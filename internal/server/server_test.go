package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/mcp"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	goodToken = "0123456789abcdef0123456789abcdef"
	host      = "mcp.example.com"
	secret    = "gateway-secret-value"
)

type fakeAccess struct{}

func (fakeAccess) Check(_ context.Context, a string) (string, error) {
	if a == "good" {
		return "me@example.com", nil
	}
	return "", errors.New("bad")
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func baseOpts(buf *bytes.Buffer, c *clock) Options {
	return Options{
		PublicHost: host, Token: []byte(goodToken),
		MaxRequestBytes: 1024, MaxResponseBytes: 64, MemoryLimit: 1 << 40, CallTimeout: time.Second, RequestsPerMinute: 60,
		Logger: slog.New(slog.NewTextHandler(buf, nil)), now: c.now, failDelay: time.Millisecond,
	}
}

type env struct {
	h     http.Handler
	logs  *bytes.Buffer
	clk   *clock
	seen  *http.Request
	calls int
	reply func(w http.ResponseWriter)
}

func newEnv(t *testing.T, mod func(*Options)) *env {
	t.Helper()
	e := &env{logs: &bytes.Buffer{}, clk: &clock{time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}}
	e.reply = func(w http.ResponseWriter) { _, _ = io.WriteString(w, `{"ok":true}`) }
	mcp := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.calls++
		e.seen = r
		e.reply(w)
	})
	o := baseOpts(e.logs, e.clk)
	if mod != nil {
		mod(&o)
	}
	h, err := New(o, mcp)
	if err != nil {
		t.Fatal(err)
	}
	e.h = h
	return e
}

func req(mod func(*http.Request)) *http.Request {
	r := httptest.NewRequest("POST", "http://"+host+"/mcp", strings.NewReader(`{"method":"tools/call","params":{"name":"mail_search","arguments":{"q":"SECRETBODY"}}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+goodToken)
	if mod != nil {
		mod(r)
	}
	return r
}

func (e *env) do(r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	e.h.ServeHTTP(w, r)
	return w
}

func TestRefusals(t *testing.T) {
	gw := func(o *Options) { o.GatewaySecret = []byte(secret) }
	tests := []struct {
		name string
		mod  func(*Options)
		r    func(*http.Request)
		code int
	}{
		{"ok", nil, nil, 200},
		{"wrong path", nil, func(r *http.Request) { r.URL.Path = "/mcp/x" }, 404},
		{"wrong host", nil, func(r *http.Request) { r.Host = "evil.example.org" }, 421},
		{"host with unexpected port", nil, func(r *http.Request) { r.Host = host + ":8443" }, 421},
		{"host case-insensitive", nil, func(r *http.Request) { r.Host = "MCP.Example.COM" }, 200},
		{"origin present", nil, func(r *http.Request) { r.Header.Set("Origin", "https://example.org") }, 403},
		{"gateway missing", gw, nil, 403},
		{"gateway wrong", gw, func(r *http.Request) { r.Header.Set(gatewayHeader, "nope") }, 403},
		{"gateway right", gw, func(r *http.Request) { r.Header.Set(gatewayHeader, secret) }, 200},
		{"get refused", nil, func(r *http.Request) { r.Method = "GET" }, 405},
		{"wrong content type", nil, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, 415},
		{"no token", nil, func(r *http.Request) { r.Header.Del("Authorization") }, 401},
		{"wrong token", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+goodToken[:31]+"x") }, 401},
		{"scheme in lower case", nil, func(r *http.Request) { r.Header.Set("Authorization", "bearer "+goodToken) }, 200},
		{"scheme in upper case", nil, func(r *http.Request) { r.Header.Set("Authorization", "BEARER "+goodToken) }, 200},
		{"scheme with no token", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer") }, 401},
		{"other scheme", nil, func(r *http.Request) { r.Header.Set("Authorization", "Basic "+goodToken) }, 401},
		{"short token", nil, func(r *http.Request) { r.Header.Set("Authorization", "Bearer x") }, 401},
		{"access good", func(o *Options) { o.Token, o.Access = nil, fakeAccess{} }, func(r *http.Request) { r.Header.Set(accessHeader, "good") }, 200},
		{"access bad", func(o *Options) { o.Token, o.Access = nil, fakeAccess{} }, func(r *http.Request) { r.Header.Set(accessHeader, "bad") }, 403},
		{"access missing", func(o *Options) { o.Token, o.Access = nil, fakeAccess{} }, nil, 403},
		{"body too large", func(o *Options) { o.MaxRequestBytes = 10 }, nil, 413},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, tc.mod)
			w := e.do(req(tc.r))
			if w.Code != tc.code {
				t.Fatalf("code %d, want %d", w.Code, tc.code)
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Error("no-store missing")
			}
			if tc.code != 200 {
				if e.calls != 0 {
					t.Error("mcp reached on a refusal")
				}
				if b := w.Body.String(); !strings.HasPrefix(b, `{"error":"`) || strings.Contains(b, "evil") {
					t.Errorf("body %q", b)
				}
			}
		})
	}
}

