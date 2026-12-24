package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/places"
)

type fakeCalendar struct {
	err error

	events     []eventkit.Event
	gotFrom    time.Time
	gotTo      time.Time
	gotText    string
	gotLimit   int
	gotCursor  string
	next       string
	gotCreate  eventkit.EventInput
	gotPatch   eventkit.EventPatch
	gotID      string
	gotOcc     *time.Time
	gotSpan    eventkit.Span
	gotPeople  []eventkit.Invitee
	gotFiles   []string
	gotGuests  eventkit.Guests
	gotHistory bool
	returnedEv eventkit.Event
}

func (f *fakeCalendar) Calendars(_ context.Context) ([]eventkit.Calendar, error) {
	return []eventkit.Calendar{{ID: "cal1", Title: "Home"}}, f.err
}

func (f *fakeCalendar) Events(_ context.Context, from, to time.Time, _ []string, text string, limit int, cursor string) ([]eventkit.Event, string, error) {
	f.gotFrom, f.gotTo, f.gotText, f.gotLimit, f.gotCursor = from, to, text, limit, cursor
	return f.events, f.next, f.err
}

func (f *fakeCalendar) Event(_ context.Context, id string, occ *time.Time) (eventkit.Event, error) {
	f.gotID, f.gotOcc = id, occ
	return f.returnedEv, f.err
}

func (f *fakeCalendar) CreateEvent(_ context.Context, in eventkit.EventInput) (eventkit.Event, error) {
	f.gotCreate = in
	return f.returnedEv, f.err
}

func (f *fakeCalendar) UpdateEvent(_ context.Context, id string, occ *time.Time, p eventkit.EventPatch, span eventkit.Span) (eventkit.Event, error) {
	f.gotID, f.gotOcc, f.gotPatch, f.gotSpan = id, occ, p, span
	return f.returnedEv, f.err
}

func (f *fakeCalendar) AddAttendees(_ context.Context, id string, occ *time.Time, people []eventkit.Invitee, span eventkit.Span) (eventkit.Event, int, error) {
	f.gotID, f.gotOcc, f.gotPeople, f.gotSpan = id, occ, people, span
	return f.returnedEv, 1, f.err
}

func (f *fakeCalendar) AddFiles(_ context.Context, id string, occ *time.Time, span eventkit.Span, paths []string, guests eventkit.Guests) (eventkit.Event, error) {
	f.gotID, f.gotOcc, f.gotSpan, f.gotFiles, f.gotGuests = id, occ, span, paths, guests
	return f.returnedEv, f.err
}

func (f *fakeCalendar) RemoveFile(_ context.Context, id string, occ *time.Time, span eventkit.Span, attachmentID string) (eventkit.Event, error) {
	f.gotID, f.gotOcc, f.gotSpan, f.gotFiles = id, occ, span, []string{attachmentID}
	return f.returnedEv, f.err
}

func (f *fakeCalendar) DeleteEvent(_ context.Context, id string, occ *time.Time, span eventkit.Span, wholeHistory bool) (eventkit.Event, error) {
	f.gotID, f.gotOcc, f.gotSpan, f.gotHistory = id, occ, span, wholeHistory
	return f.returnedEv, f.err
}

// callWith runs one tool call against reg and returns the result and the audit entries.
func callWith(t *testing.T, reg Register, name string, args any) (toolResult, []audit.Entry) {
	t.Helper()
	a := &fakeAudit{}
	res := callTool(t, newHandler(t, testDeps(a, reg)), name, args)
	return res, a.all()
}

func decode(t *testing.T, r toolResult, v any) {
	t.Helper()
	if r.IsError {
		t.Fatalf("tool failed: %s", r.text())
	}
	if err := json.Unmarshal(r.StructuredContent, v); err != nil {
		t.Fatal(err)
	}
}

func TestCalendarToolsCarryTheirHints(t *testing.T) {
	checkTools(t, CalendarTools(&fakeCalendar{}, noPlaces, EventFiles{}))
}

