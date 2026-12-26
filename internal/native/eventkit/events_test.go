package eventkit

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// draft is a Store whose one event is made by the real bridge and never saved, as newDraft
// does for a reminder. full stands for a calendar that takes everything; old for a macOS
// without the undocumented parts, on every change after the first.
type draft struct {
	*Store
	full, foreign, guest, old bool
	zone                      string // the Mac's, when it matters

	others []other   // for a repeat, those that the store would list
	split  bool      // the repeat was cut in two before, as EventKit marks it
	first  time.Time // where the last call of create put it

	isByHand bool   // the event is itself an occurrence changed by hand
	byHand   string // where its repeat begins, when that is found

	sharing any // what EventKit says of the calendar: 0 is not shared; nil when it cannot tell
}

type other struct {
	Start string `json:"start"`
	Guest string `json:"guest,omitempty"`
	Hand  bool   `json:"hand,omitempty"` // changed by hand, and held by EventKit's own class as that
}

// TestMain removes the copies EventKit made of the files that were attached. It never does so itself.
func TestMain(m *testing.M) {
	code := m.Run()
	copies, _ := filepath.Glob(filepath.Join(os.TempDir(), "TemporaryItems", "NSIRD_"+filepath.Base(os.Args[0])+"_*"))
	for _, dir := range copies {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

func newEvent(d draft) draft {
	var steps []map[string]any
	d.Store = newStore(func(raw string) string {
		var r struct {
			Op   string
			Args map[string]any
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Op == "status" {
			return allowed
		}
		if len(steps) == 0 {
			for key, on := range map[string]bool{"foreign": d.foreign, "guest": d.guest} {
				if on {
					r.Args[key] = true
				}
			}
		} else {
			r.Args["others"], r.Args["split"], r.Args["sharing"] = d.others, d.split, d.sharing
			r.Args["byHand"], r.Args["master"] = d.isByHand, d.byHand
			if d.old {
				r.Args["old"] = true
			}
			if r.Op == "event" {
				r.Args["read"] = true
			}
		}
		next := append(steps[:len(steps):len(steps)], r.Args)
		body, _ := json.Marshal(request{Op: "draftEvent", Args: map[string]any{"steps": next, "full": d.full, "zone": d.zone}})
		var out struct {
			Result []json.RawMessage
			Error  string
		}
		raw = nativeInvoke(string(body))
		if err := json.Unmarshal([]byte(raw), &out); err != nil || out.Error != "" {
			return raw
		}
		steps = next
		return `{"result":` + string(out.Result[len(out.Result)-1]) + `}`
	})
	return d
}

func (d *draft) create(t *testing.T, p EventPlan) Event {
	t.Helper()
	e, err := d.CreateEvent(t.Context(), EventInput{Title: "Dentist", Notes: "bring the card", URL: "https://example.com/visit", EventPlan: p})
	if err != nil {
		t.Fatalf("create %+v: %v", p, err)
	}
	d.first = e.Start
	return e
}

// change changes the event; a repeat from its first occurrence on when span is all.
func (d draft) change(t *testing.T, p EventPatch, span Span) Event {
	t.Helper()
	var first *time.Time
	if span == FutureEvents {
		first = &d.first
	}
	p.WholeHistory = span == FutureEvents
	e, err := d.UpdateEvent(t.Context(), "e", first, p, span)
	if err != nil {
		t.Fatalf("update %+v: %v", p, err)
	}
	return e
}

func hall() *Place {
	return &Place{Title: "Example Hall\n1 Park Road, Springfield", Latitude: ptr(53.5), Longitude: ptr(-6.5), Radius: 150}
}

// eventText is an event as a tool returns it, without what is new each time and what the change said.
func eventText(t *testing.T, e Event) string {
	t.Helper()
	e.Created, e.Modified, e.Also = nil, nil, ""
	slices.Sort(e.Alarms)
	slices.Sort(e.Other)
	b, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func fullPlan() EventPlan {
	return EventPlan{Start: "2026-03-02T18:00:00-05:00", End: "2026-03-02T19:30:00-05:00",
		Recurrence: &Recurrence{Frequency: "monthly", Interval: 2, Weekdays: []string{"first monday"}, LastDay: "2027-01-31"},
		Alarms:     []int{60, -10}, AlarmsAt: []time.Time{day(3, 1, 8)}, Place: hall(), Availability: "free", Privacy: "private", TravelTime: ptr(45)}
}

func TestEveryOptionOfAnEventReadsBackAsItWasSet(t *testing.T) {
	e, err := newEvent(draft{full: true}).CreateEvent(t.Context(), EventInput{Title: "Dentist", TimeZone: "America/New_York", EventPlan: fullPlan()})
	if err != nil {
		t.Fatal(err)
	}
	ny, _ := time.LoadLocation("America/New_York")
	if e.Start.Format(time.RFC3339) != "2026-03-02T18:00:00-05:00" || e.End.Sub(e.Start) != 90*time.Minute || e.TimeZone != "America/New_York" || e.Floating {
		t.Errorf("from %v to %v in %q", e.Start, e.End, e.TimeZone)
	}
	r := e.Recurrence
	if r == nil || r.Frequency != "monthly" || r.Interval != 2 || !slices.Equal(r.Weekdays, []string{"first monday"}) || r.Until == nil ||
		r.Until.Format(time.RFC3339) != "2027-01-31T23:59:59-05:00" {
		t.Errorf("repeat %+v", r)
	}
	slices.Sort(e.Alarms)
	if !slices.Equal(e.Alarms, []float64{-10, 60}) || len(e.AlarmsAt) != 1 || !e.AlarmsAt[0].Equal(day(3, 1, 8)) {
		t.Errorf("alarms %v at %v", e.Alarms, e.AlarmsAt)
	}
	if p := e.Place; p == nil || p.Title != hall().Title || *p.Latitude != 53.5 || *p.Longitude != -6.5 || p.Radius != 150 || e.Location != p.Title {
		t.Errorf("place %+v, location %q", e.Place, e.Location)
	}
	if e.Availability != "free" || e.Privacy != "private" || e.TravelTime != 45 || strings.Contains(e.Also, "NOT kept") || !strings.Contains(e.Also, "iCloud") {
		t.Errorf("%q %q, travel %v, also %q", e.Availability, e.Privacy, e.TravelTime, e.Also)
	}
	// Leaving is at 17:15: an hour before that, and ten minutes after it.
	want := []time.Time{day(3, 1, 8), time.Date(2026, 3, 2, 16, 15, 0, 0, ny), time.Date(2026, 3, 2, 17, 25, 0, 0, ny)}
	if !slices.EqualFunc(e.Rings, want, time.Time.Equal) {
		t.Errorf("rings %v, want %v", e.Rings, want)
	}
}

func TestChangingOneFieldOfAnEventLeavesTheRest(t *testing.T) {
	plan := func(p EventPlan) EventPatch { return EventPatch{EventPlan: p} }
	for name, c := range map[string]struct {
		patch  EventPatch
		expect func(*Event)
	}{
		"title":    {EventPatch{Title: ptr("Doctor")}, func(e *Event) { e.Title = "Doctor" }},
		"notes":    {EventPatch{Notes: ptr("")}, func(e *Event) { e.Notes = "" }},
		"url":      {EventPatch{URL: ptr("")}, func(e *Event) { e.URL = "" }},
		"location": {EventPatch{Location: ptr("Room 4")}, func(e *Event) { e.Location, e.Place = "Room 4", nil }},
		"no place": {EventPatch{Location: ptr("")}, func(e *Event) { e.Location, e.Place = "", nil }},
		"start": {plan(EventPlan{Start: "2026-04-06T18:00:00-04:00"}), func(e *Event) {
			moved := 34*24*time.Hour + 23*time.Hour
			e.Start, e.End = e.Start.Add(moved), e.End.Add(moved)
			e.Rings = []time.Time{e.AlarmsAt[0], e.Rings[1].Add(moved), e.Rings[2].Add(moved)}
		}},
		"end":          {plan(EventPlan{End: "2026-03-02T20:00:00-05:00"}), func(e *Event) { e.End = e.Start.Add(2 * time.Hour) }},
		"availability": {plan(EventPlan{Availability: "busy"}), func(e *Event) { e.Availability = "busy" }},
		"privacy":      {plan(EventPlan{Privacy: "normal"}), func(e *Event) { e.Privacy = "" }},
		"no travel": {plan(EventPlan{TravelTime: ptr(0)}), func(e *Event) {
			e.TravelTime = 0
			e.Rings = []time.Time{e.Rings[0], e.Rings[1].Add(45 * time.Minute), e.Rings[2].Add(45 * time.Minute)}
		}},
		"no alarms":    {plan(EventPlan{Alarms: []int{}}), func(e *Event) { e.Alarms, e.Rings = nil, e.Rings[:1] }},
		"no set times": {plan(EventPlan{AlarmsAt: []time.Time{}}), func(e *Event) { e.AlarmsAt, e.Rings = nil, e.Rings[1:] }},
		"no repeat":    {EventPatch{ClearRecurrence: true}, func(e *Event) { e.Recurrence = nil }},
		"repeat": {plan(EventPlan{Recurrence: &Recurrence{Frequency: "daily", Count: 3}}),
			func(e *Event) { e.Recurrence = &Recurrence{Frequency: "daily", Interval: 1, Count: 3} }},
	} {
		t.Run(name, func(t *testing.T) {
			d := newEvent(draft{full: true})
			want, err := d.CreateEvent(t.Context(), EventInput{Title: "Dentist", Notes: "bring the card", URL: "https://example.com/visit", TimeZone: "America/New_York", EventPlan: fullPlan()})
			if err != nil {
				t.Fatal(err)
			}
			d.first = want.Start
			c.expect(&want)
			if got, want := eventText(t, d.change(t, c.patch, FutureEvents)), eventText(t, want); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestWhatAnotherProgramPutOnAnEventIsShownAndKept(t *testing.T) {
	d := newEvent(draft{full: true, foreign: true})
	e := d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: daily()})
	slices.Sort(e.Other)
	if len(e.Other) != 3 || !slices.Contains(e.Other, "an alarm that sends an email") || !slices.Contains(e.Other, "an alarm at a place") || !strings.HasPrefix(e.Other[2], `another repeat: {"frequency":`) {
		t.Errorf("other %q", e.Other)
	}
	e.Title = "Doctor"
	if got, want := eventText(t, d.change(t, EventPatch{Title: ptr("Doctor")}, FutureEvents)), eventText(t, e); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestAStartWithNoZoneIsATimeOnTheClock(t *testing.T) {
	d := newEvent(draft{})
	e := d.create(t, EventPlan{Start: "2026-07-02T10:00:00"})
	if !e.Floating || e.TimeZone != "" || !e.Start.Equal(time.Date(2026, 7, 2, 10, 0, 0, 0, time.Local)) || e.End.Sub(e.Start) != time.Hour {
		t.Errorf("a time with no zone: %v to %v, floating %v in %q", e.Start, e.End, e.Floating, e.TimeZone)
	}
	if e = d.change(t, EventPatch{EventPlan: EventPlan{Start: "2026-07-03T11:00:00"}}, ThisEvent); !e.Floating || !e.Start.Equal(time.Date(2026, 7, 3, 11, 0, 0, 0, time.Local)) {
		t.Errorf("moved: %v, floating %v", e.Start, e.Floating)
	}

	d = newEvent(draft{})
	e, err := d.CreateEvent(t.Context(), EventInput{Title: "Call", TimeZone: "Asia/Tokyo", EventPlan: EventPlan{Start: "2026-07-02T10:00:00", End: "2026-07-02T10:15:00"}})
	if err != nil || e.Start.Format(time.RFC3339) != "2026-07-02T10:00:00+09:00" || e.TimeZone != "Asia/Tokyo" || e.Floating || e.End.Sub(e.Start) != 15*time.Minute {
		t.Errorf("a time in Tokyo: %v in %q, %v", e.Start, e.TimeZone, err)
	}
	if e = d.change(t, EventPatch{EventPlan: EventPlan{Start: "2026-07-03T11:00:00"}}, ThisEvent); e.Start.Format(time.RFC3339) != "2026-07-03T11:00:00+09:00" || e.TimeZone != "Asia/Tokyo" {
		t.Errorf("an event in Tokyo left its clock: %v in %q", e.Start, e.TimeZone)
	}
	if e = d.create(t, EventPlan{Start: "2026-07-02T10:00:00Z"}); e.TimeZone == "" || e.Floating {
		t.Errorf("a moment has the zone %q", e.TimeZone)
	}
}

func TestAnAllDayEventTakesDaysAndGivesThemUp(t *testing.T) {
	d := newEvent(draft{})
	e, err := d.CreateEvent(t.Context(), EventInput{Title: "Holiday", AllDay: true, EventPlan: EventPlan{Start: "2026-08-01", End: "2026-08-03", Alarms: []int{-540}}})
	if err != nil || !e.AllDay || e.Floating || e.End.Format(time.DateOnly) != "2026-08-03" || len(e.Rings) != 1 || e.Rings[0].Format(clockTime) != "2026-08-01T09:00:00" {
		t.Fatalf("%+v, %v", e, err)
	}
	if e = d.change(t, EventPatch{EventPlan: EventPlan{Start: "2026-08-10"}}, ThisEvent); e.Start.Format(time.DateOnly) != "2026-08-10" || e.End.Format(time.DateOnly) != "2026-08-12" {
		t.Errorf("moved to %v until %v", e.Start, e.End)
	}
	e = d.change(t, EventPatch{AllDay: ptr(false), EventPlan: EventPlan{Start: "2026-08-10T09:00:00Z", End: "2026-08-10T10:00:00Z"}}, ThisEvent)
	if e.AllDay || e.Floating || !e.Start.Equal(day(8, 10, 9)) || !slices.Equal(e.Alarms, []float64{-540}) || !strings.Contains(e.Also, "alarms now count") {
		t.Errorf("%+v, also %q", e, e.Also)
	}
	d.change(t, EventPatch{AllDay: ptr(true), TimeZone: ptr("")}, ThisEvent) // as the store keeps one
	if e = d.change(t, EventPatch{AllDay: ptr(false), EventPlan: EventPlan{Start: "2026-08-10T09:00:00Z"}}, ThisEvent); e.Floating {
		t.Error("a moment became a time on any clock")
	}
	if _, err = d.UpdateEvent(t.Context(), "e", nil, EventPatch{EventPlan: EventPlan{Start: "2026-08-10"}}, ThisEvent); err == nil {
		t.Error("a day was taken for an event with a time")
	}
}

// EventKit itself puts one alarm at 09:00 in place of all that count from the start.
func TestTheAlarmsStayWhenAnEventBecomesAllDay(t *testing.T) {
	d := newEvent(draft{})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Alarms: []int{60, 10}, AlarmsAt: []time.Time{day(3, 1, 8)}})
	e := d.change(t, EventPatch{AllDay: ptr(true)}, ThisEvent)
	if slices.Sort(e.Alarms); !slices.Equal(e.Alarms, []float64{10, 60}) || len(e.AlarmsAt) != 1 || !strings.Contains(e.Also, "count from midnight") {
		t.Errorf("alarms %v at %v, also %q", e.Alarms, e.AlarmsAt, e.Also)
	}
	d = newEvent(draft{})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Alarms: []int{60}})
	if e = d.change(t, EventPatch{AllDay: ptr(true), EventPlan: EventPlan{Alarms: []int{900}}}, ThisEvent); !slices.Equal(e.Alarms, []float64{900}) || e.Also != "" {
		t.Errorf("alarms %v, also %q", e.Alarms, e.Also)
	}
}

func TestAlarmsCountFromTheTimeToLeaveAndFollowIt(t *testing.T) {
	d := newEvent(draft{full: true})
	e := d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", TravelTime: ptr(30), Alarms: []int{120}})
	if len(e.Rings) != 1 || !e.Rings[0].Equal(time.Date(2026, 3, 2, 15, 30, 0, 0, time.UTC)) || strings.Contains(e.Also, "NOT kept") {
		t.Errorf("two hours before leaving at 17:30 rings at %v, also %q", e.Rings, e.Also)
	}
	e = d.change(t, EventPatch{EventPlan: EventPlan{TravelTime: ptr(60)}}, ThisEvent)
	if len(e.Rings) != 1 || !e.Rings[0].Equal(day(3, 2, 15)) || !strings.Contains(e.Also, "moved with the travel time") {
		t.Errorf("with a longer journey: %v, also %q", e.Rings, e.Also)
	}
	// 15:00 is also a set time now: one alarm for one moment.
	e = d.change(t, EventPatch{EventPlan: EventPlan{AlarmsAt: []time.Time{day(3, 2, 15)}}}, ThisEvent)
	if len(e.Rings) != 1 || len(e.AlarmsAt) != 0 || !strings.Contains(e.Also, "same moment") {
		t.Errorf("rings %v, set %v, also %q", e.Rings, e.AlarmsAt, e.Also)
	}
}

func TestWhatACalendarDoesNotTakeIsRefusedInPlainWords(t *testing.T) {
	timed := EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: daily()}
	over := &Recurrence{Frequency: "daily", Until: ptr(day(1, 1, 0))}
	for name, c := range map[string]struct {
		d     draft
		patch EventPatch
		span  Span
		want  string
	}{
		"travel time":              {draft{}, EventPatch{EventPlan: EventPlan{TravelTime: ptr(5)}}, FutureEvents, "added up"},
		"privacy":                  {draft{}, EventPatch{EventPlan: EventPlan{Privacy: "private"}}, FutureEvents, "does not take a private event"},
		"availability":             {draft{}, EventPatch{EventPlan: EventPlan{Availability: "busy"}}, FutureEvents, "does not take that availability"},
		"travel time, old macOS":   {draft{full: true, old: true}, EventPatch{EventPlan: EventPlan{TravelTime: ptr(5)}}, FutureEvents, "this version of macOS"},
		"privacy, old macOS":       {draft{full: true, old: true}, EventPatch{EventPlan: EventPlan{Privacy: "private"}}, FutureEvents, "this version of macOS"},
		"travel on a day":          {draft{full: true}, EventPatch{AllDay: ptr(true), EventPlan: EventPlan{TravelTime: ptr(5)}}, FutureEvents, "lasts all day"},
		"a repeat for one":         {draft{}, EventPatch{EventPlan: EventPlan{Recurrence: daily()}}, ThisEvent, "which occurrence"},
		"a repeat that is over":    {draft{}, EventPatch{EventPlan: EventPlan{Recurrence: over}}, FutureEvents, "ends before the start"},
		"a repeat that never is":   {draft{}, EventPatch{EventPlan: EventPlan{Recurrence: &Recurrence{Frequency: "yearly", Interval: 999}}}, FutureEvents, "never comes again after the start"},
		"a day for a timed event":  {draft{}, EventPatch{EventPlan: EventPlan{Start: "2026-03-04"}}, FutureEvents, "goes with allDay"},
		"a repeat set and cleared": {draft{}, EventPatch{ClearRecurrence: true, EventPlan: EventPlan{Recurrence: daily()}}, FutureEvents, "not both"},
	} {
		d := newEvent(c.d)
		d.create(t, timed)
		var from *time.Time
		if c.span == FutureEvents {
			from, c.patch.WholeHistory = &d.first, true
		}
		_, err := d.UpdateEvent(t.Context(), "e", from, c.patch, c.span)
		if want := c.want; name == "a repeat for one" {
			if !errors.Is(err, ErrNeedsOccurrence) {
				t.Errorf("%s: err = %v", name, err)
			}
			continue
		} else if inv := Invalid(""); !errors.As(err, &inv) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestAnOldMacOSStillReadsAndChangesTheRest(t *testing.T) {
	d := newEvent(draft{full: true, old: true})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", TravelTime: ptr(30), Privacy: "private"})
	e := d.change(t, EventPatch{Title: ptr("Doctor")}, ThisEvent)
	if e.Title != "Doctor" || e.TravelTime != 0 || e.Privacy != "" || len(e.Attachments) != 0 {
		t.Errorf("%+v", e)
	}
}

func TestOneOccurrenceKeepsWhatOnlyAWholeRepeatCanChange(t *testing.T) {
	first, occ := day(3, 2, 18), day(3, 9, 18)
	for name, c := range map[string]struct {
		patch EventPatch
		span  Span
		at    *time.Time
		ok    bool
	}{
		"title of one":             {EventPatch{Title: ptr("Doctor")}, ThisEvent, &occ, true},
		"travel time of one":       {EventPatch{EventPlan: EventPlan{TravelTime: ptr(5)}}, ThisEvent, &occ, true},
		"repeat of one":            {EventPatch{ClearRecurrence: true}, ThisEvent, &occ, false},
		"repeat from one on":       {EventPatch{ClearRecurrence: true, WholeHistory: true}, FutureEvents, &occ, true},
		"calendar of one":          {EventPatch{CalendarID: ptr("c")}, ThisEvent, &occ, false},
		"calendar from one on":     {EventPatch{CalendarID: ptr("c")}, FutureEvents, &occ, false},
		"calendar of all":          {EventPatch{CalendarID: ptr("c")}, FutureEvents, nil, true},
		"calendar from the first":  {EventPatch{CalendarID: ptr("c")}, FutureEvents, &first, true},
		"privacy of one":           {EventPatch{EventPlan: EventPlan{Privacy: "private"}}, ThisEvent, &occ, false},
		"privacy from one on":      {EventPatch{EventPlan: EventPlan{Privacy: "private"}}, FutureEvents, &occ, false},
		"privacy of all":           {EventPatch{EventPlan: EventPlan{Privacy: "private"}}, FutureEvents, nil, true},
		"privacy from the first":   {EventPatch{EventPlan: EventPlan{Privacy: "private"}}, FutureEvents, &first, true},
		"privacy beside the title": {EventPatch{Title: ptr("Doctor"), EventPlan: EventPlan{Privacy: "private"}}, ThisEvent, &occ, false},
	} {
		d := newEvent(draft{full: true})
		d.create(t, EventPlan{Start: at(first), Recurrence: daily()})
		if _, err := d.UpdateEvent(t.Context(), "e", c.at, c.patch, c.span); (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestAStartOffItsRepeatAndALostOccurrenceAreToldOf(t *testing.T) {
	d := newEvent(draft{})
	monday := &Recurrence{Frequency: "weekly", Weekdays: []string{"mon"}}
	if e := d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: monday}); e.Also != "" {
		t.Errorf("on a monday: also %q", e.Also)
	}
	if e := d.change(t, EventPatch{EventPlan: EventPlan{Recurrence: &Recurrence{Frequency: "weekly", Weekdays: []string{"tue"}}}}, FutureEvents); !strings.Contains(e.Also, "not on a day its repeat falls on") || !strings.Contains(e.Also, "changed by hand") {
		t.Errorf("also %q", e.Also)
	}
}

// kept is what a calendar reads back when it kept all that TestWhatTheCalendarDidNotKeepIsNamed gives.
const kept = `"id":"e","calendarId":"c","title":"Doctor","start":"2026-03-02T18:00:00Z","end":"2026-03-02T19:00:00Z","timeZone":"UTC","url":"https://example.com/a","notes":"card",` +
	`"location":"Office","place":{"title":"Office","latitude":53.5,"longitude":-6.5},"availability":"free","privacy":"private","travelTime":30,` +
	`"alarms":[5],"alarmsAt":["2026-03-01T08:00:00Z"],"rings":["2026-03-01T08:00:00Z","2026-03-02T17:25:00Z"],` +
	`"recurrences":[{"frequency":"monthly","interval":2,"until":"2026-12-31T23:59:59Z","days":[{"day":6,"week":-1}],"setPositions":[1]}]`

func TestWhatTheCalendarDidNotKeepIsNamed(t *testing.T) {
	patch := EventPatch{Title: ptr("Doctor"), CalendarID: ptr("c"), URL: ptr("https://example.com/a"), Notes: ptr("card"), TimeZone: ptr("UTC"),
		EventPlan: EventPlan{Start: "2026-03-02T18:00:00Z", End: "2026-03-02T19:00:00Z", TravelTime: ptr(30), Privacy: "private", Availability: "free",
			Alarms: []int{5}, AlarmsAt: []time.Time{day(3, 1, 8)}, Place: office(),
			Recurrence: &Recurrence{Frequency: "monthly", Interval: 2, LastDay: "2026-12-31", Weekdays: []string{"last friday"}, SetPositions: []int{1}}}}
	change := func(from, to string) string {
		reply := strings.Replace(kept, from, to, 1)
		if from != to && reply == kept {
			t.Fatalf("nothing like %s", from)
		}
		_, s := newFake(map[string]string{"updateEvent": `{"result":{` + reply + `}}`})
		e, err := s.UpdateEvent(t.Context(), "e", nil, patch, ThisEvent)
		if err != nil {
			t.Fatal(err)
		}
		return e.Also
	}
	if also := change("", ""); strings.Contains(also, "NOT kept") || !strings.Contains(also, "travel time and privacy") || !strings.Contains(also, "iCloud") {
		t.Errorf("all kept: also %q", also)
	}
	for _, c := range [][3]string{
		{`"Doctor"`, `"Dentist"`, "title"}, {`"calendarId":"c"`, `"calendarId":"d"`, "calendar"}, {`T18:00:00Z","end"`, `T18:30:00Z","end"`, "start"},
		{`T19:00:00Z"`, `T20:00:00Z"`, "end"}, {`example.com/a`, `example.com/b`, "url"}, {`"card"`, `""`, "notes"}, {`"timeZone":"UTC"`, `"timeZone":"Asia/Tokyo"`, "time zone"},
		{`"title":"Office"`, `"title":"Home"`, "place"}, {`53.5`, `54.5`, "place"}, {`"free"`, `"busy"`, "availability"}, {`"private"`, `""`, "privacy"},
		{`"travelTime":30`, `"travelTime":0`, "travel time"}, {`"alarms":[5]`, `"alarms":[]`, "alarm of 5"}, {`"rings":["2026-03-01T08:00:00Z",`, `"rings":[`, "alarm at 2026-03-01"},
		{`"monthly"`, `"weekly"`, "repeat"}, {`"interval":2`, `"interval":1`, "repeat"}, {`"until":"2026-12-31T23:59:59Z",`, ``, "repeat"}, {`2026-12-31T23`, `2026-11-30T23`, "repeat"},
		{`"week":-1`, `"week":1`, "repeat"}, {`"setPositions":[1]`, `"setPositions":[]`, "repeat"}, {`"recurrences"`, `"none"`, "repeat"},
	} {
		if also := change(c[0], c[1]); !strings.Contains(also, "NOT kept") || !strings.Contains(strings.Split(also, "NOT kept")[1], c[2]) {
			t.Errorf("%s became %s: also %q", c[0], c[1], also)
		}
	}
	if also := change(`"id"`, `"unread":true,"id"`); strings.Contains(also, "this Mac kept") {
		t.Errorf("not read back: also %q", also)
	}
}

func TestACountOfTheFilesTellsWhatWasLost(t *testing.T) {
	for name, c := range map[string]struct {
		had, have, lost string
	}{
		"a second one of the same name": {`"x.txt"`, `{"name":"x.txt"}`, `"x.txt"`},
		"one that was there before":     {`"old.txt"`, `{"name":"x.txt"}`, `"old.txt"`},
		"all kept":                      {`"x.txt"`, `{"name":"x.txt"},{"name":"x.txt"}`, ""},
	} {
		_, s := newFake(map[string]string{"attachments": `{"result":{"id":"e","had":[` + c.had + `],"attachments":[` + c.have + `]}}`})
		e, err := s.AddFiles(t.Context(), "e", nil, "", []string{"/s/x.txt"}, Guests{})
		if err != nil || strings.Contains(e.Also, "NOT kept") != (c.lost != "") || !strings.Contains(e.Also, c.lost) {
			t.Errorf("%s: also %q, %v", name, e.Also, err)
		}
		if strings.Contains(e.Also, "are on the event on this Mac") != (c.lost == "") {
			t.Errorf("%s: says the files are there: %q", name, e.Also)
		}
	}
}

func TestFilesKeepTheirNamesOnAnEvent(t *testing.T) {
	dir := t.TempDir()
	var paths []string
	for _, name := range []string{"ticket (1).pdf", "Билет №2.pdf", "Café.txt", "切符"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("made up"), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}
	d := newEvent(draft{full: true})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"})
	e, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, paths, Guests{})
	if err != nil || len(e.Attachments) != 4 || strings.Contains(e.Also, "NOT kept") {
		t.Fatalf("%+v, also %q, %v", e.Attachments, e.Also, err)
	}
	for _, p := range paths {
		if b, err := os.ReadFile(p); err != nil || string(b) != "made up" {
			t.Errorf("the original changed: %q, %v", b, err)
		}
	}
	if e.Attachments[0].Uploaded {
		t.Error("an attachment that is only here reads as uploaded")
	}
	if e = d.change(t, EventPatch{Title: ptr("Doctor")}, ThisEvent); len(e.Attachments) != 4 {
		t.Errorf("a new title left %d attachments", len(e.Attachments))
	}
}

func TestAFileMacOSCopiedIsNamed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ticket.pdf")
	if err := os.WriteFile(p, []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newEvent(draft{full: true})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"})
	e, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, []string{p}, Guests{})
	if err != nil || len(e.Copies) != 1 || e.Copies[0] == p {
		t.Fatalf("copies %q, %v", e.Copies, err)
	}
	// In a folder of its own, where the sweep looks for it.
	folder := filepath.Dir(e.Copies[0])
	if in := filepath.Dir(folder); filepath.Base(in) != "TemporaryItems" || !strings.HasPrefix(filepath.Base(folder), "NSIRD_") {
		t.Errorf("the copy is at %q", e.Copies[0])
	}
	if b, err := os.ReadFile(e.Copies[0]); err != nil || string(b) != "made up" {
		t.Errorf("the copy holds %q, %v", b, err)
	}
}

func TestFilesAreRefusedBeforeAnythingIsAttached(t *testing.T) {
	dir := t.TempDir()
	small, big := filepath.Join(dir, "small.txt"), filepath.Join(dir, "big.bin")
	for p, size := range map[string]int64{small: 1, big: 20_000_001} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, size); err != nil {
			t.Fatal(err)
		}
	}
	for name, c := range map[string]struct {
		d     draft
		files []string
		want  string
	}{
		"a calendar that takes none": {draft{}, []string{small}, "does not take attachments"},
		"an old macOS":               {draft{full: true, old: true}, []string{small}, "this version of macOS"},
		"too big":                    {draft{full: true}, []string{big}, "20 MB"},
		"too many":                   {draft{full: true}, slices.Repeat([]string{small}, 21), "at most 20"},
		"one that is gone":           {draft{full: true}, []string{small, filepath.Join(dir, "gone")}, "could not read"},
	} {
		d := newEvent(c.d)
		d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"})
		_, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, c.files, Guests{})
		if inv := Invalid(""); !errors.As(err, &inv) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestAFileThatWasNotKeptIsNamedAndGuestsAreCounted(t *testing.T) {
	f, s := newFake(map[string]string{"attachments": `{"result":{"id":"e","had":[],"attachments":[{"id":"a","name":"Cafe\u0301.txt"},{"id":"b","name":"x.txt"}]}}`})
	e, err := s.AddFiles(t.Context(), "e", nil, "all", []string{"/s/Caf\u00e9.txt", "/s/x.txt", "/s/y.txt"}, Guests{Known: 2})
	if err != nil || !strings.Contains(e.Also, `NOT kept`) || !strings.Contains(e.Also, `"y.txt"`) || strings.Contains(e.Also, "x.txt") || strings.Contains(e.Also, "Caf") {
		t.Errorf("also %q, %v", e.Also, err)
	}
	if a := f.args["attachments"]; a["guests"] != 2.0 || a["span"] != "future" {
		t.Errorf("args %v", a)
	}
	if e, err = s.RemoveFile(t.Context(), "e", nil, "", "a"); err != nil || !strings.Contains(e.Also, "STILL there") {
		t.Errorf("also %q, %v", e.Also, err)
	}
	f.replies["attachments"] = `{"error":"guests 3 unsure"}`
	var g Guests
	if _, err = s.AddFiles(t.Context(), "e", nil, "", []string{"/s/x"}, Guests{}); !errors.As(err, &g) || g != (Guests{3, true}) {
		t.Errorf("err = %v", err)
	}
}

// What a read of the event finds of ticket.pdf, the file just attached.
const (
	sent    = `,{"id":"b","name":"ticket.pdf","uploaded":true}`
	waiting = `,{"id":"b","name":"ticket.pdf","uploaded":false}`
	gone    = ""
)

// uploading is a Store that waits briefly for the upload of ticket.pdf, new on an event that also has
// old.pdf, which was never sent. reads is what each look for the upload finds, the last one for good.
func uploading(synced bool, reads ...string) (*fakeBridge, *Store) {
	event := func(ticket string) string {
		return `{"result":{"id":"e","synced":` + strconv.FormatBool(synced) + `,"had":["old.pdf"],"hadIds":["a"],"attachments":[{"id":"a","name":"old.pdf","uploaded":false}` + ticket + `]}}`
	}
	last := len(reads) - 1
	f, s := newFake(map[string]string{"attachments": event(waiting), "uploads": event(reads[last])})
	early := []string{`{"error":"event not found"}`}
	for _, ticket := range reads[:last] {
		early = append(early, event(ticket))
	}
	f.first = map[string][]string{"uploads": early}
	s.uploadWait, s.uploadPoll = 10*time.Second, time.Millisecond
	return f, s
}

func TestTheAnswerWaitsUntilICloudHasTheFiles(t *testing.T) {
	f, s := uploading(true, waiting, gone, sent)
	start := day(3, 2, 18)
	e, err := s.AddFiles(t.Context(), "e", &start, "", []string{"/s/ticket.pdf"}, Guests{})
	if err != nil || !strings.Contains(e.Also, "iCloud has the files") || strings.Contains(e.Also, "old.pdf") {
		t.Errorf("also %q, %v", e.Also, err)
	}
	if len(e.Attachments) != 2 || !e.Attachments[1].Uploaded {
		t.Errorf("attachments %+v", e.Attachments)
	}
	if a := f.args["uploads"]; a["id"] != "e" || a["occurrence"] != "2026-03-02T18:00:00Z" {
		t.Errorf("read %v", a)
	}
}

func TestAFileThatNeverReachesICloudIsToldOf(t *testing.T) {
	for name, c := range map[string]struct{ read, want string }{
		"still here only":        {waiting, `NOT in iCloud after 0 seconds, though on the event on this Mac, so tell the owner: "ticket.pdf". `},
		"no longer on the event": {gone, "NOT confirmed in iCloud"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, s := uploading(true, c.read)
			s.uploadWait = 500 * time.Millisecond // room for the two reads it takes, on a busy machine too
			e, err := s.AddFiles(t.Context(), "e", nil, "", []string{"/s/ticket.pdf"}, Guests{})
			if err != nil || !strings.Contains(e.Also, c.want) || strings.Contains(e.Also, "iCloud has the files") {
				t.Errorf("also %q, %v", e.Also, err)
			}
		})
	}
}

func TestAnUploadThatCouldNotBeLookedAtIsNotConfirmed(t *testing.T) {
	f, s := uploading(true, sent)
	f.replies["uploads"] = `{"error":"event not found"}`
	s.uploadWait = 20 * time.Millisecond
	e, err := s.AddFiles(t.Context(), "e", nil, "", []string{"/s/ticket.pdf"}, Guests{})
	if err != nil || !strings.Contains(e.Also, "not confirmed here") || strings.Contains(e.Also, "NOT in iCloud") {
		t.Errorf("also %q, %v", e.Also, err)
	}
}

func TestAnUploadThatIsNotWaitedForIsNotConfirmed(t *testing.T) {
	for name, c := range map[string]struct {
		synced     bool
		wait, left time.Duration
	}{
		"a calendar only on this Mac": {false, time.Second, time.Hour},
		"no wait":                     {true, 0, time.Hour},
		"a call about to run out":     {true, time.Second, uploadMargin - time.Second},
	} {
		f, s := uploading(c.synced, sent)
		s.uploadWait = c.wait
		ctx, cancel := context.WithTimeout(t.Context(), c.left)
		e, err := s.AddFiles(ctx, "e", nil, "", []string{"/s/ticket.pdf"}, Guests{})
		cancel()
		if err != nil || !strings.Contains(e.Also, "not confirmed here") || slices.Contains(f.ops, "uploads") {
			t.Errorf("%s: also %q after %v, %v", name, e.Also, f.ops, err)
		}
	}
}

func TestAFileTheSyncCannotReadIsNamedBeforeTheResult(t *testing.T) {
	f, s := uploading(true, sent)
	f.replies["attachments"] = strings.Replace(f.replies["attachments"], `"synced"`, `"protected":[{"name":"ticket.pdf","error":13}],"synced"`, 1)
	e, err := s.AddFiles(t.Context(), "e", nil, "", []string{"/s/ticket.pdf"}, Guests{})
	told, result := strings.Index(e.Also, `NOT made ready for the upload, so tell the owner: "ticket.pdf"`), strings.Index(e.Also, "iCloud has the files")
	if err != nil || told < 0 || result < told || !strings.Contains(e.Also, "(error 13)") {
		t.Errorf("also %q, %v", e.Also, err)
	}
}

// macCopy lays out the calendar's folder of attachments, with files as macOS's own copy of one attachment.
func macCopy(t *testing.T, files ...string) (root, dir string) {
	t.Helper()
	root = t.TempDir()
	dir = filepath.Join(root, "account", "ID-1")
	for _, d := range []string{dir, filepath.Join(root, "another", "ID-2")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("macOS's"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, dir
}

// original is the file that was attached, whose text says which of the two a copy came from.
func original(t *testing.T, text string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ticket.pdf")
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func unprotect(t *testing.T, root, uuid, from string, always bool) int {
	t.Helper()
	body, _ := json.Marshal(request{Op: "unprotect", Args: map[string]any{"root": root, "uuid": uuid, "from": from, "always": always}})
	var out struct{ Result struct{ Error *int } }
	if raw := nativeInvoke(string(body)); json.Unmarshal([]byte(raw), &out) != nil || out.Result.Error == nil {
		t.Fatalf("answer %s", raw)
	}
	return *out.Result.Error
}

// held is what a folder holds, by name.
func held(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, x := range entries {
		b, err := os.ReadFile(filepath.Join(dir, x.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[x.Name()] = string(b)
	}
	return out
}

func TestTheCopyOfMacOSIsReplacedUnderItsOwnName(t *testing.T) {
	const name = "Caf\u00e9 №2.pdf"
	root, dir := macCopy(t, name)
	from := original(t, "owner's")
	if n := unprotect(t, root, "ID-1", from, true); n != 0 {
		t.Fatalf("error %d", n)
	}
	if got := held(t, dir); !maps.Equal(got, map[string]string{name: "owner's"}) {
		t.Errorf("holds %q", got)
	}
	if is, err := os.Stat(filepath.Join(dir, name)); err != nil || is.Mode() != 0o600 {
		t.Errorf("mode %v, %v", is.Mode(), err)
	}
	if b, err := os.ReadFile(from); err != nil || string(b) != "owner's" {
		t.Errorf("the original changed: %q, %v", b, err)
	}
}

func TestACopyClosedWhileTheMacIsLockedIsOpenedUp(t *testing.T) {
	const protectedUnlessOpen = 2
	root, dir := macCopy(t, "ticket.pdf")
	copied := filepath.Join(dir, "ticket.pdf")
	class := func(set int) int {
		t.Helper()
		f, err := os.Open(copied)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if set != 0 {
			if _, err := unix.FcntlInt(f.Fd(), unix.F_SETPROTECTIONCLASS, set); err != nil {
				t.Skipf("this disk has no data protection: %v", err)
			}
		}
		is, err := unix.FcntlInt(f.Fd(), unix.F_GETPROTECTIONCLASS, 0)
		if err != nil {
			t.Skipf("this disk has no data protection: %v", err)
		}
		return is
	}
	if is := class(protectedUnlessOpen); is != protectedUnlessOpen {
		t.Skipf("this disk keeps class %d", is)
	}
	if n := unprotect(t, root, "ID-1", original(t, "owner's"), false); n != 0 {
		t.Fatalf("error %d", n)
	}
	if is := class(0); is == 1 || is == protectedUnlessOpen {
		t.Errorf("still of class %d", is)
	}
	if got := held(t, dir); !maps.Equal(got, map[string]string{"ticket.pdf": "owner's"}) {
		t.Errorf("holds %q", got)
	}
}

func TestACopyThatCanBeReadIsLeftAlone(t *testing.T) {
	root, dir := macCopy(t, "ticket.pdf")
	before, err := os.Stat(filepath.Join(dir, "ticket.pdf"))
	if err != nil {
		t.Fatal(err)
	}
	if n := unprotect(t, root, "ID-1", original(t, "owner's"), false); n != 0 {
		t.Fatalf("error %d", n)
	}
	if after, err := os.Stat(filepath.Join(dir, "ticket.pdf")); err != nil || !os.SameFile(before, after) {
		t.Errorf("it was replaced, %v", err)
	}
}

func TestNothingButTheCopyOfTheFileIsReplaced(t *testing.T) {
	for name, c := range map[string]struct {
		files      []string
		uuid, text string
	}{
		"another size": {[]string{"ticket.pdf"}, "ID-1", "longer than it"},
		"no such id":   {[]string{"ticket.pdf"}, "ID-3", "owner's"},
		"two files":    {[]string{"ticket.pdf", "other.pdf"}, "ID-1", "owner's"},
	} {
		root, dir := macCopy(t, c.files...)
		before := held(t, dir)
		if n := unprotect(t, root, c.uuid, original(t, c.text), true); n == 0 {
			t.Errorf("%s: no error", name)
		}
		if after := held(t, dir); !maps.Equal(before, after) {
			t.Errorf("%s: holds %q", name, after)
		}
	}
}

func TestAnAttachmentGoesByItsID(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ticket.pdf")
	if err := os.WriteFile(p, []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newEvent(draft{full: true})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"})
	e, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, []string{p}, Guests{})
	if err != nil || len(e.Attachments) != 1 || e.Attachments[0].ID == "" {
		t.Fatalf("%+v, %v", e.Attachments, err)
	}
	if _, err := d.RemoveFile(t.Context(), "e", nil, ThisEvent, "no such id"); err == nil {
		t.Error("an unknown id was taken")
	}
}

func TestOneOddEventDoesNotHideTheOthers(t *testing.T) {
	_, s := newFake(map[string]string{"events": `{"result":{"items":[
	 {"id":"odd","start":"2026-03-02T18:00:00Z","end":"2026-03-02T19:00:00Z","alarmsAt":["later"],"created":"long ago","other":["an attachment that cannot be read"]},
	 {"id":"plain","start":"2026-03-02T18:00:00Z","end":"2026-03-02T19:00:00Z"}]}}`})
	es, _, err := s.Events(t.Context(), day(3, 1, 0), day(4, 1, 0), nil, "", 0, "")
	if err != nil || len(es) != 2 || len(es[0].Other) != 2 || es[0].Created != nil {
		t.Errorf("%+v, %v", es, err)
	}
}

func TestGuestsAreNotSentAnythingWithoutAWord(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ticket.pdf")
	if err := os.WriteFile(p, []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := newEvent(draft{full: true, guest: true})
	if e := d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"}); len(e.Attendees) != 1 {
		t.Fatalf("attendees %+v", e.Attendees)
	}
	if e := d.change(t, EventPatch{EventPlan: EventPlan{Start: "2026-03-02T19:00:00Z"}}, ThisEvent); !strings.Contains(e.Also, "guests an update: 1") {
		t.Errorf("a new time: also %q", e.Also)
	}
	if e := d.change(t, EventPatch{EventPlan: EventPlan{Alarms: []int{5}, TravelTime: ptr(10)}}, ThisEvent); strings.Contains(e.Also, "guests") {
		t.Errorf("what is only the owner's: also %q", e.Also)
	}
	for _, told := range []int{0, 2} {
		var g Guests
		if _, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, []string{p}, Guests{Known: told}); !errors.As(err, &g) || g.Known != 1 || g.Unsure {
			t.Errorf("told of %d guests: err = %v", told, err)
		}
	}
	if e, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, []string{p}, Guests{Known: 1}); err != nil || len(e.Attachments) != 1 || !strings.Contains(e.Also, "guests") {
		t.Errorf("attachments %+v, also %q, %v", e.Attachments, e.Also, err)
	}
}

// macOS counts whole days by the calendar, and an alarm at 09:00 of an all-day event by the clock on
// the wall. In Dublin the clocks go forward on 29 March 2026 and back on 25 October.
func TestAlarmsRingAtTheTimeMacOSWorksOut(t *testing.T) {
	dublin, err := time.LoadLocation("Europe/Dublin")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		allDay bool
		start  When
		travel int
		alarm  int
		want   string
	}{
		"a day before, over the change":    {false, "2026-03-29T18:00:00+01:00", 0, 1440, "2026-03-28T18:00:00Z"},
		"24 hours is a day too, in autumn": {false, "2026-10-25T18:00:00Z", 0, 1440, "2026-10-24T18:00:00+01:00"},
		"a day and an hour before":         {false, "2026-03-29T18:00:00+01:00", 0, 1500, "2026-03-28T17:00:00Z"},
		"hours are hours":                  {false, "2026-03-29T06:00:00+01:00", 0, 600, "2026-03-28T19:00:00Z"},
		"a day before leaving":             {false, "2026-03-29T18:00:00+01:00", 40, 1440, "2026-03-28T17:20:00Z"},
		"all day at nine":                  {true, "2026-03-29", 0, -540, "2026-03-29T09:00:00+01:00"},
		"all day at nine, in autumn":       {true, "2026-10-25", 0, -540, "2026-10-25T09:00:00Z"},
		"all day, nine the day before":     {true, "2026-03-30", 0, 900, "2026-03-29T09:00:00+01:00"},
		"all day, nine two days before":    {true, "2026-03-31", 0, 2340, "2026-03-29T09:00:00+01:00"},
	} {
		d := newEvent(draft{full: true, zone: "Europe/Dublin"})
		p := EventPlan{Start: c.start, Alarms: []int{c.alarm}}
		if c.travel > 0 {
			p.TravelTime = &c.travel
		}
		e, err := d.CreateEvent(t.Context(), EventInput{Title: "x", AllDay: c.allDay, EventPlan: p})
		if err != nil || len(e.Rings) != 1 || e.Rings[0].In(dublin).Format(time.RFC3339) != c.want {
			t.Errorf("%s: rings %v, want %s, %v", name, e.Rings, c.want, err)
		}
	}
}

func TestAnAlarmOfAnotherKindIsNotTakenForADouble(t *testing.T) {
	d := newEvent(draft{full: true, foreign: true})
	e := d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: daily()})
	if !slices.Contains(e.Alarms, 1.5) || !slices.Contains(e.Alarms, 20) {
		t.Fatalf("alarms %v", e.Alarms)
	}
	set := time.Date(2026, 3, 2, 17, 40, 0, 0, time.UTC) // where the one with a sound rings
	e = d.change(t, EventPatch{EventPlan: EventPlan{AlarmsAt: []time.Time{set}}}, FutureEvents)
	if !slices.Contains(e.Alarms, 20) || len(e.AlarmsAt) != 1 {
		t.Errorf("alarms %v at %v, also %q", e.Alarms, e.AlarmsAt, e.Also)
	}
}

func TestNewNotesKeepTheVideoCall(t *testing.T) {
	const call = "----( Video Call )----\nhttps://example.com/join/1\n---===---"
	d := newEvent(draft{})
	if _, err := d.CreateEvent(t.Context(), EventInput{Title: "Call", Notes: "bring the card\n\n" + call, EventPlan: EventPlan{Start: "2026-03-02T18:00:00Z"}}); err != nil {
		t.Fatal(err)
	}
	for given, want := range map[string]string{
		"bring the form":                      "bring the form\n\n" + call,
		"":                                    call,
		"bring both\n\n" + call + "\nthe end": "bring both\n\n" + call + "\nthe end",
	} {
		e := d.change(t, EventPatch{Notes: ptr(given)}, ThisEvent)
		if e.Notes != want || strings.Contains(e.Also, "video call") == strings.Contains(given, call) {
			t.Errorf("notes %q became %q, also %q", given, e.Notes, e.Also)
		}
	}
	changed := strings.Replace(call, "join/1", "join/2", 1)
	if _, err := d.UpdateEvent(t.Context(), "e", nil, EventPatch{Notes: ptr("other\n" + changed)}, ThisEvent); err == nil || !strings.Contains(err.Error(), "video call") {
		t.Errorf("a video call was changed in the notes: err = %v", err)
	}
}

func TestAMomentGivenToAFloatingEventIsToldOf(t *testing.T) {
	d := newEvent(draft{})
	d.create(t, EventPlan{Start: "2026-07-02T10:00:00"})
	if e := d.change(t, EventPatch{EventPlan: EventPlan{Start: "2026-07-03T11:00:00Z"}}, ThisEvent); !e.Floating || !strings.Contains(e.Also, "wherever the owner is") {
		t.Errorf("floating %v, also %q", e.Floating, e.Also)
	}
	if e := d.change(t, EventPatch{TimeZone: ptr("Europe/Dublin"), EventPlan: EventPlan{Start: "2026-07-03T11:00:00Z"}}, ThisEvent); e.Floating || e.Also != "" {
		t.Errorf("with a zone: floating %v, also %q", e.Floating, e.Also)
	}
}

func ticket(t *testing.T) []string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ticket.pdf")
	if err := os.WriteFile(p, []byte("made up"), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{p}
}

// EventKit copies a file on a repeat to the occurrences changed by hand, which can have guests of their own.
func TestGuestsOfOccurrencesChangedByHandAreCounted(t *testing.T) {
	files := ticket(t)
	pat, sam := "pat@example.org", "sam@example.com"
	for name, c := range map[string]struct {
		d    draft
		want Guests
	}{
		"on two of them":                               {draft{others: []other{{Start: "2026-03-03T18:00:00Z", Guest: pat}, {Start: "2026-03-04T18:00:00Z", Guest: sam}}}, Guests{Known: 2}},
		"the same one twice":                           {draft{others: []other{{Start: "2026-03-03T18:00:00Z", Guest: pat}, {Start: "2026-03-04T18:00:00Z", Guest: "PAT@example.org"}}}, Guests{Known: 1}},
		"on the first one as well":                     {draft{guest: true, others: []other{{Start: "2026-03-03T18:00:00Z", Guest: pat}}}, Guests{Known: 2}},
		"on one the store does not list, ten years on": {draft{others: []other{{Start: "2036-03-03T18:00:00Z", Guest: pat, Hand: true}}}, Guests{Known: 1}},
		"none, but it was split":                       {draft{split: true}, Guests{Unsure: true}},
		"one, and it was split":                        {draft{split: true, others: []other{{Start: "2026-03-03T18:00:00Z", Guest: pat}}}, Guests{Known: 1, Unsure: true}},
		"none, but an old macOS cannot tell":           {draft{old: true}, Guests{Unsure: true}},
	} {
		c.d.full = true
		d := newEvent(c.d)
		d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: daily()})
		for _, told := range []Guests{{}, {Known: c.want.Known}, {Known: c.want.Known + 1, Unsure: true}} {
			if told == c.want {
				continue
			}
			var g Guests
			if _, err := d.AddFiles(t.Context(), "e", nil, FutureEvents, files, told); !errors.As(err, &g) || g != c.want {
				t.Errorf("%s, told %+v: err = %v", name, told, err)
			}
		}
		if e := d.change(t, EventPatch{Title: ptr("Doctor")}, FutureEvents); !strings.Contains(e.Also, "guests") {
			t.Errorf("%s: a new title: also %q", name, e.Also)
		}
		if c.d.old { // it takes no file either
			continue
		}
		if e, err := d.AddFiles(t.Context(), "e", nil, FutureEvents, files, c.want); err != nil || len(e.Attachments) != 1 {
			t.Errorf("%s, told the truth: %v", name, err)
		}
	}
	// A plain weekly event with no last day and nobody invited must not teach Claude to agree to unknown guests.
	d := newEvent(draft{full: true, others: []other{{Start: "2026-03-09T18:00:00Z"}, {Start: "2026-03-17T18:00:00Z", Hand: true}}})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: &Recurrence{Frequency: "weekly"}})
	if e, err := d.AddFiles(t.Context(), "e", nil, FutureEvents, files, Guests{}); err != nil || strings.Contains(e.Also, "guests") {
		t.Errorf("a file: also %q, %v", e.Also, err)
	}
	if e := d.change(t, EventPatch{Title: ptr("Doctor")}, FutureEvents); strings.Contains(e.Also, "guests") {
		t.Errorf("a new title: also %q", e.Also)
	}
}

