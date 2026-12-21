// Command icloud-mcp is an MCP server that gives Claude access to iCloud data on a Mac.
//
//	icloud-mcp [serve] [-config path]   serves MCP; what the LaunchAgent runs
//	icloud-mcp request-access           asks macOS for the permissions it needs, once
//	icloud-mcp version                  prints the version
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = "usage: icloud-mcp [serve [-config path] | request-access | version]"

// command is what the arguments ask for.
type command struct {
	name       string
	configPath string
}

func parseArgs(args []string) (command, error) {
	name := "serve"
	if len(args) > 0 && args[0] != "" && args[0][0] != '-' {
		name, args = args[0], args[1:]
	}
	c := command{name: name, configPath: config.DefaultPath}
	switch name {
	case "serve":
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		fs.StringVar(&c.configPath, "config", config.DefaultPath, "")
		if err := fs.Parse(args); err != nil {
			return command{}, err
		}
		if fs.NArg() > 0 {
			return command{}, errors.New("serve takes no arguments")
		}
		if c.configPath == "" {
			return command{}, errors.New("the config path is empty")
		}
	case "request-access", "version":
		if len(args) > 0 {
			return command{}, fmt.Errorf("%s takes no arguments", name)
		}
	default:
		return command{}, fmt.Errorf("unknown command %q", name)
	}
	return c, nil
}

func main() {
	cmd, err := parseArgs(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if cmd.name == "version" {
		fmt.Println(version)
		return
	}

	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	code := 0
	// AppleScript needs the main thread's run loop, so the work runs beside it.
	osa.RunMain(func() {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		var err error
		if cmd.name == "request-access" {
			err = requestAccess(ctx, os.Stdout)
		} else {
			err = serve(ctx, cmd.configPath, log)
		}
		if err != nil {
			log.Error("icloud-mcp stopped", "err", err)
			code = 1
		}
	})
	os.Exit(code)
}
