package mcp

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/messages"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/notes"
	"github.com/rossetv/icloud-mcp/internal/paging"
	"github.com/rossetv/icloud-mcp/internal/upload"
)

func TestACursorWorksOnlyWithTheSearchThatGaveIt(t *testing.T) {
	inner := paging.Position{At: 7, ID: "8"}.Cursor()
	ms, ds, ns, cal, rem, ml := &fakeMessages{page: messages.SearchPage{Next: inner}}, &fakeDrive{found: drive.Found{Next: inner}},
		&fakeNotes{found: notes.Found{Next: inner}}, &fakeCalendar{next: inner, events: []eventkit.Event{{ID: "a"}}}, &fakeReminders{next: inner}, &fakeMailStore{page: mail.Page{NextCursor: inner}}
	h := newHandler(t, testDeps(&fakeAudit{}, MailTools(ml, &fakeMailApp{}, nil, t.TempDir(), copiesOf(&upload.Client{})), MessageTools(ms, &fakeSender{}, nil, nil, nil),
		DriveTools(ds, nil), NoteTools(ns), CalendarTools(cal, noPlaces, EventFiles{}), ReminderTools(rem, noPlaces)))
	searches := []struct {
		tool, arg    string
		value, other any
		got          func() string // the cursor the store was given
		inner        string
	}{
		{"mail_search", "text", "plumber", "theo", func() string { return ml.query.Cursor }, inner},
		{"messages_search", "text", "plumber", "theo", func() string { return ms.query.Cursor }, inner},
		{"messages_read", "chat_id", 7, 8, func() string { return ms.cursor }, "older"},
		{"messages_list_chats", "", nil, nil, func() string { return ms.cursor }, "50"},
		{"drive_search", "name", "plumber", "theo", func() string { return ds.cursor }, inner},
		{"drive_list", "path", "Work", "Home", func() string { return ds.cursor }, "100"},
		{"notes_find", "text", "plumber", "theo", func() string { return ns.cursor }, inner},
		{"calendar_find_events", "text", "plumber", "theo", func() string { return cal.gotCursor }, inner},
		{"reminder_find", "text", "plumber", "theo", func() string { return rem.gotCursor }, inner},
	}
	args := func(name string, value any, cursor string, limit int) map[string]any {
		a := map[string]any{"cursor": cursor, "limit": limit}
		if name != "" {
			a[name] = value
		}
		return a
	}
	cursors := map[string]string{}
	for _, s := range searches {
		var out struct {
			Next       string
			NextCursor string `json:"next_cursor"`
		}
		r := callTool(t, h, s.tool, args(s.arg, s.value, "", 5))
		if err := json.Unmarshal(r.StructuredContent, &out); err != nil || r.IsError {
			t.Fatalf("%s: %v %s", s.tool, err, r.text())
		}
		cursors[s.tool] = out.Next + out.NextCursor
	}
	for _, s := range searches {
		if r := callTool(t, h, s.tool, args(s.arg, s.value, cursors[s.tool], 9)); r.IsError || s.got() != s.inner {
			t.Errorf("%s: its own cursor with another limit: %q, the store got %q", s.tool, r.text(), s.got())
		}
		bad := maps.Clone(cursors)
		delete(bad, s.tool)
		bad["the old form"], bad["the old form of a list"], bad["no cursor at all"] = inner, "50", "?"
		for from, cursor := range bad {
			r := callTool(t, h, s.tool, args(s.arg, s.value, cursor, 5))
			if !r.IsError || !strings.Contains(r.text(), "call again without a cursor") {
				t.Errorf("%s with a cursor of %s: %q", s.tool, from, r.text())
			}
		}
		if s.arg == "" {
			continue
		}
		if r := callTool(t, h, s.tool, args(s.arg, s.other, cursors[s.tool], 5)); !r.IsError || !strings.Contains(r.text(), "call again without a cursor") {
			t.Errorf("%s with another %s: %q", s.tool, s.arg, r.text())
		}
	}
}

