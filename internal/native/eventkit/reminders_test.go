package eventkit

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// newDraft returns a Store whose one reminder is made by the real bridge and never
// saved: every change so far is made again on a new reminder, and it reads that.
// That needs no access and touches nothing. With foreign, the first change also
// puts on what another program could have.
func newDraft(foreign bool) *Store {
	var steps []map[string]any
	return newStore(func(raw string) string {
		var r struct {
			Op   string
			Args map[string]any
		}
		if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Op == "status" {
			return allowed
		}
		if foreign && len(steps) == 0 {
			r.Args["foreign"] = true
		}
		next := append(steps[:len(steps):len(steps)], r.Args)
		body, _ := json.Marshal(request{Op: "draftReminder", Args: map[string]any{"steps": next}})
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
}

func made(t *testing.T, s *Store, p ReminderPlan) Reminder {
	t.Helper()
	r, err := s.CreateReminder(t.Context(), ReminderInput{Title: "Water the plants", Notes: "the big ones", Priority: 1, URL: "https://example.com/plants", ReminderPlan: p})
	if err != nil {
		t.Fatalf("create %+v: %v", p, err)
	}
	return r
}

func changed(t *testing.T, s *Store, p ReminderPatch) Reminder {
	t.Helper()
	r, err := s.UpdateReminder(t.Context(), "r", p)
	if err != nil {
		t.Fatalf("update %+v: %v", p, err)
	}
	return r
}

func office() *Place {
	return &Place{Title: "Office", Latitude: ptr(53.5), Longitude: ptr(-6.5), Radius: 150, When: "leaving"}
}

func daily() *ReminderRecurrence {
	return &ReminderRecurrence{Recurrence: Recurrence{Frequency: "daily"}}
}

// text is a reminder as a tool returns it, without the id, which is new each time.
func text(t *testing.T, r Reminder) string {
	t.Helper()
	r.ID = ""
	slices.Sort(r.Alarms)
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestADailyHabitIsDueByTheClockRepeatsAndRings(t *testing.T) {
	r := made(t, newDraft(false), ReminderPlan{Due: "2026-03-01T10:00:00", Recurrence: daily()})
	want := `{"id":"","listId":"","list":"","title":"Water the plants","notes":"the big ones","due":"2026-03-01T10:00:00",` +
		`"recurrence":{"frequency":"daily","interval":1},"alarms":[0],"priority":1,"completed":false,"url":"https://example.com/plants"}`
	if got := text(t, r); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestEveryOptionReadsBackAsItWasSet(t *testing.T) {
	until := time.Date(2027, 1, 31, 23, 59, 59, 0, time.UTC)
	at := time.Date(2026, 2, 27, 8, 0, 0, 0, time.UTC)
	r := made(t, newDraft(false), ReminderPlan{Due: "2026-03-02T18:00:00", TimeZone: "America/New_York", Start: "2026-03-01T09:00:00",
		Recurrence: &ReminderRecurrence{Recurrence: Recurrence{Frequency: "yearly", Interval: 2, Until: &until}, Weekdays: []string{"Last Fri", "2nd tue", "mon"},
			Months: []int{3, 9}, SetPositions: []int{-1}},
		Alarms: []int{30, 0}, AlarmsAt: []time.Time{at}, Place: office()})
	at, until = at.In(r.AlarmsAt[0].Location()), until.In(r.AlarmsAt[0].Location())
	want := Reminder{Title: "Water the plants", Notes: "the big ones", Priority: 1, URL: "https://example.com/plants",
		Due: "2026-03-02T18:00:00-05:00", Start: "2026-03-01T09:00:00-05:00", TimeZone: "America/New_York",
		Recurrence: &ReminderRecurrence{Recurrence: Recurrence{Frequency: "yearly", Interval: 2, Until: &until}, Weekdays: []string{"last friday", "second tuesday", "monday"},
			Months: []int{3, 9}, SetPositions: []int{-1}},
		Alarms: []float64{0, 30}, AlarmsAt: []time.Time{at}, Place: office()}
	if got, want := text(t, r), text(t, want); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	m := made(t, newDraft(false), ReminderPlan{Due: "2026-03-31", Recurrence: &ReminderRecurrence{
		Recurrence: Recurrence{Frequency: "monthly", Count: 4}, MonthDays: []int{1, -1}}})
	if got := text(t, m); !strings.Contains(got, `"due":"2026-03-31","recurrence":{"frequency":"monthly","interval":1,"count":4,"monthDays":[1,-1]},"priority"`) {
		t.Errorf("got %s", got)
	}
}

func TestChangingOneFieldLeavesTheRest(t *testing.T) {
	full := ReminderPlan{Due: "2026-03-02T18:00:00", Start: "2026-03-01T09:00:00", Recurrence: daily(), Alarms: []int{30},
		AlarmsAt: []time.Time{time.Date(2026, 2, 27, 8, 0, 0, 0, time.UTC)}, Place: office()}
	for name, c := range map[string]struct {
		patch  ReminderPatch
		expect func(*Reminder)
	}{
		"title":    {ReminderPatch{Title: ptr("Milk")}, func(r *Reminder) { r.Title = "Milk" }},
		"notes":    {ReminderPatch{Notes: ptr("")}, func(r *Reminder) { r.Notes = "" }},
		"priority": {ReminderPatch{Priority: ptr(0)}, func(r *Reminder) { r.Priority = 0 }},
		"url":      {ReminderPatch{URL: ptr("")}, func(r *Reminder) { r.URL = "" }},
		"due": {ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-03-05T07:30:00"}},
			func(r *Reminder) { r.Due = "2026-03-05T07:30:00" }},
		"start":        {ReminderPatch{ClearStart: true}, func(r *Reminder) { r.Start = "" }},
		"repeat":       {ReminderPatch{ClearRecurrence: true}, func(r *Reminder) { r.Recurrence = nil }},
		"place":        {ReminderPatch{ClearPlace: true}, func(r *Reminder) { r.Place = nil }},
		"alarms":       {ReminderPatch{ReminderPlan: ReminderPlan{Alarms: []int{}}}, func(r *Reminder) { r.Alarms = nil }},
		"other alarms": {ReminderPatch{ReminderPlan: ReminderPlan{Alarms: []int{5}}}, func(r *Reminder) { r.Alarms = []float64{5} }},
		"set times":    {ReminderPatch{ReminderPlan: ReminderPlan{AlarmsAt: []time.Time{}}}, func(r *Reminder) { r.AlarmsAt = nil }},
	} {
		t.Run(name, func(t *testing.T) {
			s := newDraft(false)
			want := made(t, s, full)
			c.expect(&want)
			if got, want := text(t, changed(t, s, c.patch)), text(t, want); got != want {
				t.Errorf("got  %s\nwant %s", got, want)
			}
		})
	}
}

func TestWhatAnotherProgramPutOnAReminderIsShownAndKept(t *testing.T) {
	s := newDraft(true)
	r := made(t, s, ReminderPlan{Due: "2026-03-02T18:00:00"})
	if slices.Sort(r.Alarms); !slices.Equal(r.Alarms, []float64{-10, 1.5}) || len(r.Other) != 2 || r.Other[0] != "an alarm that sends an email" || !strings.HasPrefix(r.Other[1], `another repeat: {"frequency":`) || r.Location != "Room 4" {
		t.Errorf("alarms %v, other %v, location %q", r.Alarms, r.Other, r.Location)
	}
	if r.Place == nil || r.Place.Title != "Car" || r.Place.Latitude != nil || r.Place.When != "" || r.Recurrence == nil {
		t.Errorf("place %+v, repeat %+v", r.Place, r.Recurrence)
	}
	r.Title, r.Due = "Milk", "2026-03-04T18:00:00"
	got := changed(t, s, ReminderPatch{Title: ptr("Milk"), ReminderPlan: ReminderPlan{Due: "2026-03-04T18:00:00"}})
	if got, want := text(t, got), text(t, r); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestADueTimeWithAZoneIsOneMomentAndOneWithoutIsAClock(t *testing.T) {
	forms := []ReminderPlan{{Due: "2026-07-01"}, {Due: "2026-07-01T10:00:00"}, {Due: "2026-07-01T10:00:00", TimeZone: "Asia/Tokyo"},
		{Due: "2026-07-01T10:00:00Z", TimeZone: "America/New_York"}}
	reads := [][2]string{{"2026-07-01", ""}, {"2026-07-01T10:00:00", ""}, {"2026-07-01T10:00:00+09:00", "Asia/Tokyo"}, {"2026-07-01T06:00:00-04:00", "America/New_York"}}
	for i, from := range forms {
		for j, to := range forms {
			for _, start := range []When{"", "2026-06-01"} {
				s := newDraft(false)
				from.Start = start
				if start != "" && !from.Due.AllDay() {
					from.Start = start + "T08:00:00"
				}
				if from.Due == "2026-07-01T10:00:00Z" && start != "" {
					from.Start += "Z"
				}
				made(t, s, from)
				to.Alarms = []int{}
				if to.Start = ""; to.Due.AllDay() {
					to.Start = start // a start with a time does not go with a day
				}
				r := changed(t, s, ReminderPatch{ReminderPlan: to})
				if string(r.Due) != reads[j][0] || r.TimeZone != reads[j][1] || (r.Start == "") != (start == "") {
					t.Errorf("from %s to %s with start %q: due %q in %q, start %q", reads[i], reads[j], from.Start, r.Due, r.TimeZone, r.Start)
				}
			}
		}
	}
}

func TestAChangedDueTimeStaysOnTheClockItWasOn(t *testing.T) {
	s := newDraft(false)
	made(t, s, ReminderPlan{Due: "2026-07-02T10:00:00", TimeZone: "America/New_York", Recurrence: daily()})
	r := changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-07-02T11:00:00-04:00"}})
	if r.Due != "2026-07-02T11:00:00-04:00" || r.TimeZone != "America/New_York" {
		t.Errorf("a time in New York moved to %q in %q", r.Due, r.TimeZone)
	}
	r = changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Recurrence: &ReminderRecurrence{Recurrence: Recurrence{Frequency: "daily"}, LastDay: "2026-12-31"}}})
	if got := r.Recurrence.Until.Format(time.RFC3339); got != "2026-12-31T23:59:59-05:00" {
		t.Errorf("the last day ends at %s, not with the day in New York", got)
	}
	s = newDraft(false)
	made(t, s, ReminderPlan{Due: "2026-07-02T10:00:00"})
	eleven := time.Date(2026, 7, 2, 11, 0, 0, 0, time.Local).Format(time.RFC3339)
	if r = changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: When(eleven)}}); r.Due != "2026-07-02T11:00:00" || r.TimeZone != "" {
		t.Errorf("a clock time moved to %q in %q", r.Due, r.TimeZone)
	}
	if r = changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-07-02T12:00:00", TimeZone: "Asia/Tokyo"}}); r.TimeZone != "Asia/Tokyo" {
		t.Errorf("the zone asked for became %q", r.TimeZone)
	}
}

