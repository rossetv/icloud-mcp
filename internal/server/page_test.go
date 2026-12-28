package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// accepts is a sign-in check for one application: it takes only its own assertion.
type accepts struct {
	assertion string
	asked     int
}

func (a *accepts) Check(_ context.Context, got string) (string, error) {
	a.asked++
	if got == a.assertion {
		return "sam@example.com", nil
	}
	return "", errors.New("made for another application")
}

type pageEnv struct {
	*env
	tools, page *accepts
	shown       int
	email       string
	header      http.Header
}

func newPageEnv(t *testing.T, mod func(*Options)) *pageEnv {
	t.Helper()
	p := &pageEnv{tools: &accepts{assertion: "for-tools"}, page: &accepts{assertion: "for-page"}}
	p.env = newEnv(t, func(o *Options) {
		o.Token, o.Access, o.PageAccess = nil, p.tools, p.page
		o.Page = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p.shown++
			p.email, p.header = EmailFrom(r.Context()), r.Header
			_, _ = io.WriteString(w, "PAGE")
		})
		if mod != nil {
			mod(o)
		}
	})
	return p
}

func pageReq(mod func(*http.Request)) *http.Request {
	r := httptest.NewRequest("GET", "http://"+host+"/", nil)
	r.Header.Set(accessHeader, "for-page")
	if mod != nil {
		mod(r)
	}
	return r
}

func toolsReq(mod func(*http.Request)) *http.Request {
	return req(func(r *http.Request) {
		r.Header.Del("Authorization")
		r.Header.Set(accessHeader, "for-tools")
		if mod != nil {
			mod(r)
		}
	})
}

func TestThePageIsRefusedBeforeItIsReached(t *testing.T) {
	gateway := func(o *Options) { o.GatewaySecret = []byte(secret) }
	set := func(k, v string) func(*http.Request) { return func(r *http.Request) { r.Header.Set(k, v) } }
	tests := map[string]struct {
		opts func(*Options)
		r    func(*http.Request)
		code int
		body string
	}{
		"a query":                 {r: func(r *http.Request) { r.URL.RawQuery = "a=1" }, code: 404, body: "not found"},
		"a bare question mark":    {r: func(r *http.Request) { r.URL.ForceQuery = true }, code: 404, body: "not found"},
		"an escaped path":         {r: func(r *http.Request) { r.URL.RawPath = "%2F" }, code: 404, body: "not found"},
		"another path":            {r: func(r *http.Request) { r.URL.Path = "/index.html" }, code: 404, body: "not found"},
		"another host":            {r: func(r *http.Request) { r.Host = "server.example.com" }, code: 421, body: "misdirected request"},
		"no proxy secret":         {opts: gateway, code: 403, body: "forbidden"},
		"a wrong proxy secret":    {opts: gateway, r: set(gatewayHeader, "nope"), code: 403, body: "forbidden"},
		"HEAD":                    {r: func(r *http.Request) { r.Method = "HEAD" }, code: 405, body: "method not allowed"},
		"POST":                    {r: func(r *http.Request) { r.Method = "POST" }, code: 405, body: "method not allowed"},
		"a body":                  {r: func(r *http.Request) { r.ContentLength = 4 }, code: 400, body: "bad request"},
		"a body of unknown size":  {r: func(r *http.Request) { r.ContentLength = -1 }, code: 400, body: "bad request"},
		"no sign-in":              {r: func(r *http.Request) { r.Header.Del(accessHeader) }, code: 403, body: "forbidden"},
		"a sign-in for the tools": {r: set(accessHeader, "for-tools"), code: 403, body: "forbidden"},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			p := newPageEnv(t, tc.opts)
			w := p.do(pageReq(tc.r))
			if w.Code != tc.code || w.Body.String() != `{"error":"`+tc.body+`"}` {
				t.Errorf("answered %d %q, want %d %q", w.Code, w.Body, tc.code, tc.body)
			}
			if p.shown != 0 || p.calls != 0 {
				t.Error("a handler was reached")
			}
			if tc.code == http.StatusMethodNotAllowed && w.Header().Get("Allow") != "GET" {
				t.Errorf("Allow %q", w.Header().Get("Allow"))
			}
		})
	}
}

