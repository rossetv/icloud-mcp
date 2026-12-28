// Command find-my-sign-in signs in to Apple's Find My in a temporary Chrome
// window and hands the login to the keeper.
//
//	find-my-sign-in [HOST] [--key KEY]     signs in; without HOST, for this Mac
//	find-my-sign-in [HOST] --status        how the keeper is doing
//	find-my-sign-in [HOST] --remove-login  removes the login
//	find-my-sign-in HOST --key KEY --set-up
//	                                       from inside the app: puts it in
//	                                       Applications and keeps the server
//	find-my-sign-in version                prints the version
//
// Started by macOS from inside the app, it asks in windows instead.
//
// The login is sealed to the keeper's public key before it leaves this program,
// and goes to it on standard input, never as an argument or a file.
package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/chrome"
	"github.com/rossetv/icloud-mcp/internal/dialogs"
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = "usage: find-my-sign-in [HOST] [--key KEY | --status | --remove-login | --key KEY --set-up], or find-my-sign-in version"

const (
	exitDone   = 0
	exitFailed = 1
	exitUsage  = 2
)

const (
	startPage = "https://www.icloud.com/find"
	signOut   = "To end this login at Apple: www.icloud.com, your picture, iCloud Settings, Sign Out Of All Browsers (that signs out every browser)."
)

// hostRe keeps a HOST from being taken by ssh for an option or a command. A
// colon may come first, as in an IPv6 address.
var hostRe = regexp.MustCompile(`^([A-Za-z0-9_:][A-Za-z0-9_.:-]*@)?[A-Za-z0-9_:][A-Za-z0-9_.:-]*$`)

// isKey says whether key has the form of a keeper's public key.
func isKey(key string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(key)
	return err == nil && len(key) == 43 && len(b) == 32
}

// properName is the rule for a server's name, typed or kept.
func properName(host string) bool { return len(host) <= 255 && hostRe.MatchString(host) }

// command is what the arguments ask for; an empty name signs in.
type command struct {
	name string // "", "status", "remove-login", "set-up" or "version"
	host string // empty for this Mac
	key  string // the keeper's public key, only when signing in or setting up
}

func parseArgs(args []string) (command, error) {
	if len(args) == 1 && args[0] == "version" {
		return command{name: "version"}, nil
	}
	var c command
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "--status" || a == "--remove-login" || a == "--set-up") && c.name == "":
			c.name = strings.TrimPrefix(a, "--")
		case a == "--key" && c.key == "" && i+1 < len(args) && args[i+1] != "":
			i++
			c.key = args[i]
		case c.host == "" && properName(a):
			c.host = a
		default:
			return command{}, errors.New("unknown or repeated argument")
		}
	}
	switch {
	case c.name == "set-up" && (c.host == "" || c.key == ""):
		return command{}, errors.New("--set-up needs the server's name and --key")
	case c.key != "" && c.name != "" && c.name != "set-up":
		return command{}, fmt.Errorf("--key is only for signing in or setting up, not with --%s", c.name)
	}
	return c, nil
}

// app is what the program touches, so that the tests can stand in for it.
type app struct {
	stdout, stderr io.Writer

	sshPath, keeperPath string
	support             string // the folder of the kept keys
	chromeBinary        string
	open                func(onEvent func(string, json.RawMessage)) (*chrome.Chrome, error)
	startPage           string
	limit, pause        time.Duration // of the sign-in, and between two tries of the hand-over
	takeLogin           func(context.Context) (login.Login, error)
	after               func(time.Duration) <-chan time.Time // the app's clock

	quiet  bool     // ssh may ask nothing and says nothing
	sshEnv []string // nil for this program's own
	// around, where set, stands around the ssh command for verb: it has to call
	// run, once, and may end it through the context.
	around func(ctx context.Context, verb string, run func(context.Context))

	keeperOwner uint32 // of this Mac's keeper and of its folders, up to keeperTop
	keeperTop   string

	// What --set-up touches.
	program             string // this program's own path
	sharedApps, ownApps string // the two Applications folders
	uid                 int
	appSSH              string                   // the ssh the app runs
	appEnv              func() ([]string, error) // and the environment it runs it in
	tty                 func() (io.ReadWriteCloser, error)
	ditto               func(ctx context.Context, from, to string) error
	launch              func(ctx context.Context, path string) error
}

