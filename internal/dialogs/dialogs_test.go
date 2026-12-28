package dialogs

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// standIn is an osascript that writes down its arguments and answers as told by
// the files beside it: out, err, code and hang.
const standIn = `#!/bin/sh
d=${0%/*}
printf '%s\0' "$@" > "$d/args"
if [ -f "$d/err" ]; then /bin/cat "$d/err" >&2; fi
if [ -f "$d/out" ]; then /bin/cat "$d/out"; fi
if [ -f "$d/hang" ]; then echo $$ > "$d/pid"; exec /bin/sleep 60; fi
if [ -f "$d/code" ]; then exit "$(/bin/cat "$d/code")"; fi
`

func fake(t *testing.T, files map[string]string) (Windows, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "osascript")
	if err := os.WriteFile(path, []byte(standIn), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Windows{Osascript: path}, dir
}

// asked gives the script and the names the stand-in was started with.
func asked(t *testing.T, dir string) (script string, names []string) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSuffix(string(b), "\x00"), "\x00")
	if len(args) < 3 || args[0] != "-e" || args[2] != "--" {
		t.Fatalf("arguments %q, want -e script -- names", args)
	}
	return args[1], args[3:]
}

// compiles checks the whole script with macOS's compiler, which runs nothing.
func compiles(t *testing.T, script string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "window.scpt")
	if b, err := exec.Command("/usr/bin/osacompile", "-o", out, "-e", script).CombinedOutput(); err != nil {
		t.Errorf("%v: %s in %q", err, b, script)
	}
}

// words is the text that AppleScript itself makes of a script's, showing nothing.
func words(t *testing.T, script string, names ...string) string {
	t.Helper()
	head, _, ok := strings.Cut(script, "\treturn button returned of")
	if !ok {
		t.Fatalf("no dialog in %q", script)
	}
	args := append([]string{"-e", head + "\treturn t\nend run", "--"}, names...)
	out, err := exec.Command("/usr/bin/osascript", args...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(string(out), "\n")
}

func TestEveryWindowIsAsDesigned(t *testing.T) {
	t.Parallel()
	const server = "mcp.example.com"
	ok := func(seconds string) string {
		return `buttons {"OK"} default button "OK" giving up after ` + seconds
	}
	say := func(m Message) func(Windows) {
		return func(w Windows) { w.Say(context.Background(), m) }
	}
	for name, c := range map[string]struct {
		show    func(Windows)
		words   string
		options string
		names   []string
	}{
		"question": {
			func(w Windows) { w.Ask(context.Background(), server) },
			"Sign in to Find My on mcp.example.com?\n\nChrome opens on www.icloud.com. Type your Apple password only there.\n\nIf you didn't ask for this, press Cancel.",
			`buttons {"Cancel", "Remove login", "Sign in"} default button "Cancel" cancel button "Cancel" giving up after 120`,
			[]string{server},
		},
		"remove": {
			func(w Windows) { w.ConfirmRemove(context.Background(), server) },
			"Remove the Find My login from mcp.example.com?\n\nThe login is deleted, and recording stops until you sign in again.\n\nThe history stays.",
			`buttons {"Cancel", "Remove login"} default button "Cancel" cancel button "Cancel" with icon caution giving up after 120`,
			[]string{server},
		},
		"waiting": {
			func(w Windows) { w.Waiting(context.Background(), server) },
			"Connecting to mcp.example.com.\n\nIf your security key is blinking, touch it.",
			`buttons {"Cancel"} default button "Cancel" cancel button "Cancel" giving up after 60`,
			[]string{server},
		},
		"removed":   {say(Removed), "The login is removed. The history is kept.", ok("10"), nil},
		"signed in": {say(SignedIn), "Signed in.", ok("10"), nil},
		"signed in, with a page": {say(SignedInPage),
			"Signed in.\n\nThe page shows it within a minute, or when you reload it.", ok("10"), nil},
		"no server": {say(NoServer),
			"The server can't be reached.\n\nSee that it is on and that this Mac is on its network. Then try again.", ok("120"), nil},
		"ssh asks": {say(SSHAsks),
			"ssh needs an answer from you first.\n\nConnect to the server once with ssh in Terminal and answer what it asks. Then try again.", ok("120"), nil},
		"too slow": {say(TooSlow),
			"The sign-in was not finished in time.\n\nNothing was changed. Try again when you are ready.", ok("120"), nil},
		"other key": {say(OtherKey),
			"Stopped: this server's key is not the one you set up.\n\nYour login was not sent.\n\nIf you did not set the server up again yourself, someone may have broken into it. The project's docs/find-my.md says what to do.",
			`buttons {"OK"} default button "OK" with icon stop giving up after 600`, nil},
		"not set up": {say(NotSetUp),
			"This Mac is not set up yet.\n\nThe project's docs/find-my.md says how.", ok("120"), nil},
		"no chrome": {say(NoChrome),
			"Google Chrome is not on this Mac.\n\nInstall it in Applications. Then try again.", ok("120"), nil},
		"failed": {say(Failed),
			"It did not work.\n\nThe project's docs/find-my.md says what to do.", ok("120"), nil},
		"may be done": {say(MayBeDone),
			"Cancelled, but it may have gone through.\n\nLook at the page to see. Where the server has no page, look with --status; the project's docs/find-my.md says how.", ok("120"), nil},
		"find my off": {say(FindMyOff),
			"Find My is off on the server.\n\nTurn it on on the server's Mac; the project's docs/find-my.md says how. Then try again.", ok("120"), nil},
		"no keeper": {say(NoKeeper),
			"The Find My keeper does not answer.\n\nIt may be stopped or not set up. On the server's Mac, run the installer's --find-my step again.", ok("120"), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, dir := fake(t, nil)
			c.show(w)
			script, names := asked(t, dir)
			want := `display dialog t with title "Find My Sign-In" ` + c.options + ")\n"
			if !strings.Contains(script, want) {
				t.Errorf("script %q, want %q in it", script, want)
			}
			if !slices.Equal(names, c.names) {
				t.Errorf("names %q, want %q", names, c.names)
			}
			if runtime.GOOS == "darwin" {
				compiles(t, script)
				if got := words(t, script, names...); got != c.words {
					t.Errorf("words %q, want %q", got, c.words)
				}
			}
		})
	}
}

