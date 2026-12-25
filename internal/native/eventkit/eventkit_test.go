package eventkit

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/paging"
)

const allowed = `{"result":{"events":3,"reminders":3}}`

type fakeBridge struct {
	status  string
	replies map[string]string
	first   map[string][]string // what an operation answers before its reply, one a call
	ops     []string
	args    map[string]map[string]any
}

func newFake(replies map[string]string) (*fakeBridge, *Store) {
	f := &fakeBridge{status: allowed, replies: replies, args: map[string]map[string]any{}}
	return f, newStore(f.invoke)
}

func (f *fakeBridge) invoke(raw string) string {
	var r struct {
		Op   string
		Args map[string]any
	}
	_ = json.Unmarshal([]byte(raw), &r)
	if r.Op == "status" {
		return f.status
	}
	f.ops = append(f.ops, r.Op)
	f.args[r.Op] = r.Args
	if early := f.first[r.Op]; len(early) > 0 {
		f.first[r.Op] = early[1:]
		return early[0]
	}
	if out, ok := f.replies[r.Op]; ok {
		return out
	}
	return `{"result":null}`
}

func day(m time.Month, d, h int) time.Time { return time.Date(2026, m, d, h, 0, 0, 0, time.UTC) }

func at(t time.Time) When { return When(t.Format(time.RFC3339)) }

func TestMissingPermissionIsNamedAndNothingElseRuns(t *testing.T) {
	for _, st := range []string{`{"result":{"events":0,"reminders":2}}`, `{"result":{"events":2,"reminders":4}}`} {
		f, s := newFake(nil)
		f.status = st
		_, calErr := s.Calendars(t.Context())
		_, remErr := s.ReminderLists(t.Context())
		var cal, rem *PermissionError
		if !errors.As(calErr, &cal) && !errors.As(remErr, &rem) {
			t.Fatalf("no permission error for %s", st)
		}
		if cal != nil && cal.MissingPermission() != "Calendars" {
			t.Errorf("calendar permission = %q", cal.MissingPermission())
		}
		if rem != nil && rem.MissingPermission() != "Reminders" {
			t.Errorf("reminder permission = %q", rem.MissingPermission())
		}
		if len(f.ops) != 0 {
			t.Errorf("bridge ran %v without permission", f.ops)
		}
	}
}

func TestRequestAccessNamesTheDeniedPermission(t *testing.T) {
	_, s := newFake(map[string]string{"requestAccess": `{"result":{"events":true,"reminders":false}}`})
	var pe *PermissionError
	if err := s.RequestAccess(context.Background()); !errors.As(err, &pe) || pe.MissingPermission() != "Reminders" {
		t.Fatalf("err = %v", err)
	}
}

func TestBridgeErrorsAndGarbageBecomeShortErrors(t *testing.T) {
	_, s := newFake(map[string]string{"calendars": `{"error":"event not found"}`, "reminderLists": `not json`})
	if _, err := s.Calendars(t.Context()); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	if _, err := s.ReminderLists(t.Context()); err == nil {
		t.Error("garbage reply was accepted")
	}
}

func TestEventsRangeIsChecked(t *testing.T) {
	_, s := newFake(map[string]string{"events": `{"result":{"items":[]}}`})
	from := day(1, 1, 0)
	cases := map[string][2]time.Time{
		"zero":     {{}, from},
		"reversed": {from, from.Add(-time.Hour)},
		"too long": {from, from.Add(367 * 24 * time.Hour)},
	}
	for name, c := range cases {
		if _, _, err := s.Events(context.Background(), c[0], c[1], nil, "", 0, ""); err == nil {
			t.Errorf("%s: range accepted", name)
		}
	}
	if _, _, err := s.Events(context.Background(), from, from.Add(366*24*time.Hour), nil, "", 0, ""); err != nil {
		t.Errorf("366 days refused: %v", err)
	}
}