func TestEverySafetyHintMatchesTheToolKind(t *testing.T) {
	want := map[string]string{
		"calendar_list_calendars": "read", "calendar_find_events": "read", "calendar_read_event": "read",
		"calendar_create_event": "write", "calendar_update_event": "destructive", "calendar_delete_event": "destructive",
		"calendar_add_attendees": "destructive", "calendar_add_attachments": "destructive", "calendar_remove_attachment": "destructive",
		"reminder_list_lists": "read", "reminder_find": "read", "reminder_create": "write",
		"reminder_update": "destructive", "reminder_complete": "destructive", "reminder_delete": "destructive",
		"contact_search": "read", "contact_read": "read", "contact_create": "write",
		"contact_update": "destructive", "contact_delete": "destructive",
	}
	got := map[string]string{}
	for _, tool := range listTools(t, CalendarTools(&fakeCalendar{}, noPlaces, EventFiles{}), ReminderTools(&fakeReminders{}, noPlaces), ContactTools(&fakeContacts{}, testBook(t))) {
		a := tool.Annotations
		switch {
		case a.ReadOnlyHint:
			got[tool.Name] = "read"
			if !*a.OpenWorldHint {
				t.Errorf("%s returns text others wrote but is not open-world", tool.Name)
			}
		case a.DestructiveHint != nil && *a.DestructiveHint:
			got[tool.Name] = "destructive"
		default:
			got[tool.Name] = "write"
		}
		if strings.HasSuffix(tool.Name, "delete") && !strings.Contains(tool.Description, "permanent") {
			t.Errorf("%s does not say the deletion is permanent", tool.Name)
		}
	}
	for name, k := range want {
		if got[name] != k {
			t.Errorf("%s: kind %q, want %q", name, got[name], k)
		}
	}
	if len(got) != len(want) {
		t.Errorf("tools %v", got)
	}
}

func TestFindEventsDefaultsToTheNextThirtyDaysAndPages(t *testing.T) {
	f := &fakeCalendar{events: []eventkit.Event{{ID: "a"}, {ID: "b"}}, next: "n"}
	res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_find_events", paged[findEventsIn](t, "calendar_find_events", map[string]any{"text": "dentist", "limit": 2, "cursor": "2026-01-02T12:00:00Z 2026-02-01T12:00:00Z c"}))
	var out findEventsOut
	decode(t, res, &out)
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	if !f.gotFrom.Equal(now) || !f.gotTo.Equal(now.AddDate(0, 0, 30)) || f.gotText != "dentist" {
		t.Errorf("range %v to %v text %q", f.gotFrom, f.gotTo, f.gotText)
	}
	if f.gotLimit != 2 || f.gotCursor != "c" || len(out.Events) != 2 || out.Next == "" {
		t.Errorf("asked for %d after %q, returned %d, next %q", f.gotLimit, f.gotCursor, len(out.Events), out.Next)
	}
}

func TestFindEventsHasAPlaceToStop(t *testing.T) {
	for _, tool := range listTools(t, CalendarTools(&fakeCalendar{}, noPlaces, EventFiles{})) {
		if tool.Name == "calendar_find_events" && !strings.Contains(tool.Description, "up to 3 years each way, then say which years were searched") {
			t.Errorf("the description would have Claude look for ever: %q", tool.Description)
		}
	}
}

func TestFindEventsSaysWhichTimesItSearched(t *testing.T) {
	find := func(f *fakeCalendar, args map[string]any) (out findEventsOut) {
		res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_find_events", args)
		decode(t, res, &out)
		return out
	}
	out := find(&fakeCalendar{}, map[string]any{"text": "dentist"})
	for _, want := range []string{"2026-01-02T12:00:00Z to 2026-02-01T12:00:00Z", "were not searched", "give from and to", "3 years each way", "say which years"} {
		if !strings.Contains(out.Note, want) {
			t.Errorf("nothing found: the note %q lacks %q", out.Note, want)
		}
	}
	if out = find(&fakeCalendar{}, paged[findEventsIn](t, "calendar_find_events", map[string]any{"text": "dentist", "cursor": "2026-01-02T12:00:00Z 2026-02-01T12:00:00Z c"})); !strings.Contains(out.Note, "nothing more was found after the earlier pages") {
		t.Errorf("empty last page: %q", out.Note)
	}
	out = find(&fakeCalendar{events: []eventkit.Event{{ID: "a"}}}, map[string]any{})
	if full := find(&fakeCalendar{events: []eventkit.Event{{ID: "a"}}, next: "n"}, map[string]any{}); !strings.Contains(full.Note, "pass next as cursor") {
		t.Errorf("a full page: %q", full.Note)
	}
	if out.Note != "" || out.From.IsZero() || out.To.Sub(out.From) != 30*24*time.Hour {
		t.Errorf("found: %+v", out)
	}
}

