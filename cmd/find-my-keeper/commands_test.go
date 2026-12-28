package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
	"github.com/rossetv/icloud-mcp/internal/keeper"
	"github.com/rossetv/icloud-mcp/internal/native/door"
)

// commander runs the keeper's commands against a keeper's core, without doors.
type commander struct {
	*mac
	uid uint32
	// cuts is how many calls are cut off before one is answered.
	cuts, calls int
	err         error
}

func (c *commander) caller() caller {
	return caller{
		requirement: func() (string, error) { return "the keeper", nil },
		call: func(ctx context.Context, name, requirement string, request []byte) ([]byte, error) {
			c.calls++
			switch {
			case c.err != nil:
				return nil, c.err
			case c.cuts > 0:
				c.cuts--
				return nil, door.ErrCut
			case name != findmy.CommandDoor || requirement != "the keeper":
				c.t.Errorf("asked %q as %q", name, requirement)
			}
			k := keeper.New(keeper.Options{
				Dir: c.dir, Settings: findmy.Settings{On: c.on}, Transport: c.apple, Requests: &strings.Builder{},
			})
			return answer(ctx, k, slog.New(slog.DiscardHandler), name, c.uid, request), nil
		},
	}
}

func (c *commander) run(stdin string, args ...string) (exit int, out, errs string) {
	c.t.Helper()
	cmd, err := parseArgs(args)
	if err != nil {
		c.t.Fatal(err)
	}
	var stdout, stderr strings.Builder
	exit = ask(context.Background(), cmd, c.caller(), strings.NewReader(stdin), &stdout, &stderr)
	return exit, stdout.String(), stderr.String()
}

func (c *commander) status() findmy.Status {
	c.t.Helper()
	exit, out, errs := c.run("", "status")
	s, err := findmy.FindStatus([]byte(out))
	if exit != exitDone || errs != "" || err != nil || !strings.HasSuffix(out, s.Line()) {
		c.t.Fatalf("exit %d, %q, %q, %v", exit, out, errs, err)
	}
	return s
}

func (c *commander) sealedAt(at time.Time) string {
	c.t.Helper()
	b, err := invented().JSON()
	if err != nil {
		c.t.Fatal(err)
	}
	out, err := seal.To(c.status().PublicKey, b, at)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(out)
}

func newCommander(t *testing.T) *commander {
	setPage(t, false)
	return &commander{mac: newMac(t), uid: user}
}

func setPage(t *testing.T, on bool) {
	before := pageOn
	t.Cleanup(func() { pageOn = before })
	pageOn = func() bool { return on }
}

func TestStatusSaysWhetherTheServerHasThePage(t *testing.T) {
	c := newCommander(t)
	for _, on := range []bool{false, true} {
		setPage(t, on)
		if s := c.status(); s.Page != on {
			t.Errorf("page %v: %+v", on, s)
		}
	}
}

func TestAStatusLineSaysToSignInWithTheApp(t *testing.T) {
	for name, fault := range map[string]findmy.Fault{"none": findmy.FaultNotSignedIn, "ended": findmy.FaultEnded, "unreadable": findmy.FaultDamaged} {
		var out strings.Builder
		printStatus(&out, findmy.Answer{PublicKey: "key", Fault: fault}, false, time.Now())
		login := out.String()[strings.Index(out.String(), "Login:"):]
		login, _, _ = strings.Cut(login, "\n")
		if !strings.Contains(login, "Find My Sign-In") || strings.Contains(login, "remove-login") {
			t.Errorf("%s: %q", name, login)
		}
	}
}