func TestThePageIsShownToItsOwnSignIn(t *testing.T) {
	p := newPageEnv(t, func(o *Options) { o.GatewaySecret = []byte(secret) })
	w := p.do(pageReq(func(r *http.Request) {
		r.Header.Set(gatewayHeader, secret)
		// A link to the page from anywhere must open it.
		r.Header.Set("Sec-Fetch-Site", "cross-site")
	}))
	if w.Code != 200 || w.Body.String() != "PAGE" || p.calls != 0 {
		t.Fatalf("answered %d %q, tools reached %d times", w.Code, w.Body, p.calls)
	}
	if p.email != "sam@example.com" {
		t.Errorf("the page was given the email %q", p.email)
	}
	if p.header.Get(gatewayHeader) != "" {
		t.Error("the proxy's secret reached the page")
	}
}

func TestASignInForThePageDoesNotOpenTheTools(t *testing.T) {
	p := newPageEnv(t, nil)
	w := p.do(toolsReq(func(r *http.Request) { r.Header.Set(accessHeader, "for-page") }))
	if w.Code != 403 || p.calls != 0 {
		t.Fatalf("answered %d, tools reached %d times", w.Code, p.calls)
	}
}

func TestWithoutThePageThereIsNoSuchPath(t *testing.T) {
	e := newEnv(t, func(o *Options) { o.Token, o.Access = nil, fakeAccess{} })
	if w := e.do(pageReq(nil)); w.Code != 404 || e.calls != 0 {
		t.Fatalf("answered %d", w.Code)
	}
}

func TestNewRefusesAPageThatCannotBeGuarded(t *testing.T) {
	page := http.NotFoundHandler()
	tests := map[string]func(*Options){
		"no check of its own": func(o *Options) { o.Token, o.Access, o.Page = nil, fakeAccess{}, page },
		"a check and no page": func(o *Options) { o.Token, o.Access, o.PageAccess = nil, fakeAccess{}, fakeAccess{} },
		"the token mode":      func(o *Options) { o.Page, o.PageAccess = page, fakeAccess{} },
		"no sign-in at all":   func(o *Options) { o.Token, o.Page, o.PageAccess = nil, page, fakeAccess{} },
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

func TestAWebPageCannotCallTheTools(t *testing.T) {
	tests := map[string]struct {
		values  []string
		refused bool
	}{
		"not sent":            {nil, false},
		"none":                {[]string{"none"}, false},
		"same-origin":         {[]string{"same-origin"}, true},
		"same-site":           {[]string{"same-site"}, true},
		"cross-site":          {[]string{"cross-site"}, true},
		"a value not yet met": {[]string{"nearby"}, true},
		"empty":               {[]string{""}, true},
		"none and cross-site": {[]string{"none", "cross-site"}, true},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			p := newPageEnv(t, nil)
			w := p.do(toolsReq(func(r *http.Request) { r.Header["Sec-Fetch-Site"] = tc.values }))
			if tc.refused && (w.Code != 403 || p.calls != 0 || p.tools.asked != 0) {
				t.Errorf("answered %d, sign-in asked %d times, tools reached %d times", w.Code, p.tools.asked, p.calls)
			}
			if !tc.refused && (w.Code != 200 || p.calls != 1) {
				t.Errorf("answered %d, tools reached %d times", w.Code, p.calls)
			}
		})
	}
}

