package mcp

import (
	"testing"

	"github.com/rossetv/icloud-mcp/internal/paging"
)

func TestACursorNoSearchGaveIsRefusedInPlainWords(t *testing.T) {
	for tool, reg := range map[string]Register{
		"notes_find":           NoteTools(&fakeNotes{err: paging.ErrCursor}),
		"calendar_find_events": CalendarTools(&fakeCalendar{err: paging.ErrCursor}),
		"reminder_find":        ReminderTools(&fakeReminders{err: paging.ErrCursor}, noPlaces),
	} {
		res, _ := callWith(t, reg, tool, map[string]any{"cursor": "?"})
		if !res.IsError || res.text() != "invalid cursor; search again from the start" {
			t.Errorf("%s: %q", tool, res.text())
		}
	}
}
