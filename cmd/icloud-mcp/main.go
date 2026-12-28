// Command icloud-mcp is an MCP server that gives Claude access to iCloud data on a Mac.
//
//	icloud-mcp [serve]                  serves MCP; what the LaunchAgent runs
//	icloud-mcp version                  prints the version
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/access"
	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/findmy/client"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/native/places"
)

var realStart = starter{
	load:      func() (config.Config, error) { return config.Load(config.DefaultPath) },
	openAudit: audit.Open,
	keeper:    client.New,
	words:     places.Reverse,
	access:    access.New,
}

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const usage = "usage: icloud-mcp [serve | version]"

// command is what the arguments ask for. The config is never named on the
// command line: the launch agent's plist is writable by the user's own processes.
type command struct{ name string }

func parseArgs(args []string) (command, error) {
	name := "serve"
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	switch name {
	case "serve", "version":
		if len(args) > 0 {
			return command{}, fmt.Errorf("%s takes no arguments", name)
		}
	default:
		return command{}, fmt.Errorf("unknown command %q", name)
	}
	return command{name}, nil
}

// defaultMemoryLimit is the soft heap limit used when GOMEMLIMIT is unset: the
// server shares a small machine, and a large call would otherwise leave its
// garbage near twice the live heap. It is soft, so bigger calls still finish.
const defaultMemoryLimit = 256 << 20

// setMemoryLimit applies defaultMemoryLimit unless GOMEMLIMIT is set to a value,
// in which case the runtime has already applied the operator's. An empty value
// counts as unset, as the runtime treats it.
func setMemoryLimit(lookupEnv func(string) (string, bool)) {
	if v, ok := lookupEnv("GOMEMLIMIT"); !ok || v == "" {
		debug.SetMemoryLimit(defaultMemoryLimit)
	}
}

// untrustedEnv replaces the certificates macOS trusts, or loosens how Go checks them.
var untrustedEnv = []string{"SSL_CERT_FILE", "SSL_CERT_DIR", "GODEBUG"}

func main() {
	// First, before anything reads them: the app trusts the same however it is started.
	for _, name := range untrustedEnv {
		_ = os.Unsetenv(name)
	}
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

	setMemoryLimit(os.LookupEnv)
	log := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	code := 0
	// AppleScript needs the main thread's run loop, so the work runs beside it.
	osa.RunMain(func() {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := serve(ctx, realStart, nativePermissions(), log); err != nil {
			log.Error("icloud-mcp stopped", "err", err)
			code = 1
		}
	})
	os.Exit(code)
}