// With span all and no occurrence the first one ever is meant, and all since would go or move.
func TestARepeatIsNotChangedFromItsBeginningWithoutAWord(t *testing.T) {
	for name, p := range map[string]EventPatch{
		"its end":      {ClearRecurrence: true},
		"a new repeat": {EventPlan: EventPlan{Recurrence: daily()}},
		"a new start":  {EventPlan: EventPlan{Start: "2026-06-01T18:00:00Z"}},
		"a new end":    {EventPlan: EventPlan{End: "2026-06-01T18:00:00Z"}},
		"all day":      {AllDay: ptr(true)},
		"a new zone":   {TimeZone: ptr("Asia/Tokyo")},
	} {
		d := newEvent(draft{others: []other{{Start: "2026-03-09T18:00:00Z"}, {Start: "2126-03-16T18:00:00Z"}}})
		if _, err := d.CreateEvent(t.Context(), EventInput{Title: "x", TimeZone: "UTC", EventPlan: EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: &Recurrence{Frequency: "weekly"}}}); err != nil {
			t.Fatal(err)
		}
		_, err := d.UpdateEvent(t.Context(), "e", nil, p, FutureEvents)
		var from FromWhen
		if !errors.As(err, &from) || from != (FromWhen{First: "2026-03-02T18:00:00Z", Next: "2126-03-16T18:00:00Z"}) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	d := newEvent(draft{})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: daily()})
	if _, err := d.UpdateEvent(t.Context(), "e", nil, EventPatch{Title: ptr("Doctor")}, FutureEvents); err != nil {
		t.Errorf("a title drops nothing: %v", err)
	}
	d = newEvent(draft{})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"})
	if _, err := d.UpdateEvent(t.Context(), "e", nil, EventPatch{EventPlan: EventPlan{Recurrence: daily()}}, FutureEvents); err != nil {
		t.Errorf("an event that did not repeat: %v", err)
	}
}

