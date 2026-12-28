// Package server is the HTTP front: it refuses everything that is not a
// well-formed, authenticated request to /mcp before the MCP handler sees it,
// a plain read of the page at / by a person signed in for the page, a file
// handed to /drop by an app that knows the drop secret, or one Claude uploads to
// /upload through a proxy that knows the upload secret. No web page can reach
// /mcp, the page at / included.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"mime"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	mcpPath          = "/mcp"
	gatewayHeader    = "X-Gateway-Secret"
	accessHeader     = "Cf-Access-Jwt-Assertion"
	minTokenBytes    = 32
	failSlots        = 4
	maxFailing       = 32
	failDelay        = time.Second
	maxLoggedNameLen = 64
	// CallMargin lets the MCP handler's own call timeout fire first and write
	// its answer; a deadline here first would leave Claude an empty reply.
	CallMargin = 10 * time.Second
	// BusyWait is how long a request waits for room in the bytes-in-flight bound
	// before it is told to retry; it must stay well under the read timeout.
	BusyWait = 5 * time.Second
	// bodyCost is the memory a request holds per body byte at its peak: the
	// front's copy, the MCP handler's own read of it and two parses into the
	// tool's input. Measured through the real handler with one large string
	// argument; JSON made of many tiny values costs more.
	bodyCost = 4
)

// AccessChecker verifies a Cloudflare Access assertion and returns the email it names.
type AccessChecker interface {
	Check(ctx context.Context, assertion string) (email string, err error)
}

// Options configures the front. Exactly one of Token and Access must be set.
type Options struct {
	PublicHost    string
	Token         []byte
	Access        AccessChecker
	GatewaySecret []byte
	// DropSecret opens POST /drop, which puts files into Drop. Without it
	// there is no such path.
	DropSecret []byte
	// UploadSecret opens POST /upload, which puts files into Drop too. Without it
	// there is no such path.
	UploadSecret []byte
	Drop         *waiting.Store
	// Page answers GET / for a sign-in PageAccess accepts, which is one for
	// another application than Access checks. Set both or neither, and only
	// with Access; without them there is no such path.
	Page       http.Handler
	PageAccess AccessChecker

	MaxRequestBytes  int64
	MaxResponseBytes int64
	// MemoryLimit is the process's soft memory limit; the requests admitted at
	// once are sized to stay under it, but one of the largest size always fits.
	MemoryLimit int64
	// CallTimeout is the MCP handler's timeout for one call; the front waits CallMargin longer.
	CallTimeout       time.Duration
	RequestsPerMinute int

	Logger *slog.Logger

	now        func() time.Time // tests only
	failDelay  time.Duration    // tests only
	callMargin time.Duration    // tests only
	busyWait   time.Duration    // tests only
}

type emailKey struct{}

// EmailFrom returns the email of the authenticated caller, or "" in token mode.
func EmailFrom(ctx context.Context) string {
	s, _ := ctx.Value(emailKey{}).(string)
	return s
}

type front struct {
	opts Options
	mcp  http.Handler
	log  *slog.Logger
	host string

	// Every failed sign-in holds a slot for the fail delay before it is answered,
	// so guesses are bounded however many connections are open; a right one never waits.
	// At most maxFailing are held or waiting: the rest are cut off unanswered.
	fails   chan struct{}
	failing atomic.Int32

	refMu                 sync.Mutex
	refWindow             time.Time
	refLogged, refSkipped int

	// inFlight is the weight of the request bodies being read or answered; a
	// request waits when its weight would take it past bound.
	flightMu sync.Mutex
	inFlight int64
	bound    int64
	wake     chan struct{} // closed and replaced each time weight is released

	rate, dropRate, uploadRate, pageRate bucket
	// Holds one entry for each file being taken in, at /upload and /drop together.
	uploads chan struct{}
}

// bucket is a token bucket refilled over a minute.
type bucket struct {
	mu        sync.Mutex
	perMinute int
	tokens    float64
	refilled  time.Time
}

func newBucket(perMinute int, now time.Time) bucket {
	return bucket{perMinute: perMinute, tokens: float64(perMinute), refilled: now}
}

