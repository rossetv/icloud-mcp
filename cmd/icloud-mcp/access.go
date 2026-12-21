package main

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

// promptWait is how long a permission prompt may wait for the person.
const promptWait = 2 * time.Minute

// automationProbes send each scripted app one harmless event, which makes
// macOS ask for the Automation permission.
var automationProbes = []struct{ app, source string }{
	{"Mail", "on probe()\n\ttell application \"Mail\" to return count of accounts\nend probe\n"},
	{"Notes", "on probe()\n\ttell application \"Notes\" to return count of accounts\nend probe\n"},
	{"Messages", "on probe()\n\ttell application \"Messages\" to return count of chats\nend probe\n"},
}

// requestAccess raises each permission prompt in turn and reports which are granted.
func requestAccess(ctx context.Context, out io.Writer) error {
	events := eventkit.New()
	// The outcome is read back from the status below, which also covers a refusal given earlier.
	_ = step(ctx, events.RequestAccess)
	cal, rem := events.Status()
	report(out, "Calendars", cal == eventkit.Authorized)
	report(out, "Reminders", rem == eventkit.Authorized)

	_ = step(ctx, contacts.RequestAccess)
	report(out, "Contacts", contacts.Status() == contacts.Authorized)

	for _, p := range automationProbes {
		err := step(ctx, func(ctx context.Context) error {
			s, err := osa.Compile(p.app, p.source)
			if err != nil {
				return err
			}
			_, err = s.Call(ctx, "probe")
			return err
		})
		report(out, "Automation for "+p.app, err == nil)
	}

	_, err := fmt.Fprintln(out, "\nFull Disk Access cannot be asked for: add iCloud MCP by hand in System Settings, "+
		"Privacy & Security, Full Disk Access, so it can read Mail and Messages.")
	return err
}

func step(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, promptWait)
	defer cancel()
	return f(ctx)
}

func report(out io.Writer, what string, granted bool) {
	state := "not granted"
	if granted {
		state = "granted"
	}
	_, _ = fmt.Fprintf(out, "%-22s %s\n", what+":", state)
}