func TestTheAnswerSaysWhatStaysOfARepeatAndWhatGoes(t *testing.T) {
	past, later := other{Start: "2026-02-23T18:00:00Z"}, []other{{Start: "2026-03-09T18:00:00Z"}, {Start: "2026-03-16T18:00:00Z"}}
	for name, c := range map[string]struct {
		others []other
		ends   bool
		patch  EventPatch
		want   []string
		never  string
	}{
		"its end":          {append(later, past), true, EventPatch{ClearRecurrence: true}, []string{"2026-02-23 18:00", "stay", "2026-03-09 18:00", "2026-03-16 18:00", "are gone"}, "without an end"},
		"without a last":   {append(later, past), false, EventPatch{ClearRecurrence: true}, []string{"from 2026-03-09 18:00 on", "are gone"}, "2026-03-16"},
		"from the first":   {later, true, EventPatch{ClearRecurrence: true}, []string{"none before"}, "2026-02-23"},
		"a new repeat":     {append(later, past), true, EventPatch{EventPlan: EventPlan{Recurrence: daily()}}, []string{"2026-02-23 18:00", "stay", "from 2026-03-02 18:00 on", "new repeat"}, "2026-03-09"},
		"moved":            {append(later, past), true, EventPatch{EventPlan: EventPlan{Start: "2026-03-02T19:00:00Z"}}, []string{"2026-02-23 18:00", "stay", "moved"}, "are gone"},
		"only a new title": {append(later, past), true, EventPatch{Title: ptr("Doctor")}, nil, "stay"},
	} {
		d := newEvent(draft{others: c.others})
		weekly := &Recurrence{Frequency: "weekly"}
		if c.ends {
			weekly.LastDay = "2026-03-16"
		}
		e, err := d.CreateEvent(t.Context(), EventInput{Title: "Class", TimeZone: "UTC", EventPlan: EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: weekly}})
		if err != nil {
			t.Fatal(err)
		}
		c.patch.WholeHistory = true
		if e, err = d.UpdateEvent(t.Context(), "e", &e.Start, c.patch, FutureEvents); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		for _, w := range c.want {
			if !strings.Contains(e.Also, w) {
				t.Errorf("%s: no %q in %q", name, w, e.Also)
			}
		}
		if strings.Contains(e.Also, c.never) {
			t.Errorf("%s: %q in %q", name, c.never, e.Also)
		}
	}
}