func TestOrderOriginBeforeAuth(t *testing.T) {
	e := newEnv(t, nil)
	w := e.do(req(func(r *http.Request) { r.Header.Set("Origin", "x"); r.Header.Del("Authorization") }))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestNewValidates(t *testing.T) {
	tests := map[string]func(*Options){
		"neither": func(o *Options) { o.Token = nil },
		"both":    func(o *Options) { o.Access = fakeAccess{} },
		"short":   func(o *Options) { o.Token = []byte("short") },
		"no host": func(o *Options) { o.PublicHost = "" },
		"no cap":  func(o *Options) { o.MaxRequestBytes = 0 },
		"the token as drop secret": func(o *Options) {
			o.DropSecret, o.Drop = o.Token, &waiting.Store{}
		},
		"the token as upload secret": func(o *Options) {
			o.UploadSecret, o.Drop = o.Token, &waiting.Store{}
		},
		"the gateway's as upload secret": func(o *Options) {
			o.GatewaySecret = []byte(uploadSecret)
			o.UploadSecret, o.Drop = []byte(uploadSecret), &waiting.Store{}
		},
		"the drop secret as upload secret": func(o *Options) {
			o.DropSecret, o.UploadSecret, o.Drop = []byte(dropSecret), []byte(dropSecret), &waiting.Store{}
		},
		"a short upload secret": func(o *Options) {
			o.UploadSecret, o.Drop = []byte("short"), &waiting.Store{}
		},
	}
	for name, mod := range tests {
		t.Run(name, func(t *testing.T) {
			o := baseOpts(&bytes.Buffer{}, &clock{})
			mod(&o)
			if _, err := New(o, nil); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestGatewayHeaderStripped(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.GatewaySecret = []byte(secret) })
	e.do(req(func(r *http.Request) { r.Header.Set(gatewayHeader, secret) }))
	if e.seen == nil || e.seen.Header.Get(gatewayHeader) != "" {
		t.Fatal("gateway header reached the mcp handler")
	}
}

func TestEmailInContext(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Token, o.Access = nil, fakeAccess{} })
	e.do(req(func(r *http.Request) { r.Header.Set(accessHeader, "good") }))
	if got := EmailFrom(e.seen.Context()); got != "me@example.com" {
		t.Fatalf("email %q", got)
	}
}

func TestBodyRestoredForMCP(t *testing.T) {
	e := newEnv(t, nil)
	e.do(req(nil))
	b, _ := io.ReadAll(e.seen.Body)
	if !strings.Contains(string(b), "SECRETBODY") {
		t.Fatalf("body lost: %q", b)
	}
}

func wrongToken(r *http.Request) { r.Header.Set("Authorization", "Bearer wrong") }

func TestWrongGuessesAreBoundedAcrossConnections(t *testing.T) {
	const delay, n = 20 * time.Millisecond, 16
	tests := []struct {
		name string
		mod  func(*Options)
		code int
	}{
		{"token", nil, 401},
		{"access", func(o *Options) { o.Token, o.Access = nil, fakeAccess{} }, 403},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, func(o *Options) {
				o.failDelay = delay
				if tc.mod != nil {
					tc.mod(o)
				}
			})
			start := time.Now()
			var wg sync.WaitGroup
			for range n {
				wg.Go(func() {
					if w := e.do(req(wrongToken)); w.Code != tc.code {
						t.Errorf("code %d", w.Code)
					}
				})
			}
			wg.Wait()
			if got, floor := time.Since(start), delay*n/failSlots; got < floor {
				t.Fatalf("%d wrong guesses answered in %v, want at least %v", n, got, floor)
			}
		})
	}
}

