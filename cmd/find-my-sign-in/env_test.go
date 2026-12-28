package main

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/dialogs"
)

// keepEnvironment puts the whole environment back after a test that replaces it.
func keepEnvironment(t *testing.T) {
	t.Helper()
	saved := os.Environ()
	t.Cleanup(func() {
		os.Clearenv()
		for _, v := range saved {
			name, value, _ := strings.Cut(v, "=")
			_ = os.Setenv(name, value)
		}
	})
}

func TestTheAppTakesNothingFromTheEnvironmentItWasOpenedWith(t *testing.T) {
	keepEnvironment(t)
	mine, theirs := t.TempDir(), t.TempDir()
	for home, server := range map[string]string{mine: "server.example.com", theirs: "other.example.net"} {
		a := &app{support: filepath.Join(home, "Library", "Application Support", "icloud-mcp-find-my")}
		if err := a.keepKey(server, "key"); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", theirs)
	t.Setenv("TMPDIR", theirs)
	t.Setenv("PATH", theirs)
	t.Setenv("SSH_ASKPASS", theirs)
	t.Setenv("SSH_AUTH_SOCK", "/agent.sock")
	record := func() (*user.User, error) { return &user.User{HomeDir: mine, Username: "sam"}, nil }

	s := &screen{}
	start(bundle, 1, s, func() (*app, error) {
		a, err := buildApp(record)
		if err == nil {
			a.keeperPath = filepath.Join(mine, "no-keeper")
		}
		return a, err
	}, func() int { t.Error("went Terminal's way"); return 0 })

	if want := []string{"ask server.example.com"}; !slices.Equal(s.shown, want) {
		t.Errorf("shown %q, want %q", s.shown, want)
	}
	var names []string
	for _, v := range os.Environ() {
		name, value, _ := strings.Cut(v, "=")
		names = append(names, name)
		if strings.HasPrefix(value, theirs) {
			t.Error("kept", name)
		}
	}
	slices.Sort(names)
	if want := []string{"HOME", "LOGNAME", "PATH", "SSH_AUTH_SOCK", "TMPDIR", "USER"}; !slices.Equal(names, want) {
		t.Errorf("environment %q, want %q", names, want)
	}
}

func TestTheUserRecordDoesNotFollowHOME(t *testing.T) {
	theirs := t.TempDir()
	t.Setenv("HOME", theirs)
	u, err := userRecord()
	if err != nil || u.HomeDir == theirs || !filepath.IsAbs(u.HomeDir) {
		t.Errorf("got %+v, %v", u, err)
	}
}

func TestTheAppStopsWhereTheUserRecordCannotBeRead(t *testing.T) {
	keepEnvironment(t)
	t.Setenv("HOME", t.TempDir())
	s := &screen{}
	got := start(bundle, 1, s, func() (*app, error) {
		return buildApp(func() (*user.User, error) { return nil, errors.New("no record") })
	}, func() int { t.Error("went Terminal's way"); return 0 })
	if want := []string{say(dialogs.Failed)}; got != exitFailed || !slices.Equal(s.shown, want) {
		t.Errorf("exit %d, shown %q, want %q", got, s.shown, want)
	}
}
