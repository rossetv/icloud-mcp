package eventkit

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"
)

// ReminderList is a list of reminders.
type ReminderList = Calendar

// When is the due or start date of a reminder, in one of three forms: a day
// (2026-03-01), a time wherever the owner is (2026-03-01T10:00:00), or a time
// with a zone (2026-03-01T10:00:00+00:00). Empty is none.
type When string

const clockTime = "2006-01-02T15:04:05"

// read finds the form w is written in, and the moment it names on the clock of
// loc. The form is "" when w is in none of them exactly: time.Parse is laxer.
func (w When) read(loc *time.Location) (at time.Time, form string) {
	for _, form := range []string{time.RFC3339, clockTime, time.DateOnly} {
		t, err := time.Parse(form, string(w))
		if err != nil {
			continue
		}
		// Only a moment may have fractions of a second. Any time is fine here, also one that a change of clocks skips in loc.
		if t.Format(form) == string(w) || form == time.RFC3339 && strings.HasPrefix(string(w), t.Format(clockTime)) {
			at, _ = time.ParseInLocation(form, string(w), loc)
			return at, form
		}
	}
	return time.Time{}, ""
}

// At is the moment it names, false when it is in no known form. A day starts at
// midnight; that and a time with no zone are on this Mac's clock.
func (w When) At() (time.Time, bool) {
	t, form := w.read(time.Local)
	return t, form != ""
}

// AllDay reports whether it is a day with no time.
func (w When) AllDay() bool {
	_, form := w.read(time.UTC)
	return form == time.DateOnly
}

// wire writes it for the bridge; with a zone, a time with none is on that zone's clock.
func (w When) wire(field, zone string) (When, error) {
	loc := time.UTC
	if zone != "" {
		var err error
		if loc, err = time.LoadLocation(zone); err != nil {
			return "", Invalid("unknown time zone")
		}
	}
	t, form := w.read(loc)
	switch {
	case form == "":
		return "", Invalid(field + " must be a date like 2026-03-01, a time like 2026-03-01T10:00:00, or a time with a zone like 2026-03-01T10:00:00+00:00")
	case zone != "" && form == time.DateOnly:
		return "", Invalid("timeZone needs a " + field + " with a time")
	case zone == "" && form != time.RFC3339:
		return w, nil
	}
	return When(wireTime(t, false)), nil
}

// Place is where a reminder goes off: on arriving at or leaving the circle of
// Radius metres round a point.
type Place struct {
	Title     string   `json:"title"`
	Latitude  *float64 `json:"latitude,omitempty"`
	Longitude *float64 `json:"longitude,omitempty"`
	Radius    float64  `json:"radius,omitempty"`
	When      string   `json:"when,omitempty"`
}

const maxRadius = 100_000

func (p *Place) wire() (*Place, error) {
	if p == nil {
		return nil, nil
	}
	out := *p
	if strings.TrimSpace(p.Title) == "" {
		return nil, errField("the title of the place")
	}
	if p.Latitude == nil || p.Longitude == nil || math.Abs(*p.Latitude) > 90 || math.Abs(*p.Longitude) > 180 {
		return nil, Invalid("a place needs a latitude of -90 to 90 and a longitude of -180 to 180")
	}
	if p.Radius < 0 || p.Radius > maxRadius {
		return nil, Invalid("the radius of a place must be up to 100000 metres")
	}
	switch strings.ToLower(p.When) {
	case "", "arriving", "arrive":
		out.When = "arriving"
	case "leaving", "leave":
		out.When = "leaving"
	default:
		return nil, Invalid("when must be arriving or leaving")
	}
	return &out, nil
}