func TestOwnerIsNotQueuedBehindWrongGuesses(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.failDelay = time.Hour })
	ctx, cancel := context.WithCancel(context.Background())
	var answered atomic.Int32
	var wg sync.WaitGroup
	for range 2 * failSlots {
		wg.Go(func() {
			e.do(req(wrongToken).WithContext(ctx))
			answered.Add(1)
		})
	}
	for deadline := time.Now().Add(5 * time.Second); len(e.h.(*front).fails) < failSlots; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("wrong guesses did not hold the fail slots")
		}
	}
	owner := make(chan int, 1)
	go func() { owner <- e.do(req(nil)).Code }()
	select {
	case code := <-owner:
		if code != 200 {
			t.Fatalf("owner: %d", code)
		}
	case <-time.After(5 * time.Second):
		cancel()
		t.Fatal("owner queued behind wrong guesses")
	}
	if answered.Load() != 0 {
		t.Fatal("a wrong guess was answered before its delay")
	}
	cancel()
	wg.Wait()
}

func TestWrongGuessFloodIsCutOffPastTheCap(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.failDelay = time.Hour })
	f := e.h.(*front)
	ctx, cancel := context.WithCancel(context.Background())
	const extra = 20
	var aborted, answered atomic.Int32
	var wg sync.WaitGroup
	for range maxFailing + extra {
		wg.Go(func() {
			defer func() {
				v := recover()
				if err, ok := v.(error); ok && errors.Is(err, http.ErrAbortHandler) {
					aborted.Add(1)
				} else if v != nil {
					panic(v)
				}
			}()
			if w := e.do(req(wrongToken).WithContext(ctx)); w.Code != 0 {
				answered.Add(1)
			}
		})
	}
	for deadline := time.Now().Add(5 * time.Second); aborted.Load() < extra; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("only %d of %d requests past the cap were cut off", aborted.Load(), extra)
		}
	}
	if got := f.failing.Load(); got != maxFailing {
		t.Errorf("%d held or waiting, want %d", got, maxFailing)
	}
	if answered.Load() != 0 {
		t.Errorf("%d wrong guesses were answered during the flood", answered.Load())
	}
	if w := e.do(req(nil)); w.Code != 200 {
		t.Errorf("owner during flood: %d", w.Code)
	}
	cancel()
	wg.Wait()
	if aborted.Load() != extra || f.failing.Load() != 0 {
		t.Errorf("aborted %d, still counted %d", aborted.Load(), f.failing.Load())
	}
}

func TestFailureLooksTheSameWhenThrottled(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.failDelay = 5 * time.Millisecond })
	first := e.do(req(wrongToken))
	results := make([]*httptest.ResponseRecorder, 3*failSlots)
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() { results[i] = e.do(req(wrongToken)) })
	}
	wg.Wait()
	for _, w := range results {
		if w.Code != first.Code || w.Body.String() != first.Body.String() || len(w.Header()) != len(first.Header()) ||
			w.Header().Get("Retry-After") != "" {
			t.Fatalf("throttled %d %q %v, unthrottled %d %q %v", w.Code, w.Body, w.Header(), first.Code, first.Body, first.Header())
		}
	}
}

func TestUnauthenticatedDoesNotSpendRateLimit(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.RequestsPerMinute = 3 })
	for i := 0; i < 5; i++ {
		e.do(req(wrongToken))
	}
	for i := 0; i < 3; i++ {
		if w := e.do(req(nil)); w.Code != 200 {
			t.Fatalf("req %d: %d", i, w.Code)
		}
	}
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.RequestsPerMinute = 3 })
	for i := 0; i < 3; i++ {
		if w := e.do(req(nil)); w.Code != 200 {
			t.Fatalf("req %d: %d", i, w.Code)
		}
	}
	w := e.do(req(nil))
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("limit: %d", w.Code)
	}
	e.clk.t = e.clk.t.Add(21 * time.Second)
	if w := e.do(req(nil)); w.Code != 200 {
		t.Fatalf("refill: %d", w.Code)
	}
}

