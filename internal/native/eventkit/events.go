package eventkit

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/rossetv/icloud-mcp/internal/paging"
)

const (
	maxRange     = 366 * 24 * time.Hour
	maxAlarmMin  = 366 * 24 * 60
	maxTravelMin = 7 * 24 * 60
	maxCount     = 1000
	maxInterval  = 999
	maxInvitees  = 20
)

// Span says how far a change to a repeating event reaches.
type Span string

const (
	ThisEvent    Span = "this"
	FutureEvents Span = "future"
)

// ParseSpan reads "this", "future" or "all" (this one and every later one).
func ParseSpan(s string) (Span, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "this":
		return ThisEvent, nil
	case "future", "all":
		return FutureEvents, nil
	}
	return "", Invalid("span must be this or all")
}

// Attendee is someone invited to an event.
type Attendee struct {
	Name   string `json:"name"`
	Email  string `json:"email,omitempty"`
	Role   string `json:"role"`
	Status string `json:"status"`
}

// Event is one calendar event, or one occurrence of a repeating event. For an
// all-day event End is the last day, and times are local midnight. Events leaves
// out the fields from Rings on; what has no field here is in Other.
type Event struct {
	ID            string       `json:"id"`
	CalendarID    string       `json:"calendarId"`
	CalendarTitle string       `json:"calendar"`
	Title         string       `json:"title"`
	Start         time.Time    `json:"start"`
	End           time.Time    `json:"end"`
	AllDay        bool         `json:"allDay"`
	Floating      bool         `json:"floating,omitempty" jsonschema:"start and end are that time on the clock wherever the owner is"`
	Location      string       `json:"location,omitempty"`
	Notes         string       `json:"notes,omitempty"`
	URL           string       `json:"url,omitempty"`
	TimeZone      string       `json:"timeZone,omitempty"`
	Availability  string       `json:"availability,omitempty"`
	Status        string       `json:"status,omitempty"`
	Privacy       string       `json:"privacy,omitempty" jsonschema:"left out when normal"`
	Recurrence    *Recurrence  `json:"recurrence,omitempty"`
	ChangedAlone  bool         `json:"changedAlone,omitempty" jsonschema:"an occurrence that was changed apart from its repeat"`
	TravelTime    float64      `json:"travelTime,omitempty" jsonschema:"minutes"`
	Alarms        []float64    `json:"alarms,omitempty" jsonschema:"minutes before the start or, with a travelTime, before leaving; negative is after"`
	AlarmsAt      []time.Time  `json:"alarmsAt,omitempty"`
	Attachments   []Attachment `json:"attachments,omitempty"`
	Attendees     []Attendee   `json:"attendees,omitempty"`
	Organiser     *Attendee    `json:"organiser,omitempty"`
	Other         []string     `json:"other,omitempty" jsonschema:"what else another app put on it"`

	Rings         []time.Time `json:"rings,omitempty" jsonschema:"when its alarms ring"`
	Place         *Place      `json:"place,omitempty"`
	OriginalStart *time.Time  `json:"originalStart,omitempty" jsonschema:"where its repeat had this occurrence, before it was moved"`
	Created       *time.Time  `json:"created,omitempty"`
	Modified      *time.Time  `json:"modified,omitempty"`

	Also string `json:"-"` // what a change did besides what was asked, or did not do
	// Copies are the files macOS made of those just attached, which it does not delete itself.
	Copies []string `json:"-"`
}

// Attachment is a file on an event.
type Attachment struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type,omitempty"`
	Size     int64  `json:"size,omitempty"`
	Uploaded bool   `json:"uploaded" jsonschema:"false while the calendar's server does not have it; on a calendar that syncs, one that stays false for some minutes was probably not sent: remove it and attach it again"`
}

type wireParticipant struct {
	Name, Email, Role, Status string
}

func (p wireParticipant) attendee() Attendee {
	return Attendee(p)
}

