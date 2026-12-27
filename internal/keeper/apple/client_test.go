package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

// All values here are invented.
const (
	canary   = "CANARYVALUE"
	loginURL = "https://setup.icloud.com/setup/ws/1/accountLogin?clientId=" + canary
	findURL  = "https://p42-fmipweb.icloud.com:443/fmipservice/client/web/initClient?dsid=" + canary
)

func cookie(name, value string) login.Cookie {
	return login.Cookie{Name: name, Value: value, Domain: ".icloud.com", Path: "/", Expires: -1}
}

func invented() login.Login {
	return login.Login{
		Cookies: []login.Cookie{
			cookie("X-APPLE-WEBAUTH-TOKEN", `"v=2:t=`+canary+`=="`),
			cookie("X-APPLE-WEBAUTH-HSA-LOGIN", "unlisted"),
			cookie("X-APPLE-DS-WEB-SESSION-TOKEN", "unlisted"),
		},
		Token:    login.Token{Token: canary, Trust: "trusted", Country: "GBR"},
		LoginURL: loginURL, FindURL: findURL, Agent: "Browser/1.0",
	}
}

// apple records what is sent and answers each request with the next reply.
type apple struct {
	sent    []*http.Request
	bodies  []string
	replies []reply
}

type reply struct {
	status  int
	body    string
	cookies []string
}

func (a *apple) RoundTrip(r *http.Request) (*http.Response, error) {
	b, _ := io.ReadAll(r.Body)
	a.sent, a.bodies = append(a.sent, r), append(a.bodies, string(b))
	p := reply{status: 200, body: `{"content":[]}`}
	if len(a.replies) > 0 {
		p, a.replies = a.replies[0], a.replies[1:]
	}
	h := http.Header{}
	for _, c := range p.cookies {
		h.Add("Set-Cookie", c)
	}
	return &http.Response{StatusCode: p.status, Header: h, Body: io.NopCloser(strings.NewReader(p.body))}, nil
}

type tripper func(*http.Request) (*http.Response, error)

