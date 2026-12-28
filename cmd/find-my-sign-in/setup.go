package main

// --set-up: what a laptop's setup runs from the unpacked app. It puts the app in
// Applications and keeps the server and its key.

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
)

const appName = "Find My Sign-In.app"

// appOf gives the .app that program is the program of.
func appOf(program string) (string, bool) {
	bundle, ok := strings.CutSuffix(program, "/Contents/MacOS/find-my-sign-in")
	return bundle, ok && strings.HasSuffix(bundle, ".app")
}

func openTTY() (io.ReadWriteCloser, error) { return os.OpenFile("/dev/tty", os.O_RDWR, 0) }

func ditto(ctx context.Context, from, to string) error {
	return exec.CommandContext(ctx, "/usr/bin/ditto", from, to).Run()
}

func launch(ctx context.Context, path string) error {
	return exec.CommandContext(ctx, "/usr/bin/open", path).Run()
}

func (a *app) setUp(ctx context.Context, host, key string) error {
	// Everything that can refuse comes before anything is changed.
	if _, err := seal.To(key, nil, time.Time{}); err != nil || len(key) != 43 {
		return errors.New("that is not a Find My public key: run the setup again from the guide with the code the installer prints; typed by hand, the key is the code's middle part")
	}
	bundle, ok := appOf(a.program)
	if !ok {
		return fmt.Errorf("--set-up runs only from inside the app: run %s/Contents/MacOS/find-my-sign-in", appName)
	}
	switch fi, err := os.Lstat(filepath.Join(a.sharedApps, appName)); {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return fmt.Errorf("cannot look at the app in %s", a.sharedApps)
	default:
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != a.uid {
			return fmt.Errorf("the app in %s belongs to another user: this Mac's own installer looks after it, so nothing was changed", a.sharedApps)
		}
	}
	keys, err := a.keys()
	if err != nil {
		return err
	}
	var replaced []string // names under which the server keeps a key the person gave up
	if other := otherKeyFor(keys, host, key); other != "" {
		if err := a.confirmNewKey(ctx, other); err != nil {
			return err
		}
		for name, kept := range keys {
			if sameServer(name, host) && kept != key {
				replaced = append(replaced, name)
			}
		}
	} else if added(keys, host, key) {
		if err := a.confirmNewServer(ctx, host, slices.Sorted(maps.Keys(keys))); err != nil {
			return err
		}
	}
	// A key is one server's, so its other names are this server's too.
	var renamed []string
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		if name != host && keys[name] == key {
			renamed = append(renamed, name)
		}
	}
	path, err := a.install(ctx, bundle)
	if err != nil {
		return err
	}
	a.say("The app is in %s.", filepath.Dir(path))
	if older := filepath.Join(a.ownApps, appName); otherFile(older, path) {
		a.say("An older copy of the app is at %s: move it to the Trash, so that only the new one opens.", older)
	}
	if a.keepKey(host, key, slices.Concat(replaced, renamed)...) != nil {
		return fmt.Errorf("the app is installed, but the key could not be kept in %s: run the setup again", a.keyFile())
	}
	if len(renamed) > 0 {
		a.say("%s replaces %s, which has the same key.", host, strings.Join(renamed, ", "))
	}
	switch err := a.tryServer(ctx, host, key); {
	case errors.Is(err, errStopped):
		return err
	case errors.Is(err, errSSHAsks):
		a.say("The server answered, but only after ssh asked you something, which the app cannot answer. The app needs an ssh key that gets in without a question: see \"An ssh key for the app\" in the guide, then run the setup again.")
	case err != nil:
		a.say("The server could not be used yet: %v.", err)
	default:
		a.say("The server answered, with the key you set up.")
	}
	if a.launch(ctx, path) != nil {
		return fmt.Errorf("the app could not be opened: open %s yourself", path)
	}
	return nil
}

// tryServer asks the server as the app will: with no question, by the app's ssh
// and in its environment. Only where that gets no further for want of an answer
// is ssh left free to ask, such as about a host's key met for the first time,
// and then it is tried as the app once more: errSSHAsks says that still failed.
func (a *app) tryServer(ctx context.Context, host, key string) error {
	asApp := *a
	asApp.quiet, asApp.sshPath = true, a.appSSH
	var err error
	if asApp.sshEnv, err = a.appEnv(); err != nil {
		return err
	}
	if _, err = asApp.ask(ctx, host, key, true); !errors.Is(err, errSSHAsks) {
		return err
	}
	a.quiet = false
	if _, err = a.ask(ctx, host, key, true); err != nil {
		return err
	}
	_, err = asApp.ask(ctx, host, key, true)
	return err
}