type wireEvent struct {
	ID            string
	CalendarID    string
	CalendarTitle string
	Title         string
	Start, End    string
	AllDay        bool
	Floating      bool
	Location      string
	Notes         string
	URL           string
	TimeZone      string
	Availability  string
	Status        string
	Privacy       string
	Recurrences   []wireRecurrence
	ChangedAlone  bool
	TravelTime    float64
	Alarms        []float64
	AlarmsAt      []string
	Attachments   []Attachment
	Attendees     []wireParticipant
	Organiser     *wireParticipant
	Other         []string

	Rings             []string
	Place             *Place
	OriginalStart     string
	Created, Modified string
	Unread            bool     // it was saved, but could not be read back
	EncodedURL        string   // the url that was given, as NSURL writes it
	Had               []string // the names of the attachments before
	HadIDs            []string // and their ids
	Synced            bool     // its calendar syncs to a server
	Also              []string // fixed words of the bridge
	Copies            []string // macOS's own copies of the files just attached

	// the files whose copy the sync still cannot read while this Mac is locked, with the errno
	Protected []struct {
		Name  string
		Error int
	}
}

func (w wireEvent) event() (Event, error) {
	start, err := parseWire(w.Start, w.TimeZone)
	if err != nil {
		return Event{}, errors.New("calendar access returned a bad time")
	}
	end, err := parseWire(w.End, w.TimeZone)
	if err != nil {
		return Event{}, errors.New("calendar access returned a bad time")
	}
	if w.Floating {
		start, end = start.Local(), end.Local()
	}
	e := Event{ID: w.ID, CalendarID: w.CalendarID, CalendarTitle: w.CalendarTitle, Title: w.Title,
		Start: start, End: end, AllDay: w.AllDay, Floating: w.Floating, Location: w.Location, Notes: w.Notes, URL: w.URL,
		TimeZone: w.TimeZone, Availability: w.Availability, Status: w.Status, Privacy: w.Privacy, ChangedAlone: w.ChangedAlone,
		TravelTime: w.TravelTime, Alarms: w.Alarms, Attachments: w.Attachments, Other: w.Other, Place: w.Place, Also: strings.Join(w.Also, "; "), Copies: w.Copies}
	for _, f := range []struct {
		src []string
		dst *[]time.Time
	}{{w.AlarmsAt, &e.AlarmsAt}, {w.Rings, &e.Rings}} {
		for _, a := range f.src {
			if t, err := time.Parse(time.RFC3339, a); err == nil {
				*f.dst = append(*f.dst, t.In(start.Location()))
			} else {
				e.Other = append(e.Other, "an alarm that cannot be read")
			}
		}
	}
	for _, f := range []struct {
		src string
		dst **time.Time
	}{{w.OriginalStart, &e.OriginalStart}, {w.Created, &e.Created}, {w.Modified, &e.Modified}} {
		if t, err := time.Parse(time.RFC3339, f.src); err == nil {
			*f.dst = ptr(t.In(start.Location()))
		}
	}
	for i, rec := range w.Recurrences {
		if rec := rec.recurrence(start.Location()); i == 0 {
			e.Recurrence = &rec
		} else {
			e.Other = appendAnother(e.Other, "repeat", rec)
		}
	}
	for _, p := range w.Attendees {
		e.Attendees = append(e.Attendees, p.attendee())
	}
	if w.Organiser != nil {
		o := w.Organiser.attendee()
		e.Organiser = &o
	}
	return e, nil
}

// eventArgs is the bridge request for the event operations; nil fields are left alone.
type eventArgs struct {
	ID              string          `json:"id,omitempty"`
	Occurrence      string          `json:"occurrence,omitempty"`
	Span            Span            `json:"span,omitempty"`
	CalendarID      *string         `json:"calendarId,omitempty"`
	Title           *string         `json:"title,omitempty"`
	Start           *When           `json:"start,omitempty"`
	End             *When           `json:"end,omitempty"`
	AllDay          *bool           `json:"allDay,omitempty"`
	Location        *string         `json:"location,omitempty"`
	Place           *Place          `json:"place,omitempty"`
	Notes           *string         `json:"notes,omitempty"`
	URL             *string         `json:"url,omitempty"`
	TimeZone        *string         `json:"timeZone,omitempty"`
	Availability    *string         `json:"availability,omitempty"`
	Privacy         *string         `json:"privacy,omitempty"`
	TravelTime      *int            `json:"travelTime,omitempty"`
	Alarms          *[]int          `json:"alarms,omitempty"`
	AlarmsAt        *[]string       `json:"alarmsAt,omitempty"`
	Recurrence      *wireRecurrence `json:"recurrence,omitempty"`
	ClearRecurrence bool            `json:"clearRecurrence,omitempty"`
	WholeHistory    bool            `json:"wholeHistory,omitempty"`
}

