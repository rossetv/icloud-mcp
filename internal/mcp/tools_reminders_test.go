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

type fakeReminders struct {
	err error

	found      []eventkit.Reminder
	incomplete bool
	gotText    string
	gotDone    *bool
	gotFrom    *time.Time
	gotTo      *time.Time
	gotLimit   int
	gotCreate  eventkit.ReminderInput
	gotPatch   eventkit.ReminderPatch
	gotID      string
	gotFlag    *bool
	gotAt      *time.Time
	returned   eventkit.Reminder
	lists      []eventkit.ReminderList // nil means one writable list, l1
	created    int
}

func (f *fakeReminders) ReminderLists(_ context.Context) ([]eventkit.ReminderList, error) {
	if f.lists == nil {
		return []eventkit.ReminderList{{ID: "l1", Title: "Errands", Writable: true}}, f.err
	}
	return f.lists, f.err
}

func (f *fakeReminders) FindReminders(_ context.Context, _ []string, text string, done *bool, from, to *time.Time, limit int) ([]eventkit.Reminder, bool, error) {
	f.gotText, f.gotDone, f.gotFrom, f.gotTo, f.gotLimit = text, done, from, to, limit
	return f.found, f.incomplete, f.err
}

func (f *fakeReminders) CreateReminder(_ context.Context, in eventkit.ReminderInput) (eventkit.Reminder, error) {
	f.gotCreate = in
	f.created++
	return f.returned, f.err
}

func (f *fakeReminders) UpdateReminder(_ context.Context, id string, p eventkit.ReminderPatch) (eventkit.Reminder, error) {
	f.gotID, f.gotPatch = id, p
	return f.returned, f.err
}

func (f *fakeReminders) CompleteReminder(_ context.Context, id string, done bool, at *time.Time) (eventkit.Reminder, error) {
	f.gotID, f.gotFlag, f.gotAt = id, &done, at
	return f.returned, f.err
}

func (f *fakeReminders) DeleteReminder(_ context.Context, id string) (eventkit.Reminder, error) {
	f.gotID = id
	return f.returned, f.err
}

// noPlaces stands for a lookup that must not happen.
func noPlaces(context.Context, string) ([]places.Place, error) {
	return nil, errors.New("looked up a place nobody asked for")
}

func TestReminderToolsCarryTheirHints(t *testing.T) {
	checkTools(t, ReminderTools(&fakeReminders{}, noPlaces))
}

// Every session pays for the whole tool list, so a tool must not take more of it than it needs.
func TestTheReminderToolsStaySmall(t *testing.T) {
	for _, tool := range listTools(t, ReminderTools(&fakeReminders{}, noPlaces)) {
		b, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "reminder_update" && !strings.Contains(tool.Description, "under other") {
			t.Error("reminder_update does not say that a new place or repeat replaces the extra ones")
		}
		if len(b) > 5000 {
			t.Errorf("%s takes %d characters of the tool list", tool.Name, len(b))
		}
	}
}

func TestFindRemindersPassesItsFiltersAndSaysWhenThereIsMore(t *testing.T) {
	f := &fakeReminders{found: []eventkit.Reminder{{ID: "a"}, {ID: "b"}}}
	res, _ := callWith(t, ReminderTools(f, noPlaces), "reminder_find", map[string]any{
		"text": "milk", "completed": false, "dueFrom": "2026-03-01T00:00:00Z", "dueTo": "2026-03-02T00:00:00Z", "limit": 1})
	var out findRemindersOut
	decode(t, res, &out)
	if f.gotText != "milk" || f.gotDone == nil || *f.gotDone || f.gotFrom == nil || f.gotTo == nil || f.gotLimit != 2 {
		t.Errorf("got %q %v %v %v %d", f.gotText, f.gotDone, f.gotFrom, f.gotTo, f.gotLimit)
	}
	if len(out.Reminders) != 1 || !out.More {
		t.Errorf("returned %d, more %v", len(out.Reminders), out.More)
	}
}

func TestFindRemindersLeavesCompletedUnsetWhenNotGiven(t *testing.T) {
	f := &fakeReminders{}
	callWith(t, ReminderTools(f, noPlaces), "reminder_find", map[string]any{})
	if f.gotDone != nil || f.gotFrom != nil {
		t.Errorf("completed %v, from %v", f.gotDone, f.gotFrom)
	}
}