// New wraps the MCP handler with the request checks.
func New(opts Options, mcp http.Handler) (http.Handler, error) {
	switch {
	case opts.PublicHost == "":
		return nil, errors.New("server: public host is required")
	case (opts.Token == nil) == (opts.Access == nil):
		return nil, errors.New("server: set exactly one of token and access")
	case opts.Token != nil && len(opts.Token) < minTokenBytes:
		return nil, fmt.Errorf("server: token must be at least %d bytes", minTokenBytes)
	case opts.MaxRequestBytes <= 0 || opts.MaxResponseBytes <= 0 || opts.CallTimeout <= 0 || opts.RequestsPerMinute <= 0:
		return nil, errors.New("server: limits must be positive")
	case opts.DropSecret != nil && (opts.Drop == nil || len(opts.DropSecret) < minTokenBytes || equal(opts.DropSecret, opts.GatewaySecret) || equal(opts.DropSecret, opts.Token)):
		return nil, fmt.Errorf("server: the drop secret needs a place for the files, at least %d bytes and its own value", minTokenBytes)
	case opts.UploadSecret != nil && (opts.Drop == nil || len(opts.UploadSecret) < minTokenBytes || equal(opts.UploadSecret, opts.GatewaySecret) || equal(opts.UploadSecret, opts.Token) || equal(opts.UploadSecret, opts.DropSecret)):
		return nil, fmt.Errorf("server: the upload secret needs a place for the files, at least %d bytes and its own value", minTokenBytes)
	case (opts.Page == nil) != (opts.PageAccess == nil) || opts.Page != nil && opts.Access == nil:
		return nil, errors.New("server: the page needs its handler, its own sign-in check and the Cloudflare sign-in")
	case opts.MaxRequestBytes > math.MaxInt64/(2*bodyCost):
		return nil, errors.New("server: request limit too large")
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.callMargin == 0 {
		opts.callMargin = CallMargin
	}
	if opts.busyWait == 0 {
		opts.busyWait = BusyWait
	}
	if opts.failDelay == 0 {
		opts.failDelay = failDelay
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &front{
		opts: opts, mcp: mcp, log: log,
		host:       strings.ToLower(opts.PublicHost),
		rate:       newBucket(opts.RequestsPerMinute, opts.now()),
		dropRate:   newBucket(dropsPerMinute, opts.now()),
		uploadRate: newBucket(uploadsPerMinute, opts.now()),
		pageRate:   newBucket(pagesPerMinute, opts.now()),
		uploads:    make(chan struct{}, uploadsAtOnce),
		fails:      make(chan struct{}, failSlots),
		wake:       make(chan struct{}),
		bound:      flightBound(opts.MaxRequestBytes, opts.MemoryLimit),
	}, nil
}

// flightBound is the weight the requests in flight may hold together: three
// quarters of the memory limit, leaving the rest to the process, but always room
// for one request of the largest size and never more than two of them.
func flightBound(maxRequest, memoryLimit int64) int64 {
	return min(max(memoryLimit/4*3, bodyCost*maxRequest), 2*bodyCost*maxRequest)
}

// recorder tracks what was sent.
type recorder struct {
	http.ResponseWriter
	status int
	kind   string
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
		r.ResponseWriter.WriteHeader(code)
	}
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.WriteHeader(http.StatusOK)
	}
	return r.ResponseWriter.Write(p)
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// held keeps what the MCP handler answers, up to limit bytes, so an answer over
// the limit can be replaced whole instead of being cut off.
type held struct {
	header http.Header
	status int
	body   []byte
	limit  int64
	over   bool
}

func (h *held) Header() http.Header { return h.header }

func (h *held) WriteHeader(code int) {
	if h.status == 0 {
		h.status = code
	}
}

func (h *held) Write(p []byte) (int, error) {
	if h.status == 0 {
		h.status = http.StatusOK
	}
	if h.over || int64(len(h.body)+len(p)) > h.limit {
		h.over = true
		return len(p), nil
	}
	// append grows a large slice by a quarter, where a bytes.Buffer doubles it.
	h.body = append(h.body, p...)
	return len(p), nil
}

// rpcInfo is all the front keeps of a request body: what it needs to answer in
// the request's shape and to name the call in the log. Never arguments.
type rpcInfo struct {
	id     json.RawMessage
	method string
	tool   string
}

func peekRPC(body []byte) rpcInfo {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	_ = json.Unmarshal(body, &m)
	return rpcInfo{id: m.ID, method: m.Method, tool: m.Params.Name}
}

// label names the JSON-RPC method, and the tool for a tool call.
func (i rpcInfo) label() string {
	out := i.method
	if i.method == "tools/call" && i.tool != "" {
		out += " " + i.tool
	}
	if len(out) > maxLoggedNameLen {
		out = out[:maxLoggedNameLen]
	}
	return out
}

// answer sends a refusal of a call in the shape of the request: a tool result
// Claude can read, or a JSON-RPC error for any other method.
func (r *recorder) answer(i rpcInfo, kind, text string) {
	id := i.id
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	out := map[string]any{"jsonrpc": "2.0", "id": id}
	if i.method == "tools/call" {
		out["result"] = map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": text}}}
	} else {
		out["error"] = map[string]any{"code": -32000, "message": text}
	}
	b, _ := json.Marshal(out)
	r.kind = kind
	r.Header().Set("Content-Type", "application/json")
	r.WriteHeader(http.StatusOK)
	_, _ = r.Write(b)
}

func (r *recorder) refuse(code int, kind string) {
	r.kind = kind
	r.Header().Set("Content-Type", "application/json")
	r.WriteHeader(code)
	_, _ = io.WriteString(r, `{"error":"`+strings.ToLower(strings.ReplaceAll(http.StatusText(code), `"`, ""))+`"}`)
}

func (f *front) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	start := f.opts.now()
	f.flushRefused()
	rec := &recorder{ResponseWriter: w, kind: "ok"}
	rec.Header().Set("Cache-Control", "no-store")
	var rpc string
	defer func() {
		if v := recover(); v != nil {
			if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				rec.kind = "aborted"
				if f.mayLogRefused() {
					f.log.Warn("request", "method", req.Method, "outcome", rec.kind)
				}
				panic(v)
			}
			rec.kind = "panic"
			f.log.Error("handler panic", "kind", fmt.Sprintf("%T", v))
			if rec.status == 0 {
				rec.refuse(http.StatusInternalServerError, "panic")
			}
		}
		if rec.kind == "response_too_large" {
			f.log.Warn("response too large", "limit", f.opts.MaxResponseBytes)
		}
		if quietKinds[rec.kind] && !f.mayLogRefused() {
			return
		}
		f.log.Info("request", "method", req.Method, "status", rec.status, "duration", f.opts.now().Sub(start),
			"outcome", rec.kind, "rpc", rpc)
	}()

	if f.opts.DropSecret != nil && req.URL.Path == dropPath {
		f.serveDrop(rec, req)
		return
	}
	if f.opts.UploadSecret != nil && req.URL.Path == uploadPath {
		f.serveUpload(rec, req)
		return
	}
	if f.opts.Page != nil && req.URL.Path == pagePath {
		f.servePage(rec, req)
		return
	}
	if !f.check(rec, req) {
		return
	}

	limit := f.opts.MaxRequestBytes
	if req.ContentLength > limit {
		rec.refuse(http.StatusRequestEntityTooLarge, "too_large")
		return
	}
	// A known length is charged by what it will cost; an unknown one as the
	// largest body until it has been read. An empty body costs nothing.
	weight := bodyCost * req.ContentLength
	if weight < 0 {
		weight = bodyCost * limit
	}
	if weight > 0 {
		if !f.acquire(req.Context(), weight) {
			rec.Header().Set("Retry-After", strconv.Itoa(max(1, int((f.opts.busyWait+time.Second-1)/time.Second))))
			rec.refuse(http.StatusServiceUnavailable, "busy")
			return
		}
		defer func() { f.release(weight) }()
	}

	req.Body = http.MaxBytesReader(rec, req.Body, limit)
	body, err := readBody(req.Body, req.ContentLength, limit)
	if err != nil {
		var tooBig *http.MaxBytesError
		var ne net.Error
		switch {
		case errors.As(err, &tooBig):
			rec.refuse(http.StatusRequestEntityTooLarge, "too_large")
		case errors.As(err, &ne) && ne.Timeout():
			rec.refuse(http.StatusRequestTimeout, "read_timeout")
		default:
			rec.refuse(http.StatusBadRequest, "bad_body")
		}
		return
	}
	if real := bodyCost * int64(len(body)); real < weight {
		f.release(weight - real)
		weight = real
	}
	info := peekRPC(body)
	rpc = info.label()
	req.Body = &sliceBody{b: body}

	ctx, cancel := context.WithTimeout(req.Context(), f.opts.CallTimeout+f.opts.callMargin)
	defer cancel()
	h := &held{header: http.Header{}, limit: f.opts.MaxResponseBytes}
	f.mcp.ServeHTTP(h, req.WithContext(ctx))
	switch {
	case h.over:
		rec.answer(info, "response_too_large", "result too large; nothing was cut off and delivered")
		return
	case ctx.Err() != nil && len(h.body) == 0 && h.status <= http.StatusOK:
		if req.Context().Err() != nil {
			// The caller hung up; there is nobody to answer.
			rec.kind = "client_gone"
			return
		}
		// The work outlived even the margin and nothing was said; the work may have been done.
		rec.answer(info, "timeout", "timed out; check whether it was done before trying again")
		return
	}
	maps.Copy(rec.Header(), h.header)
	rec.WriteHeader(max(h.status, http.StatusOK))
	_, _ = rec.Write(h.body)
}

