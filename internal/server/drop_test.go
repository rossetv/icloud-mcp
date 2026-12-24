package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const dropSecret = "drop-secret-of-thirty-two-bytes-00"

type dropEnv struct {
	*env
	store *waiting.Store
}

func newDropEnv(t *testing.T) *dropEnv {
	t.Helper()
	store, err := waiting.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return &dropEnv{store: store, env: newEnv(t, func(o *Options) {
		o.GatewaySecret = []byte(secret + secret)
		o.DropSecret, o.Drop = []byte(dropSecret), store
	})}
}

// untouched fails the test if the body is read.
type untouched struct{ t *testing.T }

func (u untouched) Read([]byte) (int, error) {
	u.t.Error("the body was read")
	return 0, io.EOF
}

func (d *dropEnv) link(t *testing.T) (code, id string) {
	t.Helper()
	code, id, _, err := d.store.Create()
	if err != nil {
		t.Fatal(err)
	}
	return code, id
}

func drop(code, body string, mod func(*http.Request)) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/drop", strings.NewReader(body))
	r.Host = host
	r.Header.Set("X-Drop-Secret", dropSecret)
	r.Header.Set("X-Upload-Token", code)
	r.Header.Set("X-Drop-From", "archive")
	r.Header.Set("X-Drop-Name", "Boiler%20warranty.pdf")
	r.Header.Set("X-Drop-Since", "2025-03-03T12:00:00Z")
	r.Header.Set("X-Drop-Place", "drive")
	if mod != nil {
		mod(r)
	}
	return r
}

func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var out struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Error == "" {
		t.Fatalf("status %d, body %q", w.Code, w.Body)
	}
	return out.Error
}

func TestDropTakesAFileOnceAndLogsNothingOfIt(t *testing.T) {
	d := newDropEnv(t)
	code, id := d.link(t)
	w := d.do(drop(code, "%PDF-1.4 x", nil))
	if w.Code != http.StatusCreated || w.Body.String() != `{"name":"Boiler warranty.pdf","size":10}` {
		t.Fatalf("status %d, body %q", w.Code, w.Body)
	}
	f, status := d.store.Lookup(id)
	want := waiting.Source{App: "archive", Since: time.Date(2025, 3, 3, 12, 0, 0, 0, time.UTC)}
	if status != waiting.Here || f.From != want {
		t.Errorf("status %v, from %+v", status, f.From)
	}
	if again := d.do(drop(code, "%PDF-1.4 x", nil)); again.Code != http.StatusNotFound {
		t.Errorf("second use: %d", again.Code)
	}
	for _, secretPart := range []string{code, "Boiler", dropSecret} {
		if strings.Contains(d.logs.String(), secretPart) {
			t.Errorf("log holds %q: %s", secretPart, d.logs)
		}
	}
}

func TestDropRefusesBeforeReadingTheBodyOrUsingTheCode(t *testing.T) {
	set := func(k, v string) func(*http.Request) { return func(r *http.Request) { r.Header.Set(k, v) } }
	del := func(k string) func(*http.Request) { return func(r *http.Request) { r.Header.Del(k) } }
	cases := map[string]struct {
		mod    func(*http.Request)
		status int
	}{
		"no secret":            {del("X-Drop-Secret"), 403},
		"wrong secret":         {set("X-Drop-Secret", strings.Repeat("x", 34)), 403},
		"the /mcp secret":      {set("X-Drop-Secret", secret+secret), 403},
		"wrong host":           {func(r *http.Request) { r.Host = "other.example.com" }, 421},
		"an origin":            {set("Origin", "https://"+host), 403},
		"another method":       {func(r *http.Request) { r.Method = http.MethodPut }, 405},
		"a query":              {func(r *http.Request) { r.URL.RawQuery = "a=1" }, 404},
		"an escaped path":      {func(r *http.Request) { r.URL.RawPath = "/%64rop" }, 404},
		"no sender":            {del("X-Drop-From"), 404},
		"this app as sender":   {set("X-Drop-From", "icloud"), 404},
		"two senders":          {func(r *http.Request) { r.Header.Add("X-Drop-From", "budget") }, 404},
		"a malformed code":     {set("X-Upload-Token", "short"), 404},
		"no name":              {del("X-Drop-Name"), 422},
		"a broken name":        {set("X-Drop-Name", "%zz"), 422},
		"a name too long":      {set("X-Drop-Name", strings.Repeat("n", 256)), 422},
		"a date that is none":  {set("X-Drop-Since", "yesterday"), 422},
		"a date in the future": {set("X-Drop-Since", time.Now().Add(100*365*24*time.Hour).Format(time.RFC3339)), 422},
		"too large":            {func(r *http.Request) { r.ContentLength = waiting.MaxFileBytes + 1 }, 413},
		"no length":            {func(r *http.Request) { r.ContentLength = -1 }, 422},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			d := newDropEnv(t)
			code, id := d.link(t)
			r := drop(code, "x", c.mod)
			r.Body = io.NopCloser(untouched{t})
			if w := d.do(r); w.Code != c.status {
				t.Errorf("status %d, want %d: %s", w.Code, c.status, w.Body)
			}
			if _, status := d.store.Lookup(id); status != waiting.Waiting {
				t.Errorf("the link was used: %v", status)
			}
		})
	}
}

