package main

// Everything here is invented: the people, the devices, the places and the login.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/client"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
	"github.com/rossetv/icloud-mcp/internal/keeper"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/places"
)

const testToken = "example-example-example-example-example-"

// findPhone is a device of the invented Apple; a zero at means no location.
type findPhone struct {
	id, name, class, person string
	latitude, longitude     float64
	at                      time.Time
}

// findWorld is the keeper's Mac, its clock and Apple. The clock stands at when
// set, and else runs ahead of the real one by ahead.
type findWorld struct {
	t    *testing.T
	dir  string
	mu   sync.Mutex
	when time.Time
	// ahead moves the running clock.
	ahead   time.Duration
	phones  []*findPhone
	lapsed  bool
	renew   int // the status of a renewal
	renewed int
	k       *keeper.Keeper
	calls   int // what the app asked the keeper
}

func (w *findWorld) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.when.IsZero() {
		return w.when
	}
	return time.Now().Add(w.ahead)
}

func (w *findWorld) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	status, answer := 200, "{}"
	switch {
	case r.URL.Path == login.LoginPath:
		w.renewed++
		if status = w.renew; status == 200 {
			w.lapsed = false
		}
	case w.lapsed:
		status = 450
	default:
		var content []map[string]any
		for _, p := range w.phones {
			if r.URL.Path == login.RefreshPath && bytes.Contains(body, []byte(p.id)) {
				p.at = now
			}
			d := map[string]any{"id": p.id, "name": p.name, "deviceClass": p.class, "modelDisplayName": p.class}
			if p.person != "" {
				d["prsId"], d["fmlyShare"] = p.person, true
			}
			if !p.at.IsZero() {
				d["location"] = map[string]any{"latitude": p.latitude, "longitude": p.longitude, "horizontalAccuracy": 5.0, "timeStamp": p.at.UnixMilli()}
			}
			content = append(content, d)
		}
		b, _ := json.Marshal(map[string]any{"content": content, "userInfo": map[string]any{"membersInfo": map[string]any{
			"p1": map[string]any{"firstName": "Sam", "deviceFetchStatus": "DONE"}}}})
		answer = string(b)
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(answer))}, nil
}

// restart is a new keeper process over the same folder.
func (w *findWorld) restart() {
	w.k = keeper.New(keeper.Options{
		Dir: w.dir, Settings: findmy.Settings{On: true, Family: true}, Transport: w, Now: w.now,
		Sleep: func(ctx context.Context, d time.Duration) error {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.when.IsZero() {
				w.ahead += d
			} else {
				w.when = w.when.Add(d)
			}
			return ctx.Err()
		},
		Log: slog.New(slog.DiscardHandler), Requests: io.Discard,
	})
}

func (w *findWorld) check() {
	w.restart()
	w.k.Check(context.Background())
}

// Call hands the app's question to the keeper as bytes, the way the door does.
func (w *findWorld) Call(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
	w.calls++
	r.Wire = findmy.Wire
	b, err := findmy.EncodeRequest(r)
	if err != nil {
		return findmy.Answer{}, err
	}
	got, err := findmy.DecodeRequest(b)
	if err != nil {
		return findmy.Answer{}, err
	}
	if b, err = findmy.EncodeAnswer(w.k.Handle(ctx, findmy.Door, 501, got)); err != nil {
		return findmy.Answer{}, err
	}
	return findmy.DecodeAnswer(b)
}