// Reminder is one reminder. Alarms are minutes before the due time, and AlarmsAt
// set times. What another program put on it that has no field here is in Other.
type Reminder struct {
	ID               string               `json:"id"`
	ListID           string               `json:"listId"`
	List             string               `json:"list"`
	Title            string               `json:"title"`
	Notes            string               `json:"notes,omitempty"`
	Due              When                 `json:"due,omitempty" jsonschema:"a date alone is that day with no time; a time with no zone is that time wherever the owner is"`
	TimeZone         string               `json:"timeZone,omitempty" jsonschema:"the zone of due and start; none when they have no zone"`
	Start            When                 `json:"start,omitempty" jsonschema:"left out when it is the same as due"`
	Recurrence       *ReminderRecurrence  `json:"recurrence,omitempty"`
	OtherRecurrences []ReminderRecurrence `json:"otherRecurrences,omitempty" jsonschema:"more repeats, set by another app"`
	Alarms           []float64            `json:"alarms,omitempty" jsonschema:"minutes before the due time that it rings; 0 is at the due time, below 0 after it"`
	AlarmsAt         []time.Time          `json:"alarmsAt,omitempty" jsonschema:"set times at which it rings"`
	Place            *Place               `json:"place,omitempty"`
	OtherPlaces      []Place              `json:"otherPlaces,omitempty" jsonschema:"more places, set by another app"`
	Location         string               `json:"location,omitempty" jsonschema:"a line of text set by another app; it does not ring"`
	Other            []string             `json:"other,omitempty" jsonschema:"what else it holds that cannot be shown in full"`
	Priority         int                  `json:"priority"`
	Completed        bool                 `json:"completed"`
	CompletionDate   *time.Time           `json:"completionDate,omitempty"`
	URL              string               `json:"url,omitempty"`
	Also             string               `json:"-"` // what the change did besides what was asked
}

type wireReminder struct {
	ID, ListID, ListTitle, Title, Notes string
	Due, Start                          When
	TimeZone                            string
	Recurrences                         []wireRecurrence
	Alarms                              []float64
	AlarmsAt                            []string
	Places                              []Place
	Other                               []string
	Priority                            int
	Completed                           bool
	CompletionDate                      string
	URL, Location                       string
	DueAlarmGone                        bool // the alarm at the due time went, because that time did
}

// reminder reads what the bridge returned. What it cannot read goes in Other:
// one odd reminder must not fail a whole list.
func (w wireReminder) reminder() Reminder {
	r := Reminder{ID: w.ID, ListID: w.ListID, List: w.ListTitle, Title: w.Title, Notes: w.Notes, TimeZone: w.TimeZone,
		Alarms: w.Alarms, Other: w.Other, Priority: w.Priority, Completed: w.Completed, URL: w.URL, Location: w.Location}
	zone, err := time.LoadLocation(w.TimeZone)
	if err != nil || w.TimeZone == "" {
		zone = time.Local
	}
	for _, f := range []struct {
		src When
		dst *When
	}{{w.Due, &r.Due}, {w.Start, &r.Start}} {
		t, form := f.src.read(zone)
		switch {
		case f.src == "":
		case form == "":
			r.Other = append(r.Other, "a date that cannot be read")
		case form == time.RFC3339:
			*f.dst = When(t.In(zone).Format(time.RFC3339))
		default:
			*f.dst = f.src
		}
	}
	if t, err := parseWire(w.CompletionDate, ""); err != nil {
		r.Other = append(r.Other, "a date that cannot be read")
	} else if w.CompletionDate != "" {
		r.CompletionDate = &t
	}
	for _, a := range w.AlarmsAt {
		t, err := time.Parse(time.RFC3339, a)
		if err != nil {
			r.Other = append(r.Other, "an alarm that cannot be read")
			continue
		}
		r.AlarmsAt = append(r.AlarmsAt, t.In(zone))
	}
	if w.DueAlarmGone {
		r.Also = "the alarm at the due time was removed with that time"
	}
	for i, rec := range w.Recurrences {
		if rec := rec.recurrence(zone); i == 0 {
			r.Recurrence = &rec
		} else {
			r.OtherRecurrences = append(r.OtherRecurrences, rec)
		}
	}
	for i, p := range w.Places {
		if i == 0 {
			r.Place = &p
		} else {
			r.OtherPlaces = append(r.OtherPlaces, p)
		}
	}
	return r
}

