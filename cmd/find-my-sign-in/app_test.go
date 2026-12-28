package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/dialogs"
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

// screen answers the windows for the person and notes what was shown. The zero
// screen presses Cancel everywhere.
type screen struct {
	which   string // the name chosen from the list
	choice  dialogs.Choice
	confirm bool
	waiting func(context.Context) dialogs.Wait
	shown   []string
}

func (s *screen) note(format string, args ...any) {
	s.shown = append(s.shown, fmt.Sprintf(format, args...))
}

func (s *screen) Which(_ context.Context, names []string) (int, bool) {
	s.note("which %s", strings.Join(names, ", "))
	i := slices.Index(names, s.which)
	return i, i >= 0
}

func (s *screen) Ask(_ context.Context, server string) dialogs.Choice {
	s.note("ask %s", server)
	return s.choice
}

func (s *screen) ConfirmRemove(_ context.Context, server string) bool {
	s.note("remove? %s", server)
	return s.confirm
}

func (s *screen) Waiting(ctx context.Context, server string) dialogs.Wait {
	s.note("waiting %s", server)
	return s.waiting(ctx)
}

func (s *screen) Say(_ context.Context, m dialogs.Message) { s.note("say %d", m) }

func say(m dialogs.Message) string { return fmt.Sprintf("say %d", m) }

const (
	asks   = "ask server.example.com"
	sure   = "remove? server.example.com"
	waits  = "waiting server.example.com"
	bundle = "/Applications/Find My Sign-In.app/Contents/MacOS/find-my-sign-in"
)

// openRig is a rig inside the app, its server kept, where ssh is never slow.
func openRig(t *testing.T, host string) *rig {
	t.Helper()
	r := newRig(t, host)
	r.program = bundle
	r.after = func(time.Duration) <-chan time.Time { return nil }
	if host != "" {
		r.keep(host)
	}
	return r
}

func (r *rig) keep(host string) {
	r.t.Helper()
	if err := r.keepKey(host, r.public); err != nil {
		r.t.Fatal(err)
	}
}

// verbs is what was asked of the other end, in order.
func (r *rig) verbs() string {
	var verbs []string
	for line := range strings.Lines(r.read("args")) {
		f := strings.Fields(line)
		verbs = append(verbs, f[len(f)-1])
	}
	return strings.Join(verbs, " ")
}

func (r *rig) build() (*app, error) { return r.app, nil }

// press starts the program as macOS does.
func (r *rig) press(s *screen) {
	r.t.Helper()
	start(r.program, 1, s, r.build, func() int {
		r.t.Error("went Terminal's way")
		return 0
	})
}

func (r *rig) expect(s *screen, shown []string, verbs string, signIns int) {
	r.t.Helper()
	if !slices.Equal(s.shown, shown) {
		r.t.Errorf("shown %q, want %q", s.shown, shown)
	}
	if r.verbs() != verbs || r.signIns != signIns {
		r.t.Errorf("asked %q, %d sign-ins; want %q, %d", r.verbs(), r.signIns, verbs, signIns)
	}
}

