package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
)

// All values here are invented.
const user = 501

var errNoWire = errors.New("no wire")

// fakeApple is Find My and the sign-in service.
type fakeApple struct {
	mu      sync.Mutex
	calls   int
	devices int
	age     time.Duration // of every location
	lapsed  bool          // until a renewal succeeds
	refuses bool
	busy    bool // Apple is in trouble
	// A renewal takes this long, and counts as finished if nobody cut it off.
	renewTakes time.Duration
	renewed    bool
}

func (a *fakeApple) RoundTrip(r *http.Request) (*http.Response, error) {
	_, _ = io.Copy(io.Discard, r.Body)
	a.mu.Lock()
	a.calls++
	renewal := r.URL.Path == login.LoginPath
	lapsed, refuses, busy, takes := a.lapsed, a.refuses, a.busy, a.renewTakes
	a.mu.Unlock()
	status, body := 200, "{}"
	switch {
	case renewal:
		select {
		case <-r.Context().Done():
			return nil, errNoWire
		case <-time.After(takes):
		}
		a.mu.Lock()
		a.lapsed, a.renewed = false, true
		a.mu.Unlock()
	case refuses:
		status = 401
	case busy:
		status = 500
	case lapsed:
		status = 450
	default:
		body = a.list()
	}
	if r.Context().Err() != nil {
		return nil, errNoWire
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
}

func (a *fakeApple) list() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var content []map[string]any
	for i := range max(a.devices, 1) {
		content = append(content, map[string]any{
			"id": "invented-" + string(rune('a'+i%26)) + strings.Repeat("x", i/26), "name": "Sam's iPhone", "deviceClass": "iPhone",
			"modelDisplayName": "iPhone",
			// An old location, so that a lookup waits for a newer one.
			"location": map[string]any{"latitude": 10.0, "longitude": 20.0, "horizontalAccuracy": 5.0, "timeStamp": time.Now().Add(-a.age).UnixMilli()},
		})
	}
	b, _ := json.Marshal(map[string]any{"content": content, "userInfo": map[string]any{}})
	return string(b)
}

func (a *fakeApple) total() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *fakeApple) set(f func(*fakeApple)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(a)
}

func invented() login.Login {
	cookie := func(name string) login.Cookie {
		return login.Cookie{Name: name, Value: "invented", Domain: ".icloud.com", Path: "/", Expires: -1}
	}
	return login.Login{
		Cookies:  []login.Cookie{cookie("X-APPLE-WEBAUTH-TOKEN"), cookie("X-APPLE-WEBAUTH-USER")},
		Token:    login.Token{Token: "invented-token"},
		LoginURL: "https://setup.icloud.com/setup/ws/1/accountLogin",
		FindURL:  "https://p42-fmipweb.icloud.com:443/fmipservice/client/web/initClient",
		Agent:    "invented/1.0",
	}
}

// mac is a keeper's folder, its request log, its setting and Apple.
type mac struct {
	t     *testing.T
	dir   string
	apple *fakeApple
	on    bool
	err   error // of reading the setting

	mu    sync.Mutex
	doors map[string]*fakeDoor
}

func newMac(t *testing.T) *mac {
	t.Helper()
	m := &mac{t: t, dir: t.TempDir(), apple: &fakeApple{age: time.Hour}, on: true}
	if err := os.Chmod(m.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.requests(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return m
}

func (m *mac) requests() string { return filepath.Join(m.dir, "requests.log") }

type fakeDoor struct {
	requirement string
	uids        func(uint32) bool
	serve       func(context.Context, uint32, []byte) []byte
	inHand      sync.WaitGroup
	mu          sync.Mutex
	closed      bool
	ctx         context.Context // ends what is served
	end         context.CancelFunc
}

func (d *fakeDoor) Close(ctx context.Context) {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	// As door.Close: ctx ending first ends what is being served.
	defer context.AfterFunc(ctx, d.end)()
	d.inHand.Wait()
}

func (m *mac) listen(name, requirement string, uids func(uint32) bool, serve func(context.Context, uint32, []byte) []byte) (closer, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.doors == nil {
		m.doors = map[string]*fakeDoor{}
	}
	d := &fakeDoor{requirement: requirement, uids: uids, serve: serve}
	d.ctx, d.end = context.WithCancel(context.Background())
	m.doors[name] = d
	return d, nil
}

// send takes a message to an open door; ok is false when the door is shut or
// turns the user away.
func (m *mac) send(ctx context.Context, name string, uid uint32, message []byte) (answer []byte, ok bool) {
	m.mu.Lock()
	d := m.doors[name]
	m.mu.Unlock()
	if d == nil || !d.uids(uid) {
		return nil, false
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, false
	}
	d.inHand.Add(1)
	d.mu.Unlock()
	defer d.inHand.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(d.ctx, cancel)()
	return d.serve(ctx, uid, message), true
}

func (m *mac) ask(name string, uid uint32, r findmy.Request) (findmy.Answer, bool) {
	r.Wire = findmy.Wire
	b, err := findmy.EncodeRequest(r)
	if err != nil {
		m.t.Error(err)
	}
	out, ok := m.send(context.Background(), name, uid, b)
	if !ok {
		return findmy.Answer{}, false
	}
	a, err := findmy.DecodeAnswer(out)
	if err != nil {
		m.t.Errorf("%s: %v", r.Ask, err)
	}
	return a, true
}

func (m *mac) serving() serving {
	return serving{
		userID: user, app: "the app", commands: "the commands",
		dir: m.dir, requests: m.requests(),
		settings:  func() (findmy.Settings, error) { return findmy.Settings{On: m.on}, m.err },
		transport: m.apple,
		listen:    m.listen,
		log:       slog.New(slog.DiscardHandler),
	}
}

// start is one start of the keeper.
type start struct {
	stop    context.CancelFunc
	done    chan struct{}
	started time.Time
	took    time.Duration
	err     error
}

// start is called inside a synctest bubble, and returns when both doors are open
// and nothing is left to do but wait.
func (m *mac) start() *start {
	ctx, cancel := context.WithCancel(context.Background())
	r := &start{stop: cancel, done: make(chan struct{}), started: time.Now()}
	go func() {
		defer close(r.done)
		r.err = serve(ctx, m.serving())
		r.took = time.Since(r.started)
	}()
	synctestWait()
	return r
}

// wait lets the start end, and gives how long it lasted.
func (r *start) wait(t *testing.T) time.Duration {
	t.Helper()
	<-r.done
	r.stop()
	if r.err != nil {
		t.Fatal(r.err)
	}
	return r.took
}

// signIn saves an invented login, in a start of its own.
func (m *mac) signIn() {
	m.t.Helper()
	r := m.start()
	status, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskStatus})
	b, err := invented().JSON()
	if err != nil {
		m.t.Fatal(err)
	}
	sealed, err := seal.To(status.PublicKey, b, time.Now())
	if err != nil {
		m.t.Fatal(err)
	}
	if a, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskSaveLogin, Sealed: sealed}); a.Fault != findmy.FaultNone {
		m.t.Fatalf("signing in: %q", a.Fault)
	}
	r.wait(m.t)
}