func TestANameIsAnArgumentAndNeverScript(t *testing.T) {
	t.Parallel()
	hostile := "a\"b\\c\nd\" & do shell script \"id"
	for name, show := range map[string]func(Windows){
		"question": func(w Windows) { w.Ask(context.Background(), hostile) },
		"remove":   func(w Windows) { w.ConfirmRemove(context.Background(), hostile) },
		"waiting":  func(w Windows) { w.Waiting(context.Background(), hostile) },
		"which":    func(w Windows) { w.Which(context.Background(), []string{hostile}) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, dir := fake(t, nil)
			show(w)
			script, names := asked(t, dir)
			if !slices.Equal(names, []string{hostile}) {
				t.Errorf("names %q, want the name whole", names)
			}
			if strings.Contains(script, "do shell script") {
				t.Errorf("the name is in the script: %q", script)
			}
		})
	}
}

func TestOnlyTheButtonThatGoesOnGoesOn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		files   map[string]string
		choice  Choice
		removes bool
	}{
		"sign in":                    {map[string]string{"out": "Sign in\n"}, SignIn, false},
		"remove":                     {map[string]string{"out": "Remove login\n"}, Remove, true},
		"a line on standard error":   {map[string]string{"out": "Sign in\n", "err": "harmless\n"}, SignIn, false},
		"cancel":                     {map[string]string{"err": "User canceled. (-128)\n", "code": "1"}, Cancel, false},
		"gave up":                    {map[string]string{"out": "\n"}, Cancel, false},
		"nothing":                    {nil, Cancel, false},
		"a button on standard error": {map[string]string{"err": "Sign in\nRemove login\n"}, Cancel, false},
		"a button and a failure":     {map[string]string{"out": "Sign in\n", "code": "1"}, Cancel, false},
		"a removal and a failure":    {map[string]string{"out": "Remove login\n", "code": "1"}, Cancel, false},
		"more than the name":         {map[string]string{"out": "Sign in, Remove login\n"}, Cancel, false},
		"another case":               {map[string]string{"out": "sign in\n"}, Cancel, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := fake(t, c.files)
			if got := w.Ask(context.Background(), "mcp.example.com"); got != c.choice {
				t.Errorf("Ask = %d, want %d", got, c.choice)
			}
			if got := w.ConfirmRemove(context.Background(), "mcp.example.com"); got != c.removes {
				t.Errorf("ConfirmRemove = %t, want %t", got, c.removes)
			}
		})
	}
	t.Run("no osascript", func(t *testing.T) {
		t.Parallel()
		w := Windows{Osascript: filepath.Join(t.TempDir(), "missing")}
		if w.Ask(context.Background(), "a") != Cancel || w.ConfirmRemove(context.Background(), "a") {
			t.Error("a window that did not start went on")
		}
	})
}