// checkAlarms allows an alarm after the start only where after is set.
func checkAlarms(a []int, after bool) error {
	for _, m := range a {
		if m < 0 && !after {
			return Invalid("an alarm must be 0 or more minutes before the due time")
		}
		if max(m, -m) > maxAlarmMin {
			return Invalid("an alarm must be within 527040 minutes, which is 366 days; for one further away use alarmsAt")
		}
	}
	return nil
}

// checkZone refuses a time zone name the system does not know; an empty one is allowed.
func checkZone(name *string) error {
	if name == nil || *name == "" {
		return nil
	}
	if _, err := time.LoadLocation(*name); err != nil {
		return Invalid("unknown time zone")
	}
	return nil
}

// checkURL allows a web or mail link; nil and an empty string (which clears the URL) pass.
func checkURL(raw *string) error {
	if raw == nil || *raw == "" {
		return nil
	}
	u, err := url.Parse(*raw)
	if err != nil {
		return Invalid("bad url")
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		if u.Host != "" {
			return nil
		}
	case "mailto":
		if u.Opaque != "" {
			return nil
		}
	}
	return Invalid("the url must be http, https or mailto")
}

func occurrenceArg(t *time.Time) string {
	if t == nil {
		return ""
	}
	return wireTime(*t, false)
}

func (s *Store) oneEvent(ctx context.Context, op string, args any) (Event, error) {
	var w wireEvent
	if err := s.do(ctx, permCalendars, op, args, &w); err != nil {
		return Event{}, err
	}
	return w.event()
}

// Calendars lists the event calendars.
func (s *Store) Calendars(ctx context.Context) ([]Calendar, error) {
	var cs []Calendar
	if err := s.do(ctx, permCalendars, "calendars", nil, &cs); err != nil {
		return nil, err
	}
	return cs, nil
}

// Events lists the events that overlap [from, to), at most 366 days, filtered by calendar and by
// text in the title, location or notes, in order of start. EventKit itself would silently cut a
// range of more than four years. cursor is the next of a previous page, or empty.
func (s *Store) Events(ctx context.Context, from, to time.Time, calendarIDs []string, text string, limit int, cursor string) (events []Event, next string, err error) {
	if from.IsZero() || to.IsZero() {
		return nil, "", Invalid("a start and an end of the range are required")
	}
	if !to.After(from) {
		return nil, "", Invalid("the range must end after it starts")
	}
	if to.Sub(from) > maxRange {
		return nil, "", Invalid("the range is longer than 366 days: search it in parts of up to 366 days")
	}
	after, err := afterCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	args := map[string]any{"from": wireTime(from, false), "to": wireTime(to, false), "calendarIds": calendarIDs,
		"text": strings.TrimSpace(text), "limit": capLimit(limit), "after": after}
	var page struct {
		Items []wireEvent
		Next  *paging.Position
	}
	if err := s.do(ctx, permCalendars, "events", args, &page); err != nil {
		return nil, "", err
	}
	for _, w := range page.Items {
		e, err := w.event()
		if err != nil {
			return nil, "", err
		}
		events = append(events, e)
	}
	return events, nextCursor(page.Next), nil
}

// Event reads one event; occurrence picks one occurrence of a repeating event.
func (s *Store) Event(ctx context.Context, id string, occurrence *time.Time) (Event, error) {
	if id == "" {
		return Event{}, errField("event id")
	}
	return s.oneEvent(ctx, "event", eventArgs{ID: id, Occurrence: occurrenceArg(occurrence)})
}

// EventPlan is when, where and how often an event is, and what rings for it. For a
// new one a zero field means none; for a change, that it stays as it is. A start or
// end with no zone is a time on the clock: of the zone named, of the one the event
// has, or, when it has none, wherever the owner is.
type EventPlan struct {
	Start, End   When
	Recurrence   *Recurrence
	Alarms       []int // minutes before the start or, with a travel time, before leaving; negative is after
	AlarmsAt     []time.Time
	Place        *Place // replaces the location
	Availability string // busy, free, tentative or unavailable
	Privacy      string // normal or private
	TravelTime   *int   // minutes; 0 removes it
}

