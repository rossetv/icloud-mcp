package eventkit

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

// ReminderList is a list of reminders.
type ReminderList = Calendar

// Reminder is one reminder. Due is local midnight when DueAllDay.
type Reminder struct {
	ID             string     `json:"id"`
	ListID         string     `json:"listId"`
	List           string     `json:"list"`
	Title          string     `json:"title"`
	Notes          string     `json:"notes,omitempty"`
	Due            *time.Time `json:"due,omitempty"`
	DueAllDay      bool       `json:"dueAllDay,omitempty"`
	Priority       int        `json:"priority"`
	Completed      bool       `json:"completed"`
	CompletionDate *time.Time `json:"completionDate,omitempty"`
	URL            string     `json:"url,omitempty"`
}

type wireReminder struct {
	ID, ListID, ListTitle, Title, Notes string
	Due                                 string
	DueAllDay                           bool
	Priority                            int
	Completed                           bool
	CompletionDate                      string
	URL                                 string
}

func (w wireReminder) reminder() (Reminder, error) {
	r := Reminder{ID: w.ID, ListID: w.ListID, List: w.ListTitle, Title: w.Title, Notes: w.Notes,
		DueAllDay: w.DueAllDay, Priority: w.Priority, Completed: w.Completed, URL: w.URL}
	for _, f := range []struct {
		src string
		dst **time.Time
	}{{w.Due, &r.Due}, {w.CompletionDate, &r.CompletionDate}} {
		if f.src == "" {
			continue
		}
		t, err := parseWire(f.src, "")
		if err != nil {
			return Reminder{}, errors.New("reminders returned a bad time")
		}
		*f.dst = &t
	}
	return r, nil
}

// reminderQuery makes the bridge fetch only the reminders that can match.
type reminderQuery struct {
	ListIDs   []string `json:"listIds,omitempty"`
	Completed *bool    `json:"completed,omitempty"`
	DueFrom   *string  `json:"dueFrom,omitempty"`
	DueTo     *string  `json:"dueTo,omitempty"`
	Text      string   `json:"text,omitempty"`
}

// reminderPage is what the bridge returns: the matches, cut short at its cap.
type reminderPage struct {
	Reminders []wireReminder `json:"reminders"`
	Truncated bool           `json:"truncated"`
}

type reminderArgs struct {
	ID        string  `json:"id,omitempty"`
	ListID    *string `json:"listId,omitempty"`
	Title     *string `json:"title,omitempty"`
	Notes     *string `json:"notes,omitempty"`
	Due       *string `json:"due,omitempty"`
	Priority  *int    `json:"priority,omitempty"`
	URL       *string `json:"url,omitempty"`
	Completed *bool   `json:"completed,omitempty"`
}

func (s *Store) oneReminder(ctx context.Context, op string, args any) (Reminder, error) {
	var w wireReminder
	if err := s.do(ctx, permReminders, op, args, &w); err != nil {
		return Reminder{}, err
	}
	return w.reminder()
}

// ReminderLists lists the reminder lists.
func (s *Store) ReminderLists(ctx context.Context) ([]ReminderList, error) {
	var ls []ReminderList
	if err := s.do(ctx, permReminders, "reminderLists", nil, &ls); err != nil {
		return nil, err
	}
	return ls, nil
}

// Reminders lists reminders, filtered by list, text in the title or notes,
// completion and due range, sorted by due date with undated ones last. A due
// bound leaves out reminders with no due date.
func (s *Store) Reminders(ctx context.Context, listIDs []string, text string, completed *bool, dueFrom, dueTo *time.Time, limit int) ([]Reminder, error) {
	rs, _, err := s.FindReminders(ctx, listIDs, text, completed, dueFrom, dueTo, limit)
	return rs, err
}

// FindReminders is Reminders that also says when the store held more matches
// than the bridge would hand over, so the list may be incomplete.
func (s *Store) FindReminders(ctx context.Context, listIDs []string, text string, completed *bool, dueFrom, dueTo *time.Time, limit int) (reminders []Reminder, incomplete bool, err error) {
	if dueFrom != nil && dueTo != nil && dueTo.Before(*dueFrom) {
		return nil, false, Invalid("the due range ends before it starts")
	}
	var page reminderPage
	q := reminderQuery{ListIDs: listIDs, Completed: completed, DueFrom: wireTimePtr(dueFrom, false), DueTo: wireTimePtr(dueTo, false), Text: strings.TrimSpace(text)}
	if err := s.do(ctx, permReminders, "reminders", q, &page); err != nil {
		return nil, false, err
	}
	var out []Reminder
	for _, w := range page.Reminders {
		r, err := w.reminder()
		if err != nil {
			return nil, false, err
		}
		if !containsFold(text, r.Title, r.Notes) || (completed != nil && r.Completed != *completed) {
			continue
		}
		if (dueFrom != nil || dueTo != nil) && r.Due == nil {
			continue
		}
		if (dueFrom != nil && r.Due.Before(*dueFrom)) || (dueTo != nil && r.Due.After(*dueTo)) {
			continue
		}
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Due, out[j].Due
		if a == nil || b == nil {
			return a != nil && b == nil
		}
		return a.Before(*b)
	})
	if n := capLimit(limit); len(out) > n {
		out = out[:n]
	}
	return out, page.Truncated, nil
}

// ReminderInput describes a new reminder, in the default list when ListID is
// empty. Priority is 0 (none) to 9; 1 is the highest.
type ReminderInput struct {
	ListID    string
	Title     string
	Notes     string
	Due       *time.Time
	DueAllDay bool
	Priority  int
	URL       string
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
	a := reminderArgs{Title: &in.Title, Due: wireTimePtr(in.Due, in.DueAllDay), Priority: &in.Priority}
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
// a text field. ClearDue removes the due date.
type ReminderPatch struct {
	Title     *string
	Notes     *string
	Due       *time.Time
	DueAllDay bool
	ClearDue  bool
	Priority  *int
	URL       *string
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
	if p.ClearDue && p.Due != nil {
		return Reminder{}, Invalid("set a due date or clear it, not both")
	}
	a := reminderArgs{ID: id, Title: p.Title, Notes: p.Notes, Due: wireTimePtr(p.Due, p.DueAllDay), Priority: p.Priority, URL: p.URL}
	if p.ClearDue {
		a.Due = ptr("")
	}
	if a == (reminderArgs{ID: id}) {
		return Reminder{}, Invalid("nothing to change")
	}
	return s.oneReminder(ctx, "updateReminder", a)
}

// CompleteReminder marks a reminder done, or not done.
func (s *Store) CompleteReminder(ctx context.Context, id string, done bool) (Reminder, error) {
	if id == "" {
		return Reminder{}, errField("reminder id")
	}
	return s.oneReminder(ctx, "updateReminder", reminderArgs{ID: id, Completed: &done})
}

// DeleteReminder removes a reminder and returns what was removed.
func (s *Store) DeleteReminder(ctx context.Context, id string) (Reminder, error) {
	if id == "" {
		return Reminder{}, errField("reminder id")
	}
	return s.oneReminder(ctx, "deleteReminder", reminderArgs{ID: id})
}
