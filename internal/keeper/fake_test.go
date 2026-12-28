package keeper

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
)

// All values here are invented. The canaries stand in every secret field and
// must turn up in no answer, log line or request line.
const (
	cookieCanary = "CANARYCOOKIE"
	tokenCanary  = "CANARYTOKEN"
	trustCanary  = "CANARYTRUST"
	agentCanary  = "CANARYAGENT/1.0"
	idCanary     = "CANARYAPPLEID-"
)

var start = time.Date(2026, 1, 10, 8, 0, 0, 0, time.UTC)

// outcome is what the fake Apple does with one request: a status, or no answer.
type outcome struct {
	status int
	lost   bool // no answer, after the request left
	unsent bool // no answer, and the request never left
	panics bool // the process dies before anything is sent
}

var (
	ok       = outcome{status: 200}
	lapsed   = outcome{status: 450}
	trouble  = outcome{status: 500}
	busy429  = outcome{status: 429}
	refused  = outcome{status: 401}
	lost     = outcome{lost: true}
	unsent   = outcome{unsent: true}
	dies     = outcome{panics: true}
	errWired = errors.New("no wire")
)

type phone struct {
	id, name, class, person string
	located                 bool
}

func ownPhone() phone {
	return phone{id: idCanary + "own", name: "My iPhone", class: "iPhone", located: true}
}
func familyPhone() phone {
	return phone{id: idCanary + "sam", name: "Sam's iPhone", class: "iPhone", person: "p1", located: true}
}
func tablet() phone { return phone{id: idCanary + "pad", name: "Tablet", class: "iPad"} }
func laptop() phone { return phone{id: idCanary + "mac", name: "Laptop", class: "Mac"} }

// apple is Find My and the sign-in service.
type fakeApple struct {
	mu      sync.Mutex
	now     func() time.Time
	devices []phone
	lapsed  bool    // Find My lapses until a renewal succeeds
	find    outcome // for lists and asks, when not lapsed
	renew   outcome // for renewals
	// asks is the outcome of asking one device, by its id's end, where it is not find's.
	asks  map[string]outcome
	calls []string
	// fixAt is the time of every location; zero is now.
	fixAt   time.Time
	loading int // lists that still say the family is loading
	onCall  func(string)
}

func (a *fakeApple) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	a.mu.Lock()
	var name string
	var o outcome
	switch r.URL.Path {
	case login.LoginPath:
		name, o = "renew", a.renew
	case login.RefreshPath:
		var b struct {
			Context struct {
				Device string `json:"selectedDevice"`
			} `json:"clientContext"`
		}
		_ = json.Unmarshal(body, &b)
		device := strings.TrimPrefix(b.Context.Device, idCanary)
		name, o = "ask:"+device, a.find
		if own, found := a.asks[device]; found {
			o = own
		}
	default:
		name, o = "list", a.find
	}
	if name != "renew" && a.lapsed {
		o = lapsed
	}
	hook := a.onCall
	a.mu.Unlock()
	if o.panics {
		panic(errWired)
	}
	if hook != nil {
		hook(name)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// A request whose caller has gone is not sent, as with a real transport.
	if o.unsent || r.Context().Err() != nil {
		return nil, errWired
	}
	a.calls = append(a.calls, name)
	if o.lost {
		if t := httptrace.ContextClientTrace(r.Context()); t != nil && t.WroteRequest != nil {
			t.WroteRequest(httptrace.WroteRequestInfo{})
		}
		return nil, errWired
	}
	answer := "{}"
	if name == "renew" && o.status == 200 {
		a.lapsed = false
	}
	if name != "renew" && o.status == 200 {
		answer = a.list()
	}
	return &http.Response{StatusCode: o.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

func (a *fakeApple) list() string {
	at := a.fixAt
	if at.IsZero() {
		at = a.now()
	}
	var content []map[string]any
	for _, p := range a.devices {
		d := map[string]any{"id": p.id, "name": p.name, "deviceClass": p.class, "modelDisplayName": p.class}
		if p.person != "" {
			d["prsId"], d["fmlyShare"] = p.person, true
		}
		if p.located {
			d["location"] = map[string]any{"latitude": 10.0, "longitude": 20.0, "horizontalAccuracy": 5.0, "timeStamp": at.UnixMilli()}
		}
		content = append(content, d)
	}
	status := "DONE"
	if a.loading > 0 {
		a.loading--
		status = "LOADING"
	}
	b, _ := json.Marshal(map[string]any{"content": content, "userInfo": map[string]any{"membersInfo": map[string]any{
		"p1": map[string]any{"firstName": "Sam", "deviceFetchStatus": status}}}})
	return string(b)
}

// count is how many calls began with prefix.
func (a *fakeApple) count(prefix string) (n int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (a *fakeApple) total() int { return a.count("") }

func (a *fakeApple) set(f func(*fakeApple)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(a)
}

// world is one Mac with a keeper's folder, a clock and Apple.
type world struct {
	t        *testing.T
	dir      string
	mu       sync.Mutex
	clock    time.Time
	set      findmy.Settings
	apple    *fakeApple
	log      bytes.Buffer
	requests bytes.Buffer
	broken   bool // the request log cannot be written
	answers  bytes.Buffer
	k        *Keeper
	slept    time.Duration
}

func newWorld(t *testing.T) *world {
	t.Helper()
	t.Parallel()
	return makeWorld(t)
}

// makeWorld is newWorld for a test that already has one.
func makeWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, dir: t.TempDir(), clock: start, set: findmy.Settings{On: true, Family: true}}
	if err := os.Chmod(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.apple = &fakeApple{now: w.now, devices: []phone{ownPhone(), familyPhone(), tablet(), laptop()}, find: ok, renew: ok}
	w.restart()
	t.Cleanup(w.noSecretsShown)
	return w
}

func (w *world) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.clock
}

func (w *world) pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clock = w.clock.Add(d)
}