// fill checks the plan and adds it to a request.
func (p EventPlan) fill(a *eventArgs) error {
	var err error
	if a.Start, a.End, err = p.times(a.AllDay, a.TimeZone); err != nil {
		return err
	}
	if err := checkAlarms(p.Alarms, true); err != nil {
		return err
	}
	if p.Alarms != nil {
		a.Alarms = &p.Alarms
	}
	a.AlarmsAt = wireTimes(p.AlarmsAt)
	if a.Recurrence, err = p.Recurrence.wire(); err != nil {
		return err
	}
	if a.Place, err = p.Place.wire(); err != nil {
		return err
	}
	if a.Place != nil && a.Location != nil {
		return Invalid("give a place or a location, not both: a place sets the location")
	}
	for _, w := range []struct {
		name, given string
		of          []string
		dst         **string
	}{{"availability", p.Availability, []string{"busy", "free", "tentative", "unavailable"}, &a.Availability},
		{"privacy", p.Privacy, []string{"normal", "private"}, &a.Privacy}} {
		if w.given == "" {
			continue
		}
		word := strings.ToLower(w.given)
		if !slices.Contains(w.of, word) {
			return Invalid(w.name + " must be " + strings.Join(w.of, " or "))
		}
		*w.dst = &word
	}
	if p.TravelTime != nil && (*p.TravelTime < 0 || *p.TravelTime > maxTravelMin) {
		return Invalid("travelTime must be 0 to 10080 minutes, which is a week")
	}
	a.TravelTime = p.TravelTime
	return nil
}

// times writes the start and end for the bridge. An all-day event takes only the days of them.
func (p EventPlan) times(allDay *bool, zone *string) (start, end *When, err error) {
	loc := time.UTC
	in := ""
	if zone != nil && *zone != "" && (allDay == nil || !*allDay) {
		in = *zone
		if loc, err = time.LoadLocation(in); err != nil {
			return nil, nil, Invalid("unknown time zone")
		}
	}
	var at [2]time.Time
	var forms [2]string
	var out [2]*When
	for i, w := range []When{p.Start, p.End} {
		if w == "" {
			continue
		}
		name := []string{"start", "end"}[i]
		if at[i], forms[i] = w.read(loc); forms[i] == "" {
			return nil, nil, Invalid(name + " must be a time with a zone like 2026-03-01T09:00:00+00:00 (RFC 3339), a time on the clock like 2026-03-01T09:00:00 or, for an all-day event, a date like 2026-03-01")
		}
		if allDay != nil && *allDay {
			w = w[:len(time.DateOnly)]
			at[i], forms[i] = w.read(loc)
		} else if allDay != nil && forms[i] == time.DateOnly {
			return nil, nil, Invalid("a " + name + " with no time goes with allDay")
		}
		if out[i], err = wired(w, name, in); err != nil {
			return nil, nil, err
		}
	}
	if out[0] != nil && out[1] != nil {
		if forms[0] != forms[1] {
			return nil, nil, Invalid("give start and end in the same form")
		}
		if at[1].Before(at[0]) {
			return nil, nil, Invalid("the event ends before it starts")
		}
	}
	return out[0], out[1], nil
}

func wired(w When, name, zone string) (*When, error) {
	out, err := w.wire(name, zone)
	return &out, err
}

// EventInput describes a new event. No End means one hour, or the start day when all-day.
type EventInput struct {
	CalendarID string
	Title      string
	AllDay     bool
	Location   string
	Notes      string
	URL        string
	TimeZone   string
	EventPlan
}

