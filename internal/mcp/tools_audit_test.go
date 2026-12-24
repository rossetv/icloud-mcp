package mcp

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
)

func TestASendThatMayHaveGoneOutIsAnErrorWithItsRecipientsCounted(t *testing.T) {
	for _, cause := range []error{mailapp.ErrSendUnknown, mailapp.ErrSendFailed} {
		r := newMailRig(t)
		r.app.err = fmt.Errorf("mail: %w", cause)
		res := r.call(t, "mail_send_new", map[string]any{"to": []string{"a@example.org", "b@example.org"}, "cc": []string{"c@example.org"}, "subject": "s"})
		if !res.IsError {
			t.Fatal("no error")
		}
		if e := r.lastAudit(t); e.Outcome != audit.OutcomeError || e.Recipients != 3 {
			t.Errorf("%v: audit %+v", cause, e)
		}
	}
	r := newMailRig(t)
	r.app.err = mailapp.ErrNotSent
	r.call(t, "mail_send_forward", map[string]any{"id": 5, "to": []string{"a@example.org"}})
	if e := r.lastAudit(t); e.Outcome != audit.OutcomeRefused || e.Recipients != 1 {
		t.Errorf("a send that did not start: audit %+v", e)
	}
}

func TestAGroupChatIsNotCountedAsOnePerson(t *testing.T) {
	rig := newMessagesRig(t)
	rig.call("messages_send_text", map[string]any{"chat": "iMessage;+;chat1", "text": "hi"})
	rig.call("messages_send_text", map[string]any{"chat": "iMessage;-;+15555550123", "text": "hi"})
	rig.sender.err = errors.New("boom")
	rig.call("messages_send_text", map[string]any{"chat": "iMessage;+;chat1", "text": "hi"})
	rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "hi"})
	got := rig.audit.all()
	want := []struct {
		ids  []string
		n    int
		fail bool
	}{{[]string{"iMessage;+;chat1"}, 0, false}, {nil, 1, false}, {[]string{"iMessage;+;chat1"}, 0, true}, {nil, 1, true}}
	for i, w := range want {
		if !slices.Equal(got[i].ItemIDs, w.ids) || got[i].Recipients != w.n || (got[i].Outcome == audit.OutcomeOK) == w.fail {
			t.Errorf("call %d: audit %+v", i, got[i])
		}
	}
}

func TestAFailedChangeRecordsWhatItWasAimedAt(t *testing.T) {
	boom := errors.New("boom")
	cases := []struct {
		tool string
		reg  Register
		args map[string]any
		want string
	}{
		{"calendar_update_event", CalendarTools(&fakeCalendar{err: boom}, noPlaces, EventFiles{}), map[string]any{"id": "ev1", "title": "x"}, "ev1"},
		{"calendar_delete_event", CalendarTools(&fakeCalendar{err: boom}, noPlaces, EventFiles{}), map[string]any{"id": "ev1"}, "ev1"},
		{"reminder_update", ReminderTools(&fakeReminders{err: boom}, noPlaces), map[string]any{"id": "rm1", "title": "x"}, "rm1"},
		{"reminder_complete", ReminderTools(&fakeReminders{err: boom}, noPlaces), map[string]any{"id": "rm1"}, "rm1"},
		{"reminder_delete", ReminderTools(&fakeReminders{err: boom}, noPlaces), map[string]any{"id": "rm1"}, "rm1"},
		{"contact_update", ContactTools(&fakeContacts{err: boom}, testBook(t)), map[string]any{"id": "ct1", "nickname": "x"}, "ct1"},
		{"contact_delete", ContactTools(&fakeContacts{err: boom}, testBook(t)), map[string]any{"id": "ct1"}, "ct1"},
		{"drive_create_folder", DriveTools(&fakeDrive{err: boom}, nil), map[string]any{"path": "Docs/New"}, "Docs/New"},
	}
	for _, c := range cases {
		res, entries := callWith(t, c.reg, c.tool, c.args)
		if !res.IsError || len(entries) != 1 || !slices.Equal(entries[0].ItemIDs, []string{c.want}) {
			t.Errorf("%s: error %v, audit %+v", c.tool, res.IsError, entries)
		}
	}
	mailCases := map[string]map[string]any{
		"mail_mark_read": {"id": 7, "read": true}, "mail_flag": {"id": 7, "flagged": true},
		"mail_move": {"id": 7, "mailbox": "Receipts"}, "mail_archive": {"id": 7},
	}
	for tool, args := range mailCases {
		r := newMailRig(t)
		r.app.err = boom
		res := r.call(t, tool, args)
		if e := r.lastAudit(t); !res.IsError || !slices.Equal(e.ItemIDs, []string{"7"}) {
			t.Errorf("%s: audit %+v", tool, e)
		}
	}
}