func TestFindEventsCapsTheLimitAndKeepsTheGivenRange(t *testing.T) {
	f := &fakeCalendar{}
	res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_find_events",
		map[string]any{"from": "2026-03-01T00:00:00+01:00", "to": "2026-03-08T00:00:00+01:00", "limit": 5000})
	var out findEventsOut
	decode(t, res, &out)
	if f.gotLimit != maxFindLimit || out.Next != "" || out.Events == nil {
		t.Errorf("limit %d, next %q, events %v", f.gotLimit, out.Next, out.Events)
	}
	if _, off := f.gotFrom.Zone(); off != 3600 || f.gotTo.Sub(f.gotFrom) != 7*24*time.Hour {
		t.Errorf("range %v to %v", f.gotFrom, f.gotTo)
	}
}

func TestATimeWithoutAZoneIsRefusedInPlainWords(t *testing.T) {
	f := &fakeCalendar{}
	res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_find_events", map[string]any{"from": "2026-03-01T09:00:00"})
	if !res.IsError || !strings.Contains(res.text(), "RFC 3339") || !strings.Contains(res.text(), "from") {
		t.Errorf("result %v %q", res.IsError, res.text())
	}
	if !f.gotFrom.IsZero() || len(entries) != 1 || entries[0].Outcome != audit.OutcomeRefused {
		t.Errorf("store reached %v, audit %+v", f.gotFrom, entries)
	}
}

func TestAMissingPermissionNamesWhatToGrant(t *testing.T) {
	f := &fakeCalendar{err: &eventkit.PermissionError{Permission: "Calendars"}}
	res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_list_calendars", map[string]any{})
	if !res.IsError || !strings.Contains(res.text(), "Calendars") {
		t.Errorf("result %q", res.text())
	}
}

func TestCreateEventMapsItsArgumentsAndIsAudited(t *testing.T) {
	f := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1", Title: "Standup"}}
	res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_create_event", map[string]any{
		"title": "Standup", "start": "2026-03-02T09:00:00Z", "calendarId": "cal1", "alarms": []int{10},
		"recurrence": map[string]any{"frequency": "weekly", "until": "2026-06-01T00:00:00Z"},
	})
	var out eventOut
	decode(t, res, &out)
	in := f.gotCreate
	if in.Title != "Standup" || in.CalendarID != "cal1" || in.Start != "2026-03-02T09:00:00Z" || in.End != "" || len(in.Alarms) != 1 ||
		in.Recurrence == nil || in.Recurrence.Frequency != "weekly" || in.Recurrence.Until == nil {
		t.Errorf("input %+v", in)
	}
	if len(entries) != 1 || entries[0].Tool != "calendar_create_event" || len(entries[0].ItemIDs) != 1 || entries[0].ItemIDs[0] != "ev1" || entries[0].Deleted {
		t.Errorf("audit %+v", entries)
	}
}

func TestAllDayEventTakesPlainDates(t *testing.T) {
	f := &fakeCalendar{}
	callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_create_event", map[string]any{"title": "Holiday", "start": "2026-08-01", "allDay": true})
	if f.gotCreate.Start != "2026-08-01" || !f.gotCreate.AllDay {
		t.Errorf("input %+v", f.gotCreate)
	}
}

func TestUpdateRecurringEventReachesTheChosenOccurrence(t *testing.T) {
	tests := []struct {
		name     string
		args     map[string]any
		wantSpan eventkit.Span
	}{
		{"default is this one", map[string]any{"id": "ev1", "occurrence": "2026-03-09T09:00:00Z", "title": "Sync"}, eventkit.ThisEvent},
		{"all is this and later ones", map[string]any{"id": "ev1", "occurrence": "2026-03-09T09:00:00Z", "title": "Sync", "span": "all"}, eventkit.FutureEvents},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1"}}
			res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_update_event", tt.args)
			var out eventOut
			decode(t, res, &out)
			if f.gotSpan != tt.wantSpan || f.gotID != "ev1" || f.gotOcc == nil || f.gotOcc.Hour() != 9 {
				t.Errorf("span %q id %q occurrence %v", f.gotSpan, f.gotID, f.gotOcc)
			}
			if f.gotPatch.Title == nil || *f.gotPatch.Title != "Sync" || f.gotPatch.Start != "" || f.gotPatch.Alarms != nil {
				t.Errorf("patch %+v", f.gotPatch)
			}
			if len(entries) != 1 || entries[0].Deleted || entries[0].ItemIDs[0] != "ev1" {
				t.Errorf("audit %+v", entries)
			}
			if wantWord := map[bool]string{true: "all", false: "this"}[tt.args["span"] == "all"]; entries[0].Span != wantWord {
				t.Errorf("audit span %q, want %q", entries[0].Span, wantWord)
			}
		})
	}
}