func TestAFileOnASharedCalendarIsToldOf(t *testing.T) {
	for name, c := range map[string]struct {
		sharing any
		want    string
	}{"shared": {1, "is shared"}, "shared by someone else": {2, "is shared"}, "not known": {nil, "whether its calendar is shared"}, "not shared": {0, ""}} {
		d := newEvent(draft{full: true, sharing: c.sharing})
		d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z"})
		e, err := d.AddFiles(t.Context(), "e", nil, ThisEvent, ticket(t), Guests{})
		if err != nil || !strings.Contains(e.Also, c.want) || strings.Contains(e.Also, "can see the files") != (c.want != "") {
			t.Errorf("%s: also %q, %v", name, e.Also, err)
		}
		if e = d.change(t, EventPatch{Title: ptr("Doctor")}, ThisEvent); strings.Contains(e.Also, "shared") {
			t.Errorf("%s: a new title: also %q", name, e.Also)
		}
	}
}

// The other tests stand in for what the calendar says; this asks EventKit's own class.
func TestEventKitSaysWhetherACalendarIsShared(t *testing.T) {
	body, _ := json.Marshal(request{Op: "draftSharing"})
	if got := nativeInvoke(string(body)); got != `{"result":0}` {
		t.Errorf("a new calendar, shared with nobody: %s", got)
	}
}

