package main

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type terminal struct {
	io.Reader
	io.Writer
}

func (terminal) Close() error { return nil }

// laptop is a rig with an unpacked app and two Applications folders of its own.
type laptop struct {
	*rig
	launched  []string
	installed string // the program of the app in the shared folder
}

func newLaptop(t *testing.T) *laptop {
	t.Helper()
	l := &laptop{rig: newRig(t, server)}
	bundle := filepath.Join(l.dir, "unpacked", appName)
	write(t, filepath.Join(bundle, "Contents/MacOS/find-my-sign-in"), "new")
	l.program = filepath.Join(bundle, "Contents/MacOS/find-my-sign-in")
	l.sharedApps, l.ownApps = filepath.Join(l.dir, "Applications"), filepath.Join(l.dir, "home", "Applications")
	if err := os.Mkdir(l.sharedApps, 0o755); err != nil {
		t.Fatal(err)
	}
	l.installed = filepath.Join(l.sharedApps, appName, "Contents/MacOS/find-my-sign-in")
	l.uid = os.Getuid()
	l.appSSH = l.sshPath
	l.appEnv = func() ([]string, error) { return []string{"PATH=/usr/bin:/bin", "AS_APP=yes"}, nil }
	l.tty = func() (io.ReadWriteCloser, error) { return nil, errors.New("no terminal") }
	l.ditto = func(ctx context.Context, from, to string) error {
		return exec.CommandContext(ctx, "cp", "-R", from, to).Run()
	}
	l.launch = func(_ context.Context, path string) error {
		l.launched = append(l.launched, path)
		return nil
	}
	return l
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func contents(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func names(dir string) string {
	entries, _ := os.ReadDir(dir)
	var all []string
	for _, e := range entries {
		all = append(all, e.Name())
	}
	return strings.Join(all, ",")
}

func (l *laptop) setUpRun(key string) error {
	return l.run(command{name: "set-up", host: server, key: key})
}

func TestSetUpPutsTheAppInPlaceKeepsTheKeyAndOpensIt(t *testing.T) {
	t.Parallel()
	l := newLaptop(t)
	for _, old := range []string{"", "old"} {
		if old != "" {
			write(t, l.installed, old)
		}
		l.quiet, l.launched = true, nil
		l.file("args", "")
		if err := l.setUpRun(l.public); err != nil {
			t.Fatal(err)
		}
		if contents(l.installed) != "new" || names(l.sharedApps) != appName {
			t.Error("not the new app alone:", names(l.sharedApps), contents(l.installed))
		}
		if !strings.Contains(l.kept(), l.public) || len(l.launched) != 1 || l.launched[0] != filepath.Join(l.sharedApps, appName) {
			t.Error("kept", l.kept(), "opened", l.launched)
		}
		if args := l.read("args"); !strings.Contains(args, "BatchMode=yes") || !strings.HasSuffix(args, " status\n") || strings.Count(args, "\n") != 1 {
			t.Error("ssh was to be run once, asking nothing:", args)
		}
	}
	if l.signIns != 0 {
		t.Error("signed in")
	}
}

func TestSetUpGoesOnWhenTheServerDoesNotAnswer(t *testing.T) {
	t.Parallel()
	l := newLaptop(t)
	l.file("status.exit", "255")
	if err := l.setUpRun(l.public); err != nil || len(l.launched) != 1 || !strings.Contains(l.stdout.String(), errUnreachable.Error()) {
		t.Error(err, l.launched, l.stdout.String())
	}
}

func TestSetUpUsesThePersonsFolderWhereTheSharedOneCannotBeWritten(t *testing.T) {
	t.Parallel()
	l := newLaptop(t)
	chmod(t, l.sharedApps, 0o555)
	t.Cleanup(func() { chmod(t, l.sharedApps, 0o755) })
	if err := l.setUpRun(l.public); err != nil {
		t.Fatal(err)
	}
	if names(l.ownApps) != appName || len(l.launched) != 1 || l.launched[0] != filepath.Join(l.ownApps, appName) {
		t.Error(names(l.ownApps), l.launched)
	}
}

func TestSetUpThatStopsChangesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   func(*laptop) string
		spoil func(*laptop)
		want  string
	}{
		{"a bad key", func(*laptop) string { return "short" }, nil, "not a Find My public key"},
		{"a key with a line break", func(l *laptop) string { return l.public + "\n" }, nil, "not a Find My public key"},
		{"not from an app", nil, func(l *laptop) { l.program = filepath.Join(l.dir, "find-my-sign-in") }, "only from inside the app"},
		{"another user's app", nil, func(l *laptop) { l.uid++ }, "belongs to another user"},
		{"the copy fails", nil, func(l *laptop) {
			l.ditto = func(_ context.Context, _, to string) error {
				write(l.t, filepath.Join(to, "half"), "")
				return errors.New("disk full")
			}
		}, "nothing there was changed"},
		{"the swap fails", nil, func(l *laptop) {
			l.ditto = func(context.Context, string, string) error { return nil }
		}, "nothing there was changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			write(t, l.installed, "old")
			if err := l.keepKey(server, l.public); err != nil {
				t.Fatal(err)
			}
			key := l.public
			if tc.key != nil {
				key = tc.key(l)
			}
			if tc.spoil != nil {
				tc.spoil(l)
			}
			before := l.kept()
			err := l.setUpRun(key)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Error("got", err)
			}
			if contents(l.installed) != "old" || names(l.sharedApps) != appName || l.kept() != before || len(l.launched) != 0 || l.read("args") != "" {
				t.Error("changed:", names(l.sharedApps), contents(l.installed), l.kept(), l.launched, l.read("args"))
			}
		})
	}
}

