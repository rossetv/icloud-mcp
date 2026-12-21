package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
)

// promptWait is how long a permission prompt may wait for the person.
const promptWait = 2 * time.Minute

// permissions is the part of macOS authorisation that serve can ask for up
// front. Automation is asked on first use of Mail, Notes or Messages instead.
type permissions struct {
	eventStatus     func() (calendars, reminders eventkit.AuthStatus)
	requestEvents   func(context.Context) error
	contactStatus   func() contacts.AuthStatus
	requestContacts func(context.Context) error
}

func nativePermissions() permissions {
	events := eventkit.New()
	return permissions{
		eventStatus:     events.Status,
		requestEvents:   events.RequestAccess,
		contactStatus:   contacts.Status,
		requestContacts: contacts.RequestAccess,
	}
}

// askUndecided raises the prompt for each of Calendars, Reminders and Contacts
// that has never been decided, one at a time. Run from the app itself, which
// launchd starts, the prompt is attributed to iCloud MCP and not to a terminal.
func askUndecided(ctx context.Context, p permissions, log *slog.Logger) {
	if cal, rem := p.eventStatus(); cal == eventkit.NotDetermined || rem == eventkit.NotDetermined {
		ask(ctx, "calendars and reminders", p.requestEvents, log)
	}
	if p.contactStatus() == contacts.NotDetermined {
		ask(ctx, "contacts", p.requestContacts, log)
	}
}

func ask(ctx context.Context, what string, request func(context.Context) error, log *slog.Logger) {
	ctx, cancel := context.WithTimeout(ctx, promptWait)
	defer cancel()
	// A refusal is not a fault: the tools name the permission when it is missing.
	if err := request(ctx); err != nil {
		log.Info("permission not granted", "for", what)
	}
}
