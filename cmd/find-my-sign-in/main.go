// Command find-my-sign-in signs in to Apple's Find My in a temporary Chrome
// window and hands the login to the keeper.
//
//	find-my-sign-in [HOST] [--key KEY]     signs in; without HOST, for this Mac
//	find-my-sign-in [HOST] --status        how the keeper is doing
//	find-my-sign-in [HOST] --remove-login  removes the login
//	find-my-sign-in version                prints the version
//
// The login is sealed to the keeper's public key before it leaves this program,
// and goes to it on standard input, never as an argument or a file.
package main

import (
	"context"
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
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = "usage: find-my-sign-in [HOST] [--key KEY | --status | --remove-login], or find-my-sign-in version"

const (
	exitDone   = 0
	exitFailed = 1
	exitUsage  = 2
)

const (
	startPage = "https://www.icloud.com/find"
	signOut   = "To end this login at Apple: www.icloud.com, your picture, iCloud Settings, Sign Out Of All Browsers (that signs out every browser)."
)

// hostRe keeps a HOST from being taken by ssh for an option or a command.
var hostRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._@:-]*$`)

// command is what the arguments ask for; an empty name signs in.
type command struct {
	name string // "", "status", "remove-login" or "version"
	host string // empty for this Mac
	key  string // the keeper's public key, only when signing in
}

func parseArgs(args []string) (command, error) {
	if len(args) == 1 && args[0] == "version" {
		return command{name: "version"}, nil
	}
	var c command
	for i := 0; i < len(args); i++ {
		switch a := args[i]; {
		case (a == "--status" || a == "--remove-login") && c.name == "":
			c.name = strings.TrimPrefix(a, "--")
		case a == "--key" && c.key == "" && i+1 < len(args) && args[i+1] != "":
			i++
			c.key = args[i]
		case c.host == "" && hostRe.MatchString(a):
			c.host = a
		default:
			return command{}, errors.New("unknown or repeated argument")
		}
	}
	if c.key != "" && c.name != "" {
		return command{}, fmt.Errorf("--key is only for signing in, not with --%s", c.name)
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
}

func newApp(stdout, stderr io.Writer) (*app, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return nil, errors.New("there is no home folder to keep the key in")
	}
	a := &app{
		stdout: stdout, stderr: stderr,
		sshPath: findSSH(), keeperPath: keeperPath,
		support:      filepath.Join(config, "icloud-mcp-find-my"),
		chromeBinary: chrome.Binary,
		open: func(onEvent func(string, json.RawMessage)) (*chrome.Chrome, error) {
			return chrome.Start(chrome.AppleOnly(), nil, onEvent)
		},
		startPage: startPage,
		limit:     15 * time.Minute,
		pause:     3 * time.Second,
	}
	a.takeLogin = a.signIn
	return a, nil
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
	}
	return a.signInTo(ctx, c)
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
// person signs in.
func (a *app) signInTo(ctx context.Context, c command) error {
	if _, err := os.Stat(a.chromeBinary); err != nil {
		return errors.New("sign-in needs Google Chrome: install it in /Applications")
	}
	// The key is the one the person gave, or else the one kept: never the one
	// the other end names.
	key, given := c.key, c.key != ""
	if !given {
		keys, err := a.keys()
		if err != nil {
			return err
		}
		if key = keys[c.host]; key == "" {
			return errors.New("no key is kept for this server: run the command with --key that the installer's --find-my step printed on the server's Mac")
		}
	}
	if err := a.ask(ctx, c.host, key, given); err != nil {
		return err
	}
	l, err := a.takeLogin(ctx)
	if err != nil {
		return err
	}
	b, err := l.Trim().JSON()
	if err == nil {
		_, err = login.Parse(b) // what the keeper would refuse is not sent
	}
	if err != nil {
		return errors.New("the login from Apple's page is not one that Find My can use: run the command again and sign in once more")
	}
	sealed, err := seal.To(key, b, time.Now())
	if err != nil {
		return errors.New("that is not a Find My public key")
	}
	if err := a.send(ctx, c.host, sealed); err != nil {
		return err
	}
	a.say("%s", signOut)
	return a.keepKey(c.host, key)
}

// ask sees that the other end can take a login sealed to key.
func (a *app) ask(ctx context.Context, host, key string, given bool) error {
	out, code, err := a.keeper(ctx, host, "status", nil)
	if err != nil {
		return err
	}
	if code != 0 {
		return failure(host, code)
	}
	s, err := findmy.FindStatus(out)
	switch {
	case err != nil:
		return errors.New("the other end did not answer as a Find My keeper: it may be an older version, so update it")
	case s.Wire != findmy.Wire:
		return errors.New("the keeper there and this program are of different versions: update the older one")
	case !s.On:
		return errors.New("the server's Find My is off: set find_my.on in config.json there and run the installer's --find-my step")
	// No key: the keeper opened nothing. Another's key is told as such, further down.
	case s.PublicKey == "":
		return errors.New("the keeper there could not open its key or its folder, so nothing was looked at: run the installer's --find-my step again on the server's Mac, and if that does not help, read the keeper's log there with sudo cat /Library/Logs/icloud-mcp/find-my.log")
	case s.Login == findmy.LoginUnreadable && s.PublicKey == key:
		where := ""
		if host != "" {
			where = host + " "
		}
		return fmt.Errorf("the keeper cannot read the login it keeps (damaged, or of another version): remove the login first, with find-my-sign-in %s--remove-login, then sign in", where)
	case s.PublicKey == key:
		return nil
	case given:
		return errors.New("the server's key is not the one you gave: copy the whole command that the installer printed, and if it still differs, treat the server as broken into")
	}
	return errors.New("the server's key is not the one kept for it: if you set Find My up anew there, run the command with --key that the installer printed; if you did not, treat the server as broken into")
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
			return errors.New("the login was not saved: Find My is off there")
		case code != keeperFailed && (code != sshFailed || host == ""):
			return failure(host, code)
		case try == 3:
			return errors.New("the login could not be handed over in three tries: look with --status, then sign in again")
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

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