func TestAnotherKeptKeyIsOnlyReplacedAfterATypedYes(t *testing.T) {
	old := strings.Repeat("A", 43)
	for _, tc := range []struct {
		name, typed string
		taken       bool
	}{
		{"Enter", "\n", false}, {"y", "y\n", false}, {"no", "no\n", false}, {"a yes never entered", "yes", false},
		{"no terminal", "", false}, {"yes", "yes\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			if err := l.keepKey(server, old); err != nil {
				t.Fatal(err)
			}
			var asked strings.Builder
			if tc.name != "no terminal" {
				l.tty = func() (io.ReadWriteCloser, error) { return terminal{strings.NewReader(tc.typed), &asked}, nil }
			}
			err := l.setUpRun(l.public)
			if !strings.Contains(l.stdout.String(), "broken into") {
				t.Error("no warning:", l.stdout.String())
			}
			// The server has not been asked yet: nothing may be said of what it showed.
			if strings.Contains(l.stdout.String(), "server showed") {
				t.Error("speaks for the server:", l.stdout.String())
			}
			if tc.taken {
				if err != nil || !strings.Contains(l.kept(), l.public) || len(l.launched) != 1 {
					t.Error(err, l.kept())
				}
				return
			}
			if !errors.Is(err, errOtherKey) || !strings.Contains(l.kept(), old) || names(l.sharedApps) != "" || len(l.launched) != 0 {
				t.Error("changed:", err, l.kept(), names(l.sharedApps), l.launched)
			}
		})
	}
}

func TestTheSameKeptKeyIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	l := newLaptop(t)
	if err := l.keepKey(server, l.public); err != nil {
		t.Fatal(err)
	}
	l.tty = func() (io.ReadWriteCloser, error) {
		t.Error("asked")
		return nil, errors.New("no terminal")
	}
	if err := l.setUpRun(l.public); err != nil {
		t.Error(err)
	}
}

func TestAServersOtherKeyIsAskedAboutUnderAnySpellingOfItsName(t *testing.T) {
	old := strings.Repeat("A", 43)
	for _, host := range []string{"sam@SERVER.example.com", "sam@server.example.com.", "server.example.com", "root@server.example.com"} {
		t.Run(host, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			if err := l.keepKey("sam@server.example.com", old); err != nil {
				t.Fatal(err)
			}
			before := l.kept()
			err := l.run(command{name: "set-up", host: host, key: l.public})
			if !errors.Is(err, errOtherKey) || l.kept() != before || !strings.Contains(l.stdout.String(), "sam@server.example.com") {
				t.Error("not asked:", err, l.kept(), l.stdout.String())
			}
		})
	}
}

func TestANewSpellingWithTheKeptKeyIsNotAskedAbout(t *testing.T) {
	t.Parallel()
	l := newLaptop(t)
	if err := l.keepKey("sam@server.example.com", l.public); err != nil {
		t.Fatal(err)
	}
	if err := l.run(command{name: "set-up", host: "SERVER.example.com.", key: l.public}); err != nil {
		t.Error(err)
	}
}

func TestAYesLeavesNoReplacedKeyUnderAnotherSpelling(t *testing.T) {
	old := strings.Repeat("A", 43)
	for _, typed := range []string{"yes\n", "no\n"} {
		t.Run(strings.TrimSpace(typed), func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			for name, key := range map[string]string{
				"sam@server.example.com": old, "SERVER.example.com.": old,
				"root@server.example.com": l.public, "other.example.net": old,
			} {
				if err := l.keepKey(name, key); err != nil {
					t.Fatal(err)
				}
			}
			want, err := l.keys()
			if err != nil {
				t.Fatal(err)
			}
			if typed == "yes\n" {
				delete(want, "sam@server.example.com")
				delete(want, "SERVER.example.com.")
				delete(want, "root@server.example.com")
				want[server] = l.public
			}
			l.tty = func() (io.ReadWriteCloser, error) { return terminal{strings.NewReader(typed), io.Discard}, nil }
			err = l.setUpRun(l.public)
			if (err == nil) != (typed == "yes\n") {
				t.Error(err)
			}
			if got, err := l.keys(); err != nil || !maps.Equal(got, want) {
				t.Error("kept", got, err)
			}
		})
	}
}