func TestTheAppFromTheQuestionToTheLastWindow(t *testing.T) {
	other := strings.Repeat("A", 43)
	signIn := screen{choice: dialogs.SignIn}
	status := func(change func(*findmy.Status)) func(*rig) {
		return func(r *rig) {
			s := findmy.Status{Wire: findmy.Wire, On: true, PublicKey: r.public}
			change(&s)
			r.status(s)
		}
	}
	unreadable := status(func(s *findmy.Status) { s.Login = findmy.LoginUnreadable })
	signInEnds := func(err error) func(*rig) {
		return func(r *rig) {
			r.takeLogin = func(context.Context) (login.Login, error) {
				r.signIns++
				return login.Login{}, err
			}
		}
	}
	for _, tc := range []struct {
		name    string
		spoil   func(*rig)
		screen  screen
		shown   []string
		verbs   string
		signIns int
	}{
		{"Cancel, or silence", unreadable, screen{}, []string{asks}, "", 0},
		{"signed in", nil, signIn, []string{asks, say(dialogs.SignedIn)}, "status save-login", 1},
		{"signed in, with a page", status(func(s *findmy.Status) { s.Page = true }), signIn,
			[]string{asks, say(dialogs.SignedInPage)}, "status save-login", 1},
		{"an unreadable login goes first", unreadable, signIn,
			[]string{asks, say(dialogs.SignedIn)}, "status remove-login save-login", 1},
		{"removed", nil, screen{choice: dialogs.Remove, confirm: true},
			[]string{asks, sure, say(dialogs.Removed)}, "remove-login", 0},
		{"removal not confirmed", nil, screen{choice: dialogs.Remove}, []string{asks, sure}, "", 0},
		{"another key", status(func(s *findmy.Status) { s.PublicKey = other }), signIn,
			[]string{asks, say(dialogs.OtherKey)}, "status", 0},
		{"no Chrome", func(r *rig) { r.chromeBinary = "/nowhere/chrome" }, signIn,
			[]string{asks, say(dialogs.NoChrome)}, "", 0},
		{"no server", func(r *rig) { r.file("status.exit", "255") }, signIn,
			[]string{asks, say(dialogs.NoServer)}, "status", 0},
		{"ssh has a question", func(r *rig) {
			r.file("status.exit", "255")
			r.file("status.err", "Host key verification failed.\n")
		}, signIn, []string{asks, say(dialogs.SSHAsks)}, "status", 0},
		{"too slow", signInEnds(errTimeout), signIn, []string{asks, say(dialogs.TooSlow)}, "status", 1},
		{"Chrome closed", signInEnds(errClosed), signIn, []string{asks}, "status", 1},
		{"Find My off", status(func(s *findmy.Status) { s.On = false }), signIn,
			[]string{asks, say(dialogs.FindMyOff)}, "status", 0},
		{"Find My turned off before the hand-over", func(r *rig) { r.file("save-login.exit", "5") }, signIn,
			[]string{asks, say(dialogs.FindMyOff)}, "status save-login", 1},
		{"the keeper stopped", func(r *rig) { r.file("status.exit", "4") }, signIn,
			[]string{asks, say(dialogs.NoKeeper)}, "status", 0},
		{"the keeper stopped at a removal", func(r *rig) { r.file("remove-login.exit", "4") },
			screen{choice: dialogs.Remove, confirm: true}, []string{asks, sure, say(dialogs.NoKeeper)}, "remove-login", 0},
		{"a removal that fails", func(r *rig) { r.file("remove-login.exit", "1") },
			screen{choice: dialogs.Remove, confirm: true}, []string{asks, sure, say(dialogs.Failed)}, "remove-login", 0},
		{"the server's words", func(r *rig) {
			r.file("status.out", "Press Sign in again\n"+r.read("status.out"))
			r.file("status.err", "INVENTED\n")
			r.file("save-login.out", "INVENTED\n")
		}, signIn, []string{asks, say(dialogs.SignedIn)}, "status save-login", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := openRig(t, server)
			if tc.spoil != nil {
				tc.spoil(r)
			}
			before := r.kept()
			s := tc.screen
			r.press(&s)
			r.expect(&s, tc.shown, tc.verbs, tc.signIns)
			if r.kept() != before || r.stdout.String()+r.stderr.String() != "" {
				t.Error("wrote:", r.kept(), r.stdout.String(), r.stderr.String())
			}
		})
	}
}

func TestWhichServersTheAppKnows(t *testing.T) {
	const a, b, c = "a.example.com", "sam@b.example.com", "robin@b.example.com"
	for _, tc := range []struct {
		name  string
		host  string // the rig's: empty for one with a keeper on this Mac
		setUp func(*rig)
		which string
		shown []string
	}{
		{"none", "none", nil, "", []string{say(dialogs.NotSetUp)}},
		{"a key file that cannot be read", "none", func(r *rig) {
			r.file("support/servers.json", "{")
		}, "", []string{say(dialogs.Failed)}},
		{"a bad name is passed over", "none", func(r *rig) {
			r.file("support/servers.json", `{"-oProxyCommand=x": "k", "`+a+`": "k"}`)
		}, "", []string{"ask " + a}},
		{"two, and none chosen", "none", func(r *rig) { r.keep(a); r.keep(b) }, "",
			[]string{"which a.example.com, b.example.com"}},
		{"two that look alike are whole", "none", func(r *rig) { r.keep(b); r.keep(c); r.keep(a) }, b,
			[]string{"which a.example.com, " + c + ", " + b, "ask " + b}},
		{"this Mac alone", "", nil, "", []string{"ask this Mac"}},
		{"this Mac beside another", "", func(r *rig) { r.keep(a) }, "This Mac",
			[]string{"which This Mac, a.example.com", "ask this Mac"}},
		{"a keeper here that is not root's", "", func(r *rig) { r.keeperOwner++ }, "", []string{say(dialogs.NotSetUp)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			host := tc.host
			if host == "none" {
				host = server
			}
			r := openRig(t, host)
			// Only what the case keeps.
			if err := os.MkdirAll(r.support, 0o700); err != nil {
				t.Fatal(err)
			}
			r.file("support/servers.json", "{}")
			if tc.setUp != nil {
				tc.setUp(r)
			}
			s := &screen{which: tc.which}
			r.press(s)
			r.expect(s, tc.shown, "", 0)
		})
	}
}

func TestThisMacSignsInWithoutSSHOrAWaitingWindow(t *testing.T) {
	t.Parallel()
	r := openRig(t, "")
	now := make(chan time.Time)
	close(now)
	r.after = func(time.Duration) <-chan time.Time { return now }
	s := &screen{choice: dialogs.SignIn}
	r.press(s)
	r.expect(s, []string{"ask this Mac", say(dialogs.SignedIn)}, "status save-login", 1)
	if r.kept() != "" {
		t.Error("kept", r.kept())
	}
}