func newApp(stdout, stderr io.Writer) (*app, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return nil, errors.New("there is no home folder to keep the key in")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, errors.New("there is no home folder")
	}
	program, err := self()
	if err != nil {
		return nil, errors.New("this program cannot find itself")
	}
	a := &app{
		stdout: stdout, stderr: stderr,
		sshPath: findSSH(sshElsewhere), keeperPath: keeperPath, keeperTop: "/",
		appSSH: installedSSH(sshElsewhere), appEnv: appsEnvironment,
		program: program, sharedApps: "/Applications", ownApps: filepath.Join(home, "Applications"),
		uid: os.Getuid(), tty: openTTY, ditto: ditto, launch: launch,
		support:      filepath.Join(config, "icloud-mcp-find-my"),
		chromeBinary: chrome.Binary,
		open: func(onEvent func(string, json.RawMessage)) (*chrome.Chrome, error) {
			return chrome.Start(chrome.AppleOnly(), nil, onEvent)
		},
		startPage: startPage,
		limit:     15 * time.Minute,
		pause:     3 * time.Second,
		after:     time.After,
	}
	a.takeLogin = a.signIn
	return a, nil
}

// self is this program's own path, with no link in it.
func self() (string, error) {
	program, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(program)
}

func (a *app) say(format string, args ...any) {
	_, _ = fmt.Fprintf(a.stdout, format+"\n", args...)
}

// run does the command. Ctrl-C ends what is under way, and Chrome and its
// profile still go.
func (a *app) run(c command) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	switch c.name {
	case "status":
		return a.status(ctx, c.host)
	case "remove-login":
		return a.removeLogin(ctx, c.host)
	case "set-up":
		return a.setUp(ctx, c.host, c.key)
	}
	_, err := a.signInTo(ctx, c)
	return err
}

func (a *app) status(ctx context.Context, host string) error {
	out, code, err := a.keeper(ctx, host, "status", nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return failure(host, code)
	}
	for line := range strings.Lines(string(out)) {
		if !strings.HasPrefix(line, findmy.StatusMark) {
			_, _ = io.WriteString(a.stdout, printable(line))
		}
	}
	return nil
}

func (a *app) removeLogin(ctx context.Context, host string) error {
	out, code, err := a.keeper(ctx, host, "remove-login", nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return failure(host, code)
	}
	_, _ = io.WriteString(a.stdout, printable(string(out)))
	a.say("%s", signOut)
	return nil
}

// signInTo does everything that can fail for want of the other end before the
// person signs in. It gives the status from before the sign-in.
func (a *app) signInTo(ctx context.Context, c command) (s findmy.Status, err error) {
	// A slip of the hand is not to read as a server that was broken into.
	if c.key != "" && !isKey(c.key) {
		return s, errors.New("that is not a Find My public key: a key is 43 letters, digits, - and _, such as the middle part of the setup code, between its two slashes")
	}
	if _, err := os.Stat(a.chromeBinary); err != nil {
		return s, errNoChrome
	}
	// The key is the one the person gave, or else the one kept: never the one
	// the other end names.
	key, given := c.key, c.key != ""
	if !given && c.host != "" {
		keys, err := a.keys()
		if err != nil {
			return s, err
		}
		if key = keys[c.host]; key == "" {
			return s, errors.New("no key is kept for this server: run the setup again from the guide with the code that the installer's --find-my step prints on the server's Mac")
		}
	}
	s, err = a.ask(ctx, c.host, key, given)
	if err != nil {
		return s, err
	}
	if c.host == "" {
		key = s.PublicKey // this Mac's own keeper, or the same as the one given
	}
	// Removed only now that the key is known to be right, and before the sign-in:
	// the keeper takes only a login sealed after the removal.
	if s.Login == findmy.LoginUnreadable {
		a.say("The keeper cannot read the login it keeps, so it is removed before you sign in.")
		_, code, err := a.keeper(ctx, c.host, "remove-login", nil)
		if err != nil {
			return s, err
		}
		if code != 0 {
			return s, failure(c.host, code)
		}
	}
	// Ended while ssh was finishing: Chrome is not to open after that.
	if ctx.Err() != nil {
		return s, errStopped
	}
	l, err := a.takeLogin(ctx)
	if err != nil {
		return s, err
	}
	b, err := l.Trim().JSON()
	if err == nil {
		_, err = login.Parse(b) // what the keeper would refuse is not sent
	}
	if err != nil {
		return s, errors.New("the login from Apple's page is not one that Find My can use: run the command again and sign in once more")
	}
	sealed, err := seal.To(key, b, time.Now())
	if err != nil {
		return s, errors.New("that is not a Find My public key")
	}
	if err := a.send(ctx, c.host, sealed); err != nil {
		return s, err
	}
	a.say("%s", signOut)
	// Only a key that the person gave is written, and none for this Mac.
	if !given || c.host == "" {
		return s, nil
	}
	if a.keepKey(c.host, key) != nil {
		return s, fmt.Errorf("the login is saved, but the key could not be kept in %s: give --key again next time", a.keyFile())
	}
	return s, nil
}

