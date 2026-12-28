package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/door"
)

const (
	// The most a sealed login may be on standard input.
	maxSealed = 64 << 10
	// A save asks Apple before it answers.
	askFor = 2 * time.Minute
	// Longer without an answer from Apple is said.
	longSilence = time.Hour
	// How the keeper is run by hand: the status is read on the sign-in computer too.
	keeperCommand = "sudo /Library/PrivilegedHelperTools/io.github.rossetv.icloud-mcp.find-my"
)

var (
	errCut        = errors.New("the keeper did not answer: look at the status")
	errSlow       = errors.New("the keeper did not answer in time: see its log with sudo cat /Library/Logs/icloud-mcp/find-my.log")
	errTurnedAway = errors.New("the keeper turned this program away, or did not answer")
	errImpostor   = errors.New("another program answers under the keeper's name")
)

// pageOn is replaced by the tests, which must not read this Mac's config.json.
var pageOn = func() bool { return findmy.PageOn(configPath) }

// caller asks the running keeper through the commands' door.
type caller struct {
	requirement func() (string, error)
	call        func(ctx context.Context, name, requirement string, request []byte) ([]byte, error)
}

func newCaller() caller {
	return caller{func() (string, error) { return readRequirement(reqPath, 0) }, door.Call}
}

// Call asks again once when the connection was cut, except for what changes
// something and is not safe to repeat blindly.
func (c caller) Call(ctx context.Context, r findmy.Request) (findmy.Answer, error) {
	requirement, err := c.requirement()
	if err != nil {
		return findmy.Answer{}, findmy.ErrNoKeeper
	}
	r.Wire = findmy.Wire
	request, err := findmy.EncodeRequest(r)
	if err != nil {
		return findmy.Answer{}, err
	}
	once := r.Ask == findmy.AskSaveLogin || r.Ask == findmy.AskDeleteHistory
	b, err := c.call(ctx, findmy.CommandDoor, requirement, request)
	if errors.Is(err, door.ErrCut) && !once {
		b, err = c.call(ctx, findmy.CommandDoor, requirement, request)
	}
	switch {
	case errors.Is(err, door.ErrNotThere):
		return findmy.Answer{}, findmy.ErrNoKeeper
	case errors.Is(err, door.ErrRefused):
		return findmy.Answer{}, errImpostor
	case errors.Is(err, door.ErrCut) && once:
		return findmy.Answer{}, errCut
	case errors.Is(err, door.ErrCut):
		return findmy.Answer{}, errTurnedAway
	case errors.Is(err, context.DeadlineExceeded):
		return findmy.Answer{}, errSlow
	case err != nil:
		return findmy.Answer{}, errors.New("the keeper could not be asked")
	}
	return findmy.DecodeAnswer(b)
}