func TestAMomentWithNoNamedZoneIsKeptAsThatMoment(t *testing.T) {
	// The clocks go forward over this time, which is still a time someone can write.
	made(t, newDraft(false), ReminderPlan{Due: "2026-03-08T02:30:00", TimeZone: "America/New_York"})
	if r := made(t, newDraft(false), ReminderPlan{Due: "2026-07-02T10:00:00.250Z", TimeZone: "UTC"}); r.Due != "2026-07-02T10:00:00Z" {
		t.Errorf("a moment with fractions became %q", r.Due)
	}
	r := made(t, newDraft(false), ReminderPlan{Due: "2026-03-01T09:30:00-08:00"})
	if at, ok := r.Due.At(); !ok || at.Unix() != 1772386200 || r.TimeZone == "" {
		t.Errorf("due %q in zone %q", r.Due, r.TimeZone)
	}
}

func TestTheAlarmOfADueTimeFollowsItAndASetTimeStays(t *testing.T) {
	due, ok := When("2026-03-02T18:00:00").At()
	if !ok {
		t.Fatal("no time")
	}
	set := due.Add(-26 * time.Hour)
	s := newDraft(false)
	// The Reminders app writes the alert of a due time as an alarm set for that moment.
	r := made(t, s, ReminderPlan{Due: "2026-03-02T18:00:00", Alarms: []int{}, AlarmsAt: []time.Time{due, set}})
	if !slices.Equal(r.Alarms, []float64{0}) || len(r.AlarmsAt) != 1 {
		t.Fatalf("alarms %v at %v", r.Alarms, r.AlarmsAt)
	}
	r = changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-03-09T07:00:00"}})
	if !slices.Equal(r.Alarms, []float64{0}) || len(r.AlarmsAt) != 1 || !r.AlarmsAt[0].Equal(set) {
		t.Errorf("after the move: alarms %v at %v", r.Alarms, r.AlarmsAt)
	}
}

