package main

// The app: what runs when macOS starts Find My Sign-In. Its windows ask which
// server and what to do. It takes nothing from whoever opened it, and shows no
// word of the server's.

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"os/signal"
	"os/user"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/dialogs"
)

// connectingAfter is how long ssh is waited for before the app says so.
const connectingAfter = 3 * time.Second

// windows is what the app shows, so that the tests can answer for the person.
type windows interface {
	Which(ctx context.Context, names []string) (int, bool)
	Ask(ctx context.Context, server string) dialogs.Choice
	ConfirmRemove(ctx context.Context, server string) bool
	Waiting(ctx context.Context, server string) dialogs.Wait
	Say(ctx context.Context, m dialogs.Message)
}

// start takes one of the program's two ways in. Where macOS started the app,
// which anything that links to it can make it do, the windows come before any
// argument is looked at, and none ever is.
func start(program string, ppid int, w windows, build func() (*app, error), terminal func() int) int {
	if _, inApp := appOf(program); !inApp || ppid != 1 {
		return terminal()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	a, err := build()
	if err != nil {
		w.Say(ctx, dialogs.Failed)
		return exitFailed
	}
	a.openApp(ctx, w)
	return exitDone
}

// buildApp is the program as the app runs it, in an environment of its own.
func buildApp(record func() (*user.User, error)) (*app, error) {
	if err := ownEnvironment(record); err != nil {
		return nil, err
	}
	return newApp(io.Discard, io.Discard)
}

// target is a server the app can sign in to: an empty host is this Mac.
type target struct{ host, name string }

// targets is this Mac, where its keeper is one to trust, and then the kept
// servers, each under its name without the user unless two would look alike.
func (a *app) targets() ([]target, error) {
	keys, err := a.keys()
	if err != nil {
		return nil, err
	}
	short := func(host string) string { return host[strings.LastIndex(host, "@")+1:] }
	alike := map[string]int{}
	for host := range maps.Keys(keys) {
		alike[short(host)]++
	}
	var list []target
	for host := range maps.Keys(keys) {
		name := short(host)
		if alike[name] > 1 {
			name = host
		}
		list = append(list, target{host, name})
	}
	slices.SortFunc(list, func(x, y target) int { return cmp.Compare(x.name, y.name) })
	if a.thisMac() == nil {
		list = slices.Insert(list, 0, target{name: "this Mac"})
	}
	return list, nil
}

// openApp goes from the first question to the last window.
func (a *app) openApp(ctx context.Context, w windows) {
	a.stdout, a.stderr = io.Discard, io.Discard
	a.quiet = true
	list, err := a.targets()
	switch {
	case err != nil:
		w.Say(ctx, dialogs.Failed)
		return
	case len(list) == 0:
		w.Say(ctx, dialogs.NotSetUp)
		return
	}
	t := list[0]
	if len(list) > 1 {
		names := make([]string, len(list))
		for i, t := range list {
			names[i] = t.name
			if t.host == "" {
				names[i] = "This Mac"
			}
		}
		i, ok := w.Which(ctx, names)
		if !ok {
			return
		}
		t = list[i]
	}
	choice := w.Ask(ctx, t.name)
	switch {
	case choice == dialogs.SignIn:
	case choice == dialogs.Remove && w.ConfirmRemove(ctx, t.name):
	default:
		return
	}

	// Cancel on the waiting window, or nobody there, ends the rest as well.
	flow, stop := context.WithCancel(ctx)
	defer stop()
	waited, changing := dialogs.Ended, false
	a.around = func(ctx context.Context, verb string, run func(context.Context)) {
		done := make(chan struct{})
		go func() {
			defer close(done)
			run(ctx)
		}()
		select {
		case <-done:
			return
		case <-a.after(connectingAfter):
		}
		shown, hide := context.WithCancel(ctx)
		defer hide()
		answer := make(chan dialogs.Wait, 1)
		go func() { answer <- w.Waiting(shown, t.name) }()
		var how dialogs.Wait
		select {
		case <-done:
			hide()
			how = <-answer
		case how = <-answer:
		}
		if how != dialogs.Ended {
			waited, changing = how, verb != "status"
			stop()
		}
		<-done
	}

	m := dialogs.Removed
	if choice == dialogs.SignIn {
		s, signErr := a.signInTo(flow, command{host: t.host})
		m, err = dialogs.SignedIn, signErr
		if s.Page {
			m = dialogs.SignedInPage
		}
	} else {
		err = a.removeLogin(flow, t.host)
	}
	switch {
	case waited == dialogs.GaveUp:
		m = dialogs.NoServer
	case waited == dialogs.Cancelled && changing:
		m = dialogs.MayBeDone // the server may have done it before ssh was ended
	case waited == dialogs.Cancelled, errors.Is(err, errStopped), errors.Is(err, errClosed):
		return // the person ended it
	case err != nil:
		m = windowFor(err)
	}
	w.Say(ctx, m)
}

// windowFor is the window that says why it did not work.
func windowFor(err error) dialogs.Message {
	switch {
	case errors.Is(err, errUnreachable):
		return dialogs.NoServer
	case errors.Is(err, errSSHAsks):
		return dialogs.SSHAsks
	case errors.Is(err, errTimeout):
		return dialogs.TooSlow
	case errors.Is(err, errOtherKey):
		return dialogs.OtherKey
	case errors.Is(err, errNoChrome):
		return dialogs.NoChrome
	case errors.Is(err, errFindMyOff):
		return dialogs.FindMyOff
	case errors.Is(err, errNotInstalled):
		return dialogs.NoKeeper
	}
	return dialogs.Failed
}