func TestNewAlarmsKeepAnEmailAndNameASoundThatWent(t *testing.T) {
	d := newEvent(draft{full: true, foreign: true})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: daily()})
	e := d.change(t, EventPatch{EventPlan: EventPlan{Alarms: []int{120}}}, FutureEvents)
	if slices.Sort(e.Alarms); !slices.Equal(e.Alarms, []float64{1.5, 120}) || !slices.Contains(e.Other, "an alarm that sends an email") {
		t.Errorf("alarms %v, other %q", e.Alarms, e.Other)
	}
	if !strings.Contains(e.Also, "sends an email or opens a file stayed") || !strings.Contains(e.Also, "a sound of its own went: 20 minutes before") {
		t.Errorf("also %q", e.Also)
	}
	if e = d.change(t, EventPatch{EventPlan: EventPlan{AlarmsAt: []time.Time{}}}, FutureEvents); strings.Contains(e.Also, "alarm") {
		t.Errorf("no such alarm was touched: also %q", e.Also)
	}
}

func TestAnOccurrenceWithoutATitleIsFoundAgain(t *testing.T) {
	for args, want := range map[[2]string]string{{"", ""}: "true", {"Class", "Class"}: "true", {"Class", ""}: "false"} {
		named := map[string]any{}
		for i, key := range []string{"title", "other"} {
			if args[i] != "" {
				named[key] = args[i]
			}
		}
		body, _ := json.Marshal(request{Op: "draftTitles", Args: named})
		if got := nativeInvoke(string(body)); got != `{"result":`+want+`}` {
			t.Errorf("%q: %s", args, got)
		}
	}
}