func TestAnAnswerOverTheCapIsAnErrorAndNeverCutShort(t *testing.T) {
	e := newEnv(t, nil)
	e.reply = func(w http.ResponseWriter) { _, _ = w.Write(bytes.Repeat([]byte("a"), 200)) }
	w := e.do(req(nil))
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body %q is not JSON: %v", w.Body, err)
	}
	if !resp.Result.IsError || len(resp.Result.Content) != 1 ||
		!strings.Contains(resp.Result.Content[0].Text, "nothing was cut off") || strings.Contains(w.Body.String(), "aaaa") {
		t.Fatalf("body %q", w.Body)
	}
	if !strings.Contains(e.logs.String(), "response too large") {
		t.Error("no event for it")
	}
}

func TestAnAnswerAtTheCapIsDeliveredWhole(t *testing.T) {
	e := newEnv(t, nil)
	e.reply = func(w http.ResponseWriter) { _, _ = w.Write(bytes.Repeat([]byte("a"), 64)) }
	if w := e.do(req(nil)); w.Body.Len() != 64 || w.Code != 200 {
		t.Fatalf("%d, %d bytes", w.Code, w.Body.Len())
	}
}

type failingBody struct{ err error }

func (b failingBody) Read([]byte) (int, error) { return 0, b.err }

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

func TestABodyThatCannotBeReadIsNotTooLarge(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		code int
	}{
		"read timeout":  {timeoutErr{}, 408},
		"broken stream": {errors.New("unexpected EOF"), 400},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, nil)
			w := e.do(req(func(r *http.Request) { r.Body = io.NopCloser(failingBody{tc.err}) }))
			if w.Code != tc.code || e.calls != 0 {
				t.Fatalf("code %d, calls %d, want %d", w.Code, e.calls, tc.code)
			}
		})
	}
}

func TestWrongGatewayGuessesAreThrottledLikeWrongSignIns(t *testing.T) {
	const delay, n = 20 * time.Millisecond, 16
	e := newEnv(t, func(o *Options) { o.GatewaySecret = []byte(secret); o.failDelay = delay })
	start := time.Now()
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			if w := e.do(req(func(r *http.Request) { r.Header.Set(gatewayHeader, "nope") })); w.Code != 403 {
				t.Errorf("code %d", w.Code)
			}
		})
	}
	wg.Wait()
	if got, floor := time.Since(start), delay*n/failSlots; got < floor {
		t.Fatalf("%d wrong guesses answered in %v, want at least %v", n, got, floor)
	}
}

func TestRefusedRequestsLogAFewLinesASecondAndThenASummary(t *testing.T) {
	e := newEnv(t, nil)
	notFound := func(r *http.Request) { r.URL.Path = "/other" }
	for range 50 {
		e.do(req(notFound))
	}
	if got := strings.Count(e.logs.String(), "outcome=path"); got > 5 || got == 0 {
		t.Fatalf("%d lines in one second", got)
	}
	e.clk.t = e.clk.t.Add(2 * time.Second)
	e.do(req(notFound))
	if !strings.Contains(e.logs.String(), "suppressed=") {
		t.Fatalf("no summary:\n%s", e.logs)
	}
}

func TestHeldBackRefusalsAreReportedWhenAnyLaterRequestArrives(t *testing.T) {
	e := newEnv(t, nil)
	for range 50 {
		e.do(req(func(r *http.Request) { r.URL.Path = "/other" }))
	}
	e.clk.t = e.clk.t.Add(2 * time.Second)
	e.do(req(nil))
	if !strings.Contains(e.logs.String(), "suppressed=45") {
		t.Fatalf("no summary:\n%s", e.logs)
	}
}

func TestPanicRecovered(t *testing.T) {
	e := newEnv(t, nil)
	e.reply = func(http.ResponseWriter) { panic(errors.New("boom with SECRETSTACK")) }
	w := e.do(req(nil))
	if w.Code != 500 || strings.Contains(w.Body.String(), "SECRETSTACK") || strings.Contains(w.Body.String(), "goroutine") {
		t.Fatalf("%d %q", w.Code, w.Body)
	}
	if strings.Contains(e.logs.String(), "SECRETSTACK") {
		t.Error("panic message logged")
	}
}

func TestCallTimeoutSet(t *testing.T) {
	e := newEnv(t, nil)
	e.do(req(nil))
	if _, ok := e.seen.Context().Deadline(); !ok {
		t.Fatal("no deadline")
	}
}