// signIn seals an invented login to the keeper's key and saves it.
func (w *findWorld) signIn() {
	w.t.Helper()
	command := func(r findmy.Request) findmy.Answer {
		return w.k.Handle(context.Background(), findmy.CommandDoor, 501, r)
	}
	cookie := func(name string) login.Cookie {
		return login.Cookie{Name: name, Value: "invented", Domain: ".icloud.com", Path: "/", Expires: -1}
	}
	b, err := login.Login{
		Cookies:  []login.Cookie{cookie("X-APPLE-WEBAUTH-TOKEN"), cookie("X-APPLE-WEBAUTH-USER")},
		Token:    login.Token{Token: "invented", Trust: "invented"},
		LoginURL: "https://setup.icloud.com/setup/ws/1/accountLogin",
		FindURL:  "https://p42-fmipweb.icloud.com:443/fmipservice/client/web/initClient",
		Agent:    "invented/1.0",
	}.JSON()
	if err != nil {
		w.t.Fatal(err)
	}
	sealed, err := seal.To(command(findmy.Request{Ask: findmy.AskStatus}).PublicKey, b, w.now())
	if err != nil {
		w.t.Fatal(err)
	}
	if a := command(findmy.Request{Ask: findmy.AskSaveLogin, Sealed: sealed}); a.Fault != "" {
		w.t.Fatal("the login was not saved:", a.Fault)
	}
}

func inventedWords(_ context.Context, latitude, _ float64) (places.Spot, error) {
	switch latitude {
	case 10:
		return places.Spot{Areas: []string{"Central Station"}, Town: "Springfield"}, nil
	case 11:
		return places.Spot{Number: "12", Street: "Example Street", Town: "Springfield"}, nil
	case 12:
		return places.Spot{Number: "1", Street: "Sample Road", Town: "Springfield"}, nil
	case 13:
		return places.Spot{Number: "3", Street: "Test Close", Town: "Springfield"}, nil
	}
	return places.Spot{}, nil
}

func findConfig(t *testing.T, listen, auditLog string, on bool, requirement string) config.Config {
	t.Helper()
	return config.Config{
		Listen: listen, PublicHost: "mcp.example.com", AuditLog: auditLog,
		Auth:   config.Auth{Mode: config.ModeToken, Token: config.NewSecret(testToken)},
		Limits: config.Limits{MaxRequestBytes: 1 << 20, MaxResponseBytes: 1 << 20, CallTimeoutSeconds: 60, RequestsPerMinute: 600},
		FindMy: findmy.Settings{On: on, Family: on}, FindMyKeeper: requirement,
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}

func granted() permissions {
	return permissions{
		eventStatus: func() (eventkit.AuthStatus, eventkit.AuthStatus) {
			return eventkit.Authorized, eventkit.Authorized
		},
		contactStatus: func() contacts.AuthStatus { return contacts.Authorized },
	}
}

func auditOpener(path string) (*audit.Log, error) {
	return audit.OpenWith(path, func(os.FileInfo) uint32 { return 1 << 18 })
}

// ownContainer points this process at a container of its own, as the App Sandbox does.
func ownContainer(t *testing.T) (auditLog string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("TMPDIR", filepath.Join(dir, "forbidden"))
	auditLog = filepath.Join(dir, "audit.log")
	if err := os.WriteFile(auditLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return auditLog
}

// startServe runs the app until the test ends and waits for it to listen.
func startServe(t *testing.T, st starter, listen string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, st, granted(), slog.New(slog.DiscardHandler)) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve = %v", err)
		}
	})
	until(t, "listened", func() bool {
		select {
		case err := <-done:
			t.Fatalf("serve ended: %v", err)
		default:
		}
		c, err := net.Dial("tcp", listen)
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	})
}

