package eventkit

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	maxRange    = 366 * 24 * time.Hour
	maxAlarmMin = 40320
	maxCount    = 1000
	maxInterval = 999
	maxInvitees = 20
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

// Recurrence repeats an event: daily, weekly, monthly or yearly, every Interval,
// ending after Count times or at Until.
type Recurrence struct {
	Frequency string     `json:"frequency"`
	Interval  int        `json:"interval"`
	Count     int        `json:"count,omitempty"`
	Until     *time.Time `json:"until,omitempty"`
}

func (r *Recurrence) wire() (*Recurrence, error) {
	if r == nil {
		return nil, nil
	}
	out := *r
	out.Frequency = strings.ToLower(out.Frequency)
	switch out.Frequency {
	case "daily", "weekly", "monthly", "yearly":
	default:
		return nil, Invalid("recurrence must be daily, weekly, monthly or yearly")
	}
	if out.Interval < 0 || out.Interval > maxInterval {
		return nil, Invalid("recurrence interval must be 1 to 999")
	}
	if out.Interval == 0 {
		out.Interval = 1
	}
	if out.Count > maxCount {
		return nil, Invalid("recurrence count must be at most 1000")
	}
	if out.Count < 0 || (out.Count > 0 && out.Until != nil) {
		return nil, Invalid("recurrence takes a count or an end date, not both")
	}
	if out.Until != nil {
		out.Until = ptr(out.Until.UTC().Truncate(time.Second))
	}
	return &out, nil
}

// Attendee is someone invited to an event.
type Attendee struct {
	Name   string `json:"name"`
	Email  string `json:"email,omitempty"`
	Role   string `json:"role"`
	Status string `json:"status"`
}

// Event is one calendar event, or one occurrence of a repeating event. For an
// all-day event End is the last day, and times are local midnight.
type Event struct {
	ID            string      `json:"id"`
	CalendarID    string      `json:"calendarId"`
	CalendarTitle string      `json:"calendar"`
	Title         string      `json:"title"`
	Start         time.Time   `json:"start"`
	End           time.Time   `json:"end"`
	AllDay        bool        `json:"allDay"`
	Location      string      `json:"location,omitempty"`
	Notes         string      `json:"notes,omitempty"`
	URL           string      `json:"url,omitempty"`
	TimeZone      string      `json:"timeZone,omitempty"`
	Availability  string      `json:"availability,omitempty"`
	Recurrence    *Recurrence `json:"recurrence,omitempty"`
	Attendees     []Attendee  `json:"attendees,omitempty"`
	Organiser     *Attendee   `json:"organiser,omitempty"`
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
	Location      string
	Notes         string
	URL           string
	TimeZone      string
	Availability  string
	Recurrence    *Recurrence
	Attendees     []wireParticipant
	Organiser     *wireParticipant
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
	e := Event{ID: w.ID, CalendarID: w.CalendarID, CalendarTitle: w.CalendarTitle, Title: w.Title,
		Start: start, End: end, AllDay: w.AllDay, Location: w.Location, Notes: w.Notes, URL: w.URL,
		TimeZone: w.TimeZone, Availability: w.Availability, Recurrence: w.Recurrence}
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
	ID         string      `json:"id,omitempty"`
	Occurrence string      `json:"occurrence,omitempty"`
	Span       Span        `json:"span,omitempty"`
	CalendarID *string     `json:"calendarId,omitempty"`
	Title      *string     `json:"title,omitempty"`
	Start      *string     `json:"start,omitempty"`
	End        *string     `json:"end,omitempty"`
	AllDay     *bool       `json:"allDay,omitempty"`
	Location   *string     `json:"location,omitempty"`
	Notes      *string     `json:"notes,omitempty"`
	URL        *string     `json:"url,omitempty"`
	TimeZone   *string     `json:"timeZone,omitempty"`
	Alarms     *[]int      `json:"alarms,omitempty"`
	Recurrence *Recurrence `json:"recurrence,omitempty"`
}