// ask sees that the other end can take a login sealed to key, and gives its
// status. For this Mac without a key given, the keeper's own key is the one.
func (a *app) ask(ctx context.Context, host, key string, given bool) (s findmy.Status, err error) {
	if host == "" {
		if err := a.thisMac(); err != nil {
			return s, err
		}
	}
	out, code, err := a.keeper(ctx, host, "status", nil)
	if err != nil {
		return s, err
	}
	if code != 0 {
		return s, failure(host, code)
	}
	s, err = findmy.FindStatus(out)
	switch {
	case err != nil:
		return s, errors.New("the other end did not answer as a Find My keeper: it may be an older version, so update it")
	case s.Wire != findmy.Wire:
		return s, errors.New("the keeper there and this program are of different versions: update the older one")
	case !s.On:
		return s, errFindMyOff
	// No key: the keeper opened nothing. Another's key is told as such, further down.
	case s.PublicKey == "":
		return s, errors.New("the keeper there could not open its key or its folder, so nothing was looked at: run the installer's --find-my step again on the server's Mac, and if that does not help, read the keeper's log there with sudo cat /Library/Logs/icloud-mcp/find-my.log")
	case s.PublicKey == key || host == "" && !given:
		return s, nil
	case given:
		return s, saidAs{errOtherKey, "the server's key is not the one you gave: run the setup again from the guide with the code the installer prints, or, typing the key by hand, copy the code's middle part; if it still differs, treat the server as broken into"}
	}
	return s, errOtherKey
}

// send hands the sealed login over, the same bytes each time: the keeper answers
// a login it already has as saved.
func (a *app) send(ctx context.Context, host string, sealed []byte) error {
	a.say("Handing the login over, sealed so that only the keeper can read it.")
	for try := 1; ; try++ {
		out, code, err := a.keeper(ctx, host, "save-login", sealed)
		if err != nil {
			return err
		}
		switch {
		case code == 0:
			_, _ = io.WriteString(a.stdout, printable(string(out)))
			return nil
		case code == keeperNotTaken:
			return errors.New("that login was not taken: sign in again, and if it is refused again, check that the clocks of this computer and of the server's Mac are right")
		case code == keeperFindMyOff:
			return saidAs{errFindMyOff, "the login was not saved: Find My is off there"}
		case code != keeperFailed && (code != sshFailed || host == ""):
			return failure(host, code)
		case try == 3:
			err := errors.New("the login could not be handed over in three tries: look with --status, then sign in again")
			if code == sshFailed && host != "" {
				return saidAs{errUnreachable, err.Error()}
			}
			return err
		}
		a.say("That did not work; trying again.")
		select {
		case <-ctx.Done():
			return errStopped
		case <-time.After(a.pause):
		}
	}
}

func run(args []string, stdout, stderr io.Writer) int {
	cmd, err := parseArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n%s\n", err, usage)
		return exitUsage
	}
	if cmd.name == "version" {
		_, _ = fmt.Fprintln(stdout, version)
		return exitDone
	}
	a, err := newApp(stdout, stderr)
	if err == nil {
		err = a.run(cmd)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return exitFailed
	}
	return exitDone
}

func main() {
	program, _ := self() // where this fails, run says why
	os.Exit(start(program, os.Getppid(), dialogs.Windows{},
		func() (*app, error) { return buildApp(userRecord) },
		func() int { return run(os.Args[1:], os.Stdout, os.Stderr) }))
}