const eventsReply = `{"result":{"next":{"at":1772668800,"id":"c"},"items":[
 {"id":"a","calendarId":"c1","calendarTitle":"Home","title":"Team lunch","start":"2026-03-01T12:00:00Z","end":"2026-03-01T13:00:00Z","location":"Cafe DENTIST row"},
 {"id":"b","calendarId":"c1","calendarTitle":"Home","title":"Dentist","start":"2026-03-02T09:00:00Z","end":"2026-03-02T10:00:00Z","timeZone":"Europe/Dublin","notes":"bring card"},
 {"id":"c","calendarId":"c1","calendarTitle":"Home","title":"Holiday","start":"2026-03-05","end":"2026-03-06","allDay":true,
  "recurrences":[{"frequency":"weekly","interval":2,"count":4}],
  "attendees":[{"name":"Sam Example","email":"sam@example.com","role":"required","status":"accepted"}],
  "organiser":{"name":"Pat Example","email":"pat@example.org","role":"chair","status":"accepted"}}]}}`

func TestEventsAreDecodedAndGoOnFromTheirCursor(t *testing.T) {
	f, s := newFake(map[string]string{"events": eventsReply})
	all, next, err := s.Events(context.Background(), day(3, 1, 0), day(4, 1, 0), nil, "", 0, "")
	if err != nil || len(all) != 3 || all[0].ID != "a" || all[2].ID != "c" || next == "" {
		t.Fatalf("all = %+v, %v", all, err)
	}
	h := all[2]
	if !h.AllDay || h.Start.Format("2006-01-02 15:04") != "2026-03-05 00:00" || h.Start.Location() != time.Local {
		t.Errorf("all-day start = %v", h.Start)
	}
	if h.Recurrence == nil || h.Recurrence.Interval != 2 || h.Recurrence.Count != 4 {
		t.Errorf("recurrence = %+v", h.Recurrence)
	}
	if len(h.Attendees) != 1 || h.Attendees[0].Email != "sam@example.com" || h.Organiser == nil || h.Organiser.Email != "pat@example.org" {
		t.Errorf("people = %+v %+v", h.Attendees, h.Organiser)
	}
	if got := all[1].Start.Location().String(); got != "Europe/Dublin" {
		t.Errorf("zone = %s", got)
	}

	f.replies["events"] = `{"result":{"items":[]}}`
	if es, last, err := s.Events(context.Background(), day(3, 1, 0), day(4, 1, 0), nil, "", 0, next); err != nil || len(es) != 0 || last != "" {
		t.Errorf("last page = %v %q %v", es, last, err)
	}
	if after, _ := f.args["events"]["after"].(map[string]any); after["at"] != float64(1772668800) || after["id"] != "c" {
		t.Errorf("went on after %v", f.args["events"]["after"])
	}
	if _, _, err := s.Events(context.Background(), day(3, 1, 0), day(4, 1, 0), nil, "", 0, "?"); !errors.Is(err, paging.ErrCursor) {
		t.Errorf("bad cursor: %v", err)
	}
}

// draftPages runs a query over made-up items in the real bridge, and returns the titles on each page.
func draftPages(t *testing.T, args map[string]any) (pages [][]string) {
	t.Helper()
	body, err := json.Marshal(request{Op: "draftPages", Args: args})
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Result []struct{ Items []struct{ Title string } }
		Error  string
	}
	if err := json.Unmarshal([]byte(nativeInvoke(string(body))), &out); err != nil || out.Error != "" {
		t.Fatalf("%v %s", err, out.Error)
	}
	for _, p := range out.Result {
		titles := []string{}
		for _, i := range p.Items {
			titles = append(titles, i.Title)
		}
		pages = append(pages, titles)
	}
	return pages
}

func TestEventPagesHoldEachMatchOnceInOrder(t *testing.T) {
	var events []map[string]any
	add := func(title, start, location, notes string) {
		events = append(events, map[string]any{"title": title, "start": start, "end": start, "location": location, "notes": notes})
	}
	add("late", "2026-03-09T09:00:00Z", "Cafe\u0301", "")
	for range 5 { // at one time, so that only the id tells them apart
		add("same", "2026-03-02T09:00:00Z", "", "at the CAF\u00c9")
	}
	add("caf\u00e9", "2026-03-01T09:00:00Z", "", "")
	add("other", "2026-03-03T09:00:00Z", "", "")
	for _, limit := range []int{1, 2, 7, 8} {
		var all []string
		pages := draftPages(t, map[string]any{"events": events, "text": "caf\u00e9", "limit": limit})
		for i, p := range pages {
			if len(p) > limit || len(p) < limit && i < len(pages)-1 {
				t.Errorf("limit %d: page %d has %d", limit, i, len(p))
			}
			all = append(all, p...)
		}
		if !slices.Equal(all, []string{"caf\u00e9", "same", "same", "same", "same", "same", "late"}) || len(pages) != (7+limit-1)/limit {
			t.Errorf("limit %d: %q", limit, pages)
		}
	}
}

