// Package eventkit gives Go access to the user's calendars and reminders
// through EventKit. Data crosses the cgo boundary as JSON.
package eventkit

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/paging"
)

// AuthStatus is the macOS authorisation state for one kind of data.
type AuthStatus int

const (
	NotDetermined AuthStatus = 0
	Restricted    AuthStatus = 1
	Denied        AuthStatus = 2
	Authorized    AuthStatus = 3
	WriteOnly     AuthStatus = 4
)

const (
	permCalendars = "Calendars"
	permReminders = "Reminders"
)

// PermissionError means macOS has not granted access; the person must grant it.
type PermissionError struct{ Permission string }

func (e *PermissionError) Error() string { return e.Permission + " access is not granted" }

// MissingPermission names the macOS permission to grant.
func (e *PermissionError) MissingPermission() string { return e.Permission }

// Store reads and writes calendars and reminders.
type Store struct {
	invoke func(request string) string
	slot   chan struct{} // holds a token while a call is in the event store: one at a time

	uploadWait time.Duration // how long to wait for iCloud to have a new attachment; 0 is not at all
	uploadPoll time.Duration
}

const (
	uploadWait   = 30 * time.Second
	uploadPoll   = time.Second
	uploadMargin = 5 * time.Second // left of a call's time after the wait, to answer in
)

// New returns a Store backed by the real EventKit store.
func New() *Store {
	s := newStore(nativeInvoke)
	s.uploadWait, s.uploadPoll = uploadWait, uploadPoll
	return s
}

func newStore(invoke func(request string) string) *Store {
	return &Store{invoke: invoke, slot: make(chan struct{}, 1)}
}

type request struct {
	Op   string `json:"op"`
	Args any    `json:"args,omitempty"`
}

type reply struct {
	Result json.RawMessage `json:"result"`
	Error  string          `json:"error"`
}