func TestStatusFollowsTheLoginAndTheHistory(t *testing.T) {
	c := newCommander(t)
	if s := c.status(); s.Login != findmy.LoginNone || s.History != findmy.HistoryNone || !s.On || len(s.PublicKey) != 43 {
		t.Fatalf("before signing in: %+v", s)
	}
	exit, out, errs := c.run(c.sealedAt(time.Now()), "save-login")
	if exit != exitDone || out != "The login is saved, and Find My answered it.\n" {
		t.Fatalf("exit %d, %q, %q", exit, out, errs)
	}
	if s := c.status(); s.Login != findmy.LoginGood {
		t.Errorf("signed in: %+v", s)
	}
	k := keeper.New(keeper.Options{Dir: c.dir, Settings: findmy.Settings{On: true}, Transport: c.apple})
	k.Check(context.Background())
	if s := c.status(); s.History != findmy.HistoryGood {
		t.Errorf("after a check: %+v", s)
	}

	if exit, out, errs = c.run("", "remove-login"); exit != exitDone || errs != "" || !strings.Contains(out, "removed") {
		t.Fatalf("remove-login: exit %d, %q, %q", exit, out, errs)
	}
	c.on = false
	if s := c.status(); s.Login != findmy.LoginNone || s.On {
		t.Errorf("removed and off: %+v", s)
	}
	// A key that is another's cannot read the history, and the keeper has none without it.
	if err := os.WriteFile(filepath.Join(c.dir, "keys"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s := c.status(); s.Login != findmy.LoginUnreadable || s.History != findmy.HistoryDamaged || s.PublicKey != "" {
		t.Errorf("with a damaged key file: %+v", s)
	}
	// Nothing was looked at, so nothing is to be deleted.
	if _, out, _ = c.run("", "status"); strings.Contains(out, "delete-history") || strings.Contains(out, "remove-login") || !strings.Contains(out, "--find-my") {
		t.Errorf("with a damaged key file it says:\n%s", out)
	}
}

func TestARemovalThatFailsSaysTheLoginIsStillThere(t *testing.T) {
	for name, prepare := range map[string]func(c *commander){
		"the state cannot be written": func(c *commander) {
			if err := os.WriteFile(filepath.Join(c.dir, "keys"), []byte("short"), 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"no keeper": func(c *commander) { c.err = door.ErrNotThere },
		"cut off":   func(c *commander) { c.cuts = 2 },
	} {
		c := newCommander(t)
		prepare(c)
		exit, out, errs := c.run("", "remove-login")
		if exit == exitDone || out != "" || !strings.Contains(errs, "not ") || !strings.Contains(errs, "removed") {
			t.Errorf("%s: exit %d, %q, %q", name, exit, out, errs)
		}
	}
}

func TestSaveLoginSaysWhetherTheSameLoginMayBeSentAgain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		stdin   func(c *commander) string
		prepare func(c *commander)
		exit    int
		out     string
	}{
		{"not sealed", func(*commander) string { return "not a sealed login" }, nil, exitNotTaken, ""},
		{"nothing", func(*commander) string { return "" }, nil, exitNotTaken, ""},
		{"too long", func(*commander) string { return strings.Repeat("x", maxSealed+1) }, nil, exitNotTaken, ""},
		{"too long for a message", func(*commander) string { return strings.Repeat("x", maxSealed) }, nil, exitNotTaken, ""},
		{"too old", func(c *commander) string { return c.sealedAt(time.Now().Add(-time.Hour)) }, nil, exitNotTaken, ""},
		{"refused by Apple", nil, func(c *commander) { c.apple.refuses = true; c.apple.lapsed = true }, exitNotTaken, ""},
		{"Find My off", nil, func(c *commander) { c.on = false }, exitFindMyOff, ""},
		{"Apple not reached", nil, func(c *commander) { c.apple.busy = true }, exitDone, "could not be asked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCommander(t)
			if tc.stdin == nil {
				tc.stdin = func(c *commander) string { return c.sealedAt(time.Now()) }
			}
			stdin := tc.stdin(c)
			if tc.prepare != nil {
				tc.prepare(c)
			}
			exit, out, errs := c.run(stdin, "save-login")
			if exit != tc.exit || !strings.Contains(out, tc.out) || (exit == exitDone) != (errs == "") || (exit != exitDone && out != "") {
				t.Errorf("exit %d, %q, %q", exit, out, errs)
			}
		})
	}
}

func TestSaveLoginTakesNothingFromATerminal(t *testing.T) {
	c := newCommander(t)
	// The null device is a character device, as a terminal is.
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = null.Close() }()
	var stdout, stderr strings.Builder
	if exit := ask(context.Background(), command{name: "save-login"}, c.caller(), null, &stdout, &stderr); exit != exitUsage || c.calls != 0 {
		t.Errorf("exit %d after %d calls: %s", exit, c.calls, stderr.String())
	}
}