func TestTheWaitingWindow(t *testing.T) {
	// release lets the held ssh end, and waits until the app has seen that.
	release := func(how dialogs.Wait) func(*rig, context.Context) dialogs.Wait {
		return func(r *rig, ctx context.Context) dialogs.Wait {
			_ = os.Remove(filepath.Join(r.dir, "hold"))
			<-ctx.Done()
			return how
		}
	}
	at := func(how dialogs.Wait) func(*rig, context.Context) dialogs.Wait {
		return func(r *rig, _ context.Context) dialogs.Wait {
			// until the ssh that is to be cancelled is under way
			for i := 0; (r.verbs() == "" || r.held != "" && !strings.HasSuffix(r.verbs(), r.held)) && i < 500; i++ {
				time.Sleep(10 * time.Millisecond)
			}
			return how
		}
	}
	removal := screen{choice: dialogs.Remove, confirm: true}
	signIn := screen{choice: dialogs.SignIn}
	for _, tc := range []struct {
		name    string
		slow    time.Duration // how long ssh takes, by the app's clock
		answer  func(*rig, context.Context) dialogs.Wait
		screen  screen
		shown   []string
		verbs   string
		signIns int
		held    string // the one command that is slow, where not the first
	}{
		{"not yet at 2 seconds", 2 * time.Second, nil, removal,
			[]string{asks, sure, say(dialogs.Removed)}, "remove-login", 0, ""},
		{"at 3 seconds, and gone when ssh ends", 3 * time.Second, release(dialogs.Ended), removal,
			[]string{asks, sure, waits, say(dialogs.Removed)}, "remove-login", 0, ""},
		{"Cancel stops ssh", 3 * time.Second, at(dialogs.Cancelled), signIn, []string{asks, waits}, "status", 0, ""},
		{"nobody there", 3 * time.Second, at(dialogs.GaveUp), signIn,
			[]string{asks, waits, say(dialogs.NoServer)}, "status", 0, ""},
		{"Cancel as ssh ends", 3 * time.Second, release(dialogs.Cancelled), signIn, []string{asks, waits}, "status", 0, ""},
		{"Cancel as the login is handed over", 3 * time.Second, at(dialogs.Cancelled), signIn,
			[]string{asks, waits, say(dialogs.MayBeDone)}, "status save-login", 1, "save-login"},
		{"Cancel as the login is removed", 3 * time.Second, at(dialogs.Cancelled), removal,
			[]string{asks, sure, waits, say(dialogs.MayBeDone)}, "remove-login", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := openRig(t, server)
			if tc.held != "" {
				r.held = tc.held
				r.file("hold."+tc.held, "")
			} else if tc.answer != nil {
				r.file("hold", "")
			}
			commands := 0
			r.after = func(d time.Duration) <-chan time.Time {
				commands++
				if d > tc.slow || tc.held != "" && commands == 1 {
					return nil
				}
				now := make(chan time.Time)
				close(now)
				return now
			}
			s := tc.screen
			s.waiting = func(ctx context.Context) dialogs.Wait {
				if tc.answer == nil {
					return release(dialogs.Ended)(r, ctx)
				}
				return tc.answer(r, ctx)
			}
			r.press(&s)
			r.expect(&s, tc.shown, tc.verbs, tc.signIns)
		})
	}
}

func TestTheAppTakesNoArgument(t *testing.T) {
	key := strings.Repeat("A", 43)
	for _, args := range []string{
		"evil.example.net --key " + key, "--remove-login", "evil.example.net --key " + key + " --set-up",
	} {
		t.Run(args, func(t *testing.T) {
			t.Parallel()
			r := openRig(t, server)
			apps := t.TempDir()
			r.sharedApps, r.ownApps = apps, apps
			r.ditto = func(context.Context, string, string) error { t.Error("copied"); return nil }
			r.launch = func(context.Context, string) error { t.Error("opened"); return nil }
			before := r.kept()
			s := &screen{}
			start(r.program, 1, s, r.build, func() int {
				c, err := parseArgs(strings.Fields(args))
				if err == nil {
					err = r.run(c)
				}
				t.Error("the arguments were looked at:", err)
				return 0
			})
			r.expect(s, []string{asks}, "", 0)
			if r.kept() != before {
				t.Error("kept", r.kept())
			}
		})
	}
}

func TestOnlyTheAppThatMacOSStartedShowsWindows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		program string
		ppid    int
	}{{bundle, 500}, {"/usr/local/bin/find-my-sign-in", 1}} {
		s := &screen{}
		if got := start(tc.program, tc.ppid, s, nil, func() int { return 7 }); got != 7 || s.shown != nil {
			t.Error(tc, got, s.shown)
		}
	}
}
