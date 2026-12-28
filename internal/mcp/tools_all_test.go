package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/marker"
)

// allTools lists every tool the server registers, as Claude sees them.
func allTools(t *testing.T) []Register {
	t.Helper()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stage := &fakeStage{}
	return []Register{
		MailTools(&fakeMailStore{}, &fakeMailApp{}, markers, t.TempDir(), testCopies()),
		MessageTools(&fakeMessages{}, &fakeSender{}, markers, stage.stage, testCopies()),
		NoteTools(&fakeNotes{}),
		CalendarTools(&fakeCalendar{}, noPlaces, EventFiles{}),
		ReminderTools(&fakeReminders{}, noPlaces),
		ContactTools(&fakeContacts{}, testBook(t)),
		DriveTools(&fakeDrive{}, testCopies()),
		HandedTools(testWaiting(t), testOwnLink, testUploadURL, &fakeMailApp{}, &fakeChats{}, &fakeSender{}, noName, testBook(t)),
		FindMyTools(&fakeKeeper{}, noPlaces, noWords),
	}
}

func TestEveryDestructiveToolTellsClaudeToConfirmWithTheOwner(t *testing.T) {
	n := 0
	for _, tool := range listTools(t, allTools(t)...) {
		// The tools that ask by themselves say so instead.
		if tool.Name == handedMailTool || tool.Name == handedMessagesTool {
			continue
		}
		if d := tool.Annotations.DestructiveHint; d == nil || !*d {
			continue
		}
		n++
		if !strings.HasSuffix(tool.Description, confirmFirst) {
			t.Errorf("%s: description does not end by telling Claude to confirm first", tool.Name)
		}
	}
	if n == 0 {
		t.Fatal("no destructive tool found")
	}
}

func TestOnlyTheListedToolsAreRegistered(t *testing.T) {
	allowed := []string{
		"mail_list_mailboxes", "mail_search", "mail_read", "mail_inspect", "mail_thread", "mail_open_attachment", "mail_new_since", "mail_sync",
		"mail_draft_new", "mail_draft_reply", "mail_draft_forward",
		"mail_send_new", "mail_send_reply", "mail_send_forward", "mail_send_draft",
		"mail_mark_read", "mail_flag", "mail_move", "mail_archive", "mail_copy_attachment_to_app", "mail_move_to_trash",
		"messages_copy_attachment_to_app", "drive_copy_file_to_app",
		"messages_list_chats", "messages_read", "messages_search", "messages_new", "messages_read_attachment",
		"messages_send_text", "messages_send_file",
		"notes_list_folders", "notes_find", "notes_read", "notes_create", "notes_change", "notes_move_to_trash",
		"calendar_list_calendars", "calendar_find_events", "calendar_read_event", "calendar_create_event",
		"calendar_update_event", "calendar_add_attendees", "calendar_add_attachments", "calendar_remove_attachment", "calendar_delete_event",
		"drive_list", "drive_search", "drive_read", "drive_create_file", "drive_create_folder", "drive_move", "drive_replace_file", "drive_move_to_trash",
		"reminder_list_lists", "reminder_find", "reminder_create", "reminder_update", "reminder_complete", "reminder_delete",
		"contact_search", "contact_read", "contact_create", "contact_update", "contact_delete",
		"create_handed_file_link", "create_upload_link", "mail_send_handed_files", "messages_send_handed_file",
		"findmy_devices", "findmy_locate", "findmy_history", "findmy_last_visit",
	}
	for _, tool := range listTools(t, allTools(t)...) {
		if !slices.Contains(allowed, tool.Name) {
			t.Errorf("%s is not an allowed tool", tool.Name)
		}
		for _, bad := range []string{"rule", "share", "forward-rule", "forward_rule"} {
			if strings.Contains(tool.Name, bad) {
				t.Errorf("%s: a name with %q is never allowed", tool.Name, bad)
			}
		}
	}
}
