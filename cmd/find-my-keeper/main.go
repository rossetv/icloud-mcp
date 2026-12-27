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
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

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
	_, _ = fmt.Fprintln(stderr, cmd.name+": not built yet")
	return exitFailed
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