// CreateEvent adds an event, in the default calendar when CalendarID is empty.
func (s *Store) CreateEvent(ctx context.Context, in EventInput) (Event, error) {
	if strings.TrimSpace(in.Title) == "" {
		return Event{}, errField("title")
	}
	if in.Start == "" {
		return Event{}, errField("start")
	}
	if err := checkZone(&in.TimeZone); err != nil {
		return Event{}, err
	}
	if err := checkURL(&in.URL); err != nil {
		return Event{}, err
	}
	at, form := in.Start.read(time.UTC)
	if in.End == "" {
		in.End = in.Start
		if !in.AllDay && form != "" {
			in.End = When(at.Add(time.Hour).Format(form))
		}
	}
	a := eventArgs{Title: &in.Title, AllDay: &in.AllDay}
	for p, v := range map[**string]string{&a.CalendarID: in.CalendarID, &a.Location: in.Location, &a.Notes: in.Notes, &a.URL: in.URL, &a.TimeZone: in.TimeZone} {
		if v != "" {
			*p = ptr(v)
		}
	}
	if err := in.fill(&a); err != nil {
		return Event{}, err
	}
	if form == clockTime && in.TimeZone == "" {
		a.TimeZone = ptr("") // no zone at all, where EventKit would put this Mac's
	}
	return s.changedEvent(ctx, "createEvent", a)
}

// EventPatch changes an event; nil fields stay as they are, and an empty string
// clears a text field, or the zone. A start or end that is a day needs an all-day event.
type EventPatch struct {
	CalendarID *string
	Title      *string
	AllDay     *bool
	Location   *string
	Notes      *string
	URL        *string
	TimeZone   *string
	EventPlan
	ClearRecurrence bool
	WholeHistory    bool // the owner agreed that the past occurrences of a repeat go or change too
}

// UpdateEvent changes an event, or one occurrence of a repeating one; span says
// whether later occurrences follow.
func (s *Store) UpdateEvent(ctx context.Context, id string, occurrenceStart *time.Time, p EventPatch, span Span) (Event, error) {
	if id == "" {
		return Event{}, errField("event id")
	}
	span, err := ParseSpan(string(span))
	if err != nil {
		return Event{}, err
	}
	if err := checkZone(p.TimeZone); err != nil {
		return Event{}, err
	}
	if p.Title != nil && strings.TrimSpace(*p.Title) == "" {
		return Event{}, Invalid("the title cannot be empty")
	}
	if err := checkURL(p.URL); err != nil {
		return Event{}, err
	}
	if p.Recurrence != nil && p.ClearRecurrence {
		return Event{}, Invalid("set a repeat or clear it, not both")
	}
	a := eventArgs{CalendarID: p.CalendarID, Title: p.Title, AllDay: p.AllDay, Location: p.Location,
		Notes: p.Notes, URL: p.URL, TimeZone: p.TimeZone, ClearRecurrence: p.ClearRecurrence}
	if err := p.fill(&a); err != nil {
		return Event{}, err
	}
	if a == (eventArgs{}) {
		return Event{}, Invalid("nothing to change")
	}
	a.ID, a.Occurrence, a.Span, a.WholeHistory = id, occurrenceArg(occurrenceStart), span, p.WholeHistory
	return s.changedEvent(ctx, "updateEvent", a)
}

// changedEvent makes a change and compares what the calendar then holds with what it was given.
func (s *Store) changedEvent(ctx context.Context, op string, a eventArgs) (Event, error) {
	var w wireEvent
	if err := s.do(ctx, permCalendars, op, a, &w); err != nil {
		return Event{}, err
	}
	e, err := w.event()
	if err != nil {
		return e, err
	}
	if lost := a.lost(e, w.EncodedURL); len(lost) > 0 {
		e.say(notKept + strings.Join(lost, ", ") + ". The event in this answer is how it is now")
	}
	var here []string
	if a.TravelTime != nil && *a.TravelTime > 0 && e.TravelTime == float64(*a.TravelTime) {
		here = append(here, "travel time")
	}
	if a.Privacy != nil && *a.Privacy != "normal" && *a.Privacy == e.Privacy {
		here = append(here, "privacy")
	}
	if len(here) > 0 && !w.Unread {
		e.say("this Mac kept the " + strings.Join(here, " and ") + "; whether iCloud does is not confirmed here")
	}
	return e, nil
}

// notKept starts what is said of anything that was asked for and is not there when read back.
const notKept = "NOT kept by the calendar as given, so tell the owner: "

func (e *Event) say(what string) {
	if e.Also != "" {
		what = e.Also + "; " + what
	}
	e.Also = what
}