func TestLaterPagesOfTheCalendarKeepTheRangeOfTheFirst(t *testing.T) {
	now := time.Date(2026, 1, 2, 12, 0, 0, 5_000_000, time.UTC)
	for name, args := range map[string]map[string]any{"by default": {}, "from only": {"from": "2026-01-01T09:00:00+01:00"}, "to only": {"to": "2026-01-20T09:00:00Z"}} {
		f := &fakeCalendar{next: "n", events: []eventkit.Event{{ID: "a"}}}
		at := now
		d := testDeps(&fakeAudit{}, CalendarTools(f, noPlaces, EventFiles{}))
		d.Now = func() time.Time { return at }
		h := newHandler(t, d)
		var first findEventsOut
		decode(t, callTool(t, h, "calendar_find_events", args), &first)
		from, to := f.gotFrom, f.gotTo
		cursor := first.Next
		for range 3 {
			at = at.Add(5 * time.Hour)
			args["cursor"] = cursor
			var page findEventsOut
			decode(t, callTool(t, h, "calendar_find_events", args), &page)
			if !f.gotFrom.Equal(from) || !f.gotTo.Equal(to) || !page.From.Equal(first.From) || !page.To.Equal(first.To) || f.gotCursor != "n" {
				t.Errorf("%s: a later page searched %v to %v after %q, the first %v to %v", name, f.gotFrom, f.gotTo, f.gotCursor, from, to)
			}
			cursor = page.Next
		}
	}
}

func TestTheOrderOfIdsDoesNotMatterToACursor(t *testing.T) {
	h := newHandler(t, testDeps(&fakeAudit{}, CalendarTools(&fakeCalendar{next: "n"}, noPlaces, EventFiles{}), ReminderTools(&fakeReminders{next: "n"}, noPlaces)))
	for tool, list := range map[string]string{"calendar_find_events": "calendarIds", "reminder_find": "listIds"} {
		var out struct{ Next string }
		decode(t, callTool(t, h, tool, map[string]any{list: []string{"b", "a"}}), &out)
		if r := callTool(t, h, tool, map[string]any{list: []string{"a", "b"}, "cursor": out.Next}); r.IsError {
			t.Errorf("%s: the same ids in another order: %q", tool, r.text())
		}
		if r := callTool(t, h, tool, map[string]any{list: []string{"a", "c"}, "cursor": out.Next}); !r.IsError || !strings.Contains(r.text(), "with the same other arguments, written the same way") {
			t.Errorf("%s: other ids: %q", tool, r.text())
		}
	}
}

func TestTheCalendarTakesBackTheRangeItGave(t *testing.T) {
	f := &fakeCalendar{next: "n", events: []eventkit.Event{{ID: "a"}}}
	at := time.Date(2026, 1, 2, 12, 0, 0, 5_000_000, time.UTC)
	d := testDeps(&fakeAudit{}, CalendarTools(f, noPlaces, EventFiles{}))
	d.Now = func() time.Time { return at }
	h := newHandler(t, d)
	var first struct{ From, To, Next string }
	decode(t, callTool(t, h, "calendar_find_events", map[string]any{}), &first)
	from, to := f.gotFrom, f.gotTo
	at = at.Add(5 * time.Hour)
	for name, c := range map[string]struct {
		from, to string
		refused  bool
	}{
		"as given back":        {first.From, first.To, false},
		"one of them":          {"", first.To, false},
		"neither":              {"", "", false},
		"without the fraction": {"2026-01-02T12:00:00Z", "", false},
		"in another zone":      {"2026-01-02T13:00:00+01:00", "", false},
		"another start":        {"2026-01-03T12:00:00Z", first.To, true},
		"another end":          {first.From, "2026-03-01T12:00:00Z", true},
	} {
		f.gotFrom, f.gotTo = time.Time{}, time.Time{}
		r := callTool(t, h, "calendar_find_events", map[string]any{"from": c.from, "to": c.to, "cursor": first.Next})
		if r.IsError != c.refused || c.refused && !strings.Contains(r.text(), "call again without a cursor") {
			t.Errorf("%s: %q", name, r.text())
		}
		if !c.refused && (!f.gotFrom.Equal(from) || !f.gotTo.Equal(to)) {
			t.Errorf("%s: searched %v to %v, the first page %v to %v", name, f.gotFrom, f.gotTo, from, to)
		}
	}
}

// paged makes of the store's cursor in args the one Claude has, for a tool with input In.
func paged[In any](t *testing.T, tool string, args map[string]any) map[string]any {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	var in In
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	args["cursor"] = cursorOf(tool, in).give(args["cursor"].(string))
	return args
}
