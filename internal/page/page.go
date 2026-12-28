// Package page is the small web page that says how Find My is doing. It shows no
// location, takes nothing in and changes nothing; its one button opens the app
// that signs in. Who may see it is checked before a request gets here.
package page

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

//go:embed page.html
var pageHTML string

// style goes into the document byte for byte, since the policy names its hash.
//
//go:embed style.css
var style string

var tmpl = template.Must(template.New("page").Parse(pageHTML))

// Clock is what a new page reads the time from. Only tests replace it, so that a
// server they run need not wait for a kept answer to get old.
var Clock = time.Now

var policy = func() string {
	sum := sha256.Sum256([]byte(style))
	return "default-src 'none'; style-src 'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) +
		"'; form-action 'none'; base-uri 'none'; frame-ancestors 'none'"
}()

const (
	askLimit = 5 * time.Second
	// How long one answer serves, so that reloads do not pile up on the keeper.
	reuse = 10 * time.Second
	// How long without a word from Apple before "working" is no longer true.
	quiet = time.Hour
)

type state string

const (
	working    state = "working"
	never      state = "never"
	ended      state = "ended"
	unreadable state = "unreadable"
	paused     state = "paused"
	silent     state = "silent"
	off        state = "off"
	unknown    state = "unknown"
)

// answer is all that is kept of what the keeper said.
type answer struct {
	state                                  state
	signedIn, lastReply, pausedTo, endedAt time.Time
	at                                     time.Time // when it came
}

type page struct {
	keeper findmy.Caller // nil: Find My is off
	host   string
	email  func(context.Context) string
	now    func() time.Time
	limit  time.Duration

	mu   sync.Mutex
	last answer
}

// New gives the page. A nil keeper means that Find My is off.
func New(keeper findmy.Caller, publicHost string, email func(context.Context) string) http.Handler {
	return newPage(keeper, publicHost, email)
}

func newPage(keeper findmy.Caller, host string, email func(context.Context) string) *page {
	return &page{keeper: keeper, host: host, email: email, now: Clock, limit: askLimit}
}

func (p *page) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a := p.health(r.Context())
	now := p.now()
	var body bytes.Buffer
	err := tmpl.Execute(&body, map[string]any{
		"State":       string(a.state),
		"Style":       template.CSS(style),
		"Email":       p.email(r.Context()),
		"Host":        p.host,
		"Mac":         strings.Contains(r.UserAgent(), "Macintosh"),
		"SignedIn":    clock(a.signedIn, now, ", "),
		"LastReply":   clock(a.lastReply, now, ", "),
		"PausedUntil": clock(a.pausedTo, now, ", "),
		"Ended":       clock(a.endedAt, now, " at "),
		"Checked":     clock(a.at, now, ", "),
	})
	if err != nil {
		http.Error(w, "the page could not be made", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Security-Policy", policy)
	h.Set("Content-Type", "text/html; charset=utf-8")
	// no-transform: a proxy in front, Cloudflare for one, would otherwise hide the
	// email behind a link and add scripts that the policy blocks.
	h.Set("Cache-Control", "no-store, no-transform")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=(), usb=(), serial=(), bluetooth=()")
	_, _ = w.Write(body.Bytes())
}

// health gives the kept answer while it is new enough, and else asks. The lock is
// held while asking, so that loads at the same moment ask once.
func (p *page) health(ctx context.Context) answer {
	if p.keeper == nil {
		return answer{state: off, at: p.now()}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if age := p.now().Sub(p.last.at); !p.last.at.IsZero() && age >= 0 && age <= reuse {
		return p.last
	}
	// A visitor who leaves must not leave "unknown" behind for the next one.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.limit)
	defer cancel()
	said, err := p.keeper.Call(ctx, findmy.Request{Wire: findmy.Wire, Ask: findmy.AskHealth})
	now := p.now()
	h := said.Health
	p.last = answer{
		state:    stateOf(said, err, now),
		signedIn: h.SignedIn, lastReply: h.LastGood, pausedTo: h.PausedUntil, endedAt: h.Ended,
		at: now,
	}
	return p.last
}

func stateOf(a findmy.Answer, err error, now time.Time) state {
	if err != nil || a.Wire != findmy.Wire {
		return unknown
	}
	switch a.Fault {
	case findmy.FaultOff:
		return off
	case findmy.FaultEnded:
		return ended
	case findmy.FaultNotSignedIn:
		return never
	case findmy.FaultDamaged, findmy.FaultNewer:
		return unreadable
	case findmy.FaultPaused:
		return paused
	case findmy.FaultTrouble, findmy.FaultNoNetwork:
		return silent
	case findmy.FaultNone:
		latest := a.Health.LastGood
		if a.Health.SignedIn.After(latest) {
			latest = a.Health.SignedIn
		}
		if now.Sub(latest) > quiet {
			return silent
		}
		return working
	}
	return unknown
}

// clock gives a time as the server's clock reads it, with the year only when it
// is not this one, and nothing for no time.
func clock(t, now time.Time, between string) string {
	if t.IsZero() {
		return ""
	}
	t = t.In(time.Local)
	day := "2 Jan"
	if t.Year() != now.In(time.Local).Year() {
		day = "2 Jan 2006"
	}
	return t.Format(day + between + "15:04")
}