func TestUpdateEventTellsAnEmptyAlarmListFromNoAlarmList(t *testing.T) {
	f := &fakeCalendar{}
	callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_update_event", map[string]any{"id": "ev1", "alarms": []int{}})
	if f.gotPatch.Alarms == nil || len(f.gotPatch.Alarms) != 0 {
		t.Errorf("alarms %#v: an empty list must remove the alarms", f.gotPatch.Alarms)
	}
}

func TestUpdateEventRefusesABadSpan(t *testing.T) {
	f := &fakeCalendar{}
	res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_update_event", map[string]any{"id": "ev1", "title": "x", "span": "forever"})
	if !res.IsError || !strings.Contains(res.text(), "span") || f.gotID != "" {
		t.Errorf("result %q, store reached %q", res.text(), f.gotID)
	}
}

func TestAddAttendeesReachesTheChosenOccurrenceAndCountsWhoWasInvited(t *testing.T) {
	args := map[string]any{"id": "ev1", "occurrence": "2026-03-09T09:00:00Z", "span": "all",
		"attendees": []map[string]any{{"email": "sam@example.com", "name": "Sam Example"}, {"email": "pat@example.org"}}}
	for wantCount, fail := range map[int]error{1: nil, 2: errors.New("boom")} { // only the new ones, or all when it may have gone out
		f := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1"}, err: fail}
		res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_add_attendees", args)
		if res.IsError != (fail != nil) {
			t.Fatalf("error %v: %s", res.IsError, res.text())
		}
		want := []eventkit.Invitee{{Email: "sam@example.com", Name: "Sam Example"}, {Email: "pat@example.org"}}
		if f.gotID != "ev1" || f.gotOcc == nil || !f.gotOcc.Equal(time.Date(2026, 3, 9, 9, 0, 0, 0, time.UTC)) ||
			f.gotSpan != eventkit.FutureEvents || !slices.Equal(f.gotPeople, want) {
			t.Errorf("store got %q %v %q %+v", f.gotID, f.gotOcc, f.gotSpan, f.gotPeople)
		}
		if len(entries) != 1 || entries[0].Recipients != wantCount || entries[0].Span != "all" || !slices.Equal(entries[0].ItemIDs, []string{"ev1"}) {
			t.Errorf("audit %+v", entries)
		}
	}
}

func TestDeleteEventNamesWhatWasDeletedAndIsAuditedAsPermanent(t *testing.T) {
	f := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1", Title: "Dentist"}}
	res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_delete_event",
		map[string]any{"id": "ev1", "occurrence": "2026-03-09T09:00:00Z", "span": "all"})
	var out struct {
		Deleted   eventkit.Event
		Span      string
		Permanent bool
	}
	decode(t, res, &out)
	if out.Deleted.Title != "Dentist" || out.Span != "all" || !out.Permanent {
		t.Errorf("result %+v", out)
	}
	if f.gotSpan != eventkit.FutureEvents || f.gotOcc == nil {
		t.Errorf("span %q occurrence %v", f.gotSpan, f.gotOcc)
	}
	if len(entries) != 1 || !entries[0].Deleted || !entries[0].Permanent || entries[0].ItemIDs[0] != "ev1" || entries[0].Span != "all" {
		t.Errorf("audit %+v", entries)
	}
}

func TestAFailedDeleteIsNotAuditedAsDeleted(t *testing.T) {
	f := &fakeCalendar{err: context.DeadlineExceeded}
	res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_delete_event", map[string]any{"id": "ev1"})
	if !res.IsError || !strings.Contains(res.text(), "check whether it was done") {
		t.Errorf("result %q", res.text())
	}
	if len(entries) != 1 || entries[0].Deleted || entries[0].Outcome == audit.OutcomeOK {
		t.Errorf("audit %+v", entries)
	}
}