func TestLogsHoldNoSecrets(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Token, o.Access = nil, fakeAccess{} })
	e.do(req(func(r *http.Request) {
		r.Header.Set(accessHeader, "good")
		r.Header.Set("Authorization", "Bearer "+goodToken)
	}))
	e.do(req(func(r *http.Request) { r.Header.Set(accessHeader, "bad-assertion-xyz") }))
	logs := e.logs.String()
	for _, s := range []string{goodToken, "me@example.com", "SECRETBODY", "bad-assertion-xyz", "good"} {
		if strings.Contains(logs, s) {
			t.Errorf("log holds %q:\n%s", s, logs)
		}
	}
	if !strings.Contains(logs, "tools/call mail_search") || !strings.Contains(logs, "status=200") {
		t.Errorf("log lacks method and tool:\n%s", logs)
	}
}

type nopAudit struct{}

func (nopAudit) Record(audit.Entry) error { return nil }

type blockIn struct {
	Query string `json:"query"`
}

type blockOut struct {
	Done bool `json:"done"`
}

func TestTimedOutCallReachesClaudeThroughTheFront(t *testing.T) {
	const timeout = 50 * time.Millisecond
	block := func(ctx context.Context, _ blockIn) (blockOut, error) {
		<-ctx.Done()
		return blockOut{}, ctx.Err()
	}
	core, err := mcp.New(mcp.Deps{
		Version: "test", Audit: nopAudit{}, CallTimeout: timeout, MaxRequestBytes: 1 << 16,
		Tools: []mcp.Register{func(ts *mcp.Toolset) {
			mcp.Write(ts, mcp.Tool{Name: "slow_write", Description: "writes slowly"}, block)
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	o := baseOpts(logs, &clock{time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)})
	o.CallTimeout, o.MaxResponseBytes = timeout, 1<<16
	h, err := New(o, core)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://"+host+"/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"slow_write","arguments":{"query":"x"}}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	r.Header.Set("Authorization", "Bearer "+goodToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("status %d, body %q: %v", w.Code, w.Body, err)
	}
	if !resp.Result.IsError || len(resp.Result.Content) == 0 ||
		!strings.Contains(resp.Result.Content[0].Text, "check whether it was done") {
		t.Fatalf("result %+v", resp.Result)
	}
}

func TestCutOffFloodWritesOnlyAFewLogLines(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.failDelay = time.Hour })
	ctx, cancel := context.WithCancel(context.Background())
	const extra = 400
	var aborted atomic.Int32
	var wg sync.WaitGroup
	for range maxFailing + extra {
		wg.Go(func() {
			defer func() {
				if v := recover(); v != nil {
					if err, ok := v.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
						panic(v)
					}
					aborted.Add(1)
				}
			}()
			e.do(req(wrongToken).WithContext(ctx))
		})
	}
	for deadline := time.Now().Add(10 * time.Second); aborted.Load() < extra; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("only %d requests were cut off", aborted.Load())
		}
	}
	got := strings.Count(e.logs.String(), "outcome=aborted")
	cancel()
	wg.Wait()
	if got > 2*refusedLogsPerSecond {
		t.Errorf("%d cut-off requests wrote %d log lines", extra, got)
	}
}

func TestACallThatOutlivesTheMarginIsNotAnEmptyAnswer(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.CallTimeout, o.callMargin = 10*time.Millisecond, 10*time.Millisecond })
	e.reply = func(http.ResponseWriter) { time.Sleep(60 * time.Millisecond) }
	r := rpcReq(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"x"}}`)
	w := e.do(r)
	var resp struct {
		ID     int `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("status %d, body %q: %v", w.Code, w.Body, err)
	}
	if resp.ID != 7 || !resp.Result.IsError || !strings.Contains(resp.Result.Content[0].Text, "check whether it was done") {
		t.Fatalf("body %q", w.Body)
	}

	e.reply = func(http.ResponseWriter) { time.Sleep(60 * time.Millisecond) }
	w = e.do(rpcReq(`{"jsonrpc":"2.0","id":8,"method":"ping"}`))
	if !strings.Contains(w.Body.String(), `"error"`) {
		t.Fatalf("body %q", w.Body)
	}
}

func rpcReq(body string) *http.Request {
	r := httptest.NewRequest("POST", "http://"+host+"/mcp", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+goodToken)
	return r
}