// call runs one bridge operation and decodes its result into out (may be nil).
func (s *Store) call(ctx context.Context, op string, args, out any) error {
	body, err := json.Marshal(request{Op: op, Args: args})
	if err != nil {
		return err
	}
	held := op != "status" // status never blocks, and must not wait behind a permission prompt
	if held {
		select {
		case s.slot <- struct{}{}:
		case <-ctx.Done():
			return ctx.Err()
		}
		if ctx.Err() != nil { // the caller is told this timed out, so it must not run
			<-s.slot
			return ctx.Err()
		}
	}
	done := make(chan string, 1)
	go func() {
		if held { // freed only when the bridge returns, even if the caller gave up
			defer func() { <-s.slot }()
		}
		done <- s.invoke(string(body))
	}()
	var raw string
	select {
	case raw = <-done:
	case <-ctx.Done():
		return ctx.Err()
	}
	var r reply
	if err := json.Unmarshal([]byte(raw), &r); err != nil {
		return errors.New("calendar access returned an unreadable answer")
	}
	if r.Error != "" {
		return bridgeError(r.Error)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(r.Result, out); err != nil {
		return errors.New("calendar access returned an unreadable answer")
	}
	return nil
}

// Invalid is a request the caller must fix. Its text is fixed words, never the caller's input.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// Guests is how many guests an event has, over all the occurrences of a repeat. Unsure means that not all
// of those changed by hand could be looked at, so there may be more. As an error it means that a file was
// not attached, since the owner had been told something else.
type Guests struct {
	Known  int
	Unsure bool
}

func (g Guests) Error() string { return "the event has " + strconv.Itoa(g.Known) + " guests" }

// FromWhen means that a change to a repeat needs a word from the owner on where it begins: it did not say
// from which occurrence on, or, with Past, it named the First one, and all since would go or change. Next is
// the first still to come. Both are on the clock of the event, a plain date when it lasts all day, or empty.
type FromWhen struct {
	First, Next string
	Past        bool
}

func (FromWhen) Error() string { return "this event repeats; say from which occurrence on" }

// The conditions of the calendar store the tools report in plain words.
var (
	ErrNotFound   = errors.New("not found")
	ErrReadOnly   = errors.New("calendar is read-only")
	ErrNoCalendar = errors.New("unknown calendar")
	// ErrNeedsOccurrence means the event repeats, so changing or deleting just
	// this one needs the start of the occurrence.
	ErrNeedsOccurrence = errors.New("this event repeats; say which occurrence")
)

// bridgeError names an error the bridge reported; its texts are fixed in the bridge.
func bridgeError(msg string) error {
	switch msg {
	case "event not found", "reminder not found":
		return ErrNotFound
	case "calendar is read-only":
		return ErrReadOnly
	case "unknown calendar":
		return ErrNoCalendar
	case "this event repeats; say which occurrence":
		return ErrNeedsOccurrence
	case "the end is before the start", "the event has no start", "the event has no end", "the event has no calendar",
		"the start is too far ahead", "the event is longer than its repeat", "the alarm is later than its repeat",
		"this version of macOS does not let the program add attendees", "this event does not take new attendees",
		"everyone given is already invited", "everyone given is already invited to this occurrence; for later ones, start from the next occurrence",
		"someone else organises this event, so only they can invite people",
		"unknown time zone", "bad start time", "bad end time", "bad due time", "bad time range", "bad url", "bad recurrence",
		"give start in the same form as the due date", "these dates do not go together: give due and start again, in the same form",
		"the start is after the due date: give start too, or remove it with clearStart",
		"the start has a time and this due date has none: give start as well, or remove it with clearStart",
		"this reminder also has a start date: remove it too with clearStart",
		"alarms count from a due time, and there is none: give due with a time, or use alarmsAt",
		"this reminder has alarms that count from its due time: give alarms as well, or an empty list to remove them",
		"a repeating reminder needs a due date: give one, or remove the repeat with clearRecurrence",
		"the repeat ends before the due date", "this repeat never comes again after the due date: change one of them", "an alarm comes earlier than the repeat allows",
		"the account of this list does not take a place",
		"the notes hold a video call, and these would change it: leave that part out to keep it as it is; it is changed in the Calendar app",
		"a start or end with no time goes with allDay", "the repeat ends before the start",
		"this repeat never comes again after the start: change one of them",
		"this calendar does not take that availability; most take busy and free",
		"this version of macOS does not let the program set a travel time; it is set in the Calendar app",
		"a travel time needs an event with a start time, and this one lasts all day",
		"this calendar does not take a travel time. To ring before leaving, give alarms that count from the start: the journey and the time before leaving, added up",
		"this version of macOS does not let the program set the privacy; it is set in the Calendar app",
		"this calendar does not take a private event",
		"a repeat is changed from an occurrence on, not for one alone: give span all",
		"a repeating event has one calendar, one privacy and one set of attachments for every occurrence, past ones too: give span all, the id of the repeat and not of an occurrence changed by hand, and as occurrence the first one or none",
		"this version of macOS does not let the program change attachments; they are changed in the Calendar app",
		"someone else organises this event, so only they can change its attachments", "this calendar does not take attachments",
		"an event holds at most 20 attachments", "the attachments of an event may take 20 MB in all",
		"macOS could not read the file, so nothing was attached", "the event has no such attachment; read it again",
		"macOS gave no list of reminders at all: either none match, or it could not read them; try again to be sure":
		return Invalid(msg)
	}
	if words := strings.Fields(msg); len(words) == 3 && (words[0] == "since" || words[0] == "history") {
		known := func(date string) string { return strings.TrimPrefix(date, "-") }
		return FromWhen{First: known(words[1]), Next: known(words[2]), Past: words[0] == "history"}
	}
	if rest, ok := strings.CutPrefix(msg, "guests "); ok {
		n, unsure := strings.CutSuffix(rest, " unsure")
		if known, err := strconv.Atoi(n); err == nil {
			return Guests{known, unsure}
		}
	}
	return errors.New(msg)
}

// Status reports the authorisation state for calendars and reminders.
func (s *Store) Status() (events, reminders AuthStatus) {
	var st struct{ Events, Reminders int }
	if err := s.call(context.Background(), "status", nil, &st); err != nil {
		return NotDetermined, NotDetermined
	}
	return AuthStatus(st.Events), AuthStatus(st.Reminders)
}

// RequestAccess asks macOS for full access to calendars and reminders. It can
// show a permission prompt, so only serve calls it, at start, for undecided access.
func (s *Store) RequestAccess(ctx context.Context) error {
	var granted struct{ Events, Reminders bool }
	if err := s.call(ctx, "requestAccess", nil, &granted); err != nil {
		return err
	}
	if !granted.Events {
		return &PermissionError{permCalendars}
	}
	if !granted.Reminders {
		return &PermissionError{permReminders}
	}
	return nil
}

func (s *Store) require(permission string) error {
	events, reminders := s.Status()
	st := events
	if permission == permReminders {
		st = reminders
	}
	if st != Authorized {
		return &PermissionError{permission}
	}
	return nil
}

// do checks the permission, then runs the operation.
func (s *Store) do(ctx context.Context, permission, op string, args, out any) error {
	if err := s.require(permission); err != nil {
		return err
	}
	return s.call(ctx, op, args, out)
}

// Calendar is an event calendar or a reminder list.
type Calendar struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Source   string `json:"source"`
	Colour   string `json:"colour"`
	Writable bool   `json:"writable"`
	Type     string `json:"type"`
}

const (
	defaultLimit = 50
	maxLimit     = 200
)

func capLimit(n int) int {
	switch {
	case n <= 0:
		return defaultLimit
	case n > maxLimit:
		return maxLimit
	}
	return n
}

// afterCursor is the position a page goes on from; no cursor is the start.
func afterCursor(cursor string) (*paging.Position, error) {
	if cursor == "" {
		return nil, nil
	}
	p, err := paging.Parse(cursor)
	return &p, err
}

// nextCursor is the cursor of a page's end; no position means nothing follows.
func nextCursor(p *paging.Position) string {
	if p == nil {
		return ""
	}
	return p.Cursor()
}

func ptr[T any](v T) *T { return &v }

// wireTime formats a time for the bridge: a date for all-day, else an instant.
func wireTime(t time.Time, dateOnly bool) string {
	if dateOnly {
		return t.Format(time.DateOnly)
	}
	return t.UTC().Truncate(time.Second).Format(time.RFC3339)
}

// parseWire reads a bridge time. A date becomes local midnight.
func parseWire(s, zone string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	if len(s) == len(time.DateOnly) {
		return time.ParseInLocation(time.DateOnly, s, time.Local)
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return t, err
	}
	if loc, err := time.LoadLocation(zone); err == nil && zone != "" {
		t = t.In(loc)
	}
	return t, nil
}

func wireTimePtr(t *time.Time, dateOnly bool) *string {
	if t == nil {
		return nil
	}
	return ptr(wireTime(*t, dateOnly))
}

// wireTimes writes set times for the bridge; nil stays nil, which leaves them alone.
func wireTimes(ts []time.Time) *[]string {
	if ts == nil {
		return nil
	}
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = wireTime(t, false)
	}
	return &out
}

func errField(name string) error { return Invalid(name + " is required") }