func TestADailyHabitReachesTheStoreAsWritten(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	_, entries := callWith(t, ReminderTools(f, noPlaces), "reminder_create", map[string]any{"title": "Take vitamins", "priority": 1,
		"due": "2026-03-01T10:00:00", "recurrence": map[string]any{"frequency": "daily"}})
	in := f.gotCreate
	if in.Due != "2026-03-01T10:00:00" || in.Recurrence == nil || in.Recurrence.Frequency != "daily" || in.Priority != 1 {
		t.Errorf("input %+v", in)
	}
	if in.Alarms != nil {
		t.Error("alarms were given for the owner, so the due time would not ring by itself")
	}
	if len(entries) != 1 || entries[0].ItemIDs[0] != "r1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestEveryOptionOfAReminderReachesTheStore(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	args := map[string]any{"due": "2026-03-02T18:00:00", "timeZone": "Europe/Dublin", "start": "2026-03-01T09:00:00",
		"recurrence": map[string]any{"frequency": "monthly", "interval": 2, "until": "2026-12-31", "weekdays": []string{"last friday"},
			"monthDays": []int{-1}, "months": []int{3}, "daysOfYear": []int{5}, "setPositions": []int{-2}},
		"alarms": []int{30, 0}, "alarmsAt": []string{"2026-03-01T08:00:00+00:00"},
		"place": map[string]any{"title": "Office", "latitude": 53.5, "longitude": -6.5, "radius": 150, "when": "leaving"}}
	check := func(tool string, p eventkit.ReminderPlan) {
		t.Helper()
		rec, pl := p.Recurrence, p.Place
		if p.Due != "2026-03-02T18:00:00" || p.Start != "2026-03-01T09:00:00" || p.TimeZone != "Europe/Dublin" ||
			!slices.Equal(p.Alarms, []int{30, 0}) || len(p.AlarmsAt) != 1 || p.AlarmsAt[0].Unix() != 1772352000 {
			t.Errorf("%s: plan %+v", tool, p)
		}
		if rec == nil || rec.Interval != 2 || rec.Weekdays[0] != "last friday" || rec.MonthDays[0] != -1 || rec.Months[0] != 3 ||
			rec.DaysOfYear[0] != 5 || rec.SetPositions[0] != -2 {
			t.Fatalf("%s: recurrence %+v", tool, rec)
		}
		if rec.LastDay != "2026-12-31" || rec.Until != nil {
			t.Errorf("%s: a repeat until a day ends on %q or at %v", tool, rec.LastDay, rec.Until)
		}
		if pl == nil || pl.Title != "Office" || *pl.Latitude != 53.5 || *pl.Longitude != -6.5 || pl.Radius != 150 || pl.When != "leaving" {
			t.Errorf("%s: place %+v", tool, pl)
		}
	}
	args["title"] = "Water the plants"
	callWith(t, ReminderTools(f, noPlaces), "reminder_create", args)
	check("create", f.gotCreate.ReminderPlan)
	delete(args, "title")
	args["id"], args["listId"] = "r1", "l2"
	callWith(t, ReminderTools(f, noPlaces), "reminder_update", args)
	check("update", f.gotPatch.ReminderPlan)
	if f.gotPatch.ListID == nil || *f.gotPatch.ListID != "l2" {
		t.Errorf("list %v", f.gotPatch.ListID)
	}
}

func TestAnAddressBecomesThePlaceThatAppleMapsFound(t *testing.T) {
	park := places.Place{Name: "Example Park", Address: "1 Park Road, Springfield", Latitude: 53.5, Longitude: -6.5, Radius: 900, Interest: true, Town: "Springfield"}
	for tool, args := range map[string]map[string]any{"reminder_create": {"title": "Feed the ducks"}, "reminder_update": {"id": "r1"}} {
		f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
		var asked string
		find := func(_ context.Context, q string) ([]places.Place, error) { asked = q; return []places.Place{park}, nil }
		args["place"] = map[string]any{"address": "Example Park, Springfield"}
		res, _ := callWith(t, ReminderTools(f, find), tool, args)
		p := f.gotCreate.Place
		if tool == "reminder_update" {
			p = f.gotPatch.Place
		}
		if asked != "Example Park, Springfield" || p == nil || p.Title != "Example Park" || *p.Latitude != 53.5 || *p.Longitude != -6.5 || p.Radius != 900 {
			t.Fatalf("%s: asked %q, place %+v, result %q", tool, asked, p, res.text())
		}
		var out reminderOut
		decode(t, res, &out)
		if m := out.MatchedPlace; m != "Example Park, 1 Park Road, Springfield (latitude 53.50000, longitude -6.50000, radius 900)" {
			t.Errorf("%s: matched %q", tool, m)
		}
	}
}