// lost names what was asked for and is not on the event that was read back.
// encodedURL is the url asked for as NSURL writes it, which encodes some of it.
func (a eventArgs) lost(e Event, encodedURL string) (lost []string) {
	check := func(what string, ok bool) {
		if !ok {
			lost = append(lost, what)
		}
	}
	same := func(what string, given *string, is string) { check(what, given == nil || *given == is) }
	same("the title", a.Title, e.Title)
	same("the calendar", a.CalendarID, e.CalendarID)
	same("the location", a.Location, e.Location)
	same("the availability", a.Availability, e.Availability)
	same("the privacy", a.Privacy, cmp.Or(e.Privacy, "normal"))
	check("the notes", a.Notes == nil || strings.HasPrefix(e.Notes, *a.Notes)) // a video call may follow
	check("the url", a.URL == nil || e.URL == cmp.Or(encodedURL, *a.URL))
	check("all day", a.AllDay == nil || *a.AllDay == e.AllDay)
	if !e.AllDay {
		check("the time zone", a.TimeZone == nil || sameZone(*a.TimeZone, e.TimeZone, e.Start))
	}
	check("the start", a.Start == nil || a.Start.is(e.Start))
	check("the end", a.End == nil || a.End.is(e.End))
	check("the place", a.Place == nil || a.Place.near(e.Place))
	check("the travel time", a.TravelTime == nil || e.TravelTime == float64(*a.TravelTime))
	check("the repeat", a.Recurrence == nil || a.Recurrence.same(e))
	check("the end of the repeat", !a.ClearRecurrence || e.Recurrence == nil)
	if a.Alarms != nil {
		for _, m := range *a.Alarms {
			check("the alarm of "+strconv.Itoa(m)+" minutes", slices.Contains(e.Alarms, float64(m)))
		}
	}
	if a.AlarmsAt != nil {
		for _, at := range *a.AlarmsAt {
			t, err := time.Parse(time.RFC3339, at)
			check("the alarm at "+t.In(e.Start.Location()).Format("2006-01-02 15:04"), err == nil && slices.ContainsFunc(e.Rings, t.Equal))
		}
	}
	return lost
}

// sameZone reports whether two zones have the same clock in the years around a time: macOS gives some
// another name, such as GMT for UTC.
func sameZone(given, is string, around time.Time) bool {
	if given == is || given == "" || is == "" {
		return given == is
	}
	x, err := time.LoadLocation(given)
	y, err2 := time.LoadLocation(is)
	if err != nil || err2 != nil {
		return false
	}
	for week := range 104 {
		t := around.AddDate(0, 0, 7*(week-52))
		_, a := t.In(x).Zone()
		_, b := t.In(y).Zone()
		if a != b {
			return false
		}
	}
	return true
}

// is reports whether w names t: that moment, or that reading of the clock or the calendar where t is.
func (w When) is(t time.Time) bool {
	at, form := w.read(t.Location())
	return at.Equal(t) || form != "" && form != time.RFC3339 && t.Format(form) == string(w)
}

// near reports whether q is p, to about a metre.
func (p *Place) near(q *Place) bool {
	return q != nil && q.Latitude != nil && q.Longitude != nil && p.Title == q.Title &&
		math.Abs(*p.Latitude-*q.Latitude) < 1e-5 && math.Abs(*p.Longitude-*q.Longitude) < 1e-5
}

// same reports whether an event repeats by the whole of r.
func (r *wireRecurrence) same(e Event) bool {
	is := e.Recurrence
	if is == nil || r.Frequency != is.Frequency || r.Interval != is.Interval || r.Count != is.Count {
		return false
	}
	var days []string
	for _, d := range r.Days {
		days = append(days, d.String())
	}
	if !sameSet(days, is.Weekdays) || !sameSet(r.MonthDays, is.MonthDays) || !sameSet(r.Months, is.Months) ||
		!sameSet(r.DaysOfYear, is.DaysOfYear) || !sameSet(r.SetPositions, is.SetPositions) {
		return false
	}
	switch {
	case r.LastDay != "":
		return is.Until != nil && r.LastDay.is(is.Until.In(e.Start.Location()))
	case r.Until != nil && is.Until != nil:
		return r.Until.Equal(*is.Until) || e.AllDay && r.Until.In(e.Start.Location()).Format(time.DateOnly) == is.Until.Format(time.DateOnly)
	}
	return r.Until == nil && is.Until == nil
}