// sliceBody serves a request body from memory and lets go of the bytes once
// they have all been read, so a long call does not keep them alive.
type sliceBody struct{ b []byte }

func (s *sliceBody) Read(p []byte) (int, error) {
	if len(s.b) == 0 {
		return 0, io.EOF
	}
	n := copy(p, s.b)
	s.b = s.b[n:]
	if len(s.b) == 0 {
		s.b = nil
	}
	return n, nil
}

func (s *sliceBody) Close() error { s.b = nil; return nil }

// readBody reads the whole body. With a known length it fills one buffer of
// that size, where io.ReadAll would double its way up and leave a copy behind.
func readBody(r io.Reader, length, limit int64) ([]byte, error) {
	if length <= 0 || length > limit {
		return io.ReadAll(r)
	}
	buf := make([]byte, length)
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
			return nil, io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf, nil
}

// acquire waits until weight fits in the bytes-in-flight bound, or ctx ends, or
// the busy wait runs out: a wait must end well inside the read timeout.
// The bound is by bytes, so a small request waits only while it is full.
func (f *front) acquire(ctx context.Context, weight int64) bool {
	wait := time.NewTimer(f.opts.busyWait)
	defer wait.Stop()
	for {
		f.flightMu.Lock()
		if f.inFlight+weight <= f.bound {
			f.inFlight += weight
			f.flightMu.Unlock()
			return true
		}
		wake := f.wake
		f.flightMu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return false
		case <-wait.C:
			return false
		}
	}
}