func TestDeletingHistoryIsForRootAndWithoutADeviceOnlyLists(t *testing.T) {
	c := newCommander(t)
	if exit, _, errs := c.run(c.sealedAt(time.Now()), "save-login"); exit != exitDone {
		t.Fatal(errs)
	}
	keeper.New(keeper.Options{Dir: c.dir, Settings: findmy.Settings{On: true}, Transport: c.apple}).Check(context.Background())

	for _, args := range [][]string{{"delete-history"}, {"delete-history", "--all"}, {"delete-history", "000000000000"}} {
		if exit, out, _ := c.run("", args...); exit != exitNoKeeper || out != "" {
			t.Errorf("%q without root: exit %d, %q", args, exit, out)
		}
	}
	c.uid = 0
	_, listed, _ := c.run("", "delete-history")
	_, again, _ := c.run("", "delete-history")
	if !strings.Contains(listed, "Sam's iPhone") || listed != again || strings.Contains(listed, "10.0") {
		t.Fatalf("listed %q, then %q", listed, again)
	}
	id := strings.Fields(listed[strings.Index(listed, "\n"):])[0]
	if exit, _, errs := c.run("", "delete-history", "000000000000"); exit != exitFailed || errs == "" {
		t.Errorf("an unknown device: exit %d, %q", exit, errs)
	}
	if exit, _, errs := c.run("", "delete-history", id); exit != exitDone {
		t.Errorf("one device: exit %d, %q", exit, errs)
	}
	if _, out, _ := c.run("", "delete-history"); !strings.Contains(out, "Nothing is recorded") {
		t.Errorf("after deleting it: %q", out)
	}
	if exit, _, errs := c.run("", "delete-history", "--all"); exit != exitDone {
		t.Errorf("all: exit %d, %q", exit, errs)
	}
}

func TestAHistoryNobodyLookedAtIsNotToBeDeleted(t *testing.T) {
	c := newCommander(t)
	c.uid = 0
	if err := os.WriteFile(filepath.Join(c.dir, "keys"), []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	exit, _, errs := c.run("", "delete-history")
	if exit != exitFailed || strings.Contains(errs, "--all") || !strings.Contains(errs, "find-my status") {
		t.Errorf("exit %d, %q", exit, errs)
	}
}

func TestAKeeperThatCannotBeAsked(t *testing.T) {
	for _, tc := range []struct {
		name        string
		args        []string
		err         error
		cuts        int
		exit, calls int
	}{
		{"not there", []string{"status"}, door.ErrNotThere, 0, exitNoKeeper, 1},
		{"another program", []string{"status"}, door.ErrRefused, 0, exitNoKeeper, 1},
		{"too slow", []string{"status"}, context.DeadlineExceeded, 0, exitFailed, 1},
		{"a removal too slow", []string{"remove-login"}, context.DeadlineExceeded, 0, exitFailed, 1},
		{"cut once", []string{"status"}, nil, 1, exitDone, 2},
		{"turned away", []string{"status"}, nil, 2, exitNoKeeper, 2},
		{"a save is not repeated", []string{"save-login"}, nil, 1, exitFailed, 1},
		{"a removal is", []string{"remove-login"}, nil, 1, exitDone, 2},
		{"a deletion is not", []string{"delete-history", "--all"}, nil, 1, exitFailed, 1},
	} {
		c := newCommander(t)
		c.err, c.cuts = tc.err, tc.cuts
		exit, out, errs := c.run("sealed", tc.args...)
		if exit != tc.exit || c.calls != tc.calls || (exit != exitDone && (out != "" || errs == "")) {
			t.Errorf("%s: exit %d after %d calls, %q, %q", tc.name, exit, c.calls, out, errs)
		}
		want := "status"
		switch {
		case errors.Is(tc.err, context.DeadlineExceeded) && tc.args[0] == "remove-login":
			want = "may not have been removed: the keeper did not answer in time"
		case errors.Is(tc.err, context.DeadlineExceeded):
			want = "did not answer in time: see its log"
		}
		if exit == exitFailed && !strings.Contains(errs, want) {
			t.Errorf("%s: does not say %q: %q", tc.name, want, errs)
		}
	}
}

func TestOnlyRootsOwnRequirementIsBelieved(t *testing.T) {
	me := uint32(os.Getuid())
	dir := t.TempDir()
	path := filepath.Join(dir, "keeper.req")
	write := func(mode os.FileMode) {
		if err := os.WriteFile(path, []byte("identifier x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	write(0o644)
	if got, err := readRequirement(path, me); err != nil || got != "identifier x" {
		t.Fatalf("%q, %v", got, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	for name, got := range map[string]func() (string, error){
		"a link":          func() (string, error) { return readRequirement(link, me) },
		"another's":       func() (string, error) { return readRequirement(path, me+1) },
		"others write it": func() (string, error) { write(0o666); return readRequirement(path, me) },
		"others write its folder": func() (string, error) {
			write(0o644)
			if err := os.Chmod(dir, 0o777); err != nil {
				t.Fatal(err)
			}
			return readRequirement(path, me)
		},
	} {
		if text, err := got(); err == nil || text != "" {
			t.Errorf("%s: believed %q", name, text)
		}
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
}