func bigReq(size int) *http.Request {
	r := httptest.NewRequest("POST", "http://"+host+"/mcp", bytes.NewReader(bytes.Repeat([]byte(" "), size)))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+goodToken)
	return r
}

func TestLargeRequestsInFlightAreBounded(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000; o.RequestsPerMinute = 600 })
	e.h.(*front).mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		<-release
	})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() { defer wg.Done(); e.do(bigReq(1000)) }()
	}
	waitFor(t, func() bool { return started.Load() == 2 })
	time.Sleep(50 * time.Millisecond)
	if n := started.Load(); n != 2 {
		t.Fatalf("%d large requests running, want 2", n)
	}
	// The bound is by bytes: with it full, even a small request waits its turn.
	small := make(chan struct{})
	go func() { e.do(bigReq(10)); close(small) }()
	time.Sleep(50 * time.Millisecond)
	if n := started.Load(); n != 2 {
		t.Fatalf("%d requests running with the bound full, want 2", n)
	}
	close(release)
	wg.Wait()
	<-small
	if n := started.Load(); n != 4 {
		t.Fatalf("%d requests ran, want 4", n)
	}
}

func TestTwoMaxSizeRequestsWhoseRealCostPassesTheMemoryLimitDoNotRunTogether(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	// One 1000 byte body costs several times that in memory once the MCP
	// handler has parsed it, so two of them do not fit under 6000.
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes, o.MemoryLimit, o.RequestsPerMinute = 1000, 6000, 600 })
	e.h.(*front).mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		<-release
	})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { e.do(bigReq(1000)) })
	}
	waitFor(t, func() bool { return started.Load() >= 1 })
	time.Sleep(50 * time.Millisecond)
	if n := started.Load(); n != 1 {
		t.Fatalf("%d max-size requests running together, want 1", n)
	}
	// A small request still runs beside the large one.
	wg.Go(func() { e.do(bigReq(10)) })
	waitFor(t, func() bool { return started.Load() == 2 })
	close(release)
	wg.Wait()
	if n := started.Load(); n != 3 {
		t.Fatalf("%d requests ran, want 3", n)
	}
}

func TestOneMaxSizeRequestIsAdmittedWhateverTheMemoryLimit(t *testing.T) {
	for name, length := range map[string]int64{"known length": 1000, "unknown length": -1} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, func(o *Options) { o.MaxRequestBytes, o.MemoryLimit, o.busyWait = 1000, 100, 20*time.Millisecond })
			w := e.do(req(func(r *http.Request) {
				r.Body = io.NopCloser(strings.NewReader(strings.Repeat(" ", 1000)))
				r.ContentLength = length
			}))
			if w.Code != http.StatusOK || e.calls != 1 {
				t.Fatalf("code %d, calls %d", w.Code, e.calls)
			}
		})
	}
}

func TestASmallRequestRunsBesideALargeOneWhileTheBoundHasRoom(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000; o.RequestsPerMinute = 600 })
	e.h.(*front).mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started.Add(1)
		<-release
	})
	// What is held leaves room for one large request, then for a small one
	// only if the small one is charged its real size and not the limit.
	f := e.h.(*front)
	f.acquire(context.Background(), f.bound-bodyCost*1010)
	var wg sync.WaitGroup
	for i, size := range []int{1000, 10} {
		wg.Add(1)
		go func() { defer wg.Done(); e.do(bigReq(size)) }()
		waitFor(t, func() bool { return started.Load() == int32(i+1) })
	}
	close(release)
	wg.Wait()
}

func TestAWaitingRequestIsAnsweredBusyBeforeTheReadTimeout(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000; o.busyWait = 20 * time.Millisecond })
	e.h.(*front).acquire(context.Background(), e.h.(*front).bound)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- e.do(bigReq(1000)) }()
	var w *httptest.ResponseRecorder
	select {
	case w = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a waiting request was not answered busy")
	}
	if w.Code != http.StatusServiceUnavailable || e.calls != 0 || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("code %d, calls %d, retry-after %q", w.Code, e.calls, w.Header().Get("Retry-After"))
	}
	if !strings.Contains(e.logs.String(), "outcome=busy") {
		t.Fatalf("logs %q", e.logs)
	}
}

