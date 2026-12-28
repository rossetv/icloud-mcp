package mcp

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/audit"
)

// Auditor records one entry per tool call; *audit.Log is one.
type Auditor interface {
	Record(audit.Entry) error
}

// Register adds a group of tools to the server.
type Register func(*Toolset)

// Deps is what the server needs.
type Deps struct {
	Version         string
	Audit           Auditor
	Logger          *slog.Logger
	Now             func() time.Time
	CallTimeout     time.Duration
	MaxRequestBytes int64
	Tools           []Register
}

// New builds the MCP HTTP handler with every tool the registers add.
func New(d Deps) (http.Handler, error) {
	switch {
	case d.Audit == nil:
		return nil, errors.New("mcp: an audit log is required")
	case d.CallTimeout <= 0 || d.MaxRequestBytes <= 0:
		return nil, errors.New("mcp: limits must be positive")
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Logger == nil {
		d.Logger = slog.New(slog.DiscardHandler)
	}
	ts := &Toolset{deps: d, names: map[string]bool{}}
	for _, r := range d.Tools {
		r(ts)
	}
	text := instructions
	var copying []string
	for _, name := range []string{uploadTool, driveCopyTool, messageCopyTool} {
		if ts.names[name] {
			copying = append(copying, name)
		}
	}
	if len(copying) > 0 {
		text += copyInstructions + strings.Join(copying, ", ") + "."
	}
	if ts.names[handedMailTool] {
		text += handedInstructions
	}
	if ts.names[findDevicesTool] {
		text += findInstructions
	}
	srv := sdk.NewServer(&sdk.Implementation{Name: "icloud-mcp", Version: d.Version}, &sdk.ServerOptions{Instructions: text})
	for _, add := range ts.adds {
		add(srv)
	}
	if err := errors.Join(ts.errs...); err != nil {
		return nil, err
	}
	return sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return srv }, &sdk.StreamableHTTPOptions{
		Stateless:           true,
		JSONResponse:        true,
		MaxRequestBodyBytes: d.MaxRequestBytes,
		// The front accepts only the exact public host; this check would refuse it on a loopback listener.
		DisableLocalhostProtection: true,
	}), nil
}