func TestSetUpSaysWhereTheAppWillNotGetInWithoutAQuestion(t *testing.T) {
	for _, tc := range []struct {
		name, asks string // "" never, "once" as for a host not met before, "always"
		ssh        int
		warned     bool
	}{
		{"a key that works", "", 1, false},
		{"a host not met before", "once", 3, false},
		{"a password", "always", 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			if tc.asks != "" {
				l.file("asks", tc.asks)
			}
			if err := l.setUpRun(l.public); err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(l.read("args"), "\n"); got != tc.ssh {
				t.Errorf("ssh ran %d times, want %d: %s", got, tc.ssh, l.read("args"))
			}
			if got := strings.Contains(l.stdout.String(), "without a question"); got != tc.warned {
				t.Error("warned:", got, l.stdout.String())
			}
			// Asked as the app asks, and in its environment; only the question in between is Terminal's.
			want := map[int]string{1: "yes\n", 3: "yes\nno\nyes\n"}[tc.ssh]
			if l.read("env") != want {
				t.Errorf("environments %q, want %q", l.read("env"), want)
			}
			if !strings.Contains(l.kept(), l.public) || len(l.launched) != 1 {
				t.Error("kept", l.kept(), "opened", l.launched)
			}
		})
	}
}

func TestSetUpUnderANewNameTakesThePlaceOfTheNamesWithThatKey(t *testing.T) {
	t.Parallel()
	l := newLaptop(t)
	other := strings.Repeat("A", 43)
	for name, key := range map[string]string{"sam@server.local": l.public, "other.example.net": other} {
		if err := l.keepKey(name, key); err != nil {
			t.Fatal(err)
		}
	}
	if err := l.setUpRun(l.public); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{server: l.public, "other.example.net": other}
	if got, err := l.keys(); err != nil || !maps.Equal(got, want) {
		t.Error("kept", got, err)
	}
	if !strings.Contains(l.stdout.String(), "replaces sam@server.local") {
		t.Error("not said:", l.stdout.String())
	}
}

func TestAServerWithANewNameAndKeyIsOnlyAddedAfterATypedYes(t *testing.T) {
	kept := strings.Repeat("A", 43)
	for _, tc := range []struct {
		name, typed string
		taken       bool
	}{
		{"Enter", "\n", false}, {"y", "y\n", false}, {"no terminal", "", false}, {"yes", "yes\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			if err := l.keepKey("sam@other.example.net", kept); err != nil {
				t.Fatal(err)
			}
			before := l.kept()
			if tc.name != "no terminal" {
				l.tty = func() (io.ReadWriteCloser, error) { return terminal{strings.NewReader(tc.typed), io.Discard}, nil }
			}
			err := l.setUpRun(l.public)
			if said := l.stdout.String(); !strings.Contains(said, server) || !strings.Contains(said, "sam@other.example.net") {
				t.Error("names not both said:", said)
			}
			if tc.taken {
				want := map[string]string{"sam@other.example.net": kept, server: l.public}
				if got, kerr := l.keys(); err != nil || kerr != nil || !maps.Equal(got, want) || len(l.launched) != 1 {
					t.Error(err, got, l.launched)
				}
				return
			}
			if !errors.Is(err, errOtherKey) || l.kept() != before || names(l.sharedApps) != "" || len(l.launched) != 0 || l.read("args") != "" {
				t.Error("changed:", err, l.kept(), names(l.sharedApps), l.launched)
			}
		})
	}
}

func TestAKnownNameOrKeyOrAFirstSetUpAddsNothingToAskAbout(t *testing.T) {
	for _, tc := range []struct {
		name, keptName string // nothing kept where empty
		sameKey        bool
	}{
		{"the first set-up", "", false},
		{"a known name", "sam@" + server, true},
		{"a known key", "sam@other.example.net", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			if tc.keptName != "" {
				if err := l.keepKey(tc.keptName, l.public); err != nil {
					t.Fatal(err)
				}
			}
			l.tty = func() (io.ReadWriteCloser, error) {
				t.Error("asked")
				return nil, errors.New("no terminal")
			}
			if err := l.setUpRun(l.public); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestSetUpPointsOutAnOlderCopyInThePersonsFolderAndLeavesIt(t *testing.T) {
	for name, tc := range map[string]struct {
		setUp func(*laptop)
		told  bool
	}{
		"none": {func(*laptop) {}, false},
		"an older copy": {func(l *laptop) {
			write(t, filepath.Join(l.ownApps, appName, "Contents/MacOS/find-my-sign-in"), "old")
		}, true},
		"one folder linked to the other": {func(l *laptop) {
			if err := os.MkdirAll(filepath.Dir(l.ownApps), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(l.sharedApps, l.ownApps); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := newLaptop(t)
			tc.setUp(l)
			before := names(l.ownApps)
			if err := l.setUpRun(l.public); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(l.stdout.String(), "Trash"); got != tc.told {
				t.Error("told:", l.stdout.String())
			}
			if name != "one folder linked to the other" && names(l.ownApps) != before {
				t.Error("changed the person's folder:", names(l.ownApps))
			}
		})
	}
}