func (f *front) release(weight int64) {
	f.flightMu.Lock()
	f.inFlight -= weight
	close(f.wake)
	f.wake = make(chan struct{})
	f.flightMu.Unlock()
}

// quietKinds are refusals that need no secret of the caller's own, a wrong
// sign-in among them; only a few of them a second are logged, so they cannot
// fill the log. The delay of slow does not do that: it ends when a caller hangs up.
var quietKinds = map[string]bool{"path": true, "host": true, "origin": true, "browser": true, "gateway": true, "access": true, "auth": true, "drop_secret": true, "upload_secret": true, "upload_no_link": true, "upload_spent": true, "method": true, "content_type": true, "page_body": true}

const refusedLogsPerSecond = 5

// mayLogRefused counts a refused request and says whether its line may be written.
func (f *front) mayLogRefused() bool {
	f.refMu.Lock()
	defer f.refMu.Unlock()
	f.rollRefused()
	if f.refLogged < refusedLogsPerSecond {
		f.refLogged++
		return true
	}
	f.refSkipped++
	return false
}

// rollRefused starts a new second when the last one is over, and reports the
// refusals held back in it in one line. Called under refMu.
func (f *front) rollRefused() {
	now := f.opts.now()
	if now.Sub(f.refWindow) < time.Second {
		return
	}
	if f.refSkipped > 0 {
		f.log.Warn("refused requests not logged", "suppressed", f.refSkipped)
	}
	f.refWindow, f.refLogged, f.refSkipped = now, 0, 0
}

// flushRefused reports held-back refusals when any request arrives after the window.
func (f *front) flushRefused() {
	f.refMu.Lock()
	defer f.refMu.Unlock()
	f.rollRefused()
}