func TestAFailedSpanCallStillAuditsItsSpan(t *testing.T) {
	for name, args := range map[string]map[string]any{
		"calendar_delete_event": {"id": "ev1", "span": "all"},
		"calendar_update_event": {"id": "ev1", "title": "x", "span": "all"},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeCalendar{err: context.DeadlineExceeded}
			res, entries := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), name, args)
			if !res.IsError || len(entries) != 1 || entries[0].Span != "all" || entries[0].ItemIDs[0] != "ev1" {
				t.Errorf("result %q audit %+v", res.text(), entries)
			}
		})
	}
}

func TestEveryOptionOfAnEventReachesTheStore(t *testing.T) {
	f := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1", Also: "not all was kept"}}
	args := map[string]any{"start": "2026-03-02T18:00:00", "end": "2026-03-02T19:00:00", "timeZone": "Europe/Dublin",
		"recurrence": map[string]any{"frequency": "monthly", "until": "2026-12-31", "weekdays": []string{"last friday"}, "setPositions": []int{-2}},
		"travelTime": 40, "alarms": []int{120, -5}, "alarmsAt": []string{"2026-03-01T08:00:00+00:00"}, "availability": "free", "privacy": "private",
		"place": map[string]any{"title": "Office", "latitude": 53.5, "longitude": -6.5, "radius": 150}}
	check := func(tool string, p eventkit.EventPlan) {
		t.Helper()
		if p.Start != "2026-03-02T18:00:00" || p.End != "2026-03-02T19:00:00" || p.TravelTime == nil || *p.TravelTime != 40 ||
			!slices.Equal(p.Alarms, []int{120, -5}) || len(p.AlarmsAt) != 1 || p.Availability != "free" || p.Privacy != "private" {
			t.Errorf("%s: plan %+v", tool, p)
		}
		if r := p.Recurrence; r == nil || r.LastDay != "2026-12-31" || !slices.Equal(r.Weekdays, []string{"last friday"}) || !slices.Equal(r.SetPositions, []int{-2}) {
			t.Errorf("%s: recurrence %+v", tool, r)
		}
		if p.Place == nil || p.Place.Title != "Office" || *p.Place.Latitude != 53.5 || p.Place.Radius != 150 {
			t.Errorf("%s: place %+v", tool, p.Place)
		}
	}
	args["title"] = "Dentist"
	res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_create_event", args)
	check("create", f.gotCreate.EventPlan)
	var out eventOut
	if decode(t, res, &out); out.Note != "not all was kept" {
		t.Errorf("note %q", out.Note)
	}
	args["id"], args["clearRecurrence"] = "ev1", true
	callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_update_event", args)
	check("update", f.gotPatch.EventPlan)
	if !f.gotPatch.ClearRecurrence || *f.gotPatch.TimeZone != "Europe/Dublin" {
		t.Errorf("patch %+v", f.gotPatch)
	}
	callWith(t, CalendarTools(f, noPlaces, EventFiles{}), "calendar_update_event", map[string]any{"id": "ev1", "title": "Doctor"})
	if p := f.gotPatch; p.Alarms != nil || p.AlarmsAt != nil || p.TravelTime != nil || p.Recurrence != nil || p.Place != nil || p.Location != nil || p.Start != "" || p.Privacy+p.Availability != "" || p.ClearRecurrence {
		t.Errorf("a new title touched more: %+v", p)
	}
}

func TestThePlaceOfAnEventComesWithItsAddress(t *testing.T) {
	hall := places.Place{Name: "Example Hall", Address: "1 Park Road, Springfield", Latitude: 53.5, Longitude: -6.5, Interest: true, Town: "Springfield"}
	house := places.Place{Name: "1 Park Road", Address: "1 Park Road, Springfield", Latitude: 53.5, Longitude: -6.5, Number: "1", Town: "Springfield"}
	for asked, c := range map[string]struct {
		found places.Place
		want  string
	}{"Example Hall, Springfield": {hall, "Example Hall\n1 Park Road, Springfield"}, "1 Park Road, Springfield": {house, "1 Park Road, Springfield"}} {
		f := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1"}}
		find := func(context.Context, string) ([]places.Place, error) { return []places.Place{c.found}, nil }
		res, _ := callWith(t, CalendarTools(f, find, EventFiles{}), "calendar_create_event", map[string]any{"title": "Fair", "start": "2026-03-02T09:00:00Z", "place": map[string]any{"address": asked}})
		var out eventOut
		if decode(t, res, &out); f.gotCreate.Place == nil || f.gotCreate.Place.Title != c.want || !strings.Contains(out.MatchedPlace, "latitude 53.5") {
			t.Errorf("%s: place %+v, matched %q", asked, f.gotCreate.Place, out.MatchedPlace)
		}
	}
	f := &fakeCalendar{}
	find := func(context.Context, string) ([]places.Place, error) { return []places.Place{hall, house}, nil }
	res, _ := callWith(t, CalendarTools(f, find, EventFiles{}), "calendar_update_event", map[string]any{"id": "ev1", "place": map[string]any{"address": "Example Hall"}})
	if !res.IsError || !strings.Contains(res.text(), "nothing was saved") || f.gotID != "" {
		t.Errorf("an unclear place: %q, store reached %q", res.text(), f.gotID)
	}
}