func TestAWebPageIsRefusedBeforeTheProxySecretIsLookedAt(t *testing.T) {
	p := newPageEnv(t, func(o *Options) { o.GatewaySecret = []byte(secret) })
	p.do(toolsReq(func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") }))
	if logs := p.logs.String(); !strings.Contains(logs, "outcome=browser") {
		t.Fatalf("refused for another reason:\n%s", logs)
	}
}

func TestThePageAndTheToolsSpendSeparateRates(t *testing.T) {
	p := newPageEnv(t, func(o *Options) { o.RequestsPerMinute = 2 })
	for i := range pagesPerMinute {
		if w := p.do(pageReq(nil)); w.Code != 200 {
			t.Fatalf("page load %d: %d", i, w.Code)
		}
	}
	w := p.do(pageReq(nil))
	if w.Code != 429 || w.Header().Get("Retry-After") == "" || p.shown != pagesPerMinute {
		t.Fatalf("past the rate: %d, Retry-After %q, shown %d times", w.Code, w.Header().Get("Retry-After"), p.shown)
	}
	for range 2 {
		if w := p.do(toolsReq(nil)); w.Code != 200 {
			t.Fatalf("the page's rate used up the tools': %d", w.Code)
		}
	}

	p = newPageEnv(t, func(o *Options) { o.RequestsPerMinute = 2 })
	for range 3 {
		p.do(toolsReq(nil))
	}
	if w := p.do(toolsReq(nil)); w.Code != 429 {
		t.Fatalf("the tools' rate was not used up: %d", w.Code)
	}
	if w := p.do(pageReq(nil)); w.Code != 200 {
		t.Fatalf("the tools' rate used up the page's: %d", w.Code)
	}
}

func TestRefusedPageSignInsAreSlowed(t *testing.T) {
	p := newPageEnv(t, func(o *Options) { o.failDelay = time.Hour })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.do(pageReq(func(r *http.Request) { r.Header.Del(accessHeader) }).WithContext(ctx))
	}()
	waitFor(t, func() bool { return len(p.h.(*front).fails) == 1 })
	cancel()
	<-done
}

func TestThePageLogsNoEmail(t *testing.T) {
	p := newPageEnv(t, nil)
	p.do(pageReq(nil))
	p.do(toolsReq(nil))
	if logs := p.logs.String(); strings.Contains(logs, "sam@example.com") || !strings.Contains(logs, "status=200") {
		t.Fatalf("log:\n%s", logs)
	}
}

func TestRefusalsBeforeAnySignInCannotFillTheLog(t *testing.T) {
	tests := map[string]struct {
		outcome string
		r       func(*http.Request) *http.Request
	}{
		"a query":         {"path", func(r *http.Request) *http.Request { r.URL.RawQuery = "a=1"; return r }},
		"another host":    {"host", func(r *http.Request) *http.Request { r.Host = "server.example.com"; return r }},
		"no proxy secret": {"gateway", func(r *http.Request) *http.Request { r.Header.Del(gatewayHeader); return r }},
		"POST":            {"method", func(r *http.Request) *http.Request { r.Method = "POST"; return r }},
		"a body":          {"page_body", func(r *http.Request) *http.Request { r.ContentLength = 4; return r }},
		"a web page at the tools": {"browser", func(r *http.Request) *http.Request {
			r.URL.Path = mcpPath
			r.Header.Set("Sec-Fetch-Site", "cross-site")
			return r
		}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			p := newPageEnv(t, func(o *Options) {
				o.GatewaySecret, o.failDelay = []byte(secret), time.Nanosecond
			})
			const sent = 50
			for range sent {
				p.do(tc.r(pageReq(func(r *http.Request) {
					r.Header.Del(accessHeader)
					r.Header.Set(gatewayHeader, secret)
				})))
			}
			if got := strings.Count(p.logs.String(), "outcome="+tc.outcome+" "); got == 0 || got > refusedLogsPerSecond {
				t.Errorf("%d refused requests wrote %d lines of %q:\n%s", sent, got, tc.outcome, p.logs)
			}
			if p.page.asked != 0 || p.tools.asked != 0 {
				t.Error("a sign-in was looked at")
			}
		})
	}
}

func TestRefusedSignInsOfCallersWhoHangUpCannotFillTheLog(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	slow := func(o *Options) { o.failDelay = time.Hour }
	noSignIn := func(r *http.Request) { r.Header.Del(accessHeader) }
	tests := map[string]struct {
		outcome string
		env     *env
		r       *http.Request
	}{
		"the page":           {"access", newPageEnv(t, slow).env, pageReq(noSignIn)},
		"the tools":          {"access", newPageEnv(t, slow).env, toolsReq(noSignIn)},
		"the tools by token": {"auth", newEnv(t, slow), req(wrongToken)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			const sent = 50
			for range sent {
				tc.env.do(tc.r.WithContext(gone))
			}
			if got := strings.Count(tc.env.logs.String(), "outcome="+tc.outcome+" "); got != refusedLogsPerSecond {
				t.Errorf("%d refused requests wrote %d lines of %q", sent, got, tc.outcome)
			}
			tc.env.clk.t = tc.env.clk.t.Add(2 * time.Second)
			tc.env.do(tc.r.WithContext(gone))
			if !strings.Contains(tc.env.logs.String(), "suppressed=45") {
				t.Errorf("no summary:\n%s", tc.env.logs)
			}
		})
	}
}