func TestWhichGivesOnlyAServerThatWasListed(t *testing.T) {
	t.Parallel()
	names := []string{"mcp.example.com", "home.example.com"}
	for name, c := range map[string]struct {
		files map[string]string
		i     int
		ok    bool
	}{
		"the second":           {map[string]string{"out": "home.example.com\n"}, 1, true},
		"cancel":               {map[string]string{"out": "\n"}, 0, false},
		"another name":         {map[string]string{"out": "evil.example.net\n"}, 0, false},
		"a part of a name":     {map[string]string{"out": "home.example\n"}, 0, false},
		"a name and a failure": {map[string]string{"out": "home.example.com\n", "code": "1"}, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, dir := fake(t, c.files)
			if i, ok := w.Which(context.Background(), names); i != c.i || ok != c.ok {
				t.Errorf("Which = %d, %t, want %d, %t", i, ok, c.i, c.ok)
			}
			script, got := asked(t, dir)
			if !slices.Equal(got, names) {
				t.Errorf("names %q, want %q", got, names)
			}
			if strings.Contains(script, "activate") {
				t.Error("activate keeps the list from appearing")
			}
			want := `with title "Find My Sign-In" with prompt "Which server?" OK button name "Choose" cancel button name "Cancel"` + "\n"
			if !strings.Contains(script, want) || strings.Contains(script, "default items") {
				t.Errorf("script %q, want %q and nothing chosen", script, want)
			}
			if runtime.GOOS == "darwin" {
				compiles(t, script)
			}
		})
	}
	t.Run("two equal names", func(t *testing.T) {
		t.Parallel()
		w, dir := fake(t, map[string]string{"out": "a\n"})
		if _, ok := w.Which(context.Background(), []string{"a", "b", "a"}); ok {
			t.Error("chose between equal names")
		}
		if _, err := os.Stat(filepath.Join(dir, "args")); err == nil {
			t.Error("a list was shown")
		}
	})
}

// shown waits until the stand-in hangs, and gives its process.
func shown(t *testing.T, dir string) int {
	t.Helper()
	for range 500 {
		b, _ := os.ReadFile(filepath.Join(dir, "pid"))
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			return pid
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the window never showed")
	return 0
}

func TestTheWaitingWindowSaysHowItEnded(t *testing.T) {
	t.Parallel()
	t.Run("the context ends it", func(t *testing.T) {
		t.Parallel()
		w, dir := fake(t, map[string]string{"hang": ""})
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		ended := make(chan Wait, 1)
		go func() { ended <- w.Waiting(ctx, "mcp.example.com") }()
		pid := shown(t, dir)
		cancel()
		if got := <-ended; got != Ended {
			t.Errorf("Waiting = %d, want Ended", got)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("the process is left: %v", err)
		}
	})
	for name, c := range map[string]struct {
		files map[string]string
		want  Wait
	}{
		"cancel":  {map[string]string{"err": "User canceled. (-128)\n", "code": "1"}, Cancelled},
		"gave up": {map[string]string{"out": "\n"}, GaveUp},
		"odd":     {map[string]string{"out": "Sign in\n"}, Cancelled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _ := fake(t, c.files)
			if got := w.Waiting(context.Background(), "mcp.example.com"); got != c.want {
				t.Errorf("Waiting = %d, want %d", got, c.want)
			}
		})
	}
}

