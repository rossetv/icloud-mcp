// Command find-my-keeper keeps the Find My login and history, as a user of its
// own, and answers the app.
//
//	find-my-keeper serve --user-id UID --app REQUIREMENT --commands REQUIREMENT
//	                                    what launchd runs, and nobody else
//	find-my-keeper status               how the keeper is doing
//	find-my-keeper save-login           takes a sealed login on standard input
//	find-my-keeper remove-login         removes the login
//	find-my-keeper delete-history [DEVICE | --all]
//	find-my-keeper version              prints the version
//
// The keeper does not stay running: launchd starts it, it answers, and it ends.
// The other commands ask it through its second door.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/confine"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

// Where the keeper's things are. They are never arguments.
const (
	dataDir     = "/private/var/db/icloud-mcp-find-my"
	configPath  = "/Library/Application Support/icloud-mcp/config.json"
	reqPath     = "/Library/Application Support/icloud-mcp/find-my-keeper.req"
	logPath     = "/Library/Logs/icloud-mcp/find-my.log" // launchd makes it standard error
	requestPath = "/Library/Logs/icloud-mcp/find-my-requests.log"
)

// memoryLimit is what the runtime tries to stay under.
const memoryLimit = 24 << 20

const usage = "usage: find-my-keeper [status | save-login | remove-login | delete-history [DEVICE | --all] | version]"

// The exit statuses, which the installer and find-my-sign-in read.
const (
	exitDone      = 0 // for status: the keeper answered, whatever it said
	exitFailed    = 1 // may be tried again
	exitUsage     = 2
	exitNotTaken  = 3 // save-login: not readable, too old or refused by Apple; not to be sent again
	exitNoKeeper  = 4 // not set up, not there, or it turned the caller away
	exitFindMyOff = 5 // save-login
)

// command is what the arguments ask for.
type command struct {
	name string

	// serve: who may ask, and the requirements of the two doors.
	userID         uint32
	app, ownCaller string

	// delete-history: one device, or all, or neither to list them.
	device string
	all    bool
}

func parseArgs(args []string) (command, error) {
	if len(args) == 0 {
		return command{}, errors.New("no command")
	}
	c := command{name: args[0]}
	args = args[1:]
	switch c.name {
	case "serve":
		// In this order and no other, as the plist holds them.
		if len(args) != 6 || args[0] != "--user-id" || args[2] != "--app" || args[4] != "--commands" {
			return command{}, errors.New("serve takes --user-id, --app and --commands, in that order")
		}
		uid, err := strconv.ParseUint(args[1], 10, 32)
		if err != nil || args[3] == "" || args[5] == "" {
			return command{}, errors.New("serve: a user id and two requirements are needed")
		}
		c.userID, c.app, c.ownCaller = uint32(uid), args[3], args[5]
	case "delete-history":
		switch {
		case len(args) == 0:
		case len(args) == 1 && args[0] == "--all":
			c.all = true
		case len(args) == 1 && args[0] != "" && !strings.HasPrefix(args[0], "-"):
			c.device = args[0]
		default:
			return command{}, errors.New("delete-history takes one device or --all")
		}
	case "status", "save-login", "remove-login", "version":
		if len(args) > 0 {
			return command{}, fmt.Errorf("%s takes no arguments", c.name)
		}
	default:
		return command{}, errors.New("unknown command")
	}
	return c, nil
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	cmd, err := parseArgs(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n%s\n", err, usage)
		return exitUsage
	}
	switch cmd.name {
	case "version":
		_, _ = fmt.Fprintln(stdout, version)
		return exitDone
	case "serve":
		if err := serveByLaunchd(cmd, stderr); err != nil {
			_, _ = fmt.Fprintln(stderr, err)
			return exitFailed
		}
		return exitDone
	}
	return ask(context.Background(), cmd, newCaller(), stdin, stdout, stderr)
}

// mayServe refuses the users who must not hold the login: root, which needs no
// keeper, and the user it serves, whose other programs could then read it.
func mayServe(uid, euid int, served uint32) error {
	switch {
	case uid == 0 || euid == 0:
		return errors.New("the keeper does not serve as root")
	case uint32(uid) == served || uint32(euid) == served:
		return errors.New("the keeper does not serve as the user it answers")
	}
	return nil
}

// serveByLaunchd is serve with the real doors, paths and Apple.
func serveByLaunchd(cmd command, stderr io.Writer) error {
	// Before anything, so that no SIGTERM is missed.
	stop, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer cancel()
	if err := mayServe(os.Getuid(), os.Geteuid(), cmd.userID); err != nil {
		return err
	}
	debug.SetMemoryLimit(memoryLimit)
	log := slog.New(slog.NewTextHandler(stderr, nil))
	settings, err := confineSelf(confine.Self, log, dataDir, configPath, requestPath,
		func() (findmy.Settings, error) { return findmy.ReadSettings(configPath) })
	if err != nil {
		return err
	}
	return serve(stop, serving{
		userID: cmd.userID, app: cmd.app, commands: cmd.ownCaller,
		dir: dataDir, requests: requestPath,
		settings: settings,
		listen:   listenDoor,
		log:      log,
	})
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