func TestAPlaceThatIsNotCertainSavesNothingAndSaysWhatWasFound(t *testing.T) {
	shop := places.Place{Name: "Example Shop", Address: strings.Repeat("Long Lane, ", 20) + "Springfield", Latitude: 53.5, Longitude: -6.5, Interest: true}
	for name, c := range map[string]struct {
		found []places.Place
		err   error
		want  string
	}{
		"several":     {slices.Repeat([]places.Place{shop}, 7), nil, "2 more"},
		"none":        {nil, nil, "no such place"},
		"busy":        {nil, places.ErrBusy, "in a minute"},
		"unreachable": {nil, places.ErrUnreachable, "did not answer"},
	} {
		for tool, args := range map[string]map[string]any{"reminder_create": {"title": "Buy milk"}, "reminder_update": {"id": "r1"}} {
			f := &fakeReminders{}
			args["place"] = map[string]any{"address": "Example Shop"}
			find := func(context.Context, string) ([]places.Place, error) { return c.found, c.err }
			res, entries := callWith(t, ReminderTools(f, find), tool, args)
			if !res.IsError || !strings.Contains(res.text(), "nothing was saved") || !strings.Contains(res.text(), c.want) {
				t.Errorf("%s, %s: result %q", tool, name, res.text())
			}
			if f.created != 0 || f.gotID != "" || entries[0].Outcome != audit.OutcomeRefused {
				t.Errorf("%s, %s: saved, or audited as %q", tool, name, entries[0].Outcome)
			}
			if name == "several" && strings.Count(res.text(), "latitude 53.50000, longitude -6.50000") != 5 {
				t.Errorf("%s: the places are not all there: %q", tool, res.text())
			}
		}
	}
}

func TestABigPlaceInTheListComesWithItsSize(t *testing.T) {
	found := []places.Place{{Name: "Example Park", Latitude: 53.5, Longitude: -6.5, Radius: 2434.4}, {Name: "Example Park Cafe", Latitude: 53.6, Longitude: -6.6, Radius: 71}}
	find := func(context.Context, string) ([]places.Place, error) { return found, nil }
	res, _ := callWith(t, ReminderTools(&fakeReminders{}, find), "reminder_create", map[string]any{"title": "Buy milk", "place": map[string]any{"address": "Example Park"}})
	if got := res.text(); !strings.Contains(got, "longitude -6.50000, radius 2434)") || !strings.Contains(got, "longitude -6.60000)") || !strings.Contains(got, "latitude, longitude and radius if it has one") {
		t.Errorf("result %q", got)
	}
}

// With nobody to ask, Claude does what the refusal says and nothing more.
func TestFollowingTheListToTheLetterSavesThePlaceInOneCall(t *testing.T) {
	park := places.Place{Name: "Example Park", Address: "Park Road, Springfield", Latitude: 53.5, Longitude: -6.5, Radius: 2434}
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	find := func(context.Context, string) ([]places.Place, error) { return []places.Place{park}, nil }
	res, _ := callWith(t, ReminderTools(f, find), "reminder_create", map[string]any{"title": "Buy milk", "place": map[string]any{"address": "Example Park"}})
	told, _, _ := strings.Cut(res.text(), "otherwise")
	again := map[string]any{}
	for field, v := range map[string]any{"address": "Example Park", "latitude": 53.5, "longitude": -6.5, "radius": 2434} {
		if strings.Contains(told, field) {
			again[field] = v
		}
	}
	res, _ = callWith(t, ReminderTools(f, noPlaces), "reminder_create", map[string]any{"title": "Buy milk", "place": again})
	if p := f.gotCreate.Place; res.IsError || p == nil || p.Title == "" || p.Latitude == nil || p.Longitude == nil || p.Radius != 2434 {
		t.Errorf("told %q, which gives the place %+v, result %q", told, p, res.text())
	}
}

