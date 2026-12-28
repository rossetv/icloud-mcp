package page

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

type keeperFunc func(context.Context, findmy.Request) (findmy.Answer, error)

func (f keeperFunc) Call(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
	return f(ctx, r)
}

func at(hour, minute int) time.Time {
	return time.Date(2026, time.December, 28, hour, minute, 0, 0, time.Local)
}

var checkedAt = at(14, 32)

// The times of a signed-in keeper; each state shows the ones it has a use for.
var health = findmy.Health{SignedIn: at(12, 27), LastGood: at(14, 31), PausedUntil: at(14, 40), Ended: at(9, 14)}

func says(fault findmy.Fault, h findmy.Health) keeperFunc {
	return func(context.Context, findmy.Request) (findmy.Answer, error) {
		return findmy.Answer{Wire: findmy.Wire, Fault: fault, Health: h}, nil
	}
}

func built(k findmy.Caller, now time.Time) *page {
	p := newPage(k, "mcp.example.com", func(context.Context) string { return "sam@example.com" })
	p.now = func() time.Time { return now }
	return p
}

const macAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)"

func load(p *page, agent string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("User-Agent", agent)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	return w
}

var titleRe = regexp.MustCompile(`<title>Find My: (.*)</title>`)

func title(body string) string {
	m := titleRe.FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return strings.ReplaceAll(m[1], "&#39;", "'")
}