// readRequirement reads the code requirement of the keeper: owner's file in
// owner's folder, no link, and neither writable by others.
func readRequirement(path string, owner uint32) (string, error) {
	trusted := func(fi fs.FileInfo) bool {
		st, ok := fi.Sys().(*syscall.Stat_t)
		return ok && st.Uid == owner && fi.Mode().Perm()&0o022 == 0
	}
	untrusted := errors.New("the keeper's requirement cannot be trusted")
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil || !trusted(dir) {
		return "", untrusted
	}
	f, err := os.OpenFile(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", untrusted
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !trusted(fi) {
		return "", untrusted
	}
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	text := strings.TrimSpace(string(b))
	if err != nil || text == "" {
		return "", untrusted
	}
	return text, nil
}

// ask runs a command other than serve and version.
func ask(ctx context.Context, cmd command, c findmy.Caller, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	fail := func(exit int, sentence string) int {
		// Whoever asked to remove the login has to know that it is still there.
		if cmd.name == "remove-login" {
			sentence = "the login was not removed: " + sentence
		}
		_, _ = fmt.Fprintln(stderr, sentence)
		return exit
	}

	r := findmy.Request{}
	switch cmd.name {
	case "status":
		r.Ask = findmy.AskStatus
	case "save-login":
		if f, ok := stdin.(*os.File); ok {
			if fi, err := f.Stat(); err != nil || fi.Mode()&fs.ModeCharDevice != 0 {
				return fail(exitUsage, "give the sealed login on standard input: find-my-sign-in does")
			}
		}
		sealed, err := io.ReadAll(io.LimitReader(stdin, maxSealed+1))
		if err != nil {
			return fail(exitFailed, "the sealed login could not be read")
		}
		if len(sealed) == 0 || len(sealed) > maxSealed {
			return fail(exitNotTaken, notTaken)
		}
		r.Ask, r.Sealed = findmy.AskSaveLogin, sealed
	case "remove-login":
		r.Ask = findmy.AskRemoveLogin
	case "delete-history":
		r.Ask, r.Device, r.All = findmy.AskDeleteHistory, cmd.device, cmd.all
		if cmd.device == "" && !cmd.all {
			r.Ask = findmy.AskRecorded
		}
	}

	a, err := c.Call(ctx, r)
	switch {
	case errors.Is(err, findmy.ErrNoKeeper):
		return fail(exitNoKeeper, "Find My's keeper is not set up or not running on this Mac: run the installer's --find-my step")
	case errors.Is(err, findmy.ErrMessage) && r.Ask == findmy.AskSaveLogin:
		return fail(exitNotTaken, notTaken)
	case errors.Is(err, errTurnedAway) && cmd.name == "remove-login":
		// Cut off twice: whether it was done cannot be told.
		_, _ = fmt.Fprintln(stderr, "the login may not have been removed: the keeper did not answer, so look at the status")
		return exitNoKeeper
	case errors.Is(err, errSlow) && cmd.name == "remove-login":
		_, _ = fmt.Fprintln(stderr, "the login may not have been removed: "+errSlow.Error())
		return exitFailed
	case errors.Is(err, errSlow):
		return fail(exitFailed, errSlow.Error())
	case errors.Is(err, errCut):
		return fail(exitFailed, errCut.Error())
	case errors.Is(err, findmy.ErrWire), a.Fault == findmy.FaultWire:
		return fail(exitFailed, "the keeper is of another version than this program")
	case errors.Is(err, errImpostor), errors.Is(err, errTurnedAway):
		return fail(exitNoKeeper, err.Error())
	case err != nil:
		return fail(exitFailed, "the keeper gave no answer that can be read: look at the status")
	case a.Fault == findmy.FaultNotAllowed:
		return fail(exitNoKeeper, "the keeper does not allow this: run it with sudo")
	}

	switch cmd.name {
	case "status":
		printStatus(stdout, a, pageOn(), time.Now())
		return exitDone
	case "save-login":
		switch a.Fault {
		case findmy.FaultNone:
			if a.Unchecked {
				_, _ = fmt.Fprintln(stdout, "The login is saved, but Find My could not be asked just now: look at the status in a few minutes.")
			} else {
				_, _ = fmt.Fprintln(stdout, "The login is saved, and Find My answered it.")
			}
			return exitDone
		case findmy.FaultOff:
			return fail(exitFindMyOff, "Find My is off: turn it on on the server's Mac first")
		case findmy.FaultBadLogin:
			return fail(exitNotTaken, notTaken)
		case findmy.FaultOldLogin:
			return fail(exitNotTaken, "this login was not taken as too old: check that the clocks of this Mac and of the computer you signed in on are right, then sign in again")
		case findmy.FaultRefused:
			return fail(exitNotTaken, "Apple refused this login, so it was not saved: sign in again")
		}
	case "remove-login":
		if a.Fault == findmy.FaultNone {
			_, _ = fmt.Fprintln(stdout, "The login is removed from this Mac.")
			return exitDone
		}
		return fail(exitFailed, "the keeper cannot read or write what it keeps")
	case "delete-history":
		switch a.Fault {
		case findmy.FaultNone:
			printDeleted(stdout, r, a)
			return exitDone
		case findmy.FaultNoDevice:
			return fail(exitFailed, "no such device is recorded: delete-history without one lists them")
		case findmy.FaultDamaged:
			// Also a key or folder that cannot be opened: only the status says whether the history was looked at.
			return fail(exitFailed, "the keeper could not do it: see what is wrong with "+keeperCommand+" status")
		case findmy.FaultOtherKey, findmy.FaultNewer:
			return fail(exitFailed, "the history cannot be read: delete-history --all removes it")
		}
	}
	if a.Fault == findmy.FaultNewer || a.Fault == findmy.FaultDamaged {
		return fail(exitFailed, "the keeper cannot read what it keeps: remove-login, then sign in again")
	}
	return fail(exitFailed, "the keeper could not do it: try again")
}

const notTaken = "this login was not taken: it cannot be read, so sign in again"

func stamp(t time.Time) string { return t.Local().Format("2006-01-02 15:04 -07:00") }

// printStatus says in lines for people how the keeper does, then in the marked
// line for programs. Neither holds a device or a place.
func printStatus(w io.Writer, a findmy.Answer, page bool, now time.Time) {
	s := findmy.Status{Wire: findmy.Wire, On: a.On, PublicKey: a.PublicKey, Login: findmy.LoginUnreadable, History: findmy.HistoryDamaged, Page: page}
	line := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	if a.On {
		line("Find My: on")
	} else {
		line("Find My: off, so nothing is asked of Apple")
	}
	// Without a key the keeper could not open what it keeps at all, so nothing is known of it.
	if a.PublicKey == "" {
		line("Login and history: could not be looked at, since the keeper cannot open its key or its folder: run the installer's --find-my step again on the server's Mac, and if that does not help, read the keeper's log there with sudo cat /Library/Logs/icloud-mcp/find-my.log")
		_, _ = io.WriteString(w, s.Line())
		return
	}

	h := a.Health
	switch a.Fault {
	case findmy.FaultNone:
		s.Login = findmy.LoginGood
		line("Login: signed in on %s", stamp(h.SignedIn))
	case findmy.FaultNotSignedIn:
		s.Login = findmy.LoginNone
		line("Login: none yet: sign in with Find My Sign-In")
	case findmy.FaultTrouble, findmy.FaultNoNetwork:
		s.Login = findmy.LoginTrouble
		line("Login: signed in on %s, but the last try to ask Apple failed", stamp(h.SignedIn))
	case findmy.FaultPaused:
		s.Login = findmy.LoginPaused
		line("Login: paused until %s, after too many renewals; it goes on by itself", stamp(a.Until))
	case findmy.FaultEnded:
		s.Login = findmy.LoginEnded
		line("Login: ended on %s: sign in again with Find My Sign-In", stamp(h.Ended))
	default:
		line("Login: cannot be read (damaged, or of another version): sign in again with Find My Sign-In")
	}
	if !h.LastGood.IsZero() {
		line("Apple last answered on %s", stamp(h.LastGood))
	}
	since := h.LastGood
	if h.SignedIn.After(since) {
		since = h.SignedIn
	}
	if a.On && (s.Login == findmy.LoginGood || s.Login == findmy.LoginTrouble) && now.Sub(since) > longSilence {
		line("Apple has not answered since %s", stamp(since))
	}

	switch a.History {
	case findmy.FaultNone:
		s.History = findmy.HistoryGood
	case findmy.FaultNoDevice:
		s.History = findmy.HistoryNone
	case findmy.FaultOtherKey:
		s.History = findmy.HistoryOtherKey
	case findmy.FaultNewer:
		s.History = findmy.HistoryNewer
	}
	switch s.History {
	case findmy.HistoryGood:
		line("History: can be read")
	case findmy.HistoryNone:
		line("History: none yet")
	case findmy.HistoryOtherKey:
		line("History: sealed with another key, so it cannot be read: on the server's Mac, %s delete-history --all removes it", keeperCommand)
	case findmy.HistoryNewer:
		line("History: written by a newer version, so this one cannot read it")
	default:
		line("History: damaged: on the server's Mac, %s delete-history --all removes it", keeperCommand)
	}
	_, _ = io.WriteString(w, s.Line())
}

func printDeleted(w io.Writer, r findmy.Request, a findmy.Answer) {
	switch {
	case r.All:
		_, _ = fmt.Fprintln(w, "All history is removed. While Find My is on, the next check starts a new record.")
	case r.Ask == findmy.AskDeleteHistory:
		_, _ = fmt.Fprintln(w, "That device's history is removed. While Find My is on, the next check starts a new record.")
	case len(a.Recorded) == 0:
		_, _ = fmt.Fprintln(w, "Nothing is recorded.")
	default:
		_, _ = fmt.Fprintln(w, "Recorded devices; nothing was deleted:")
		for _, d := range a.Recorded {
			owner := ""
			if d.Owner != "" {
				owner = ", " + d.Owner + "'s"
			}
			_, _ = fmt.Fprintf(w, "  %s  %s%s, since %s\n", d.ID, d.Name, owner, stamp(d.Since))
		}
		_, _ = fmt.Fprintln(w, "To delete one: delete-history DEVICE. To delete all: delete-history --all.")
	}
}