// check runs every refusal of /mcp in order and reports whether the request may proceed.
func (f *front) check(rec *recorder, req *http.Request) bool {
	switch {
	case req.URL.Path != mcpPath:
		rec.refuse(http.StatusNotFound, "path")
		return false
	case strings.ToLower(req.Host) != f.host:
		rec.refuse(http.StatusMisdirectedRequest, "host")
		return false
	case len(req.Header.Values("Origin")) > 0:
		rec.refuse(http.StatusForbidden, "origin")
		return false
	// A browser says "none" only for what a person starts, never for a request a
	// web page makes, so a value nobody knows yet is refused too. A client that
	// is no browser sends nothing.
	case slices.ContainsFunc(req.Header.Values("Sec-Fetch-Site"), func(v string) bool { return v != "none" }):
		rec.refuse(http.StatusForbidden, "browser")
		return false
	}
	if !f.fromProxy(rec, req) {
		return false
	}
	if req.Method != http.MethodPost {
		rec.Header().Set("Allow", http.MethodPost)
		rec.refuse(http.StatusMethodNotAllowed, "method")
		return false
	}
	if mt, _, err := mime.ParseMediaType(req.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		rec.refuse(http.StatusUnsupportedMediaType, "content_type")
		return false
	}
	return f.authenticate(rec, req, f.opts.Access) && f.spend(rec, &f.rate)
}

// fromProxy checks the proxy's secret, where one is set, and takes it off the request.
func (f *front) fromProxy(rec *recorder, req *http.Request) bool {
	if f.opts.GatewaySecret == nil {
		return true
	}
	if !equal([]byte(req.Header.Get(gatewayHeader)), f.opts.GatewaySecret) {
		f.slow(req.Context())
		rec.refuse(http.StatusForbidden, "gateway")
		return false
	}
	req.Header.Del(gatewayHeader)
	return true
}

// spend takes one request from the rate of b, or refuses it.
func (f *front) spend(rec *recorder, b *bucket) bool {
	wait, ok := b.take(f.opts.now())
	if !ok {
		rec.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		rec.refuse(http.StatusTooManyRequests, "rate_limit")
	}
	return ok
}

// authenticate checks the sign-in against access, or against the token where
// access is nil, and puts the email it names into the request's context.
func (f *front) authenticate(rec *recorder, req *http.Request, access AccessChecker) bool {
	if access != nil {
		email, err := access.Check(req.Context(), req.Header.Get(accessHeader))
		if err != nil || email == "" {
			f.slow(req.Context())
			rec.refuse(http.StatusForbidden, "access")
			return false
		}
		*req = *req.WithContext(context.WithValue(req.Context(), emailKey{}, email))
		return true
	}
	got, ok := bearer(req.Header.Get("Authorization"))
	if ok && equal([]byte(got), f.opts.Token) {
		return true
	}
	f.slow(req.Context())
	rec.refuse(http.StatusUnauthorized, "auth")
	return false
}

// bearer returns the token of an Authorization header; the scheme's case does not matter.
func bearer(h string) (string, bool) {
	const scheme = "Bearer "
	if len(h) < len(scheme) || !strings.EqualFold(h[:len(scheme)], scheme) {
		return "", false
	}
	return h[len(scheme):], true
}

// take spends one token of the bucket, or says how long until one is free.
func (b *bucket) take(now time.Time) (time.Duration, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	perSec := float64(b.perMinute) / 60
	b.tokens = min(float64(b.perMinute), b.tokens+now.Sub(b.refilled).Seconds()*perSec)
	b.refilled = now
	if b.tokens < 1 {
		return time.Duration((1 - b.tokens) / perSec * float64(time.Second)), false
	}
	b.tokens--
	return 0, true
}

// slow waits for a free fail slot and holds it for the fail delay. The pool is
// global, not per client: there is one allowed caller, and a client address
// behind a proxy cannot be trusted. Past maxFailing it cuts the connection with
// no answer, so waiting connections stay bounded and the attacker learns nothing.
func (f *front) slow(ctx context.Context) {
	if f.failing.Add(1) > maxFailing {
		f.failing.Add(-1)
		panic(http.ErrAbortHandler)
	}
	defer f.failing.Add(-1)
	select {
	case f.fails <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-f.fails }()
	t := time.NewTimer(f.opts.failDelay)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

// equal compares in constant time, hashing first so the length does not leak.
func equal(a, b []byte) bool {
	ha, hb := sha256.Sum256(a), sha256.Sum256(b)
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1
}