type requestLog struct{ w *world }

func (r requestLog) Write(b []byte) (int, error) {
	if r.w.broken {
		return 0, errWired
	}
	return r.w.requests.Write(b)
}

// restart is a new process over the same folder.
func (w *world) restart() {
	w.k = New(Options{
		Dir: w.dir, Settings: w.set, Transport: w.apple, Now: w.now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			w.slept += d
			w.pass(d)
			return ctx.Err()
		},
		Log:      slog.New(slog.NewTextHandler(&w.log, nil)),
		Requests: requestLog{w},
	})
}

func (w *world) handle(door string, uid uint32, r findmy.Request) findmy.Answer {
	a := w.k.Handle(context.Background(), door, uid, r)
	b, err := json.Marshal(a)
	if err != nil {
		w.t.Fatal(err)
	}
	w.answers.Write(b)
	return a
}

func (w *world) app(r findmy.Request) findmy.Answer { return w.handle(findmy.Door, 501, r) }

func (w *world) command(r findmy.Request) findmy.Answer { return w.handle(findmy.CommandDoor, 501, r) }

func (w *world) root(r findmy.Request) findmy.Answer { return w.handle(findmy.CommandDoor, 0, r) }

func (w *world) ask(ask string) findmy.Answer { return w.app(findmy.Request{Ask: ask}) }

// check is what launchd's start does.
func (w *world) check() {
	w.restart()
	w.k.Check(context.Background())
}

// starts runs the checks of so long, five minutes apart.
func (w *world) starts(d time.Duration) {
	for range int(d / (5 * time.Minute)) {
		w.pass(5 * time.Minute)
		w.check()
	}
}

func invented() login.Login {
	cookie := func(name string) login.Cookie {
		return login.Cookie{Name: name, Value: cookieCanary, Domain: ".icloud.com", Path: "/", Expires: -1}
	}
	return login.Login{
		Cookies:  []login.Cookie{cookie("X-APPLE-WEBAUTH-TOKEN"), cookie("X-APPLE-WEBAUTH-USER")},
		Token:    login.Token{Token: tokenCanary, Trust: trustCanary},
		LoginURL: "https://setup.icloud.com/setup/ws/1/accountLogin",
		FindURL:  "https://p42-fmipweb.icloud.com:443/fmipservice/client/web/initClient",
		Agent:    agentCanary,
	}
}

// sealed is a login sealed on the laptop to the keeper's key, now.
func (w *world) sealed() []byte {
	b, err := invented().JSON()
	if err != nil {
		w.t.Fatal(err)
	}
	key := w.command(findmy.Request{Ask: findmy.AskStatus}).PublicKey
	out, err := seal.To(key, b, w.now())
	if err != nil {
		w.t.Fatal(err)
	}
	return out
}

func (w *world) sealedAt(at time.Time) []byte {
	now := w.now()
	w.pass(at.Sub(now))
	defer w.pass(now.Sub(at))
	return w.sealed()
}

func (w *world) save(sealed []byte) findmy.Answer {
	return w.command(findmy.Request{Ask: findmy.AskSaveLogin, Sealed: sealed})
}

// signIn saves a login and forgets the request it took.
func (w *world) signIn() {
	w.t.Helper()
	w.pass(2 * time.Minute)
	if a := w.save(w.sealed()); a.Fault != "" {
		w.t.Fatal("not saved:", a.Fault)
	}
	w.apple.set(func(a *fakeApple) { a.calls = nil })
}

func (w *world) noSecretsShown() {
	keys, err := os.ReadFile(filepath.Join(w.dir, "keys"))
	if err != nil {
		return
	}
	secrets := []string{cookieCanary, tokenCanary, trustCanary, agentCanary, idCanary}
	for _, k := range [][]byte{keys[:32], keys[32:], w.k.keys.State[:], w.k.keys.History[:]} {
		secrets = append(secrets, string(k), hex.EncodeToString(k),
			strings.TrimRight(base64.StdEncoding.EncodeToString(k), "="), strings.TrimRight(base64.URLEncoding.EncodeToString(k), "="))
	}
	shown := w.answers.String() + w.log.String() + w.requests.String()
	if i := slices.IndexFunc(secrets, func(s string) bool { return s != "" && strings.Contains(shown, s) }); i >= 0 {
		w.t.Error("a secret was shown, number", i)
	}
}

func (w *world) deviceID(name string) string {
	w.t.Helper()
	for _, d := range w.ask(findmy.AskDevices).Devices {
		if d.Name == name {
			return d.ID
		}
	}
	w.t.Fatal("no such device", name)
	return ""
}