func (f tripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func client(family bool, replies ...reply) (*Client, *apple) {
	a := &apple{replies: replies}
	return New(invented(), family, a), a
}

const list = `{"userInfo":{"membersInfo":{
  "100":{"firstName":"Sam","lastName":"Example","deviceFetchStatus":"DONE"}}},
 "other":{"unknown":1},
 "content":[
  {"id":"a","name":"Own phone","deviceDisplayName":"iPhone 1","modelDisplayName":"iPhone","deviceClass":"iPhone","fmlyShare":false,"prsId":null,
   "location":{"latitude":10,"longitude":20,"horizontalAccuracy":5,"timeStamp":1000000,"extra":true}},
  {"id":"b","name":"Sam's iPhone","modelDisplayName":"iPhone","deviceClass":"iPhone","fmlyShare":true,"prsId":"100"},
  {"id":"c","name":"Tablet","deviceClass":"iPad","fmlyShare":true,"prsId":"200","location":null},
  {"id":"d","name":"One coordinate","fmlyShare":false,"location":{"latitude":10,"timeStamp":1000000}},
  {"id":"e","name":"Off the globe","location":{"latitude":91,"longitude":20,"timeStamp":1000000}},
  {"id":"f","name":"No time","location":{"latitude":10,"longitude":20}},
  {"id":"g","name":"Shared without a person","fmlyShare":true}
 ]}`

func TestDevicesReadsOwnAndFamilyAndOnlyWholeLocations(t *testing.T) {
	c, a := client(true, reply{status: 200, body: list})
	got, err := c.Devices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	fix := &Fix{At: time.UnixMilli(1000000).UTC(), Latitude: 10, Longitude: 20, Accuracy: 5}
	want := List{Devices: []Device{
		{ID: "a", Name: "Own phone", Model: "iPhone 1", Kind: "iPhone", Fix: fix},
		{ID: "b", Name: "Sam's iPhone", Model: "iPhone", Kind: "iPhone", Owner: "Sam Example", Family: true},
		{ID: "c", Name: "Tablet", Kind: "iPad", Owner: "a family member", Family: true},
		{ID: "d", Name: "One coordinate"},
		{ID: "e", Name: "Off the globe"},
		{ID: "f", Name: "No time"},
		{ID: "g", Name: "Shared without a person", Owner: "a family member", Family: true},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if u := a.sent[0].URL; u.Path != login.InitPath || u.RawQuery != "dsid="+canary || strings.Contains(a.bodies[0], "shouldLocate") || !strings.Contains(a.bodies[0], `"fmly":true`) {
		t.Error("not the list request", a.bodies[0])
	}
}

func TestWithoutFamilyOnlyOnesOwnIsAskedForAndGiven(t *testing.T) {
	c, a := client(false, reply{status: 200, body: strings.Replace(list, "DONE", "LOADING", 1)})
	got, err := c.Devices(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range got.Devices {
		if d.Family || d.Owner != "" {
			t.Error("a family device was given", d.ID)
		}
	}
	if len(got.Devices) != 4 || got.Partial || !strings.Contains(a.bodies[0], `"fmly":false`) {
		t.Errorf("got %d devices, partial %v, body %s", len(got.Devices), got.Partial, a.bodies[0])
	}
}

func TestAListIsPartialWhileTheFamilyLoads(t *testing.T) {
	c, _ := client(true, reply{status: 200, body: strings.Replace(list, "DONE", "LOADING", 1)})
	if got, err := c.Devices(t.Context()); err != nil || !got.Partial {
		t.Error("not partial", err)
	}
}

func TestAskNamesExactlyOneDevice(t *testing.T) {
	c, a := client(true)
	for _, id := range []string{"", " ", "all", "ALL", " all "} {
		if c.Ask(t.Context(), id) == nil {
			t.Errorf("asked %q", id)
		}
	}
	if len(a.sent) != 0 {
		t.Fatal("a request left for no single device")
	}
	if err := c.Ask(t.Context(), "device-1"); err != nil {
		t.Fatal(err)
	}
	var body struct{ ClientContext map[string]any }
	if err := json.Unmarshal([]byte(a.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	ctx := body.ClientContext
	if len(a.sent) != 1 || a.sent[0].URL.Path != login.RefreshPath || ctx["selectedDevice"] != "device-1" || ctx["shouldLocate"] != true || ctx["fmly"] != true {
		t.Error("not one request for one device", a.bodies[0])
	}
}

func TestEachStatusOfFindMy(t *testing.T) {
	for status, want := range map[int]error{200: nil, 401: ErrLapsed, 403: ErrLapsed, 421: ErrLapsed, 450: ErrLapsed,
		302: ErrBusy, 400: ErrBusy, 404: ErrBusy, 408: ErrBusy, 429: ErrBusy, 500: ErrBusy, 503: ErrBusy} {
		c, a := client(true, reply{status: status, body: `{"content":[]}`})
		if _, err := c.Devices(t.Context()); !errors.Is(err, want) {
			t.Error("list", status, err)
		}
		if len(a.sent) != 1 {
			t.Error("sent more than once on", status)
		}
		c, _ = client(true, reply{status: status})
		// An ask is never a lapse: the list before it has just worked. Any
		// refusal is of that one device, but not a call to slow down.
		if status >= 400 && status < 500 && status != 408 && status != 429 {
			want = ErrDenied
		}
		if err := c.Ask(t.Context(), "x"); !errors.Is(err, want) {
			t.Error("ask", status, err)
		}
	}
}

func TestAnAnswerWithoutADeviceListOrTooLargeIsTrouble(t *testing.T) {
	for _, body := range []string{`{}`, canary, `{"content":[{"id":1}]}`, `{"content":[]}` + strings.Repeat(" ", maxAnswer)} {
		c, _ := client(true, reply{status: 200, body: body})
		if _, err := c.Devices(t.Context()); !errors.Is(err, ErrBusy) || strings.Contains(err.Error(), canary) {
			t.Error(err)
		}
	}
}

func TestRenewSendsTheTokenOnce(t *testing.T) {
	for status, want := range map[int]error{200: nil, 400: ErrRefused, 401: ErrRefused, 421: ErrRefused, 450: ErrRefused,
		404: ErrBusy, 408: ErrBusy, 429: ErrBusy, 302: ErrBusy, 500: ErrBusy, 503: ErrBusy} {
		c, a := client(true, reply{status: status})
		if err := c.Renew(t.Context()); !errors.Is(err, want) {
			t.Error(status, err)
		}
		if len(a.sent) != 1 || a.sent[0].URL.String() != loginURL || a.bodies[0] != `{"dsWebAuthToken":"`+canary+`","trustToken":"trusted","accountCountryCode":"GBR","extended_login":false}` {
			t.Error("not one renewal with the token", status, len(a.sent))
		}
		if a.sent[0].GetBody != nil {
			t.Error("the request can be sent again")
		}
	}
}

func TestWithoutATokenNothingIsSent(t *testing.T) {
	l := invented()
	l.Token, l.LoginURL = login.Token{}, ""
	a := &apple{}
	if err := New(l, true, a).Renew(t.Context()); !errors.Is(err, ErrRefused) || len(a.sent) != 0 {
		t.Error(err, len(a.sent))
	}
}

func TestRenewTakesTheNewFindMyHostOnlyFromTheList(t *testing.T) {
	for given, want := range map[string]string{
		"https://p7-fmipweb.icloud.com:443": "p7-fmipweb.icloud.com:443",
		"https://p7-fmipweb.example.com":    "p42-fmipweb.icloud.com:443",
		"http://p7-fmipweb.icloud.com":      "p42-fmipweb.icloud.com:443",
		"https://setup.icloud.com":          "p42-fmipweb.icloud.com:443",
		"":                                  "p42-fmipweb.icloud.com:443",
	} {
		c, a := client(true, reply{status: 200, body: `{"webservices":{"findme":{"url":"` + given + `"}}}`})
		if err := c.Renew(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Devices(t.Context()); err != nil {
			t.Fatal(given, err)
		}
		if u := a.sent[1].URL; u.Host != want || u.RawQuery != "dsid="+canary || c.Login().FindURL != u.String() {
			t.Error(given, "->", u.Host)
		}
	}
}

func TestOnlyKeptCookiesLeaveAndStay(t *testing.T) {
	set := []string{
		`X-APPLE-WEBAUTH-TOKEN="v=2:t=new==";Path=/;Domain=.icloud.com;Secure;HttpOnly`,
		`X-APPLE-WEBAUTH-USER="q";Expires=Fri, 01-Jan-2100 00:00:00 GMT;Path=/;Domain=.icloud.com`,
		`X-APPLE-WEBAUTH-HSA-LOGIN=unlisted;Path=/;Domain=.icloud.com`,
		`X-APPLE-DS-WEB-SESSION-TOKEN=unlisted;Path=/;Domain=.icloud.com`,
		`X-APPLE-WEBAUTH-VALIDATE=1;Domain=.example.com`,
	}
	c, a := client(true,
		reply{status: 200, body: `{"content":[]}`, cookies: set},
		reply{status: 200, body: `{"content":[]}`, cookies: []string{`X-APPLE-WEBAUTH-USER=;Max-Age=0;Path=/;Domain=.icloud.com`}},
		reply{status: 200, body: `{"content":[]}`})
	for range 3 {
		if _, err := c.Devices(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for i, want := range []string{
		`X-APPLE-WEBAUTH-TOKEN="v=2:t=` + canary + `=="`,
		`X-APPLE-WEBAUTH-TOKEN="v=2:t=new=="; X-APPLE-WEBAUTH-USER="q"`,
		`X-APPLE-WEBAUTH-TOKEN="v=2:t=new=="`,
	} {
		if got := a.sent[i].Header.Get("Cookie"); got != want {
			t.Errorf("request %d carried %s", i, got)
		}
	}
	got := c.Login()
	if len(got.Cookies) != 1 || got.Cookies[0].Name != "X-APPLE-WEBAUTH-TOKEN" || got.Cookies[0].Value != `"v=2:t=new=="` {
		t.Error("the login holds other cookies than the kept ones")
	}
}

func TestACookieGoesOnlyWhereABrowserWouldSendIt(t *testing.T) {
	u, _ := url.Parse(loginURL)
	with := func(f func(*login.Cookie)) login.Cookie {
		c := cookie("X-APPLE-WEBAUTH-X", "x")
		f(&c)
		return c
	}
	for name, c := range map[string]login.Cookie{
		"expired":    with(func(c *login.Cookie) { c.Expires = 5 }),
		"other host": with(func(c *login.Cookie) { c.Domain = "www.icloud.com" }),
		"other path": with(func(c *login.Cookie) { c.Path = "/set" }),
	} {
		if h := (jar{c}).header(u, time.Now()); h != "" {
			t.Error(name, "sent")
		}
	}
}

func TestEveryRequestHasItsBound(t *testing.T) {
	c, a := client(true)
	_, err1 := c.Devices(t.Context())
	err2, err3 := c.Ask(t.Context(), "x"), c.Renew(t.Context())
	if err := errors.Join(err1, err2, err3); err != nil {
		t.Fatal(err)
	}
	for i, max := range []time.Duration{20 * time.Second, 20 * time.Second, 40 * time.Second} {
		end, ok := a.sent[i].Context().Deadline()
		if left := time.Until(end); !ok || left > max || left < max-5*time.Second {
			t.Error("request", i, "bound", left)
		}
	}
}

func TestANetworkErrorSaysWhetherTheRequestMayHaveLeft(t *testing.T) {
	failure := errors.New(canary)
	for name, c := range map[string]struct {
		sent bool
		rt   tripper
	}{
		"no connection": {false, func(*http.Request) (*http.Response, error) { return nil, failure }},
		"a connection got": {true, func(r *http.Request) (*http.Response, error) {
			httptrace.ContextClientTrace(r.Context()).GotConn(httptrace.GotConnInfo{})
			return nil, failure
		}},
		"written": {true, func(r *http.Request) (*http.Response, error) {
			httptrace.ContextClientTrace(r.Context()).WroteRequest(httptrace.WroteRequestInfo{})
			return nil, failure
		}},
		"the answer breaks off": {true, func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Body: io.NopCloser(iotest.ErrReader(failure))}, nil
		}},
	} {
		err := New(invented(), true, c.rt).Renew(t.Context())
		var n NetworkError
		if !errors.As(err, &n) || n.Sent != c.sent {
			t.Error(name, err, n.Sent)
		}
		if strings.Contains(err.Error(), canary) {
			t.Error(name, "passes on another's text")
		}
	}
}

func TestNoRequestGoesOffTheList(t *testing.T) {
	for _, bad := range []string{"https://example.com/fmipservice/client/web/initClient", "http://p42-fmipweb.icloud.com/x", "::" + canary} {
		l := invented()
		l.FindURL, l.LoginURL = bad, bad
		a := &apple{}
		c := New(l, true, a)
		_, err1 := c.Devices(t.Context())
		err2 := c.Ask(t.Context(), "x")
		err3 := c.Renew(t.Context())
		for _, err := range []error{err1, err2, err3} {
			if err == nil || strings.Contains(err.Error(), canary) {
				t.Error(bad, err)
			}
		}
		if len(a.sent) != 0 {
			t.Error("sent to", bad)
		}
	}
}

func TestAClientPrintsNothingOfItsLogin(t *testing.T) {
	c, _ := client(true)
	var out bytes.Buffer
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		fmt.Fprintf(&out, verb, c)
	}
	slog.New(slog.NewTextHandler(&out, nil)).Info("m", "c", c)
	slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "c", c)
	if strings.Contains(out.String(), canary) {
		t.Error("a value of the login is printed")
	}
}

func TestTheTransportDialsOnlyTheListedHostsAt443(t *testing.T) {
	tr := Transport().(*http.Transport)
	if tr.Proxy != nil || !tr.DisableKeepAlives || (tr.TLSClientConfig != nil && tr.TLSClientConfig.InsecureSkipVerify) {
		t.Error("a proxy, kept connections or unchecked certificates")
	}
	done, cancel := context.WithCancel(context.Background())
	cancel() // so that nothing is dialled for the hosts that pass
	for _, addr := range []string{"example.com:443", "setup.icloud.com.example.com:443", "www.icloud.com:443",
		"17.0.0.1:443", "[::1]:443", "setup.icloud.com:80", "setup.icloud.com:8443", "setup.icloud.com"} {
		if _, err := tr.DialContext(done, "tcp", addr); !errors.Is(err, errDial) {
			t.Error("not refused:", addr)
		}
	}
	for _, addr := range []string{"setup.icloud.com:443", "p42-fmipweb.icloud.com:443"} {
		if _, err := tr.DialContext(done, "tcp", addr); errors.Is(err, errDial) {
			t.Error("refused:", addr)
		}
	}
}

func TestNoPrivateAddressIsConnectedTo(t *testing.T) {
	for _, ip := range []string{"127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.0.1", "169.254.0.1", "100.64.0.1", "0.0.0.0",
		"224.0.0.1", "::1", "::", "fe80::1", "fd00::1", "::ffff:10.0.0.1"} {
		if publicOnly("tcp", net.JoinHostPort(ip, "443"), nil) == nil {
			t.Error("allowed", ip)
		}
	}
	for _, ip := range []string{"17.0.0.1", "2620:149::1"} {
		if publicOnly("tcp", net.JoinHostPort(ip, "443"), nil) != nil {
			t.Error("refused", ip)
		}
	}
}

func TestCookiesOfAnAnswerThatBreaksOffAreKept(t *testing.T) {
	c := New(invented(), true, tripper(func(*http.Request) (*http.Response, error) {
		h := http.Header{"Set-Cookie": {`X-APPLE-WEBAUTH-TOKEN=new;Path=/;Domain=.icloud.com`}}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(iotest.ErrReader(io.ErrUnexpectedEOF))}, nil
	}))
	var n NetworkError
	if err := c.Renew(t.Context()); !errors.As(err, &n) {
		t.Fatal(err)
	}
	if got := c.Login().Cookies; len(got) != 1 || got[0].Value != "new" {
		t.Error("the new cookie was lost")
	}
}

func TestACookieForTheHostItselfIsKeptAndNoOtherDomains(t *testing.T) {
	for domain, want := range map[string]int{
		"setup.icloud.com":   1,
		"a.setup.icloud.com": 0,
		"www.icloud.com":     0,
		"up.icloud.com":      0,
	} {
		var j jar
		j.merge([]string{"X-APPLE-WEBAUTH-USER=q;Path=/;Domain=" + domain}, "setup.icloud.com", time.Now())
		u, _ := url.Parse(loginURL)
		if len(j) != want || (want == 1 && j.header(u, time.Now()) == "") {
			t.Error(domain, len(j))
		}
	}
}