func TestCreateEventRefusesBadInputWithoutCallingTheBridge(t *testing.T) {
	f, s := newFake(nil)
	nine := at(day(3, 1, 9))
	bad := map[string]EventInput{
		"empty title":   {Title: "  ", EventPlan: EventPlan{Start: nine}},
		"no start":      {Title: "x"},
		"ends first":    {Title: "x", EventPlan: EventPlan{Start: nine, End: at(day(3, 1, 8))}},
		"bad alarm":     {Title: "x", EventPlan: EventPlan{Start: nine, Alarms: []int{-maxAlarmMin - 1}}},
		"bad frequency": {Title: "x", EventPlan: EventPlan{Start: nine, Recurrence: &Recurrence{Frequency: "hourly"}}},
		"count + until": {Title: "x", EventPlan: EventPlan{Start: nine, Recurrence: &Recurrence{Frequency: "daily", Count: 2, Until: &time.Time{}}}},
		"a day, timed":  {Title: "x", EventPlan: EventPlan{Start: "2026-03-01"}},
		"words":         {Title: "x", EventPlan: EventPlan{Start: "tomorrow"}},
		"two forms":     {Title: "x", EventPlan: EventPlan{Start: nine, End: "2026-03-01T10:00:00"}},
		"two places":    {Title: "x", Location: "Office", EventPlan: EventPlan{Start: nine, Place: office()}},
		"availability":  {Title: "x", EventPlan: EventPlan{Start: nine, Availability: "asleep"}},
		"privacy":       {Title: "x", EventPlan: EventPlan{Start: nine, Privacy: "secret"}},
		"travel time":   {Title: "x", EventPlan: EventPlan{Start: nine, TravelTime: ptr(-1)}},
	}
	for name, in := range bad {
		if _, err := s.CreateEvent(t.Context(), in); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(f.ops) != 0 {
		t.Errorf("bridge ran %v", f.ops)
	}
}

func TestCreateEventSendsRecurrenceAlarmsAndAllDayDates(t *testing.T) {
	f, s := newFake(map[string]string{"createEvent": `{"result":{"id":"n","title":"Trip"}}`})
	until := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	_, err := s.CreateEvent(t.Context(), EventInput{Title: "Trip", AllDay: true,
		EventPlan: EventPlan{Start: "2026-03-01", Recurrence: &Recurrence{Frequency: "Monthly", Until: &until}, Alarms: []int{15, 60}}})
	if err != nil {
		t.Fatal(err)
	}
	a := f.args["createEvent"]
	if a["start"] != "2026-03-01" || a["end"] != "2026-03-01" || a["allDay"] != true {
		t.Errorf("args = %v", a)
	}
	rec := a["recurrence"].(map[string]any)
	if rec["frequency"] != "monthly" || rec["interval"] != float64(1) || rec["until"] != "2026-12-01T00:00:00Z" {
		t.Errorf("recurrence = %v", rec)
	}
	if got := a["alarms"].([]any); len(got) != 2 {
		t.Errorf("alarms = %v", got)
	}
}

func TestUpdateEventSendsOnlyWhatChangedAndRefusesEmptyPatches(t *testing.T) {
	f, s := newFake(map[string]string{"updateEvent": `{"result":{"id":"e"}}`})
	if _, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{}, ThisEvent); err == nil {
		t.Error("empty patch accepted")
	}
	if _, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{Title: ptr(" ")}, ThisEvent); err == nil {
		t.Error("blank title accepted")
	}
	if _, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{Title: ptr("x")}, Span("forever")); err == nil {
		t.Error("bad span accepted")
	}
	occ := day(3, 8, 9)
	if _, err := s.UpdateEvent(t.Context(), "e", &occ, EventPatch{Location: ptr("")}, FutureEvents); err != nil {
		t.Fatal(err)
	}
	a := f.args["updateEvent"]
	if a["location"] != "" || a["span"] != "future" || a["occurrence"] != "2026-03-08T09:00:00Z" {
		t.Errorf("args = %v", a)
	}
	if _, has := a["title"]; has {
		t.Error("untouched title was sent")
	}
}