// otherKeyFor gives the name under which another key is kept for the server that
// host names, or nothing. A login sealed to a wrong key cannot be taken back, so
// the user, letter case and a final dot make no other server here.
func otherKeyFor(keys map[string]string, host, key string) string {
	if keys[host] == key {
		return ""
	}
	if keys[host] != "" {
		return host
	}
	for _, name := range slices.Sorted(maps.Keys(keys)) {
		if sameServer(name, host) && keys[name] != key {
			return name
		}
	}
	return ""
}

// sameServer says whether two kept names are one server's, whatever the user,
// the letter case and a final dot.
func sameServer(x, y string) bool {
	server := func(name string) string {
		return strings.TrimSuffix(name[strings.LastIndex(name, "@")+1:], ".")
	}
	return strings.EqualFold(server(x), server(y))
}

// added says whether neither the server's name nor its key is known, though
// other servers are kept.
func added(keys map[string]string, host, key string) bool {
	for name, kept := range keys {
		if kept == key || sameServer(name, host) {
			return false
		}
	}
	return len(keys) > 0
}

// confirmNewKey and confirmNewServer ask about what a code from a broken-into
// server could bring: a login sent to a false one cannot be taken back.
func (a *app) confirmNewKey(ctx context.Context, kept string) error {
	a.say("The key you gave is not the one kept for this server, as %s. If you did not set the server up again yourself, someone may have broken into it.", kept)
	return a.typedYes(ctx, "Type yes to take the new key, or press Enter to keep the old one: ",
		"the key kept for this server stays, and nothing was changed")
}

func (a *app) confirmNewServer(ctx context.Context, host string, kept []string) error {
	a.say("This adds a new server, %s, beside what is kept already: %s. If you only wanted to renew the app, press Return and look at your server: someone may have broken into it.", host, strings.Join(kept, ", "))
	return a.typedYes(ctx, "Type yes to add the new server, or press Enter to keep things as they are: ",
		"the new server was not added, and nothing was changed")
}

// typedYes asks on the terminal, and only a typed yes goes on.
func (a *app) typedYes(ctx context.Context, question, no string) error {
	refused := saidAs{errOtherKey, no}
	tty, err := a.tty()
	if err != nil {
		return refused
	}
	defer func() { _ = tty.Close() }()
	if _, err := io.WriteString(tty, question); err != nil {
		return refused
	}
	// Read aside, so that Ctrl-C still ends the program.
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(tty).ReadString('\n')
		answer <- line
	}()
	select {
	case <-ctx.Done():
		return errStopped
	case line := <-answer:
		if line != "yes\n" {
			return refused
		}
		return nil
	}
}

// otherFile says whether something is at x that is not what is at y, so that a
// linked folder never has the person throw the new app away.
func otherFile(x, y string) bool {
	xi, xerr := os.Stat(x)
	yi, yerr := os.Stat(y)
	return xerr == nil && yerr == nil && !os.SameFile(xi, yi)
}

// install copies the app beside its place and swaps it in, so that the old one
// goes only once the new one is there.
func (a *app) install(ctx context.Context, bundle string) (path string, err error) {
	var dir, staging string
	for _, dir = range []string{a.sharedApps, a.ownApps} {
		if dir == a.ownApps {
			_ = os.MkdirAll(dir, 0o755) // MkdirTemp says if it is not there
		}
		if staging, err = os.MkdirTemp(dir, ".find-my-sign-in-*"); err == nil {
			break
		}
	}
	if err != nil {
		return "", fmt.Errorf("the app can be put neither in %s nor in %s", a.sharedApps, a.ownApps)
	}
	keep := false
	defer func() {
		if !keep {
			_ = os.RemoveAll(staging)
		}
	}()
	path = filepath.Join(dir, appName)
	fresh, old := filepath.Join(staging, appName), filepath.Join(staging, "old.app")
	failed := fmt.Errorf("the app could not be put in %s: nothing there was changed", dir)
	if a.ditto(ctx, bundle, fresh) != nil {
		return "", failed
	}
	had := os.Rename(path, old)
	if had != nil && !errors.Is(had, fs.ErrNotExist) {
		return "", failed
	}
	if os.Rename(fresh, path) != nil {
		if had == nil && os.Rename(old, path) != nil {
			keep = true
			return "", fmt.Errorf("the app could not be put in %s: the old one is now at %s", dir, old)
		}
		return "", failed
	}
	return path, nil
}
