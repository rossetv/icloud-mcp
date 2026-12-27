// Command find-my-sign-in signs in to Apple's Find My in a temporary Chrome
// window and hands the login to the keeper.
//
//	find-my-sign-in [HOST] [--key KEY]     signs in; without HOST, for this Mac
//	find-my-sign-in [HOST] --status        how the keeper is doing
//	find-my-sign-in [HOST] --remove-login  removes the login
//	find-my-sign-in version                prints the version
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = "usage: find-my-sign-in [HOST] [--key KEY | --status | --remove-login], or find-my-sign-in version"

const (
	exitDone   = 0
	exitFailed = 1
	exitUsage  = 2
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
	_, _ = fmt.Fprintln(stderr, "not built yet")
	return exitFailed
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