// The zone, the link and the time are read back from an event that EventKit made, which writes them its own way.
func TestWhatMacOSWritesItsOwnWayWasKept(t *testing.T) {
	for name, c := range map[string]struct {
		zone, url string
		start     When
	}{
		"UTC, which macOS calls GMT": {zone: "UTC", start: "2026-03-02T18:00:00"},
		"another name of a zone":     {zone: "Asia/Calcutta", start: "2026-03-02T18:00:00"},
		"an umlaut and brackets":     {url: "https://example.com/\u00fc?a=[x]", start: "2026-03-02T18:00:00Z"},
		"a host with an umlaut":      {url: "https://m\u00fcnchen.example/x", start: "2026-03-02T18:00:00Z"},
	} {
		d := newEvent(draft{full: true})
		e, err := d.CreateEvent(t.Context(), EventInput{Title: "x", URL: c.url, TimeZone: c.zone, EventPlan: EventPlan{Start: c.start}})
		if err != nil || strings.Contains(e.Also, "NOT kept") {
			t.Errorf("%s: also %q, %v", name, e.Also, err)
		}
	}
	d := newEvent(draft{full: true})
	if _, err := d.CreateEvent(t.Context(), EventInput{Title: "x", TimeZone: "Europe/Dublin", EventPlan: EventPlan{Start: "2026-10-24T01:30:00"}}); err != nil {
		t.Fatal(err)
	}
	for _, twice := range []When{"2026-10-25T01:00:00", "2026-10-25T01:30:00"} { // the clocks go back at two
		if e := d.change(t, EventPatch{EventPlan: EventPlan{Start: twice}}, ThisEvent); strings.Contains(e.Also, "NOT kept") {
			t.Errorf("%s: %v, also %q", twice, e.Start, e.Also)
		}
	}
	at := time.Date(2026, 3, 2, 18, 0, 0, 0, time.UTC)
	for given, is := range map[string]string{"UTC": "Europe/London", "Europe/Dublin": "", "": "GMT"} {
		if sameZone(given, is, at) {
			t.Errorf("%q passes for %q", is, given)
		}
	}
	dublin, _ := time.LoadLocation("Europe/Dublin")
	for _, h := range []int{0, 1} { // 01:30 in summer time, and again an hour later
		if again := time.Date(2026, 10, 25, h, 30, 0, 0, time.UTC).In(dublin); !When("2026-10-25T01:30:00").is(again) {
			t.Errorf("%v does not read 01:30", again)
		}
	}
}