func TestStateFollowsWhatTheKeeperSays(t *testing.T) {
	t.Parallel()
	lastGood := func(ago time.Duration) findmy.Health {
		return findmy.Health{SignedIn: checkedAt.Add(-48 * time.Hour), LastGood: checkedAt.Add(-ago)}
	}
	answers := func(a findmy.Answer, err error) keeperFunc {
		return func(context.Context, findmy.Request) (findmy.Answer, error) { return a, err }
	}
	failed := func(err error) keeperFunc { return answers(findmy.Answer{}, err) }
	for name, c := range map[string]struct {
		keeper findmy.Caller
		want   string
	}{
		"no keeper":                  {nil, "Turned off"},
		"off":                        {says(findmy.FaultOff, health), "Turned off"},
		"ended":                      {says(findmy.FaultEnded, health), "Login ended"},
		"not signed in":              {says(findmy.FaultNotSignedIn, findmy.Health{}), "Not signed in"},
		"damaged":                    {says(findmy.FaultDamaged, health), "Login can't be read"},
		"newer":                      {says(findmy.FaultNewer, health), "Login can't be read"},
		"paused":                     {says(findmy.FaultPaused, health), "Paused"},
		"trouble":                    {says(findmy.FaultTrouble, health), "Apple is not answering"},
		"no network":                 {says(findmy.FaultNoNetwork, health), "Apple is not answering"},
		"replied 59 minutes ago":     {says(findmy.FaultNone, lastGood(59*time.Minute)), "Working"},
		"replied 61 minutes ago":     {says(findmy.FaultNone, lastGood(61*time.Minute)), "Apple is not answering"},
		"signed in since it replied": {says(findmy.FaultNone, findmy.Health{SignedIn: checkedAt, LastGood: checkedAt.Add(-5 * time.Hour)}), "Working"},
		"another fault":              {says(findmy.FaultLimit, health), "Can't tell"},
		"another version":            {says(findmy.FaultWire, health), "Can't tell"},
		"answer of another version":  {answers(findmy.Answer{Wire: findmy.Wire + 1, Health: health}, nil), "Can't tell"},
		"no keeper there":            {failed(findmy.ErrNoKeeper), "Can't tell"},
		"turned away":                {failed(findmy.ErrTurnedAway), "Can't tell"},
		"wire error":                 {failed(findmy.ErrWire), "Can't tell"},
		"timeout":                    {failed(context.DeadlineExceeded), "Can't tell"},
		"any other error":            {failed(errors.New("x")), "Can't tell"},
	} {
		if got := title(load(built(c.keeper, checkedAt), macAgent).Body.String()); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// eachState is one keeper per state, and what may be pressed or reloaded there.
var eachState = []struct {
	name    string
	keeper  findmy.Caller
	reloads bool
	button  bool // on a Mac
}{
	{"working", says(findmy.FaultNone, health), false, true},
	{"never", says(findmy.FaultNotSignedIn, findmy.Health{}), true, true},
	{"ended", says(findmy.FaultEnded, health), true, true},
	{"unreadable", says(findmy.FaultDamaged, health), true, true},
	{"paused", says(findmy.FaultPaused, health), false, false},
	{"silent", says(findmy.FaultTrouble, health), false, true},
	{"off", nil, false, false},
	{"unknown", says(findmy.FaultLimit, health), false, false},
}

var (
	hrefRe    = regexp.MustCompile(`href="([^"]*)"`)
	handlerRe = regexp.MustCompile(`(?i)\son[a-z]+\s*=`)
	styleRe   = regexp.MustCompile(`(?s)<style>(.*?)</style>`)
)

func TestEveryStateOnlyShowsAndOpensTheApp(t *testing.T) {
	t.Parallel()
	for _, c := range eachState {
		for _, agent := range []string{macAgent, "Mozilla/5.0 (iPhone)"} {
			mac := agent == macAgent
			w := load(built(c.keeper, checkedAt), agent)
			body := w.Body.String()
			for _, bad := range []string{"<script", "<form", "<input", "ZgotmplZ", "<img", "<link", "src="} {
				if strings.Contains(body, bad) {
					t.Errorf("%s: holds %q", c.name, bad)
				}
			}
			if handlerRe.MatchString(body) {
				t.Errorf("%s: holds an event handler", c.name)
			}
			var links []string
			for _, m := range hrefRe.FindAllStringSubmatch(body, -1) {
				links = append(links, m[1])
				if m[1] != "/" && m[1] != "find-my-sign-in:" {
					t.Errorf("%s: links to %q", c.name, m[1])
				}
			}
			if got, want := slices.Contains(links, "find-my-sign-in:"), c.button && mac; got != want {
				t.Errorf("%s, mac %v: button %v, want %v", c.name, mac, got, want)
			}
			if got := strings.Contains(body, `http-equiv="refresh" content="60"`); got != c.reloads {
				t.Errorf("%s: reloads %v, want %v", c.name, got, c.reloads)
			}
			if !mac && strings.Contains(body, `<div class="`+"other") {
				t.Errorf("%s: what another device gets would be hidden on a touch screen", c.name)
			}

			style := styleRe.FindStringSubmatch(body)
			if style == nil {
				t.Fatalf("%s: no style", c.name)
			}
			sum := sha256.Sum256([]byte(style[1]))
			want := "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
				"'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'"
			if got := w.Header().Get("Content-Security-Policy"); got != want {
				t.Errorf("%s: policy %q, want %q", c.name, got, want)
			}
			if got := w.Header().Get("Cache-Control"); got != "no-store, no-transform" {
				t.Errorf("%s: Cache-Control %q", c.name, got)
			}
			if got := w.Header().Get("X-Frame-Options"); got != "DENY" {
				t.Errorf("%s: X-Frame-Options %q", c.name, got)
			}
		}
	}
}

func TestTheEmailIsShownAsText(t *testing.T) {
	t.Parallel()
	p := built(nil, checkedAt)
	p.email = func(context.Context) string { return `<a href="https://example.com">x</a>` }
	if body := load(p, macAgent).Body.String(); strings.Contains(body, "<a href=\"https:") {
		t.Errorf("the email became markup: %s", body)
	}
}

func TestNoDeviceOrPlaceIsShown(t *testing.T) {
	t.Parallel()
	p := built(keeperFunc(func(_ context.Context, r findmy.Request) (findmy.Answer, error) {
		if r.Ask != findmy.AskHealth {
			t.Errorf("asked %q", r.Ask)
		}
		return findmy.Answer{
			Wire: findmy.Wire, Health: health,
			Devices:  []findmy.Device{{ID: "id1", Name: "Zebra", Owner: "Robin", Fix: &findmy.Fix{Latitude: 12.3456, Longitude: 65.4321}}},
			Recorded: []findmy.Recorded{{ID: "id1", Name: "Zebra"}},
		}, nil
	}), checkedAt)
	body := load(p, macAgent).Body.String()
	for _, private := range []string{"Zebra", "Robin", "12.34", "65.43", "id1"} {
		if strings.Contains(body, private) {
			t.Errorf("the page holds %q", private)
		}
	}
}

func TestTimesAreTheServersClockTimes(t *testing.T) {
	t.Parallel()
	earlier := findmy.Health{SignedIn: at(12, 27).AddDate(-1, 0, 0), LastGood: at(14, 31), Ended: at(9, 14).AddDate(-1, 0, 0)}
	for name, c := range map[string]struct {
		keeper     keeperFunc
		want, gone string
	}{
		"this year":          {says(findmy.FaultNone, health), "Apple last replied: <b>28 Dec, 14:31</b>", ""},
		"no reply yet":       {says(findmy.FaultNone, findmy.Health{SignedIn: at(14, 0)}), "Signed in to Apple: <b>28 Dec, 14:00</b>", "Apple last replied"},
		"ended":              {says(findmy.FaultEnded, health), "on 28 Dec at 09:14.", ""},
		"paused":             {says(findmy.FaultPaused, health), "Paused until 28 Dec, 14:40", ""},
		"another year":       {says(findmy.FaultNone, earlier), "Signed in to Apple: <b>28 Dec 2025, 12:27</b>", ""},
		"ended another year": {says(findmy.FaultEnded, earlier), "on 28 Dec 2025 at 09:14.", ""},
	} {
		body := load(built(c.keeper, checkedAt), macAgent).Body.String()
		if !strings.Contains(body, c.want) {
			t.Errorf("%s: no %q in %s", name, c.want, body)
		}
		if c.gone != "" && strings.Contains(body, c.gone) {
			t.Errorf("%s: holds %q", name, c.gone)
		}
	}
}

func TestOneAnswerServesTenSeconds(t *testing.T) {
	t.Parallel()
	asked := 0
	now := checkedAt.Add(55 * time.Second)
	p := built(keeperFunc(func(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
		asked++
		return says(findmy.FaultNone, health)(ctx, r)
	}), now)
	p.now = func() time.Time { return now }
	load(p, macAgent)
	now = now.Add(10 * time.Second)
	body := load(p, macAgent).Body.String()
	if asked != 1 || !strings.Contains(body, "Checked 28 Dec, 14:32.") {
		t.Errorf("10 s later: asked %d times, or the time of the check moved", asked)
	}
	now = now.Add(time.Second)
	body = load(p, macAgent).Body.String()
	if asked != 2 || !strings.Contains(body, "Checked 28 Dec, 14:33.") {
		t.Errorf("11 s later: asked %d times", asked)
	}
}

func TestLoadsAtOnceAskOnce(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	release := make(chan struct{})
	p := built(keeperFunc(func(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
		asked.Add(1)
		<-release
		return says(findmy.FaultNone, health)(ctx, r)
	}), checkedAt)
	var done sync.WaitGroup
	for range 10 {
		done.Go(func() { load(p, macAgent) })
	}
	close(release)
	done.Wait()
	if asked.Load() != 1 {
		t.Errorf("asked %d times", asked.Load())
	}
}

func TestAKeeperThatHangsIsGivenUp(t *testing.T) {
	t.Parallel()
	p := built(keeperFunc(func(ctx context.Context, _ findmy.Request) (findmy.Answer, error) {
		<-ctx.Done()
		return findmy.Answer{}, ctx.Err()
	}), checkedAt)
	p.limit = time.Millisecond
	if got := title(load(p, macAgent).Body.String()); got != "Can't tell" {
		t.Errorf("state %q", got)
	}
}

func TestAVisitorWhoLeavesDoesNotEndTheQuestion(t *testing.T) {
	t.Parallel()
	p := built(keeperFunc(func(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
		if err := ctx.Err(); err != nil {
			return findmy.Answer{}, err
		}
		return says(findmy.FaultNone, health)(ctx, r)
	}), checkedAt)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	p.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(gone))
	if got := title(w.Body.String()); got != "Working" {
		t.Errorf("state %q", got)
	}
}

// TestWriteStates writes each state to a folder, to be looked at in a browser:
// ICLOUD_MCP_PAGES=<folder> go test ./internal/page -run TestWriteStates
func TestWriteStates(t *testing.T) {
	dir := os.Getenv("ICLOUD_MCP_PAGES")
	if dir == "" {
		t.Skip("ICLOUD_MCP_PAGES names no folder")
	}
	quietly := findmy.Health{SignedIn: at(12, 27), LastGood: at(12, 35), PausedUntil: at(14, 40)}
	for _, c := range eachState {
		keeper := c.keeper
		switch c.name {
		case "paused":
			keeper = says(findmy.FaultPaused, quietly)
		case "silent":
			keeper = says(findmy.FaultTrouble, quietly)
		}
		for device, agent := range map[string]string{"mac": macAgent, "other": ""} {
			body := load(built(keeper, checkedAt), agent).Body.Bytes()
			if err := os.WriteFile(filepath.Join(dir, c.name+"-"+device+".html"), body, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
}