// reminderQuery makes the bridge fetch only the reminders that can match.
type reminderQuery struct {
	ListIDs   []string `json:"listIds,omitempty"`
	Completed *bool    `json:"completed,omitempty"`
	DueFrom   *string  `json:"dueFrom,omitempty"`
	DueTo     *string  `json:"dueTo,omitempty"`
	Text      string   `json:"text,omitempty"`
	Limit     int      `json:"limit"`
}

// reminderPage is what the bridge returns: the matches, cut short at its cap.
type reminderPage struct {
	Reminders []wireReminder `json:"reminders"`
	Truncated bool           `json:"truncated"`
}

// reminderArgs is the bridge request for a change; nil fields are left alone,
// and an empty due or start removes it.
type reminderArgs struct {
	ID              string          `json:"id,omitempty"`
	ListID          *string         `json:"listId,omitempty"`
	Title           *string         `json:"title,omitempty"`
	Notes           *string         `json:"notes,omitempty"`
	Due             *When           `json:"due,omitempty"`
	Start           *When           `json:"start,omitempty"`
	TimeZone        *string         `json:"timeZone,omitempty"`
	Recurrence      *wireRecurrence `json:"recurrence,omitempty"`
	ClearRecurrence bool            `json:"clearRecurrence,omitempty"`
	Alarms          *[]int          `json:"alarms,omitempty"`
	AlarmsAt        *[]string       `json:"alarmsAt,omitempty"`
	Place           *Place          `json:"place,omitempty"`
	ClearPlace      bool            `json:"clearPlace,omitempty"`
	Priority        *int            `json:"priority,omitempty"`
	URL             *string         `json:"url,omitempty"`
	Completed       *bool           `json:"completed,omitempty"`
	CompletedAt     *string         `json:"completedAt,omitempty"`
}

func (s *Store) oneReminder(ctx context.Context, op string, args any) (Reminder, error) {
	var w wireReminder
	if err := s.do(ctx, permReminders, op, args, &w); err != nil {
		return Reminder{}, err
	}
	return w.reminder(), nil
}

// ReminderLists lists the reminder lists.
func (s *Store) ReminderLists(ctx context.Context) ([]ReminderList, error) {
	var ls []ReminderList
	if err := s.do(ctx, permReminders, "reminderLists", nil, &ls); err != nil {
		return nil, err
	}
	return ls, nil
}

// FindReminders lists reminders, filtered by list, text in the title or notes,
// completion and due range, sorted by due date with undated ones last. A due
// bound leaves out reminders with no due date. It also says when the store held
// more matches than the bridge would hand over, so the list may be incomplete.
func (s *Store) FindReminders(ctx context.Context, listIDs []string, text string, completed *bool, dueFrom, dueTo *time.Time, limit int) (reminders []Reminder, incomplete bool, err error) {
	if dueFrom != nil && dueTo != nil && dueTo.Before(*dueFrom) {
		return nil, false, Invalid("the due range ends before it starts")
	}
	var page reminderPage
	q := reminderQuery{ListIDs: listIDs, Completed: completed, DueFrom: wireTimePtr(dueFrom, false), DueTo: wireTimePtr(dueTo, false), Text: strings.TrimSpace(text), Limit: capLimit(limit) + 1}
	if err := s.do(ctx, permReminders, "reminders", q, &page); err != nil {
		return nil, false, err
	}
	var out []Reminder
	for _, w := range page.Reminders {
		r := w.reminder()
		if !containsFold(text, r.Title, r.Notes) || (completed != nil && r.Completed != *completed) {
			continue
		}
		due, dated := r.Due.At()
		if (dueFrom != nil || dueTo != nil) && !dated {
			continue
		}
		if (dueFrom != nil && due.Before(*dueFrom)) || (dueTo != nil && due.After(*dueTo)) {
			continue
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, aDated := out[i].Due.At()
		b, bDated := out[j].Due.At()
		if !aDated || !bDated {
			return aDated && !bDated
		}
		return a.Before(b)
	})
	if n := capLimit(limit); len(out) > n {
		out = out[:n]
	}
	return out, page.Truncated, nil
}