func TestAnOccurrenceChangedByHandIsNotTakenForTheStartOfItsRepeat(t *testing.T) {
	files := ticket(t)
	for name, c := range map[string]struct {
		master string
		refuse string
	}{"the repeat is found": {"2026-03-02T18:00:00Z", "the first one"}, "it is not": {"", "the first one"}} {
		d := newEvent(draft{full: true, byHand: c.master, isByHand: true})
		d.create(t, EventPlan{Start: "2026-03-10T19:00:00Z"})
		for what, change := range map[string]func() error{
			"a file": func() error { _, err := d.AddFiles(t.Context(), "e", nil, FutureEvents, files, Guests{}); return err },
			"a calendar": func() error {
				_, err := d.UpdateEvent(t.Context(), "e", nil, EventPatch{CalendarID: ptr("c")}, FutureEvents)
				return err
			},
			"by its own start": func() error {
				_, err := d.UpdateEvent(t.Context(), "e", ptr(time.Date(2026, 3, 10, 19, 0, 0, 0, time.UTC)), EventPatch{EventPlan: EventPlan{Privacy: "private"}}, FutureEvents)
				return err
			},
		} {
			if err := change(); err == nil || !strings.Contains(err.Error(), c.refuse) {
				t.Errorf("%s, %s: err = %v", name, what, err)
			}
		}
		e := d.change(t, EventPatch{Title: ptr("Doctor")}, FutureEvents)
		if unsure := strings.Contains(e.Also, "guests"); unsure != (c.master == "") {
			t.Errorf("%s: also %q", name, e.Also)
		}
	}
}