func TestAReminderRingsOnceAtAnyMoment(t *testing.T) {
	due, ok := When("2026-07-02T09:00:00").At()
	if !ok {
		t.Fatal("no time")
	}
	at := func(d time.Duration) []time.Time { return []time.Time{due.Add(d)} }
	for name, c := range map[string]struct {
		from ReminderPlan
		then *ReminderPlan
		want []float64
	}{
		"a set time at the due time":            {ReminderPlan{Due: "2026-07-02T09:00:00", AlarmsAt: at(0)}, nil, []float64{0}},
		"a set time put at the due time":        {ReminderPlan{Due: "2026-07-02T09:00:00"}, &ReminderPlan{AlarmsAt: at(0)}, []float64{0}},
		"a day with an alarm that gets a time":  {ReminderPlan{Due: "2026-07-02", AlarmsAt: at(0)}, &ReminderPlan{Due: "2026-07-02T09:00:00"}, []float64{0}},
		"a due time moved onto a set time":      {ReminderPlan{Due: "2026-07-01T09:00:00", AlarmsAt: at(0)}, &ReminderPlan{Due: "2026-07-02T09:00:00"}, []float64{0}},
		"the same alarm twice":                  {ReminderPlan{Due: "2026-07-02T09:00:00", Alarms: []int{30, 30, 0}}, nil, []float64{0, 30}},
		"a set time half an hour before as due": {ReminderPlan{Due: "2026-07-02T09:00:00", Alarms: []int{30}, AlarmsAt: at(-30 * time.Minute)}, nil, []float64{30}},
	} {
		s := newDraft(false)
		r := made(t, s, c.from)
		if c.then != nil {
			r = changed(t, s, ReminderPatch{ReminderPlan: *c.then})
		}
		if slices.Sort(r.Alarms); !slices.Equal(r.Alarms, c.want) || len(r.AlarmsAt) != 0 {
			t.Errorf("%s: alarms %v at %v, want %v", name, r.Alarms, r.AlarmsAt, c.want)
		}
	}
}