// ReminderPlan is when, how often and where a reminder goes off. For a new one,
// a zero field means none; for a change, that it stays as it is.
type ReminderPlan struct {
	Due        When
	Start      When
	TimeZone   string // the zone of a due and start with a time; empty is the one the due date has now, or this Mac's
	Recurrence *ReminderRecurrence
	Alarms     []int // minutes before the due time; nil rings at a due time that is new, empty is silent
	AlarmsAt   []time.Time
	Place      *Place
}

// fill checks the plan and adds it to a request.
func (p ReminderPlan) fill(a *reminderArgs) error {
	if err := checkZone(&p.TimeZone); err != nil {
		return err
	}
	if p.TimeZone != "" {
		if p.Due == "" {
			return Invalid("timeZone goes with a due time: give due as well")
		}
		a.TimeZone = &p.TimeZone
	}
	for _, f := range []struct {
		name string
		src  When
		dst  **When
	}{{"due", p.Due, &a.Due}, {"start", p.Start, &a.Start}} {
		if f.src == "" {
			continue
		}
		w, err := f.src.wire(f.name, p.TimeZone)
		if err != nil {
			return err
		}
		*f.dst = &w
	}
	if err := checkAlarms(p.Alarms); err != nil {
		return err
	}
	if p.Alarms != nil {
		a.Alarms = &p.Alarms
	}
	if p.AlarmsAt != nil {
		at := make([]string, len(p.AlarmsAt))
		for i, t := range p.AlarmsAt {
			at[i] = wireTime(t, false)
		}
		a.AlarmsAt = &at
	}
	var err error
	if a.Recurrence, err = p.Recurrence.wire(); err != nil {
		return err
	}
	a.Place, err = p.Place.wire()
	return err
}

// ReminderInput describes a new reminder, in the default list when ListID is
// empty. Priority is 0 (none) to 9; 1 is the highest.
type ReminderInput struct {
	ListID   string
	Title    string
	Notes    string
	Priority int
	URL      string
	ReminderPlan
}

func checkPriority(p int) error {
	if p < 0 || p > 9 {
		return Invalid("priority must be 0 to 9")
	}
	return nil
}

// CreateReminder adds a reminder.
func (s *Store) CreateReminder(ctx context.Context, in ReminderInput) (Reminder, error) {
	if strings.TrimSpace(in.Title) == "" {
		return Reminder{}, errField("title")
	}
	if err := checkPriority(in.Priority); err != nil {
		return Reminder{}, err
	}
	if err := checkURL(&in.URL); err != nil {
		return Reminder{}, err
	}
	if in.Recurrence != nil && in.Due == "" {
		return Reminder{}, Invalid("a repeating reminder needs a due date: the first time it is due")
	}
	if len(in.Alarms) > 0 && (in.Due == "" || in.Due.AllDay()) {
		return Reminder{}, Invalid("alarms count from a due time, and there is none: give due with a time, or use alarmsAt")
	}
	a := reminderArgs{Title: &in.Title, Priority: &in.Priority}
	if err := in.fill(&a); err != nil {
		return Reminder{}, err
	}
	if in.ListID != "" {
		a.ListID = &in.ListID
	}
	if in.Notes != "" {
		a.Notes = &in.Notes
	}
	if in.URL != "" {
		a.URL = &in.URL
	}
	return s.oneReminder(ctx, "createReminder", a)
}