func TestWeightFollowsTheRealSizeOfTheBody(t *testing.T) {
	for name, tc := range map[string]struct {
		length int64
		body   string
		want   int64
	}{
		"empty body":   {0, "", 0},
		"chunked body": {-1, strings.Repeat(" ", 10), bodyCost * 10},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000 })
			f := e.h.(*front)
			var held int64 = -2
			f.mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				f.flightMu.Lock()
				held = f.inFlight
				f.flightMu.Unlock()
			})
			w := e.do(req(func(r *http.Request) {
				r.Body = io.NopCloser(strings.NewReader(tc.body))
				r.ContentLength = tc.length
			}))
			if w.Code != http.StatusOK || held != tc.want {
				t.Fatalf("code %d, %d bytes held during the call, want %d", w.Code, held, tc.want)
			}
			if f.inFlight != 0 {
				t.Fatalf("%d bytes still held after the call", f.inFlight)
			}
		})
	}
}

func TestAnEmptyBodyIsNotHeldUpByAFullBound(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000; o.busyWait = time.Second })
	e.h.(*front).acquire(context.Background(), e.h.(*front).bound)
	w := e.do(req(func(r *http.Request) { r.Body = http.NoBody; r.ContentLength = 0 }))
	if w.Code != http.StatusOK {
		t.Fatalf("code %d", w.Code)
	}
}

func TestARequestOverTheLimitIsRefusedAtOnce(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000; o.busyWait = time.Second })
	e.h.(*front).acquire(context.Background(), e.h.(*front).bound)
	w := e.do(bigReq(1001))
	if w.Code != http.StatusRequestEntityTooLarge || e.calls != 0 {
		t.Fatalf("code %d, calls %d", w.Code, e.calls)
	}
	if f := e.h.(*front); f.inFlight != f.bound {
		t.Fatalf("in flight %d", f.inFlight)
	}
}

// genBody makes n bytes as they are read, holding none of them.
type genBody struct{ n int }

func (g *genBody) Read(p []byte) (int, error) {
	if g.n == 0 {
		return 0, io.EOF
	}
	n := min(len(p), g.n)
	clear(p[:n])
	g.n -= n
	return n, nil
}

func TestTheBodyBufferIsCollectableWhileTheCallRuns(t *testing.T) {
	const size = 16 << 20
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 2 * size; o.RequestsPerMinute = 600 })
	var heap uint64
	e.h.(*front).mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		heap = m.HeapAlloc
	})
	w := e.do(req(func(r *http.Request) { r.Body = io.NopCloser(&genBody{size}); r.ContentLength = size }))
	if w.Code != http.StatusOK || heap == 0 {
		t.Fatalf("code %d", w.Code)
	}
	if heap > size/2 {
		t.Fatalf("%d bytes of heap live after the body was read, the %d byte buffer is still held", heap, size)
	}
}

func TestAClientThatHangsUpIsNotAnsweredAsATimeout(t *testing.T) {
	e := newEnv(t, nil)
	ctx, cancel := context.WithCancel(context.Background())
	e.h.(*front).mcp = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		<-r.Context().Done()
	})
	w := e.do(req(nil).WithContext(ctx))
	if strings.Contains(w.Body.String(), "check whether it was done") || strings.Contains(e.logs.String(), "outcome=timeout") {
		t.Fatalf("body %q, logs %q", w.Body, e.logs)
	}
	if !strings.Contains(e.logs.String(), "outcome=client_gone") {
		t.Fatalf("logs %q", e.logs)
	}
}

func TestAWaitingRequestGivesUpWhenItsContextEnds(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.MaxRequestBytes = 1000 })
	f := e.h.(*front)
	f.acquire(context.Background(), f.bound)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	w := e.do(bigReq(1000).WithContext(ctx))
	if w.Code != http.StatusServiceUnavailable || e.calls != 0 {
		t.Fatalf("code %d, calls %d", w.Code, e.calls)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("condition not reached")
}

func BenchmarkLargeBody(b *testing.B) {
	e := &env{logs: &bytes.Buffer{}, clk: &clock{time.Now()}}
	o := baseOpts(e.logs, e.clk)
	o.MaxRequestBytes, o.RequestsPerMinute = 64<<20, 1_000_000
	h, _ := New(o, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
	}))
	payload := bytes.Repeat([]byte(" "), 40<<20)
	b.ReportAllocs()
	for b.Loop() {
		r := httptest.NewRequest("POST", "http://"+host+"/mcp", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+goodToken)
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
}