func TestCoordinatesNeedNoLookup(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	res, _ := callWith(t, ReminderTools(f, noPlaces), "reminder_create", map[string]any{"title": "Buy milk",
		"place": map[string]any{"address": "Example Shop, Springfield", "latitude": 53.5, "longitude": -6.5}})
	if p := f.gotCreate.Place; res.IsError || p == nil || p.Title != "Example Shop, Springfield" || *p.Latitude != 53.5 {
		t.Errorf("place %+v, result %q", p, res.text())
	}
}

func TestAnUpdateTellsWhatIsLeftOutFromWhatIsRemoved(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	callWith(t, ReminderTools(f, noPlaces), "reminder_update", map[string]any{"id": "r1", "title": "Milk"})
	if p := f.gotPatch; p.Alarms != nil || p.AlarmsAt != nil || p.Recurrence != nil || p.Place != nil || p.ClearRecurrence || p.ClearPlace || p.ClearStart || p.ClearDue {
		t.Errorf("a new title touched more: %+v", p)
	}
	callWith(t, ReminderTools(f, noPlaces), "reminder_update", map[string]any{"id": "r1", "alarms": []int{}, "alarmsAt": []string{},
		"clearRecurrence": true, "clearPlace": true, "clearStart": true})
	if p := f.gotPatch; p.Alarms == nil || p.AlarmsAt == nil || !p.ClearRecurrence || !p.ClearPlace || !p.ClearStart {
		t.Errorf("not all was removed: %+v", p)
	}
}

func TestAnEmptyDueIsNotPassedOver(t *testing.T) {
	f := &fakeReminders{}
	res, _ := callWith(t, ReminderTools(f, noPlaces), "reminder_update", map[string]any{"id": "r1", "title": "Milk", "due": ""})
	if !res.IsError || !strings.Contains(res.text(), "clearDue") || f.gotID != "" {
		t.Errorf("result %q", res.text())
	}
}

func TestWhatAReminderHoldsIsInTheAnswer(t *testing.T) {
	lat, lon := 53.5, -6.5
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1", Due: "2026-03-01T10:00:00", Alarms: []float64{0},
		Recurrence: &eventkit.ReminderRecurrence{Recurrence: eventkit.Recurrence{Frequency: "weekly", Interval: 1}, Weekdays: []string{"monday"}},
		Place:      &eventkit.Place{Title: "Office", Latitude: &lat, Longitude: &lon, When: "arriving"}}}
	f.found = []eventkit.Reminder{f.returned}
	for tool, args := range map[string]map[string]any{"reminder_find": {}, "reminder_create": {"title": "x"},
		"reminder_update": {"id": "r1", "title": "x"}, "reminder_complete": {"id": "r1"}, "reminder_delete": {"id": "r1"}} {
		res, _ := callWith(t, ReminderTools(f, noPlaces), tool, args)
		got := string(res.StructuredContent)
		for _, want := range []string{`"due":"2026-03-01T10:00:00"`, `"alarms":[0]`, `"frequency":"weekly"`, `"weekdays":["monday"]`, `"latitude":53.5`, `"when":"arriving"`} {
			if !strings.Contains(got, want) {
				t.Errorf("%s: no %s in %s", tool, want, got)
			}
		}
	}
}

func TestUpdateReminderMapsItsPatchAndIsDestructive(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1", Also: "the alarm went"}}
	res, entries := callWith(t, ReminderTools(f, noPlaces), "reminder_update", map[string]any{"id": "r1", "notes": "", "clearDue": true})
	var out reminderOut
	decode(t, res, &out)
	if out.Note != "the alarm went" {
		t.Errorf("note %q", out.Note)
	}
	p := f.gotPatch
	if f.gotID != "r1" || p.Notes == nil || *p.Notes != "" || !p.ClearDue || p.Title != nil || p.Due != "" {
		t.Errorf("patch %+v", p)
	}
	if len(entries) != 1 || entries[0].Deleted || entries[0].ItemIDs[0] != "r1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestCompleteReminderDefaultsToDone(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1", Completed: true, Also: "next due tomorrow"}}
	res, _ := callWith(t, ReminderTools(f, noPlaces), "reminder_complete", map[string]any{"id": "r1"})
	if !strings.Contains(string(res.StructuredContent), `"note":"next due tomorrow"`) {
		t.Errorf("result %s", res.StructuredContent)
	}
	if f.gotFlag == nil || !*f.gotFlag {
		t.Errorf("done %v", f.gotFlag)
	}
	callWith(t, ReminderTools(f, noPlaces), "reminder_complete", map[string]any{"id": "r1", "completedAt": "2026-03-01T09:00:00Z"})
	if f.gotAt == nil || f.gotAt.Unix() != 1772355600 {
		t.Errorf("completed at %v", f.gotAt)
	}
	callWith(t, ReminderTools(f, noPlaces), "reminder_complete", map[string]any{"id": "r1", "done": false})
	if *f.gotFlag {
		t.Error("done false was lost")
	}
}