func TestDeleteEventReturnsWhatWasDeleted(t *testing.T) {
	_, s := newFake(map[string]string{"deleteEvent": `{"result":{"id":"e","title":"Old","start":"2026-03-01T09:00:00Z","end":"2026-03-01T10:00:00Z"}}`})
	e, err := s.DeleteEvent(t.Context(), "e", nil, ThisEvent, false)
	if err != nil || e.Title != "Old" {
		t.Fatalf("%+v %v", e, err)
	}
	if _, err := s.DeleteEvent(t.Context(), "", nil, ThisEvent, false); err == nil {
		t.Error("empty id accepted")
	}
}

func TestParseSpan(t *testing.T) {
	for in, want := range map[string]Span{"": ThisEvent, "this": ThisEvent, "ALL": FutureEvents, "future": FutureEvents} {
		if got, err := ParseSpan(in); err != nil || got != want {
			t.Errorf("%q = %q, %v", in, got, err)
		}
	}
	if _, err := ParseSpan("some"); err == nil {
		t.Error("unknown span accepted")
	}
}

func TestRemindersAreDecodedAndGoOnFromTheirCursor(t *testing.T) {
	f, s := newFake(map[string]string{"reminders": `{"result":{"next":{"at":9223372036854775807,"id":"2"},"items":[
 {"id":"3","title":"Call mum","due":"2026-03-05"},
 {"id":"2","title":"Buy milk","completed":true,"completionDate":"2026-03-01T08:00:00Z"}]}}`})
	rs, next, err := s.FindReminders(t.Context(), nil, "", nil, nil, nil, 0, "")
	if err != nil || len(rs) != 2 || !rs[0].Due.AllDay() || rs[1].CompletionDate == nil || next == "" {
		t.Fatalf("%+v %q %v", rs, next, err)
	}
	f.replies["reminders"] = `{"result":{"items":[]}}`
	if _, last, err := s.FindReminders(t.Context(), nil, "", nil, nil, nil, 0, next); err != nil || last != "" {
		t.Errorf("last page: %q %v", last, err)
	}
	if after, _ := f.args["reminders"]["after"].(map[string]any); after["at"] != float64(math.MaxInt64) || after["id"] != "2" {
		t.Errorf("went on after %v", f.args["reminders"]["after"])
	}
	if _, _, err := s.FindReminders(t.Context(), nil, "", nil, nil, nil, 0, "?"); !errors.Is(err, paging.ErrCursor) {
		t.Errorf("bad cursor: %v", err)
	}
}

func TestReminderPagesHoldEachMatchOnceInOrder(t *testing.T) {
	reminders := []map[string]any{{"title": "undated rent"}, {"title": "undated", "notes": "the RENT"}, {"title": "later rent", "due": "2026-03-10T09:00:00Z"}, {"title": "milk", "due": "2026-03-01"}}
	for range 4 { // at one time, so that only the id tells them apart
		reminders = append(reminders, map[string]any{"title": "rent", "due": "2026-03-05"})
	}
	pages := func(args map[string]any) []string {
		args["reminders"] = reminders
		return slices.Concat(draftPages(t, args)...)
	}
	for limit := 1; limit < 9; limit++ {
		got := pages(map[string]any{"text": "rent", "limit": limit})
		slices.Sort(got[min(5, len(got)):]) // two undated ones have no order but their ids
		if want := []string{"rent", "rent", "rent", "rent", "later rent", "undated", "undated rent"}; !slices.Equal(got, want) {
			t.Errorf("limit %d: %q", limit, got)
		}
	}
	if got := pages(map[string]any{"limit": 9, "dueFrom": "2026-03-06T00:00:00Z"}); !slices.Equal(got, []string{"later rent"}) {
		t.Errorf("due from drops undated and earlier ones: %q", got)
	}
}

