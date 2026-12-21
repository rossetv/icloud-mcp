// Package server is the HTTP front: it refuses everything that is not a
// well-formed, authenticated request to /mcp before the MCP handler sees it.
package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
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

	MaxRequestBytes  int64
	MaxResponseBytes int64
	// CallTimeout is the MCP handler's timeout for one call; the front waits CallMargin longer.
	CallTimeout       time.Duration
	RequestsPerMinute int

	Logger *slog.Logger

	now       func() time.Time // tests only
	failDelay time.Duration    // tests only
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

	mu       sync.Mutex
	tokens   float64
	refilled time.Time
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
	}
	if opts.now == nil {
		opts.now = time.Now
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
		host:     strings.ToLower(opts.PublicHost),
		tokens:   float64(opts.RequestsPerMinute),
		refilled: opts.now(),
		fails:    make(chan struct{}, failSlots),
	}, nil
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
	body   bytes.Buffer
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
	if h.over || int64(h.body.Len()+len(p)) > h.limit {
		h.over = true
		return len(p), nil
	}
	return h.body.Write(p)
}

// tooLarge answers a call whose result did not fit, in the shape of the request:
// a tool result Claude can read, or a JSON-RPC error for any other method.
func (r *recorder) tooLarge(body []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	_ = json.Unmarshal(body, &m)
	if len(m.ID) == 0 {
		m.ID = json.RawMessage("null")
	}
	const text = "result too large; nothing was cut off and delivered"
	out := map[string]any{"jsonrpc": "2.0", "id": m.ID}
	if m.Method == "tools/call" {
		out["result"] = map[string]any{"isError": true, "content": []map[string]string{{"type": "text", "text": text}}}
	} else {
		out["error"] = map[string]any{"code": -32000, "message": text}
	}
	b, _ := json.Marshal(out)
	r.kind = "response_too_large"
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

	if !f.check(rec, req) {
		return
	}

	req.Body = http.MaxBytesReader(rec, req.Body, f.opts.MaxRequestBytes)
	body, err := io.ReadAll(req.Body)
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
	req.Body = io.NopCloser(bytes.NewReader(body))
	rpc = peekRPC(body)

	ctx, cancel := context.WithTimeout(req.Context(), f.opts.CallTimeout+CallMargin)
	defer cancel()
	h := &held{header: http.Header{}, limit: f.opts.MaxResponseBytes}
	f.mcp.ServeHTTP(h, req.WithContext(ctx))
	if h.over {
		rec.tooLarge(body)
		return
	}
	maps.Copy(rec.Header(), h.header)
	rec.WriteHeader(max(h.status, http.StatusOK))
	_, _ = rec.Write(h.body.Bytes())
}

// quietKinds are refusals any local process can cause before it signs in; only a
// few of them a second are logged, so they cannot fill the log.
var quietKinds = map[string]bool{"path": true, "host": true, "origin": true, "gateway": true, "method": true, "content_type": true}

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

// check runs every refusal in order and reports whether the request may proceed.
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
	}
	if f.opts.GatewaySecret != nil {
		if !equal([]byte(req.Header.Get(gatewayHeader)), f.opts.GatewaySecret) {
			f.slow(req.Context())
			rec.refuse(http.StatusForbidden, "gateway")
			return false
		}
		req.Header.Del(gatewayHeader)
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
	if !f.authenticate(rec, req) {
		return false
	}
	if wait, ok := f.take(); !ok {
		rec.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		rec.refuse(http.StatusTooManyRequests, "rate_limit")
		return false
	}
	return true
}

func (f *front) authenticate(rec *recorder, req *http.Request) bool {
	if f.opts.Access != nil {
		email, err := f.opts.Access.Check(req.Context(), req.Header.Get(accessHeader))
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
func (f *front) take() (time.Duration, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.opts.now()
	perSec := float64(f.opts.RequestsPerMinute) / 60
	f.tokens = min(float64(f.opts.RequestsPerMinute), f.tokens+now.Sub(f.refilled).Seconds()*perSec)
	f.refilled = now
	if f.tokens < 1 {
		return time.Duration((1 - f.tokens) / perSec * float64(time.Second)), false
	}
	f.tokens--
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

// peekRPC names the JSON-RPC method, and the tool for a tool call; never arguments.
func peekRPC(body []byte) string {
	var m struct {
		Method string `json:"method"`
		Params struct {
			Name string `json:"name"`
		} `json:"params"`
	}
	if json.Unmarshal(body, &m) != nil {
		return ""
	}
	out := m.Method
	if m.Method == "tools/call" && m.Params.Name != "" {
		out += " " + m.Params.Name
	}
	if len(out) > maxLoggedNameLen {
		out = out[:maxLoggedNameLen]
	}
	return out
}