func TestASetAlarmThatJoinsTheDueTimeIsToldOf(t *testing.T) {
	due, _ := When("2026-07-02T09:00:00").At()
	at := func(d time.Duration) []time.Time { return []time.Time{due.Add(d)} }
	for name, c := range map[string]struct {
		from ReminderPlan
		to   ReminderPatch
		want string
	}{
		"the due time moves onto it":     {ReminderPlan{Due: "2026-07-01T09:00:00", AlarmsAt: at(0)}, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-07-02T09:00:00"}}, "at the due time"},
		"with no other alarm there":      {ReminderPlan{Due: "2026-07-01T09:00:00", Alarms: []int{30}, AlarmsAt: at(0)}, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-07-02T09:00:00"}}, "at the due time"},
		"an earlier alarm moves onto it": {ReminderPlan{Due: "2026-07-01T09:00:00", Alarms: []int{30}, AlarmsAt: at(-30 * time.Minute)}, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-07-02T09:00:00"}}, "30 minutes before"},
		"it is set at the due time":      {ReminderPlan{Due: "2026-07-02T09:00:00"}, ReminderPatch{ReminderPlan: ReminderPlan{AlarmsAt: at(0)}}, "at the due time"},
		"the due time moves elsewhere":   {ReminderPlan{Due: "2026-07-01T09:00:00", AlarmsAt: at(0)}, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-07-03T09:00:00"}}, ""},
		"the app's own alarm of it":      {ReminderPlan{Due: "2026-07-02T09:00:00", Alarms: []int{}, AlarmsAt: at(0)}, ReminderPatch{ReminderPlan: ReminderPlan{AlarmsAt: at(time.Hour)}}, ""},
		"another field":                  {ReminderPlan{Due: "2026-07-02T09:00:00", Alarms: []int{}, AlarmsAt: at(0)}, ReminderPatch{Title: ptr("Milk")}, ""},
	} {
		s := newDraft(false)
		made(t, s, c.from)
		if r := changed(t, s, c.to); !strings.Contains(r.Also, c.want) || (c.want == "") != (r.Also == "") {
			t.Errorf("%s: also %q", name, r.Also)
		}
	}
}

func TestADueTimePastTheEndOfItsRepeatIsSavedAndToldOf(t *testing.T) {
	s := newDraft(false)
	made(t, s, ReminderPlan{Due: "2026-03-01T10:00:00", Recurrence: &ReminderRecurrence{Recurrence: Recurrence{Frequency: "daily"}, LastDay: "2026-03-31"}})
	if r := changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-03-31T10:00:00"}}); r.Also != "" {
		t.Errorf("on the last day: also %q", r.Also)
	}
	if r := changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-04-01T10:00:00"}}); r.Due != "2026-04-01T10:00:00" || r.Recurrence == nil || !strings.Contains(r.Also, "repeat") {
		t.Errorf("a day later: due %q, repeat %+v, also %q", r.Due, r.Recurrence, r.Also)
	}
}

func TestAReminderThatGetsADueTimeRingsAtItUnlessItWasToldNotTo(t *testing.T) {
	for name, c := range map[string]struct {
		from ReminderPlan
		want []float64
	}{
		"no due date":           {ReminderPlan{}, []float64{0}},
		"a day with no time":    {ReminderPlan{Due: "2026-03-01"}, []float64{0}},
		"a silent due time":     {ReminderPlan{Due: "2026-03-01T10:00:00", Alarms: []int{}}, nil},
		"half an hour in front": {ReminderPlan{Due: "2026-03-01T10:00:00", Alarms: []int{30}}, []float64{30}},
	} {
		s := newDraft(false)
		made(t, s, c.from)
		if r := changed(t, s, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-03-02T10:00:00"}}); !slices.Equal(r.Alarms, c.want) {
			t.Errorf("%s: alarms %v, want %v", name, r.Alarms, c.want)
		}
	}
}

func TestChangesThatWouldLoseSomethingAreRefusedInPlainWords(t *testing.T) {
	timed := ReminderPlan{Due: "2026-03-02T18:00:00", Start: "2026-03-01T09:00:00", Recurrence: daily()}
	silent := timed
	silent.Alarms = []int{}
	for name, c := range map[string]struct {
		from  ReminderPlan
		patch ReminderPatch
		want  string
	}{
		"a day for an earlier alarm":  {ReminderPlan{Due: "2026-03-02T18:00:00", Alarms: []int{30, 0}}, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-03-02"}}, "give alarms"},
		"no due date for a repeat":    {ReminderPlan{Due: "2026-03-02T18:00:00", Recurrence: daily()}, ReminderPatch{ClearDue: true}, "clearRecurrence"},
		"no due date for an alarm":    {ReminderPlan{Due: "2026-03-02T18:00:00", Alarms: []int{30, 0}}, ReminderPatch{ClearDue: true}, "give alarms"},
		"no due date for a start":     {timed, ReminderPatch{ClearDue: true, ClearRecurrence: true}, "clearStart"},
		"an alarm on a day":           {ReminderPlan{Due: "2026-03-02"}, ReminderPatch{ReminderPlan: ReminderPlan{Alarms: []int{5}}}, "alarmsAt"},
		"a repeat without a due date": {ReminderPlan{}, ReminderPatch{ReminderPlan: ReminderPlan{Recurrence: daily()}}, "needs a due date"},
		"due before the start":        {timed, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-02-01T10:00:00"}}, "clearStart"},
		"a day beside a start time":   {silent, ReminderPatch{ReminderPlan: ReminderPlan{Due: "2026-03-04"}}, "give start"},
		"a start of another form":     {timed, ReminderPatch{ReminderPlan: ReminderPlan{Start: "2026-03-01"}}, "same form"},
		"a repeat over before it is due": {timed, ReminderPatch{ReminderPlan: ReminderPlan{Recurrence: &ReminderRecurrence{
			Recurrence: Recurrence{Frequency: "daily", Until: ptr(day(1, 1, 0))}}}}, "ends before"},
	} {
		s := newDraft(false)
		made(t, s, c.from)
		_, err := s.UpdateReminder(t.Context(), "r", c.patch)
		var inv Invalid
		if !errors.As(err, &inv) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	s := newDraft(false)
	made(t, s, timed)
	r := changed(t, s, ReminderPatch{ClearDue: true, ClearRecurrence: true, ClearStart: true})
	if r.Due != "" || len(r.Alarms) != 0 || r.Recurrence != nil || r.Start != "" {
		t.Errorf("all given at once: %+v", r)
	}
}

func TestTheAlarmOfADueTimeGoesWithItAndTheAnswerSaysSo(t *testing.T) {
	due, _ := When("2026-03-02T18:00:00").At()
	app := ReminderPlan{Due: "2026-03-02T18:00:00", Alarms: []int{}, AlarmsAt: []time.Time{due}} // as the Reminders app writes it
	for name, from := range map[string]ReminderPlan{"ours": {Due: "2026-03-02T18:00:00"}, "the app's": app} {
		for _, to := range []ReminderPatch{{ClearDue: true}, {ReminderPlan: ReminderPlan{Due: "2026-03-02"}}} {
			s := newDraft(false)
			made(t, s, from)
			if r := changed(t, s, to); r.Due == from.Due || len(r.Alarms)+len(r.AlarmsAt) != 0 || !strings.Contains(r.Also, "alarm") {
				t.Errorf("%s: due %q, alarms %v at %v, also %q", name, r.Due, r.Alarms, r.AlarmsAt, r.Also)
			}
		}
	}
	s := newDraft(false)
	made(t, s, ReminderPlan{Due: "2026-03-02T18:00:00", Alarms: []int{}, AlarmsAt: []time.Time{due.Add(-26 * time.Hour)}})
	if r := changed(t, s, ReminderPatch{ClearDue: true}); len(r.AlarmsAt) != 1 || r.Also != "" {
		t.Errorf("a set time went too: at %v, also %q", r.AlarmsAt, r.Also)
	}
}

func TestReminderPlansAreCheckedBeforeTheBridge(t *testing.T) {
	due := When("2026-03-02T18:00:00")
	repeat := func(frequency string, r ReminderRecurrence) ReminderPlan {
		r.Frequency = frequency
		return ReminderPlan{Due: due, Recurrence: &r}
	}
	for name, p := range map[string]ReminderPlan{
		"due in words":                {Due: "tomorrow"},
		"a day that does not exist":   {Due: "2026-02-30"},
		"a clock time with fractions": {Due: "2026-07-02T10:00:00.000"},
		"a zone and fractions":        {Due: "2026-07-02T10:00:00.000", TimeZone: "Asia/Tokyo"},
		"an hour of one digit":        {Due: "2026-07-02T9:00:00"},
		"one digit and a zone":        {Due: "2026-07-02T9:00:00Z"},
		"no seconds":                  {Due: "2026-07-02T10:00"},
		"start in words":              {Due: due, Start: "soon"},
		"a zone for a day":            {Due: "2026-03-02", TimeZone: "Europe/Dublin"},
		"a zone and no due":           {TimeZone: "Europe/Dublin"},
		"an unknown zone":             {Due: due, TimeZone: "Mars/Olympus"},
		"a repeat and no due":         {Recurrence: daily()},
		"an alarm and no due":         {Alarms: []int{10}},
		"an alarm before a day":       {Due: "2026-03-02", Alarms: []int{10}},
		"an alarm after":              {Due: due, Alarms: []int{-10}},
		"hourly":                      repeat("hourly", ReminderRecurrence{}),
		"weekdays by the day":         repeat("daily", ReminderRecurrence{Weekdays: []string{"mon"}}),
		"a weekday nobody knows":      repeat("weekly", ReminderRecurrence{Weekdays: []string{"someday"}}),
		"the last friday of a week":   repeat("weekly", ReminderRecurrence{Weekdays: []string{"last friday"}}),
		"the sixth friday of a month": repeat("monthly", ReminderRecurrence{Weekdays: []string{"6 friday"}}),
		"days of the month by week":   repeat("weekly", ReminderRecurrence{MonthDays: []int{1}}),
		"day 32":                      repeat("monthly", ReminderRecurrence{MonthDays: []int{32}}),
		"day 0":                       repeat("monthly", ReminderRecurrence{MonthDays: []int{0}}),
		"months by month":             repeat("monthly", ReminderRecurrence{Months: []int{1}}),
		"month -1":                    repeat("yearly", ReminderRecurrence{Months: []int{-1}}),
		"a week of the year":          repeat("yearly", ReminderRecurrence{WeeksOfYear: []int{10}}),
		"a week and its monday":       repeat("yearly", ReminderRecurrence{WeeksOfYear: []int{-1}, Weekdays: []string{"mon"}}),
		"the 20th monday of a year":   repeat("yearly", ReminderRecurrence{Weekdays: []string{"20 monday"}}),
		"the 10th monday of march":    repeat("yearly", ReminderRecurrence{Weekdays: []string{"10 monday"}, Months: []int{3}}),
		"a yearly friday, no month":   repeat("yearly", ReminderRecurrence{Weekdays: []string{"last friday"}}),
		"day 100, but in march":       repeat("yearly", ReminderRecurrence{DaysOfYear: []int{100}, Months: []int{3}}),
		"day 100, but a monday":       repeat("yearly", ReminderRecurrence{DaysOfYear: []int{100}, Weekdays: []string{"mon"}}),
		"day 367":                     repeat("yearly", ReminderRecurrence{DaysOfYear: []int{-367}}),
		"a last day and a count":      {Due: due, Recurrence: &ReminderRecurrence{Recurrence: Recurrence{Frequency: "daily", Count: 2}, LastDay: "2026-12-31"}},
		"a last day with a time":      {Due: due, Recurrence: &ReminderRecurrence{Recurrence: Recurrence{Frequency: "daily"}, LastDay: "2026-12-31T10:00:00"}},
		"a position in nothing":       repeat("monthly", ReminderRecurrence{SetPositions: []int{1}}),
		"a place with no name":        {Place: &Place{Latitude: ptr(1.0), Longitude: ptr(1.0)}},
		"a place with no coordinates": {Place: &Place{Title: "Office"}},
		"latitude 91":                 {Place: &Place{Title: "Office", Latitude: ptr(91.0), Longitude: ptr(1.0)}},
		"a radius below 0":            {Place: &Place{Title: "Office", Latitude: ptr(1.0), Longitude: ptr(1.0), Radius: -1}},
		"passing a place":             {Place: &Place{Title: "Office", Latitude: ptr(1.0), Longitude: ptr(1.0), When: "passing"}},
	} {
		f, s := newFake(nil)
		var inv Invalid
		if _, err := s.CreateReminder(t.Context(), ReminderInput{Title: "x", ReminderPlan: p}); !errors.As(err, &inv) {
			t.Errorf("%s: err = %v", name, err)
		}
		if len(f.ops) != 0 {
			t.Errorf("%s: reached the bridge", name)
		}
	}
	_, s := newFake(nil)
	var inv Invalid
	if _, err := s.UpdateReminder(t.Context(), "r", ReminderPatch{ClearPlace: true, ReminderPlan: ReminderPlan{Place: office()}}); !errors.As(err, &inv) {
		t.Errorf("a place set and cleared at once: err = %v", err)
	}
}

// EventKit takes a rule that never falls on another day, and the reminder is then gone once it is done.
func TestARepeatThatNeverComesAgainIsRefused(t *testing.T) {
	rule := func(frequency string, interval int, r ReminderRecurrence) *ReminderRecurrence {
		r.Frequency, r.Interval = frequency, interval
		return &r
	}
	for name, c := range map[string]struct {
		due  When
		rec  *ReminderRecurrence
		want bool
	}{
		"the last working day":                {"2026-01-30", rule("monthly", 1, ReminderRecurrence{Weekdays: []string{"mon", "tue", "wed", "thu", "fri"}, SetPositions: []int{-1}}), true},
		"the 31st, in months that have one":   {"2026-01-31", rule("monthly", 1, ReminderRecurrence{MonthDays: []int{31}}), true},
		"the 31st of every april":             {"2026-04-30", rule("monthly", 12, ReminderRecurrence{MonthDays: []int{31}}), false},
		"friday the 13th":                     {"2026-02-13T09:00:00", rule("monthly", 1, ReminderRecurrence{Weekdays: []string{"fri"}, MonthDays: []int{13}}), true},
		"the first monday, but on the 20th":   {"2026-03-02", rule("monthly", 1, ReminderRecurrence{Weekdays: []string{"first monday"}, MonthDays: []int{20}}), false},
		"the 40th working day of a month":     {"2026-03-02", rule("monthly", 1, ReminderRecurrence{Weekdays: []string{"mon", "tue"}, SetPositions: []int{40}}), false},
		"the third of two days of a week":     {"2026-03-02", rule("weekly", 2, ReminderRecurrence{Weekdays: []string{"mon", "tue"}, SetPositions: []int{3}}), false},
		"29 february":                         {"2028-02-29", rule("yearly", 1, ReminderRecurrence{}), true},
		"29 february every 3 years":           {"2028-02-29", rule("yearly", 3, ReminderRecurrence{}), true},
		"the 31st of january in february":     {"2026-01-31", rule("yearly", 1, ReminderRecurrence{Months: []int{2}}), false},
		"once in 999 years":                   {"2026-03-02", rule("yearly", 999, ReminderRecurrence{}), false},
		"the last friday of march and of may": {"2026-03-27", rule("yearly", 1, ReminderRecurrence{Weekdays: []string{"last friday"}, Months: []int{3, 5}}), true},
		"the last day of a year":              {"2026-12-31", rule("yearly", 1, ReminderRecurrence{DaysOfYear: []int{-1}}), true},
		"every 3 days":                        {"2026-03-02", rule("daily", 3, ReminderRecurrence{}), true},
		"every other week":                    {"2026-03-02", rule("weekly", 2, ReminderRecurrence{}), true},
	} {
		_, err := newDraft(false).CreateReminder(t.Context(), ReminderInput{Title: "x", ReminderPlan: ReminderPlan{Due: c.due, Recurrence: c.rec}})
		var inv Invalid
		if c.want && err != nil || !c.want && !errors.As(err, &inv) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestCompletingARepeatSaysThatThisTimeIsDoneAndWhenTheNextIs(t *testing.T) {
	const repeat = `"recurrences":[{"frequency":"daily","interval":1}]`
	next := `{"id":"other","title":"Vitamins too","due":"2026-03-03T09:00:00",` + repeat + `},{"id":"r2","title":"Vitamins","due":"2026-03-03T10:00:00",` + repeat + `}`
	for name, c := range map[string]struct {
		reply, open string
		want        []string
	}{
		"moved on to its next time": {`"due":"2026-03-03T10:00:00","completed":false,` + repeat, "", []string{"this time is done", "next due 2026-03-03T10:00:00"}},
		"done, with the next apart": {`"due":"2026-03-02T10:00:00","completed":true,` + repeat, next, []string{"this time is done", "next due 2026-03-03T10:00:00", "r2"}},
		"done for the last time":    {`"due":"2026-03-02T10:00:00","completed":true,` + repeat, "", []string{"this time is done", "no later time"}},
		"not a repeat":              {`"due":"2026-03-02T10:00:00","completed":true`, "", nil},
	} {
		_, s := newFake(map[string]string{"updateReminder": `{"result":{"id":"r","listId":"l","title":"Vitamins",` + c.reply + `}}`,
			"reminders": `{"result":{"reminders":[` + c.open + `]}}`})
		r, err := s.CompleteReminder(t.Context(), "r", true, nil)
		if err != nil || (len(c.want) == 0) != (r.Also == "") {
			t.Errorf("%s: also %q, %v", name, r.Also, err)
		}
		for _, want := range c.want {
			if !strings.Contains(r.Also, want) {
				t.Errorf("%s: no %q in %q", name, want, r.Also)
			}
		}
	}
	_, s := newFake(map[string]string{"updateReminder": `{"result":{"id":"r","completed":false,` + repeat + `}}`})
	if r, _ := s.CompleteReminder(t.Context(), "r", false, nil); r.Also != "" {
		t.Errorf("not done again: also %q", r.Also)
	}
}

func TestOneOddReminderDoesNotHideTheOthers(t *testing.T) {
	_, s := newFake(map[string]string{"reminders": `{"result":{"reminders":[
	 {"id":"odd","title":"Odd","due":"soon","completionDate":"long ago","alarmsAt":["later"],"timeZone":"Mars/Olympus"},
	 {"id":"day","title":"Day","due":"2026-03-05"},
	 {"id":"zone","title":"Zone","due":"2026-03-04T23:00:00Z","timeZone":"UTC"}]}}`})
	rs, _, err := s.FindReminders(t.Context(), nil, "", nil, nil, nil, 0)
	if err != nil || len(rs) != 3 {
		t.Fatalf("%d reminders, %v", len(rs), err)
	}
	if odd := rs[2]; odd.ID != "odd" || odd.Due != "" || len(odd.Other) != 3 {
		t.Errorf("odd %+v", odd)
	}
}

func TestAFloatingDueTimeIsSortedAndFilteredByThisMacsClock(t *testing.T) {
	noon := time.Date(2026, 3, 5, 12, 0, 0, 0, time.Local)
	zoned := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	_, s := newFake(map[string]string{"reminders": `{"result":{"reminders":[
	 {"id":"after","due":"` + zoned(noon.Add(time.Minute)) + `","timeZone":"Asia/Tokyo"},
	 {"id":"clock","due":"2026-03-05T12:00:00"},
	 {"id":"before","due":"` + zoned(noon.Add(-time.Minute)) + `","timeZone":"Asia/Tokyo"}]}}`})
	rs, _, err := s.FindReminders(t.Context(), nil, "", nil, nil, &noon, 0)
	if err != nil || len(rs) != 2 || rs[0].ID != "before" || rs[1].ID != "clock" {
		t.Errorf("due up to noon: %+v, %v", rs, err)
	}
}