func TestDeleteReminderNamesWhatWasDeletedAndIsAuditedAsPermanent(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1", Title: "Milk"}}
	res, entries := callWith(t, ReminderTools(f, noPlaces), "reminder_delete", map[string]any{"id": "r1"})
	var out struct {
		Deleted   eventkit.Reminder
		Permanent bool
	}
	decode(t, res, &out)
	if out.Deleted.Title != "Milk" || !out.Permanent {
		t.Errorf("result %+v", out)
	}
	if len(entries) != 1 || !entries[0].Deleted || !entries[0].Permanent || entries[0].ItemIDs[0] != "r1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestReminderPermissionAndMissingItemAreInPlainWords(t *testing.T) {
	res, _ := callWith(t, ReminderTools(&fakeReminders{err: &eventkit.PermissionError{Permission: "Reminders"}}, noPlaces), "reminder_find", map[string]any{})
	if !res.IsError || !strings.Contains(res.text(), "Reminders") {
		t.Errorf("result %q", res.text())
	}
	res, _ = callWith(t, ReminderTools(&fakeReminders{err: Problem("that reminder no longer exists")}, noPlaces), "reminder_delete", map[string]any{"id": "gone"})
	if res.text() != "that reminder no longer exists" {
		t.Errorf("result %q", res.text())
	}
}

func TestFindRemindersSaysWhenTheStoreCutTheMatchesShort(t *testing.T) {
	f := &fakeReminders{found: []eventkit.Reminder{{ID: "a"}}, incomplete: true}
	res, _ := callWith(t, ReminderTools(f, noPlaces), "reminder_find", map[string]any{})
	var out findRemindersOut
	decode(t, res, &out)
	if !out.More || !strings.Contains(out.Note, "narrower") {
		t.Errorf("more %v, note %q", out.More, out.Note)
	}
	f.incomplete = false
	res, _ = callWith(t, ReminderTools(f, noPlaces), "reminder_find", map[string]any{})
	out = findRemindersOut{}
	decode(t, res, &out)
	if out.More || out.Note != "" {
		t.Errorf("a complete answer carries more %v, note %q", out.More, out.Note)
	}
}

func TestCreateReminderWithoutAListNeedsExactlyOneWritableList(t *testing.T) {
	readOnly := eventkit.ReminderList{ID: "shared", Title: "Shared", Writable: false}
	cases := []struct {
		name    string
		lists   []eventkit.ReminderList
		listID  string
		wantID  string
		wantErr string
	}{
		{"the only writable list is used", []eventkit.ReminderList{readOnly, {ID: "l1", Writable: true}}, "", "l1", ""},
		{"several writable lists must be chosen from", []eventkit.ReminderList{{ID: "l1", Writable: true}, {ID: "l2", Writable: true}}, "", "", "more than one reminder list"},
		{"no writable list", []eventkit.ReminderList{readOnly}, "", "", "no reminder list"},
		{"a list given is used as it is", []eventkit.ReminderList{{ID: "l1", Writable: true}, {ID: "l2", Writable: true}}, "l2", "l2", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fakeReminders{lists: c.lists, returned: eventkit.Reminder{ID: "r1"}}
			args := map[string]any{"title": "Milk"}
			if c.listID != "" {
				args["listId"] = c.listID
			}
			res, _ := callWith(t, ReminderTools(f, noPlaces), "reminder_create", args)
			if c.wantErr != "" {
				if !res.IsError || !strings.Contains(res.text(), c.wantErr) || f.created != 0 {
					t.Errorf("result %q, created %d", res.text(), f.created)
				}
				return
			}
			if res.IsError || f.gotCreate.ListID != c.wantID {
				t.Errorf("result %q, list %q", res.text(), f.gotCreate.ListID)
			}
		})
	}
}