func TestDatesForTheOwnerAreOnTheClockOfTheEvent(t *testing.T) {
	for name, c := range map[string]struct {
		in    EventInput
		other string
		want  FromWhen
		note  string
	}{
		"early in Tokyo": {EventInput{TimeZone: "Asia/Tokyo", EventPlan: EventPlan{Start: "2026-03-02T07:00:00"}}, "2126-03-10T22:00:00Z",
			FromWhen{First: "2026-03-02T07:00:00+09:00", Next: "2126-03-11T07:00:00+09:00"}, "from 2126-03-11 07:00 on"},
		"all day": {EventInput{AllDay: true, EventPlan: EventPlan{Start: "2026-03-02"}}, time.Date(2126, 3, 11, 0, 0, 0, 0, time.Local).Format(time.RFC3339),
			FromWhen{First: "2026-03-02", Next: "2126-03-11"}, "from 2126-03-11 on"},
	} {
		d := newEvent(draft{others: []other{{Start: c.other}}})
		c.in.Title, c.in.Recurrence = "Class", &Recurrence{Frequency: "weekly"}
		e, err := d.CreateEvent(t.Context(), c.in)
		if err != nil {
			t.Fatal(err)
		}
		var from FromWhen
		if _, err = d.UpdateEvent(t.Context(), "e", nil, EventPatch{ClearRecurrence: true}, FutureEvents); !errors.As(err, &from) || from != c.want {
			t.Errorf("%s: refused with %+v, want %+v", name, from, c.want)
		}
		if e, err = d.UpdateEvent(t.Context(), "e", &e.Start, EventPatch{ClearRecurrence: true, WholeHistory: true}, FutureEvents); err != nil || !strings.Contains(e.Also, c.note) {
			t.Errorf("%s: also %q, %v", name, e.Also, err)
		}
	}
	_, s := newFake(map[string]string{"updateEvent": `{"result":{"id":"e","start":"2026-03-02T18:00:00Z","end":"2026-03-02T19:00:00Z","timeZone":"Asia/Tokyo"}}`})
	e, err := s.UpdateEvent(t.Context(), "e", nil, EventPatch{EventPlan: EventPlan{AlarmsAt: []time.Time{day(3, 1, 22)}}}, ThisEvent)
	if err != nil || !strings.Contains(e.Also, "the alarm at 2026-03-02 07:00") {
		t.Errorf("a lost alarm: also %q, %v", e.Also, err)
	}
}

// Read without an occurrence, an event is the first of its repeat; its start must not take all since along.
func TestTheFirstOccurrenceDoesNotTakeThePastAlongUnasked(t *testing.T) {
	first := day(3, 2, 18)
	d := newEvent(draft{others: []other{{Start: "2026-03-09T18:00:00Z"}, {Start: "2126-03-16T18:00:00Z"}}})
	if _, err := d.CreateEvent(t.Context(), EventInput{Title: "x", TimeZone: "UTC", EventPlan: EventPlan{Start: at(first), Recurrence: &Recurrence{Frequency: "weekly"}}}); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]EventPatch{"its end": {ClearRecurrence: true}, "a new repeat": {EventPlan: EventPlan{Recurrence: daily()}}, "a new start": {EventPlan: EventPlan{Start: "2026-06-01T18:00:00Z"}}} {
		_, err := d.UpdateEvent(t.Context(), "e", &first, p, FutureEvents)
		var from FromWhen
		if !errors.As(err, &from) || from != (FromWhen{First: "2026-03-02T18:00:00Z", Next: "2126-03-16T18:00:00Z", Past: true}) {
			t.Errorf("%s: err = %v, %+v", name, err, from)
		}
	}
	for name, p := range map[string]EventPatch{"a title": {Title: ptr("y")}, "with the word for it": {ClearRecurrence: true, WholeHistory: true}} {
		if _, err := d.UpdateEvent(t.Context(), "e", &first, p, FutureEvents); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	d = newEvent(draft{})
	ahead := time.Date(2040, 3, 2, 18, 0, 0, 0, time.UTC)
	d.create(t, EventPlan{Start: at(ahead), Recurrence: daily()})
	if _, err := d.UpdateEvent(t.Context(), "e", &ahead, EventPatch{ClearRecurrence: true}, FutureEvents); err != nil {
		t.Errorf("a repeat with no past: %v", err)
	}
	f, s := newFake(map[string]string{"deleteEvent": `{"error":"history 2026-03-02 -"}`})
	var from FromWhen
	if _, err := s.DeleteEvent(t.Context(), "e", &first, FutureEvents, false); !errors.As(err, &from) || from != (FromWhen{First: "2026-03-02", Past: true}) || f.args["deleteEvent"]["wholeHistory"] != nil {
		t.Errorf("a delete: %v, args %v", err, f.args)
	}
	if _, _ = s.DeleteEvent(t.Context(), "e", &first, FutureEvents, true); f.args["deleteEvent"]["wholeHistory"] != true {
		t.Errorf("args %v", f.args)
	}
}

func TestReadingARepeatSaysThatItIsTheFirstOccurrence(t *testing.T) {
	d := newEvent(draft{others: []other{{Start: "2026-03-09T18:00:00Z"}, {Start: "2126-03-16T18:00:00Z"}}})
	d.create(t, EventPlan{Start: "2026-03-02T18:00:00Z", Recurrence: &Recurrence{Frequency: "weekly"}})
	d.change(t, EventPatch{TimeZone: ptr("UTC")}, FutureEvents)
	if e, err := d.Event(t.Context(), "e", nil); err != nil || !strings.Contains(e.Also, "first occurrence") || !strings.Contains(e.Also, "2126-03-16T18:00:00Z") {
		t.Errorf("also %q, %v", e.Also, err)
	}
	first := day(3, 2, 18)
	if e, err := d.Event(t.Context(), "e", &first); err != nil || e.Also != "" {
		t.Errorf("one that was asked for: also %q, %v", e.Also, err)
	}
}

// The original first date can be deleted or moved; the oldest one left then takes all of the past along.
func TestTheOldestOccurrenceLeftCountsAsTheFirst(t *testing.T) {
	occ := day(3, 9, 18)
	for name, c := range map[string]struct {
		others []other
		asks   bool
	}{"the oldest left": {nil, true}, "one with others before it": {[]other{{Start: "2026-03-03T18:00:00Z"}}, false}} {
		d := newEvent(draft{others: c.others, byHand: "2026-03-02T18:00:00Z"})
		if _, err := d.CreateEvent(t.Context(), EventInput{Title: "x", TimeZone: "UTC", EventPlan: EventPlan{Start: at(occ), Recurrence: &Recurrence{Frequency: "weekly"}}}); err != nil {
			t.Fatal(err)
		}
		_, err := d.UpdateEvent(t.Context(), "e", &occ, EventPatch{ClearRecurrence: true}, FutureEvents)
		var from FromWhen
		if errors.As(err, &from) != c.asks || from.Past != c.asks || !c.asks && err != nil {
			t.Errorf("%s: err = %v, %+v", name, err, from)
		}
	}
}