func TestDropAnswersAnUnknownLinkAndAMissingSenderAlike(t *testing.T) {
	d := newDropEnv(t)
	code, _ := d.link(t)
	noSender := errorOf(t, d.do(drop(code, "x", func(r *http.Request) { r.Header.Del("X-Drop-From") })))
	unknown := errorOf(t, d.do(drop(strings.Repeat("a", 43), "x", nil)))
	if noSender != unknown {
		t.Errorf("%q and %q", noSender, unknown)
	}
}

func TestTheDropSecretOpensNothingAtMCP(t *testing.T) {
	d := newDropEnv(t)
	for _, header := range []string{"X-Gateway-Secret", "X-Drop-Secret"} {
		w := d.do(req(func(r *http.Request) { r.Header.Set(header, dropSecret) }))
		if w.Code != http.StatusForbidden || d.calls != 0 {
			t.Errorf("%s: status %d, %d calls", header, w.Code, d.calls)
		}
	}
}

func TestDropIsNoPathWithoutASecret(t *testing.T) {
	e := newEnv(t, nil)
	if w := e.do(drop(strings.Repeat("a", 43), "x", nil)); w.Code != http.StatusNotFound || e.calls != 0 {
		t.Errorf("status %d", w.Code)
	}
}

// gate holds a drop in the middle of its body until let go.
type gate struct {
	reached, go_ chan struct{}
	done         bool
}

func (g *gate) Read(p []byte) (int, error) {
	if g.done {
		return 0, io.EOF
	}
	g.done = true
	g.reached <- struct{}{}
	<-g.go_
	return copy(p, "x"), nil
}

func TestDropsAreBoundedAtOnceAndByTheMinuteWithoutHoldingUpMCP(t *testing.T) {
	d := newDropEnv(t)
	release := make(chan struct{})
	finished := make(chan int)
	for range dropsAtOnce {
		code, _ := d.link(t)
		g := &gate{reached: make(chan struct{}), go_: release}
		r := drop(code, "x", nil)
		r.Body = io.NopCloser(g)
		go func() {
			w := httptest.NewRecorder()
			d.h.ServeHTTP(w, r)
			finished <- w.Code
		}()
		<-g.reached
	}
	code, _ := d.link(t)
	if w := d.do(drop(code, "x", nil)); w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Errorf("while full: %d", w.Code)
	}
	if w := d.do(req(func(r *http.Request) { r.Header.Set("X-Gateway-Secret", secret+secret) })); w.Code != http.StatusOK {
		t.Errorf("/mcp while drops are full: %d", w.Code)
	}
	close(release)
	for range dropsAtOnce {
		<-finished
	}

	unknown := strings.Repeat("a", 43)
	var last *httptest.ResponseRecorder
	for range dropsPerMinute {
		last = d.do(drop(unknown, "x", nil))
	}
	if last.Code != http.StatusTooManyRequests || last.Header().Get("Retry-After") == "" {
		t.Errorf("past the rate: %d", last.Code)
	}
	if w := d.do(req(func(r *http.Request) { r.Header.Set("X-Gateway-Secret", secret+secret) })); w.Code != http.StatusOK {
		t.Errorf("/mcp past the drops' rate: %d", w.Code)
	}
}

func TestDropSaysWhenTheFileDoesNotArriveWhole(t *testing.T) {
	d := newDropEnv(t)
	code, _ := d.link(t)
	r := drop(code, "x", nil)
	// A real server reports a body cut short as an error.
	r.Body, r.ContentLength = io.NopCloser(failingBody{io.ErrUnexpectedEOF}), 10
	if w := d.do(r); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("status %d: %s", w.Code, w.Body)
	}
}