func TestAWindowThatStaysIsEnded(t *testing.T) {
	t.Parallel()
	w, dir := fake(t, map[string]string{"hang": "", "out": "Sign in\n"})
	// Long enough for the stand-in to start on a busy machine.
	answer, err := w.run(context.Background(), 2*time.Second, "script")
	if answer != "" || err == nil {
		t.Errorf("run = %q, %v, want no answer and an error", answer, err)
	}
	if err := syscall.Kill(shown(t, dir), 0); err != syscall.ESRCH {
		t.Errorf("the process is left: %v", err)
	}
}

// TestShow puts the real windows on the screen, and only when asked to:
// ICLOUD_MCP_WINDOWS=1 shows each for 4 seconds, and a window's name shows that
// one for its real time.
func TestShow(t *testing.T) {
	which := os.Getenv("ICLOUD_MCP_WINDOWS")
	if which == "" {
		t.Skip("set ICLOUD_MCP_WINDOWS to see the windows")
	}
	const server = "mcp.example.com"
	servers := []string{server, "home.example.com"}
	var w Windows
	ctx := context.Background()
	windows := []string{"a", "b", "removed", "c", "d", "d-page", "e-server", "e-ssh", "e-slow", "f", "g", "h", "i", "j", "k", "l", "m"}
	said := map[string]Message{"removed": Removed, "d": SignedIn, "d-page": SignedInPage, "e-server": NoServer,
		"e-ssh": SSHAsks, "e-slow": TooSlow, "f": OtherKey, "h": NotSetUp, "i": NoChrome, "j": Failed, "k": MayBeDone, "l": FindMyOff, "m": NoKeeper}
	if which != "1" {
		start := time.Now()
		switch m, ok := said[which]; {
		case ok:
			w.Say(ctx, m)
		case which == "a":
			t.Logf("Ask = %d", w.Ask(ctx, server))
		case which == "b":
			t.Logf("ConfirmRemove = %t", w.ConfirmRemove(ctx, server))
		case which == "c":
			t.Logf("Waiting = %d", w.Waiting(ctx, server))
		case which == "g":
			i, chosen := w.Which(ctx, servers)
			t.Logf("Which = %d, %t", i, chosen)
		default:
			t.Fatalf("no window %q, there are %v", which, windows)
		}
		t.Logf("%s ended after %s", which, time.Since(start).Round(time.Second))
		return
	}
	for _, name := range windows {
		start := time.Now()
		short, cancel := context.WithTimeout(ctx, 4*time.Second)
		switch name {
		case "c": // ended as ssh ending would end it
			if got := w.Waiting(short, server); got != Ended {
				t.Errorf("c: Waiting = %d, want Ended", got)
			}
			t.Logf("c: process ended at %d", time.Now().UnixMilli())
		case "g": // the list has no time of its own
			if _, chosen := w.Which(short, servers); chosen {
				t.Error("g: a server was chosen")
			}
		default:
			d, args := messages[said[name]], []string(nil)
			switch name {
			case "a":
				d, args = question, []string{server}
			case "b":
				d, args = removal, []string{server}
			}
			d.seconds = 4
			got, err := w.run(ctx, d.limit(), d.script(), args...)
			if got != "" || err != nil {
				t.Errorf("%s: %q, %v, want the empty answer of a timeout", name, got, err)
			}
		}
		cancel()
		t.Logf("%s: shown for %s", name, time.Since(start).Round(100*time.Millisecond))
	}
}