func checkAlarms(a []int) error {
	for _, m := range a {
		if m < 0 || m > maxAlarmMin {
			return Invalid("an alarm must be 0 to 40320 minutes before")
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

func (s *Store) events(ctx context.Context, op string, args any) ([]Event, error) {
	var ws []wireEvent
	if err := s.do(ctx, permCalendars, op, args, &ws); err != nil {
		return nil, err
	}
	out := make([]Event, 0, len(ws))
	for _, w := range ws {
		e, err := w.event()
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, nil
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

// Events lists events starting in [from, to), at most 366 days, filtered by
// calendar and by text in the title, location or notes, sorted by start.
func (s *Store) Events(ctx context.Context, from, to time.Time, calendarIDs []string, text string, limit int) ([]Event, error) {
	if from.IsZero() || to.IsZero() {
		return nil, Invalid("a start and an end of the range are required")
	}
	if !to.After(from) {
		return nil, Invalid("the range must end after it starts")
	}
	if to.Sub(from) > maxRange {
		return nil, Invalid("the range is longer than 366 days")
	}
	all, err := s.events(ctx, "events", map[string]any{"from": wireTime(from, false), "to": wireTime(to, false), "calendarIds": calendarIDs,
		"text": strings.TrimSpace(text), "limit": capLimit(limit) + 1})
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, e := range all {
		if containsFold(text, e.Title, e.Location, e.Notes) {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start.Before(out[j].Start) })
	if n := capLimit(limit); len(out) > n {
		out = out[:n]
	}
	return out, nil
}

// Event reads one event; occurrence picks one occurrence of a repeating event.
func (s *Store) Event(ctx context.Context, id string, occurrence *time.Time) (Event, error) {
	if id == "" {
		return Event{}, errField("event id")
	}
	return s.oneEvent(ctx, "event", eventArgs{ID: id, Occurrence: occurrenceArg(occurrence)})
}

// EventInput describes a new event. A zero End means one hour, or the start day
// when all-day. Alarms are minutes before the start.
type EventInput struct {
	CalendarID string
	Title      string
	Start, End time.Time
	AllDay     bool
	Location   string
	Notes      string
	URL        string
	TimeZone   string
	Recurrence *Recurrence
	Alarms     []int
}

// CreateEvent adds an event, in the default calendar when CalendarID is empty.
func (s *Store) CreateEvent(ctx context.Context, in EventInput) (Event, error) {
	if strings.TrimSpace(in.Title) == "" {
		return Event{}, errField("title")
	}
	if in.Start.IsZero() {
		return Event{}, errField("start")
	}
	end := in.End
	if end.IsZero() {
		end = in.Start.Add(time.Hour)
		if in.AllDay {
			end = in.Start
		}
	}
	if end.Before(in.Start) {
		return Event{}, Invalid("the event ends before it starts")
	}
	if err := checkAlarms(in.Alarms); err != nil {
		return Event{}, err
	}
	if err := checkZone(&in.TimeZone); err != nil {
		return Event{}, err
	}
	if err := checkURL(&in.URL); err != nil {
		return Event{}, err
	}
	rec, err := in.Recurrence.wire()
	if err != nil {
		return Event{}, err
	}
	a := eventArgs{Title: &in.Title, Start: ptr(wireTime(in.Start, in.AllDay)), End: ptr(wireTime(end, in.AllDay)),
		AllDay: &in.AllDay, Recurrence: rec}
	if in.CalendarID != "" {
		a.CalendarID = &in.CalendarID
	}
	for p, v := range map[**string]string{&a.Location: in.Location, &a.Notes: in.Notes, &a.URL: in.URL, &a.TimeZone: in.TimeZone} {
		if v != "" {
			*p = ptr(v)
		}
	}
	if len(in.Alarms) > 0 {
		a.Alarms = &in.Alarms
	}
	return s.oneEvent(ctx, "createEvent", a)
}

// EventPatch changes an event; nil fields stay as they are, and an empty string
// clears a text field. To move an all-day event, set AllDay as well as the times.
type EventPatch struct {
	CalendarID *string
	Title      *string
	Start, End *time.Time
	AllDay     *bool
	Location   *string
	Notes      *string
	URL        *string
	TimeZone   *string
	Recurrence *Recurrence
	Alarms     []int // nil keeps the alarms, empty removes them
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
	if p.Start != nil && p.End != nil && p.End.Before(*p.Start) {
		return Event{}, Invalid("the event ends before it starts")
	}
	if err := checkAlarms(p.Alarms); err != nil {
		return Event{}, err
	}
	if err := checkURL(p.URL); err != nil {
		return Event{}, err
	}
	rec, err := p.Recurrence.wire()
	if err != nil {
		return Event{}, err
	}
	dateOnly := p.AllDay != nil && *p.AllDay
	a := eventArgs{ID: id, Occurrence: occurrenceArg(occurrenceStart), Span: span, CalendarID: p.CalendarID, Title: p.Title,
		Start: wireTimePtr(p.Start, dateOnly), End: wireTimePtr(p.End, dateOnly), AllDay: p.AllDay, Location: p.Location,
		Notes: p.Notes, URL: p.URL, TimeZone: p.TimeZone, Recurrence: rec}
	if p.Alarms != nil {
		a.Alarms = &p.Alarms
	}
	b := a
	b.ID, b.Occurrence, b.Span = "", "", ""
	if b == (eventArgs{}) {
		return Event{}, Invalid("nothing to change")
	}
	return s.oneEvent(ctx, "updateEvent", a)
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
// returns what was removed.
func (s *Store) DeleteEvent(ctx context.Context, id string, occurrenceStart *time.Time, span Span) (Event, error) {
	if id == "" {
		return Event{}, errField("event id")
	}
	span, err := ParseSpan(string(span))
	if err != nil {
		return Event{}, err
	}
	return s.oneEvent(ctx, "deleteEvent", eventArgs{ID: id, Occurrence: occurrenceArg(occurrenceStart), Span: span})
}