type toolAnswer struct {
	IsError bool `json:"isError"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
}

func (a toolAnswer) text() (s string) {
	for _, c := range a.Content {
		s += c.Text
	}
	return s
}

// signRequest adds the tools' sign-in to what rpc sends.
var signRequest = func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+testToken) }

// rpc asks the running app over HTTP, as Claude does.
func rpc(t *testing.T, listen, method string, params any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+listen+"/mcp", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "mcp.example.com"
	signRequest(req)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("%s: %d %v", method, resp.StatusCode, err)
	}
	if out.Result == nil {
		return out.Error
	}
	return out.Result
}

func askTool(t *testing.T, listen, name string, args map[string]any) toolAnswer {
	t.Helper()
	var a toolAnswer
	if err := json.Unmarshal(rpc(t, listen, "tools/call", map[string]any{"name": name, "arguments": args}), &a); err != nil {
		t.Fatal(err)
	}
	return a
}

// answered decodes what a tool gave Claude, which must not be an error.
func answered[T any](t *testing.T, a toolAnswer) (out T) {
	t.Helper()
	if a.IsError {
		t.Fatal(a.text())
	}
	if err := json.Unmarshal([]byte(a.text()), &out); err != nil {
		t.Fatalf("%v: %s", err, a.text())
	}
	return out
}

type spotted struct {
	ID, Name, Place, Seen, Owner string
	Yours, NoLocation            bool
}

type deviceList struct {
	Devices  []spotted
	Recorded []spotted
	Note     string
}

func TestFindMyAnswers(t *testing.T) {
	auditLog := ownContainer(t)
	listen := freeAddress(t)
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	own := &findPhone{id: "own", name: "My iPhone", class: "iPhone", latitude: 13, longitude: 20}
	sam := &findPhone{id: "sam", name: "Sam's iPhone", class: "iPhone", person: "p1", latitude: 10, longitude: 20}
	w := &findWorld{t: t, dir: dir, renew: 200, phones: []*findPhone{own, sam,
		{id: "pad", name: "iPad", class: "iPad"}, {id: "mac", name: "Laptop", class: "Mac"}}}

	// The record: the last Thursday, at a mother's, then at 12 Example Street.
	today := time.Now()
	back := (int(today.Weekday()) - int(time.Thursday) + 7) % 7
	if back == 0 {
		back = 7
	}
	day := time.Date(today.Year(), today.Month(), today.Day()-back, 0, 0, 0, 0, time.Local)
	clock := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	w.when = clock(15, 50)
	w.restart()
	w.signIn()
	// Enough checks for the stays, none further apart than a record holds together.
	checks := []time.Time{clock(15, 55), clock(16, 0), clock(16, 30), clock(17, 0), clock(18, 0), clock(18, 45),
		clock(19, 40), clock(20, 30), clock(21, 30), clock(22, 20), clock(23, 15), clock(23, 45)}
	for i, at := range checks {
		w.when = at
		switch {
		case !at.After(clock(17, 0)):
			own.latitude = 13
		case !at.Before(clock(19, 40)) && !at.After(clock(23, 15)):
			own.latitude = 11
		default:
			own.latitude = 10.3 + 0.02*float64(i) // on the way somewhere
		}
		own.at, sam.at = at, at
		w.check()
	}
	w.when = time.Time{}
	own.at = w.now()
	w.check()
	sam.at = w.now().Add(-3 * time.Minute)
	w.restart()

	var requirement string
	st := starter{
		load: func() (config.Config, error) {
			return findConfig(t, listen, auditLog, true, "invented requirement"), nil
		},
		openAudit: auditOpener,
		keeper:    func(r string) findmy.Caller { requirement = r; return w },
		words:     inventedWords,
	}
	startServe(t, st, listen)
	if requirement != "invented requirement" {
		t.Errorf("the keeper was asked for with %q", requirement)
	}
	row := func(asked, expected string, a toolAnswer) {
		t.Logf("| %s | %s |\n  Claude is given: %s", asked, expected, a.text())
	}

	all := answered[deviceList](t, askTool(t, listen, "findmy_devices", map[string]any{}))
	if len(all.Devices) != 4 || !all.Devices[2].NoLocation || !all.Devices[3].NoLocation || all.Devices[0].Place != "" || all.Note != "" {
		t.Fatalf("the list: %+v", all)
	}
	mine := all.Devices[0]
	if !mine.Yours || mine.Name != "My iPhone" {
		t.Fatalf("one's own iPhone: %+v", mine)
	}

	a := askTool(t, listen, "findmy_devices", map[string]any{"device": "Sam"})
	row("Where's (family member)'s iPhone?", `"Near Central Station, seen 3 minutes ago."`, a)
	if d := answered[deviceList](t, a).Devices; len(d) != 1 || d[0].Place != "near Central Station, Springfield" || d[0].Seen != "3 minutes ago" || d[0].Owner != "Sam" {
		t.Errorf("Sam's iPhone: %+v", d)
	}

	// Sam gets home; Claude asks again, as it would while watching.
	sam.latitude, sam.at = 12, w.now()
	w.restart()
	a = askTool(t, listen, "findmy_devices", map[string]any{"device": "Sam"})
	row("Text her when she gets home", "Claude keeps checking while it's running, then uses Messages.", a)
	if d := answered[deviceList](t, a).Devices; len(d) != 1 || d[0].Place != "1 Sample Road, Springfield" {
		t.Errorf("Sam at home: %+v", d)
	}

	fresh := answered[struct {
		Fresh bool
		Place string
	}](t, askTool(t, listen, "findmy_locate", map[string]any{"device": "Sam"}))
	if !fresh.Fresh || fresh.Place != "1 Sample Road, Springfield" {
		t.Errorf("a fresh location: %+v", fresh)
	}

	a = askTool(t, listen, "findmy_history", map[string]any{"device": mine.ID,
		"from": clock(18, 0).Format(time.RFC3339), "to": clock(24, 0).Format(time.RFC3339)})
	row("Where was I last Thursday night?", `"Your iPhone was at 12 Example Street from 19:40 to 23:15."`, a)
	past := answered[struct {
		Parts []struct{ Kind, From, To, Place string }
	}](t, a)
	found := false
	for _, p := range past.Parts {
		found = found || p.Kind == "stay" && p.Place == "12 Example Street, Springfield" &&
			p.From == clock(19, 40).Format(time.RFC3339) && p.To == clock(23, 15).Format(time.RFC3339)
	}
	if !found {
		t.Errorf("no stay at 12 Example Street from 19:40 to 23:15: %+v", past.Parts)
	}

	a = askTool(t, listen, "findmy_last_visit", map[string]any{"device": mine.ID, "place": map[string]any{"latitude": 13.0, "longitude": 20.0}})
	row("When was I last at my mother's?", "The last recorded visit, from the day recording starts.", a)
	visit := answered[struct {
		Found           bool
		From, To, Since string
	}](t, a)
	if !visit.Found || visit.From != clock(16, 0).Format(time.RFC3339) || visit.To != clock(17, 0).Format(time.RFC3339) ||
		visit.Since != clock(15, 55).Format(time.RFC3339) {
		t.Errorf("the last visit: %+v", visit)
	}

	// A lapse is renewed, and Claude sees nothing of it.
	lapse := func(renewStatus int) {
		w.mu.Lock()
		w.lapsed, w.renew = true, renewStatus
		w.ahead += 5 * time.Minute
		w.mu.Unlock()
		w.check()
	}
	lapse(200)
	if got := answered[deviceList](t, askTool(t, listen, "findmy_devices", map[string]any{})); w.renewed != 1 || got.Note != "" || len(got.Devices) != 4 {
		t.Errorf("after a renewal (%d): %+v", w.renewed, got)
	}
	// A refused one ends the login, and what is recorded stays.
	lapse(401)
	a = askTool(t, listen, "findmy_devices", map[string]any{})
	t.Logf("after a refused renewal: %s", a.text())
	got := answered[deviceList](t, a)
	if w.renewed != 2 || !strings.Contains(got.Note, "login has ended") || len(got.Devices) != 0 || len(got.Recorded) != 4 {
		t.Errorf("after a refusal (%d): %+v", w.renewed, got)
	}
	w.mu.Lock()
	w.lapsed, w.renew = false, 200
	w.ahead += 2 * time.Minute
	w.mu.Unlock()
	w.signIn()
	w.restart()
	a = askTool(t, listen, "findmy_devices", map[string]any{})
	t.Logf("after a new sign-in: %s", a.text())
	if got := answered[deviceList](t, a); got.Note != "" || len(got.Devices) != 4 {
		t.Errorf("after a new sign-in: %+v", got)
	}
}

func TestFindMyOffAddsNoToolAndAsksNoKeeper(t *testing.T) {
	auditLog := ownContainer(t)
	listen := freeAddress(t)
	asked := 0
	startServe(t, starter{
		load:      func() (config.Config, error) { return findConfig(t, listen, auditLog, false, ""), nil },
		openAudit: auditOpener,
		keeper:    func(string) findmy.Caller { asked++; return &findWorld{} },
		words:     inventedWords,
	}, listen)
	list := string(rpc(t, listen, "tools/list", map[string]any{}))
	hello := string(rpc(t, listen, "initialize", map[string]any{ //nolint:misspell // the protocol's method name
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"}}))
	if !strings.Contains(list, "mail_") || strings.Contains(list, "findmy") || !strings.Contains(hello, "instructions") || strings.Contains(hello, "findmy") {
		t.Errorf("off, but Find My is there:\n%s\n%s", list, hello)
	}
	if a := rpc(t, listen, "tools/call", map[string]any{"name": "findmy_devices", "arguments": map[string]any{}}); !strings.Contains(string(a), "unknown tool") {
		t.Errorf("findmy_devices answered: %s", a)
	}
	if asked != 0 {
		t.Error("a keeper was made while Find My is off")
	}
}

// With no requirement to check the keeper by, the app starts and says what is missing.
func TestFindMyWithoutAKeeperStartsAndSaysSo(t *testing.T) {
	auditLog := ownContainer(t)
	listen := freeAddress(t)
	startServe(t, starter{
		load:      func() (config.Config, error) { return findConfig(t, listen, auditLog, true, ""), nil },
		openAudit: auditOpener,
		keeper:    client.New,
		words:     inventedWords,
	}, listen)
	a := askTool(t, listen, "findmy_devices", map[string]any{})
	if !a.IsError || !strings.Contains(a.text(), "keeper is not set up") || !strings.Contains(a.text(), "--find-my") {
		t.Errorf("with no keeper: %v %s", a.IsError, a.text())
	}
}

// canned answers as the keeper would, through the same bytes, without holding one.
type canned struct{}

func (canned) Call(_ context.Context, r findmy.Request) (findmy.Answer, error) {
	at := time.Now().Add(-time.Minute)
	a := findmy.Answer{Wire: findmy.Wire, Health: findmy.Health{SignedIn: at, LastGood: at}, Fresh: true}
	for i, name := range []string{"My iPhone", "Sam's iPhone", "iPad", "Laptop"} {
		a.Devices = append(a.Devices, findmy.Device{ID: strings.Repeat(strconv.Itoa(i), 12), Name: name, Model: "iPhone",
			Fix: &findmy.Fix{At: at, Latitude: 10 + float64(i%3), Longitude: 20, Accuracy: 5}})
	}
	if r.Ask == findmy.AskLocate {
		a.Devices = a.Devices[1:2]
	}
	a.Timeline = &findmy.Timeline{Since: at.Add(-240 * time.Hour)}
	for i := range 30 {
		from := at.Add(time.Duration(i-30) * time.Hour)
		a.Timeline.Parts = append(a.Timeline.Parts, findmy.Part{Kind: findmy.PartStay, From: from, To: from.Add(time.Hour), Latitude: 10 + float64(i%3), Longitude: 20, Accuracy: 5})
	}
	a.Visit = &findmy.Visit{Found: true, From: at.Add(-time.Hour), To: at, Since: at.Add(-240 * time.Hour), Latitude: 13, Longitude: 20, Accuracy: 5}
	b, err := findmy.EncodeAnswer(a)
	if err != nil {
		return findmy.Answer{}, err
	}
	return findmy.DecodeAnswer(b)
}

// TestFindMyMemoryChild is the app that TestMeasureFindMyMemory measures.
func TestFindMyMemoryChild(t *testing.T) {
	mode, listen := os.Getenv("ICLOUD_MCP_CHILD_FINDMY"), os.Getenv("ICLOUD_MCP_CHILD_LISTEN")
	if mode == "" {
		t.Skip("run by TestMeasureFindMyMemory")
	}
	setMemoryLimit(os.LookupEnv)
	auditLog := ownContainer(t)
	st := starter{
		load: func() (config.Config, error) {
			return pageConfig(t, listen, auditLog, mode != "off", mode == "page"), nil
		},
		openAudit: auditOpener,
		keeper:    func(string) findmy.Caller { return canned{} },
		words:     inventedWords,
		access:    teamFromEnv(t).access,
	}
	if err := serve(t.Context(), st, granted(), slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
}

// footprint is a process's phys_footprint in MiB, as top reports it.
func footprint(t *testing.T, pid int) float64 {
	t.Helper()
	out, err := exec.Command("/usr/bin/top", "-l", "1", "-pid", strconv.Itoa(pid), "-stats", "mem").Output()
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(out))
	last := strings.TrimRight(fields[len(fields)-1], "+-")
	n, err := strconv.ParseFloat(last[:len(last)-1], 64)
	if err != nil {
		t.Fatal(err)
	}
	switch last[len(last)-1] {
	case 'K':
		return n / 1024
	case 'G':
		return n * 1024
	}
	return n
}

func TestMeasureFindMyMemory(t *testing.T) {
	if os.Getenv("ICLOUD_MCP_MEASURE") != "1" {
		t.Skip("set ICLOUD_MCP_MEASURE=1 to measure")
	}
	type child struct {
		mode, listen string
		pid          int
	}
	var children []child
	team := newTeam(t)
	own := signRequest
	t.Cleanup(func() { signRequest = own })
	signRequest = func(r *http.Request) { r.Header.Set(assertionHeader, team.token(t, toolsAudience, "sam@example.com")) }
	for range 3 {
		for _, mode := range []string{"off", "on", "page"} {
			listen := freeAddress(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestFindMyMemoryChild$")
			cmd.Env = append(os.Environ(), "ICLOUD_MCP_CHILD_FINDMY="+mode, "ICLOUD_MCP_CHILD_LISTEN="+listen, "TMPDIR="+t.TempDir(), "ICLOUD_MCP_CHILD_KEY="+team.pem())
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			})
			children = append(children, child{mode, listen, cmd.Process.Pid})
		}
	}
	for _, c := range children {
		until(t, "listened", func() bool {
			conn, err := net.Dial("tcp", c.listen)
			if err == nil {
				_ = conn.Close()
			}
			return err == nil
		})
		// Both list the tools twenty times; with Find My on, twenty questions follow.
		for range 20 {
			rpc(t, c.listen, "tools/list", map[string]any{})
		}
		for range 20 {
			if c.mode != "page" {
				break
			}
			if code, body := get(t, c.listen, team.token(t, pageAudience, "sam@example.com"), nil); code != http.StatusOK {
				t.Fatal(code, body)
			}
		}
		for i := range 20 {
			if c.mode == "off" {
				break
			}
			name, args := []string{"findmy_devices", "findmy_locate", "findmy_history", "findmy_last_visit"}[i%4], map[string]any{"device": "111111111111"}
			switch name {
			case "findmy_history":
				args["from"], args["to"] = time.Now().Add(-48*time.Hour).Format(time.RFC3339), time.Now().Format(time.RFC3339)
			case "findmy_last_visit":
				args["place"] = map[string]any{"latitude": 13.0, "longitude": 20.0}
			}
			if a := askTool(t, c.listen, name, args); a.IsError {
				t.Fatal(name, a.text())
			}
		}
	}
	time.Sleep(2 * time.Minute)
	got := map[string][]float64{}
	for _, c := range children {
		got[c.mode] = append(got[c.mode], footprint(t, c.pid))
	}
	t.Logf("phys_footprint in MiB after 20 questions and two idle minutes: off %v, on %v, on with the page %v",
		got["off"], got["on"], got["page"])
}