func TestReminderInputIsChecked(t *testing.T) {
	f, s := newFake(map[string]string{"createReminder": `{"result":{"id":"r"}}`, "updateReminder": `{"result":{"id":"r"}}`})
	if _, err := s.CreateReminder(t.Context(), ReminderInput{Title: ""}); err == nil {
		t.Error("empty title accepted")
	}
	if _, err := s.CreateReminder(t.Context(), ReminderInput{Title: "x", Priority: 10}); err == nil {
		t.Error("priority 10 accepted")
	}
	if _, err := s.UpdateReminder(t.Context(), "r", ReminderPatch{}); err == nil {
		t.Error("empty patch accepted")
	}
	if len(f.ops) != 0 {
		t.Errorf("bridge ran %v", f.ops)
	}
	if _, err := s.CreateReminder(t.Context(), ReminderInput{Title: "x", ReminderPlan: ReminderPlan{Due: "2026-03-05"}}); err != nil {
		t.Fatal(err)
	}
	if got := f.args["createReminder"]["due"]; got != "2026-03-05" {
		t.Errorf("due = %v", got)
	}
	if _, err := s.CompleteReminder(t.Context(), "r", false, nil); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.args["updateReminder"]["completed"]; !ok || got != false {
		t.Errorf("completing to false was not sent: %v", f.args["updateReminder"])
	}
	if _, err := s.UpdateReminder(t.Context(), "r", ReminderPatch{ClearDue: true}); err != nil {
		t.Fatal(err)
	}
	if got, ok := f.args["updateReminder"]["due"]; !ok || got != "" {
		t.Errorf("clear due not sent: %v", f.args["updateReminder"])
	}
}