// ReminderPatch changes a reminder; nil fields stay, and an empty string clears
// a text field. An empty list in the plan removes the alarms of its kind.
type ReminderPatch struct {
	ListID   *string
	Title    *string
	Notes    *string
	Priority *int
	URL      *string
	ReminderPlan
	ClearDue        bool
	ClearStart      bool
	ClearRecurrence bool
	ClearPlace      bool
}

// UpdateReminder changes a reminder.
func (s *Store) UpdateReminder(ctx context.Context, id string, p ReminderPatch) (Reminder, error) {
	if id == "" {
		return Reminder{}, errField("reminder id")
	}
	if p.Title != nil && strings.TrimSpace(*p.Title) == "" {
		return Reminder{}, Invalid("the title cannot be empty")
	}
	if p.Priority != nil {
		if err := checkPriority(*p.Priority); err != nil {
			return Reminder{}, err
		}
	}
	if err := checkURL(p.URL); err != nil {
		return Reminder{}, err
	}
	for _, c := range []struct{ clear, set bool }{{p.ClearDue, p.Due != ""}, {p.ClearStart, p.Start != ""},
		{p.ClearRecurrence, p.Recurrence != nil}, {p.ClearPlace, p.Place != nil}} {
		if c.clear && c.set {
			return Reminder{}, Invalid("set a due date, start, repeat or place, or clear it, not both")
		}
	}
	a := reminderArgs{ID: id, ListID: p.ListID, Title: p.Title, Notes: p.Notes, Priority: p.Priority, URL: p.URL,
		ClearRecurrence: p.ClearRecurrence, ClearPlace: p.ClearPlace}
	if err := p.fill(&a); err != nil {
		return Reminder{}, err
	}
	if p.ClearDue {
		a.Due = ptr(When(""))
	}
	if p.ClearStart {
		a.Start = ptr(When(""))
	}
	if a == (reminderArgs{ID: id}) {
		return Reminder{}, Invalid("nothing to change")
	}
	return s.oneReminder(ctx, "updateReminder", a)
}

// CompleteReminder marks a reminder done, at a time that is now when at is nil, or not done.
func (s *Store) CompleteReminder(ctx context.Context, id string, done bool, at *time.Time) (Reminder, error) {
	if id == "" {
		return Reminder{}, errField("reminder id")
	}
	if at != nil && !done {
		return Reminder{}, Invalid("a time goes with marking it done")
	}
	r, err := s.oneReminder(ctx, "updateReminder", reminderArgs{ID: id, Completed: &done, CompletedAt: wireTimePtr(at, false)})
	if err == nil && done && r.Recurrence != nil {
		r.Also = "this time is done: do not complete it again. " + s.nextTime(ctx, r)
	}
	return r, err
}

// nextTime says when a repeating reminder that was just completed is due next. It either
// moves on to that time itself, and reads as not completed, or leaves it to a new reminder.
func (s *Store) nextTime(ctx context.Context, r Reminder) string {
	if !r.Completed {
		return "The reminder repeats and is next due " + string(r.Due) + ", which it shows now"
	}
	open, _, err := s.FindReminders(ctx, []string{r.ListID}, r.Title, ptr(false), nil, nil, maxLimit)
	was, _ := r.Due.At()
	for _, o := range open { // in order of due date
		if due, ok := o.Due.At(); ok && due.After(was) && o.Title == r.Title && o.Recurrence != nil {
			return "The reminder repeats and is next due " + string(o.Due) + ", with the id " + o.ID
		}
	}
	if err != nil {
		return "The reminder repeats: look up its next time with reminder_find"
	}
	return "The reminder repeats, but no later time of it was found"
}

// DeleteReminder removes a reminder and returns what was removed.
func (s *Store) DeleteReminder(ctx context.Context, id string) (Reminder, error) {
	if id == "" {
		return Reminder{}, errField("reminder id")
	}
	return s.oneReminder(ctx, "deleteReminder", reminderArgs{ID: id})
}