func TestAChangeToARepeatIsAskedFromWhichDateOn(t *testing.T) {
	from := eventkit.FromWhen{First: "2024-01-08", Next: "2026-12-28T18:00:00+01:00"}
	for tool, args := range map[string]map[string]any{"calendar_update_event": {"id": "ev1", "span": "all", "clearRecurrence": true}, "calendar_delete_event": {"id": "ev1", "span": "all"}} {
		res, entries := callWith(t, CalendarTools(&fakeCalendar{err: from}, noPlaces, EventFiles{}), tool, args)
		for _, want := range []string{"nothing was changed", "since 2024-01-08;", "2026-12-28T18:00:00+01:00", "tell the owner"} {
			if !res.IsError || !strings.Contains(res.text(), want) || entries[0].Outcome != audit.OutcomeRefused {
				t.Errorf("%s: no %q in %q, audit %+v", tool, want, res.text(), entries)
			}
		}
	}
	res, _ := callWith(t, CalendarTools(&fakeCalendar{returnedEv: eventkit.Event{ID: "ev1", Also: "later ones are gone"}}, noPlaces, EventFiles{}), "calendar_delete_event", map[string]any{"id": "ev1", "span": "all"})
	var out eventDeletedOut
	if decode(t, res, &out); out.Note != "later ones are gone" {
		t.Errorf("note %q", out.Note)
	}
}

func TestThePlaceSaysThatMacOSMayAddAnAlertOfItsOwn(t *testing.T) {
	for _, tool := range listTools(t, CalendarTools(&fakeCalendar{}, noPlaces, EventFiles{})) {
		b, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"place":`) && !strings.Contains(string(b), "macOS may add its own time-to-leave alert") {
			t.Errorf("%s does not say so", tool.Name)
		}
	}
}

func TestTakingThePastAlongNeedsTheWordForIt(t *testing.T) {
	past := eventkit.FromWhen{First: "2024-01-08", Next: "2026-12-28", Past: true}
	for tool, args := range map[string]map[string]any{"calendar_update_event": {"clearRecurrence": true}, "calendar_delete_event": {}} {
		args["id"], args["span"], args["occurrence"] = "ev1", "all", "2024-01-08"
		f := &fakeCalendar{err: past}
		res, _ := callWith(t, CalendarTools(f, noPlaces, EventFiles{}), tool, args)
		for _, want := range []string{"nothing was changed", "first occurrence", "2024-01-08", "2026-12-28", "wholeHistory true"} {
			if !strings.Contains(res.text(), want) {
				t.Errorf("%s: no %q in %q", tool, want, res.text())
			}
		}
		if f.gotOcc == nil || !f.gotOcc.Equal(time.Date(2024, 1, 8, 0, 0, 0, 0, time.Local)) || f.gotHistory || f.gotPatch.WholeHistory {
			t.Errorf("%s: occurrence %v, history %v", tool, f.gotOcc, f.gotHistory || f.gotPatch.WholeHistory)
		}
		args["wholeHistory"] = true
		callWith(t, CalendarTools(f, noPlaces, EventFiles{}), tool, args)
		if !f.gotHistory && !f.gotPatch.WholeHistory {
			t.Errorf("%s: the word did not reach the store", tool)
		}
	}
	res, _ := callWith(t, CalendarTools(&fakeCalendar{returnedEv: eventkit.Event{ID: "ev1", Also: "this is the first occurrence"}}, noPlaces, EventFiles{}), "calendar_read_event", map[string]any{"id": "ev1"})
	var out readEventOut
	if decode(t, res, &out); out.Note != "this is the first occurrence" {
		t.Errorf("note %q", out.Note)
	}
}
