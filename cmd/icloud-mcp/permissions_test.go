package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
)

func TestAskUndecided(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                  string
		cal, rem              eventkit.AuthStatus
		contact               contacts.AuthStatus
		wantEvents, wantCards bool
	}{
		{name: "all undecided", wantEvents: true, wantCards: true},
		{name: "reminders undecided", cal: eventkit.Authorized, rem: eventkit.NotDetermined, contact: contacts.Authorized, wantEvents: true},
		{name: "only contacts undecided", cal: eventkit.Authorized, rem: eventkit.Authorized, contact: contacts.NotDetermined, wantCards: true},
		{name: "all decided", cal: eventkit.Denied, rem: eventkit.Authorized, contact: contacts.Denied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var events, cards bool
			p := permissions{
				eventStatus:   func() (eventkit.AuthStatus, eventkit.AuthStatus) { return tt.cal, tt.rem },
				requestEvents: func(context.Context) error { events = true; return nil },
				contactStatus: func() contacts.AuthStatus { return tt.contact },
				requestContacts: func(context.Context) error {
					cards = true
					return errors.New("denied")
				},
			}
			askUndecided(t.Context(), p, slog.New(slog.DiscardHandler))
			if events != tt.wantEvents || cards != tt.wantCards {
				t.Fatalf("asked events=%v contacts=%v, want %v and %v", events, cards, tt.wantEvents, tt.wantCards)
			}
		})
	}
}