func sameSet[T cmp.Ordered](a, b []T) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

// Invitee is someone to invite to an event.
type Invitee struct {
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// emailPattern allows a plain address only: it goes into a mailto URL, where ?, % and & have a meaning.
var emailPattern = regexp.MustCompile(`^[A-Za-z0-9._+'-]+@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)+$`)

// checkInvitees trims the people to invite and drops repeated addresses.
func checkInvitees(people []Invitee) ([]Invitee, error) {
	seen := map[string]bool{}
	var out []Invitee
	for _, p := range people {
		p.Email, p.Name = strings.TrimSpace(p.Email), strings.TrimSpace(p.Name)
		if !emailPattern.MatchString(p.Email) {
			return nil, Invalid("each attendee needs a plain email address like sam@example.com")
		}
		if strings.ContainsFunc(p.Name, unicode.IsControl) {
			return nil, Invalid("an attendee's name must be one line of text")
		}
		if key := strings.ToLower(p.Email); !seen[key] {
			seen[key] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return nil, errField("an attendee")
	}
	if len(out) > maxInvitees {
		return nil, Invalid("at most 20 attendees can be added at once")
	}
	return out, nil
}

// AddAttendees invites people to an event, or to one occurrence and optionally
// later ones, keeps those already invited, and says how many were new. The calendar's server sends the invitations.
func (s *Store) AddAttendees(ctx context.Context, id string, occurrenceStart *time.Time, people []Invitee, span Span) (Event, int, error) {
	if id == "" {
		return Event{}, 0, errField("event id")
	}
	span, err := ParseSpan(string(span))
	if err != nil {
		return Event{}, 0, err
	}
	people, err = checkInvitees(people)
	if err != nil {
		return Event{}, 0, err
	}
	var r struct {
		Event wireEvent
		Added int
	}
	if err := s.do(ctx, permCalendars, "addAttendees", map[string]any{"id": id, "occurrence": occurrenceArg(occurrenceStart), "span": span, "attendees": people}, &r); err != nil {
		return Event{}, 0, err
	}
	e, err := r.Event.event()
	return e, r.Added, err
}

// DeleteEvent removes an event, or one occurrence and optionally later ones, and
// returns what was removed. wholeHistory means that the past of a repeat may go too.
func (s *Store) DeleteEvent(ctx context.Context, id string, occurrenceStart *time.Time, span Span, wholeHistory bool) (Event, error) {
	if id == "" {
		return Event{}, errField("event id")
	}
	span, err := ParseSpan(string(span))
	if err != nil {
		return Event{}, err
	}
	return s.oneEvent(ctx, "deleteEvent", eventArgs{ID: id, Occurrence: occurrenceArg(occurrenceStart), Span: span, WholeHistory: wholeHistory})
}

type fileArgs struct {
	ID           string   `json:"id"`
	Occurrence   string   `json:"occurrence,omitempty"`
	Span         Span     `json:"span"`
	Files        []string `json:"files,omitempty"`
	Guests       int      `json:"guests,omitempty"`
	Unsure       bool     `json:"unsure,omitempty"`
	AttachmentID string   `json:"attachmentId,omitempty"`
}

// AddFiles attaches the files at paths, which the caller staged, to an event. told is what the
// owner was told of its guests; when that is wrong nothing is attached and the error is Guests.
// EventKit takes its own copy of a file at once, but only the calendar's server makes it safe.
func (s *Store) AddFiles(ctx context.Context, id string, occurrenceStart *time.Time, span Span, paths []string, told Guests) (Event, error) {
	if len(paths) == 0 {
		return Event{}, errField("a file")
	}
	if told.Known < 0 {
		return Event{}, Invalid("guests must be 0 or more")
	}
	e, w, err := s.changeFiles(ctx, fileArgs{ID: id, Occurrence: occurrenceArg(occurrenceStart), Span: span, Files: paths, Guests: told.Known, Unsure: told.Unsure})
	if err != nil {
		return e, err
	}
	there := map[string]int{}
	for _, a := range e.Attachments {
		there[norm.NFC.String(a.Name)]++
	}
	names := w.Had
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	var lost []string
	for _, name := range names {
		if key := norm.NFC.String(name); there[key] > 0 {
			there[key]--
		} else {
			lost = append(lost, "the file "+strconv.Quote(name))
		}
	}
	if len(w.Protected) > 0 {
		var names []string
		for _, p := range w.Protected {
			names = append(names, strconv.Quote(p.Name))
		}
		e.say("NOT made ready for the upload, so tell the owner: " + strings.Join(names, ", ") +
			": the program could not check or change the copy macOS keeps, which its sync cannot read while this Mac is locked (error " + strconv.Itoa(w.Protected[0].Error) + ")")
	}
	if len(lost) > 0 {
		e.say(notKept + strings.Join(lost, ", "))
	} else if !w.Unread {
		s.awaitUpload(ctx, &e, w, eventArgs{ID: id, Occurrence: occurrenceArg(occurrenceStart)})
	}
	return e, nil
}

// awaitUpload waits for iCloud to have the files just attached to e, which read reads again, and says whether it has.
func (s *Store) awaitUpload(ctx context.Context, e *Event, w wireEvent, read eventArgs) {
	const unconfirmed = "the files are on the event on this Mac; whether iCloud gets them is not confirmed here: calendar_read_event shows uploaded true once it is known to have one"
	wait := s.uploadWait
	if end, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(end)-uploadMargin)
	}
	if !w.Synced || wait <= 0 {
		e.say(unconfirmed)
		return
	}
	// look counts the new attachments and names those iCloud does not have; an older one that was never sent does not count.
	look := func() (listed int, pending []string) {
		for _, a := range e.Attachments {
			if slices.Contains(w.HadIDs, a.ID) {
				continue
			}
			listed++
			if !a.Uploaded {
				pending = append(pending, strconv.Quote(a.Name))
			}
		}
		return listed, pending
	}
	need, _ := look()
	seen := false // whether any read of the event succeeded
	waiting, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	for {
		listed, pending := look()
		if len(pending) == 0 && listed >= need {
			e.say("iCloud has the files")
			return
		}
		select {
		case <-time.After(s.uploadPoll):
		case <-waiting.Done():
			if ctx.Err() != nil || !seen { // the call was given up, so the wait was cut short, or nothing was learnt in it
				e.say(unconfirmed)
				return
			}
			after := " in iCloud after " + strconv.Itoa(int(wait.Seconds())) + " seconds"
			if len(pending) == 0 {
				e.say("NOT confirmed" + after + ": the event no longer lists every file that was attached, so tell the owner, and read the event again")
				return
			}
			e.say("NOT" + after + ", though on the event on this Mac, so tell the owner: " + strings.Join(pending, ", ") +
				". Read the event again in a few minutes; one that still shows uploaded false then was probably not sent: remove it and attach it again")
			return
		}
		var now struct{ Attachments []Attachment }
		if err := s.do(waiting, permCalendars, "uploads", read, &now); err == nil {
			e.Attachments, seen = now.Attachments, true
		}
	}
}

// RemoveFile takes an attachment off an event.
func (s *Store) RemoveFile(ctx context.Context, id string, occurrenceStart *time.Time, span Span, attachmentID string) (Event, error) {
	if attachmentID == "" {
		return Event{}, errField("attachment id")
	}
	e, _, err := s.changeFiles(ctx, fileArgs{ID: id, Occurrence: occurrenceArg(occurrenceStart), Span: span, AttachmentID: attachmentID})
	if err == nil && slices.ContainsFunc(e.Attachments, func(a Attachment) bool { return a.ID == attachmentID }) {
		e.say("the attachment is STILL there, so tell the owner")
	}
	return e, err
}

func (s *Store) changeFiles(ctx context.Context, a fileArgs) (e Event, w wireEvent, err error) {
	if a.ID == "" {
		return e, w, errField("event id")
	}
	if a.Span, err = ParseSpan(string(a.Span)); err != nil {
		return e, w, err
	}
	if err = s.do(ctx, permCalendars, "attachments", a, &w); err != nil {
		return e, w, err
	}
	e, err = w.event()
	return e, w, err
}