func TestCancelledContextStopsWaiting(t *testing.T) {
	block := make(chan string)
	s := newStore(func(raw string) string {
		if strings.Contains(raw, `"status"`) {
			return allowed
		}
		return <-block
	})
	defer close(block)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.FindReminders(ctx, nil, "", nil, nil, nil, 0, ""); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestLiveListsCalendars(t *testing.T) {
	if os.Getenv("ICLOUD_MCP_LIVE") != "1" {
		t.Skip("set ICLOUD_MCP_LIVE=1 to read the real calendar list")
	}
	cs, err := New().Calendars(t.Context())
	var pe *PermissionError
	if errors.As(err, &pe) {
		t.Skipf("grant %s access first", pe.MissingPermission())
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d calendars", len(cs))
}

func TestBridgeConditionsAreSentinels(t *testing.T) {
	for msg, want := range map[string]error{
		"event not found":       ErrNotFound,
		"reminder not found":    ErrNotFound,
		"calendar is read-only": ErrReadOnly,
		"unknown calendar":      ErrNoCalendar,

		"this event repeats; say which occurrence": ErrNeedsOccurrence,
	} {
		_, s := newFake(map[string]string{"calendars": `{"error":"` + msg + `"}`})
		if _, err := s.Calendars(t.Context()); !errors.Is(err, want) {
			t.Errorf("%q: err = %v", msg, err)
		}
	}
}

func TestEveryOperationGivesUpWhenItsContextEnds(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	s := newStore(func(raw string) string {
		if strings.Contains(raw, `"status"`) {
			return allowed
		}
		<-release
		return `{"result":null}`
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	ops := map[string]func() error{
		"calendars": func() error { _, err := s.Calendars(ctx); return err },
		"event":     func() error { _, err := s.Event(ctx, "e", nil); return err },
		"create event": func() error {
			_, err := s.CreateEvent(ctx, EventInput{Title: "x", EventPlan: EventPlan{Start: at(day(3, 1, 9))}})
			return err
		},
		"update event": func() error {
			_, err := s.UpdateEvent(ctx, "e", nil, EventPatch{Title: ptr("y")}, ThisEvent)
			return err
		},
		"delete event":   func() error { _, err := s.DeleteEvent(ctx, "e", nil, ThisEvent, false); return err },
		"reminder lists": func() error { _, err := s.ReminderLists(ctx); return err },
		"create rem":     func() error { _, err := s.CreateReminder(ctx, ReminderInput{Title: "x"}); return err },
		"update rem":     func() error { _, err := s.UpdateReminder(ctx, "r", ReminderPatch{Title: ptr("y")}); return err },
		"complete rem":   func() error { _, err := s.CompleteReminder(ctx, "r", true, nil); return err },
		"delete rem":     func() error { _, err := s.DeleteReminder(ctx, "r"); return err },
	}
	for name, op := range ops {
		if err := op(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSpanAllReachesTheBridgeAsFuture(t *testing.T) {
	f, s := newFake(map[string]string{"updateEvent": `{"result":{"id":"e"}}`, "deleteEvent": `{"result":{"id":"e"}}`})
	occ := day(3, 8, 9)
	if _, err := s.UpdateEvent(t.Context(), "e", &occ, EventPatch{Title: ptr("x")}, Span("all")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteEvent(t.Context(), "e", &occ, Span("all"), false); err != nil {
		t.Fatal(err)
	}
	if f.args["updateEvent"]["span"] != "future" || f.args["deleteEvent"]["span"] != "future" {
		t.Errorf("args = %v %v", f.args["updateEvent"], f.args["deleteEvent"])
	}
}

func TestAnUnknownTimeZoneIsRefusedBeforeTheBridge(t *testing.T) {
	f, s := newFake(nil)
	_, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{TimeZone: ptr("Mars/Olympus")}, ThisEvent)
	var inv Invalid
	if !errors.As(err, &inv) {
		t.Errorf("update err = %v", err)
	}
	_, err = s.CreateEvent(t.Context(), EventInput{Title: "x", EventPlan: EventPlan{Start: at(day(3, 1, 9))}, TimeZone: "Mars/Olympus"})
	if !errors.As(err, &inv) {
		t.Errorf("create err = %v", err)
	}
	if len(f.ops) != 0 {
		t.Errorf("bridge ran: %v", f.ops)
	}
	if _, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{TimeZone: ptr("")}, ThisEvent); err != nil {
		t.Errorf("clearing the zone refused: %v", err)
	}
}

func TestBridgeReasonsAreInvalidRequests(t *testing.T) {
	for _, reason := range []string{
		"the end is before the start", "this version of macOS does not let the program add attendees",
		"this event does not take new attendees", "everyone given is already invited",
		"everyone given is already invited to this occurrence; for later ones, start from the next occurrence",
		"someone else organises this event, so only they can invite people",
		"an alarm comes earlier than the repeat allows", "the account of this list does not take a place",
		"macOS gave no list of reminders at all: either none match, or it could not read them; try again to be sure",
	} {
		_, s := newFake(map[string]string{"updateEvent": `{"error":"` + reason + `"}`})
		_, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{Title: ptr("x")}, ThisEvent)
		var inv Invalid
		if !errors.As(err, &inv) || err.Error() != reason {
			t.Errorf("%q: err = %v", reason, err)
		}
	}
}

func TestReminderFiltersGoToTheBridge(t *testing.T) {
	f, s := newFake(map[string]string{"reminders": `{"result":{"items":[]}}`})
	from, to := day(3, 1, 0), day(3, 9, 0)
	if _, _, err := s.FindReminders(t.Context(), []string{"l"}, " rent ", ptr(false), &from, &to, 0, ""); err != nil {
		t.Fatal(err)
	}
	a := f.args["reminders"]
	if a["text"] != "rent" || a["completed"] != false || a["dueFrom"] != "2026-03-01T00:00:00Z" || a["dueTo"] != "2026-03-09T00:00:00Z" {
		t.Errorf("args = %v", a)
	}
	if _, _, err := s.FindReminders(t.Context(), nil, "", nil, nil, nil, 0, ""); err != nil {
		t.Fatal(err)
	}
	if _, has := f.args["reminders"]["completed"]; has {
		t.Error("completed sent when not asked")
	}
}

func TestACallWhoseContextEndedWhileItWaitedNeverRuns(t *testing.T) {
	gate := make(chan struct{})
	var mu sync.Mutex
	var ran []string
	s := newStore(func(raw string) string {
		var r struct{ Op string }
		_ = json.Unmarshal([]byte(raw), &r)
		mu.Lock()
		ran = append(ran, r.Op)
		mu.Unlock()
		if r.Op == "first" {
			<-gate
		}
		return `{"result":null}`
	})
	firstDone := make(chan struct{})
	go func() { _ = s.call(context.Background(), "first", nil, nil); close(firstDone) }()
	for { // wait until the first call is inside the store
		mu.Lock()
		n := len(ran)
		mu.Unlock()
		if n == 1 {
			break
		}
		runtime.Gosched()
	}
	ctx, cancel := context.WithCancel(context.Background())
	waiter := make(chan error, 1)
	go func() { waiter <- s.call(ctx, "late", nil, nil) }()
	runtime.Gosched()
	cancel()
	if err := <-waiter; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	close(gate)
	<-firstDone
	if err := s.call(context.Background(), "last", nil, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(ran, ",") != "first,last" {
		t.Errorf("bridge ran %v", ran)
	}
}

func TestCallsReachTheEventStoreOneAtATime(t *testing.T) {
	var inside, overlap atomic.Int32
	s := newStore(func(raw string) string {
		if strings.Contains(raw, `"status"`) {
			return allowed
		}
		if inside.Add(1) > 1 {
			overlap.Add(1)
		}
		time.Sleep(10 * time.Millisecond)
		inside.Add(-1)
		return `{"result":[]}`
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _ = s.Calendars(t.Context()) }()
	}
	wg.Wait()
	if overlap.Load() != 0 {
		t.Fatal("two calls were inside the event store at once")
	}
}

func TestRecurrenceBoundsAreRefusedBeforeTheBridge(t *testing.T) {
	f, s := newFake(nil)
	for name, r := range map[string]*Recurrence{
		"count too big":     {Frequency: "daily", Count: 4294967296},
		"count over limit":  {Frequency: "daily", Count: 1001},
		"interval too big":  {Frequency: "daily", Interval: 4294967297},
		"interval over":     {Frequency: "daily", Interval: 1000},
		"interval negative": {Frequency: "daily", Interval: -1},
	} {
		var inv Invalid
		_, err := s.CreateEvent(t.Context(), EventInput{Title: "x", EventPlan: EventPlan{Start: at(day(3, 1, 9)), Recurrence: r}})
		if !errors.As(err, &inv) {
			t.Errorf("create %s: err = %v", name, err)
		}
		_, err = s.UpdateEvent(t.Context(), "e", nil, EventPatch{EventPlan: EventPlan{Recurrence: r}}, ThisEvent)
		if !errors.As(err, &inv) {
			t.Errorf("update %s: err = %v", name, err)
		}
	}
	if len(f.ops) != 0 {
		t.Errorf("bridge ran %v", f.ops)
	}
	for _, r := range []*Recurrence{{Frequency: "daily", Count: 1000, Interval: 999}, {Frequency: "weekly"}} {
		if _, err := s.CreateEvent(t.Context(), EventInput{Title: "x", EventPlan: EventPlan{Start: at(day(3, 1, 9)), Recurrence: r}}); err != nil {
			t.Errorf("%+v refused: %v", r, err)
		}
	}
}

func TestURLsAreCheckedBeforeTheBridge(t *testing.T) {
	f, s := newFake(map[string]string{"updateEvent": `{"result":{}}`, "createReminder": `{"result":{}}`, "updateReminder": `{"result":{}}`})
	for _, u := range []string{"http://a b", "javascript:alert(1)", "file:///etc/hosts", "no-scheme", "://x"} {
		var inv Invalid
		if _, err := s.CreateEvent(t.Context(), EventInput{Title: "x", EventPlan: EventPlan{Start: at(day(3, 1, 9))}, URL: u}); !errors.As(err, &inv) {
			t.Errorf("create event %q: err = %v", u, err)
		}
		if _, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{URL: ptr(u)}, ThisEvent); !errors.As(err, &inv) {
			t.Errorf("update event %q: err = %v", u, err)
		}
		if _, err := s.CreateReminder(t.Context(), ReminderInput{Title: "x", URL: u}); !errors.As(err, &inv) {
			t.Errorf("create reminder %q: err = %v", u, err)
		}
		if _, err := s.UpdateReminder(t.Context(), "r", ReminderPatch{URL: ptr(u)}); !errors.As(err, &inv) {
			t.Errorf("update reminder %q: err = %v", u, err)
		}
	}
	if len(f.ops) != 0 {
		t.Errorf("bridge ran %v", f.ops)
	}
	for _, u := range []string{"https://example.com/a?b=1", "HTTP://example.com", "mailto:a@example.com", ""} {
		if _, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{URL: ptr(u)}, ThisEvent); err != nil {
			t.Errorf("update event %q refused: %v", u, err)
		}
		if _, err := s.UpdateReminder(t.Context(), "r", ReminderPatch{URL: ptr(u)}); err != nil {
			t.Errorf("update reminder %q refused: %v", u, err)
		}
	}
	if got, ok := f.args["updateReminder"]["url"]; !ok || got != "" {
		t.Errorf("clearing the url was not sent: %v", f.args["updateReminder"])
	}
}

func TestBadURLFromTheBridgeIsInvalid(t *testing.T) {
	_, s := newFake(map[string]string{"updateEvent": `{"error":"bad url"}`})
	_, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{Title: ptr("x")}, ThisEvent)
	var inv Invalid
	if !errors.As(err, &inv) {
		t.Errorf("err = %v", err)
	}
}

func TestOnlyAPageIsAskedOfTheBridge(t *testing.T) {
	f, s := newFake(map[string]string{"events": `{"result":{"items":[]}}`, "reminders": `{"result":{"items":[]}}`})
	if _, _, err := s.Events(t.Context(), day(3, 1, 0), day(4, 1, 0), nil, " dentist ", 5, ""); err != nil {
		t.Fatal(err)
	}
	if a := f.args["events"]; a["text"] != "dentist" || a["limit"] != float64(5) {
		t.Errorf("events args = %v", a)
	}
	if _, _, err := s.FindReminders(t.Context(), nil, "", nil, nil, nil, 0, ""); err != nil {
		t.Fatal(err)
	}
	if a := f.args["reminders"]; a["limit"] != float64(defaultLimit) {
		t.Errorf("reminders args = %v", a)
	}
	if _, _, err := s.Events(t.Context(), day(3, 1, 0), day(4, 1, 0), nil, "", 1000, ""); err != nil {
		t.Fatal(err)
	}
	if f.args["events"]["limit"] != float64(maxLimit) {
		t.Errorf("limit not capped: %v", f.args["events"])
	}
}

func TestACallWaitingForTheStoreLeavesWhenItsContextEndsAndStartsNothing(t *testing.T) {
	var calls atomic.Int32
	s := newStore(func(string) string { calls.Add(1); return `{"result":null}` })
	s.slot <- struct{}{} // another call holds the event store
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- s.call(ctx, "calendars", nil, nil) }()
	runtime.Gosched()
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	<-s.slot
	if err := s.call(t.Context(), "calendars", nil, nil); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Errorf("bridge ran %d times, want only the live call", calls.Load())
	}
}

func TestAddAttendeesRefusesBadPeopleBeforeTheBridge(t *testing.T) {
	many := make([]Invitee, maxInvitees+1)
	for i := range many {
		many[i].Email = strings.Repeat("a", i+1) + "@example.com"
	}
	cases := map[string][]Invitee{
		"nobody": nil, "no address": {{Name: "Sam"}}, "no domain": {{Email: "sam"}},
		"mailto header": {{Email: "sam?cc=pat@example.com"}}, "two addresses": {{Email: "sam@example.com,pat@example.com"}},
		"name with a line break": {{Email: "sam@example.com", Name: "Sam\nExample"}}, "too many": many,
	}
	for name, people := range cases {
		f, s := newFake(nil)
		var inv Invalid
		if _, _, err := s.AddAttendees(t.Context(), "ev1", nil, people, ThisEvent); !errors.As(err, &inv) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(f.ops) != 0 {
			t.Errorf("%s: reached the bridge", name)
		}
	}
}

func TestAddAttendeesSendsEachAddressOnce(t *testing.T) {
	f, s := newFake(map[string]string{"addAttendees": `{"result":{"added":1,"event":{"id":"ev1","start":"2026-03-02T09:00:00Z","end":"2026-03-02T10:00:00Z",
	  "attendees":[{"name":"Sam Example","email":"sam@example.com","role":"unknown","status":"pending"}]}}}`})
	occ := day(3, 2, 9)
	e, added, err := s.AddAttendees(t.Context(), "ev1", &occ, []Invitee{{Email: " sam@example.com ", Name: "Sam Example"}, {Email: "SAM@example.com"}}, FutureEvents)
	if err != nil || added != 1 || len(e.Attendees) != 1 || e.Attendees[0].Email != "sam@example.com" {
		t.Fatalf("event %+v, err %v", e, err)
	}
	a := f.args["addAttendees"]
	people, _ := a["attendees"].([]any)
	if a["id"] != "ev1" || a["span"] != "future" || a["occurrence"] != "2026-03-02T09:00:00Z" || len(people) != 1 {
		t.Fatalf("args %v", a)
	}
	if p, _ := people[0].(map[string]any); p["email"] != "sam@example.com" || p["name"] != "Sam Example" {
		t.Errorf("person %v", p)
	}
}
