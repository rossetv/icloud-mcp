package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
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
	returned   eventkit.Reminder
}

func (f *fakeReminders) ReminderLists(_ context.Context) ([]eventkit.ReminderList, error) {
	return []eventkit.ReminderList{{ID: "l1", Title: "Errands"}}, f.err
}

func (f *fakeReminders) FindReminders(_ context.Context, _ []string, text string, done *bool, from, to *time.Time, limit int) ([]eventkit.Reminder, bool, error) {
	f.gotText, f.gotDone, f.gotFrom, f.gotTo, f.gotLimit = text, done, from, to, limit
	return f.found, f.incomplete, f.err
}

func (f *fakeReminders) CreateReminder(_ context.Context, in eventkit.ReminderInput) (eventkit.Reminder, error) {
	f.gotCreate = in
	return f.returned, f.err
}

func (f *fakeReminders) UpdateReminder(_ context.Context, id string, p eventkit.ReminderPatch) (eventkit.Reminder, error) {
	f.gotID, f.gotPatch = id, p
	return f.returned, f.err
}

func (f *fakeReminders) CompleteReminder(_ context.Context, id string, done bool) (eventkit.Reminder, error) {
	f.gotID, f.gotFlag = id, &done
	return f.returned, f.err
}

func (f *fakeReminders) DeleteReminder(_ context.Context, id string) (eventkit.Reminder, error) {
	f.gotID = id
	return f.returned, f.err
}

func TestReminderToolsCarryTheirHints(t *testing.T) { checkTools(t, ReminderTools(&fakeReminders{})) }

func TestFindRemindersPassesItsFiltersAndSaysWhenThereIsMore(t *testing.T) {
	f := &fakeReminders{found: []eventkit.Reminder{{ID: "a"}, {ID: "b"}}}
	res, _ := callWith(t, ReminderTools(f), "reminder_find", map[string]any{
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
	callWith(t, ReminderTools(f), "reminder_find", map[string]any{})
	if f.gotDone != nil || f.gotFrom != nil {
		t.Errorf("completed %v, from %v", f.gotDone, f.gotFrom)
	}
}

func TestCreateReminderTellsADateFromAnInstant(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	_, entries := callWith(t, ReminderTools(f), "reminder_create", map[string]any{"title": "Milk", "due": "2026-03-01", "priority": 1})
	if f.gotCreate.Due == nil || !f.gotCreate.DueAllDay || f.gotCreate.Priority != 1 {
		t.Errorf("input %+v", f.gotCreate)
	}
	if len(entries) != 1 || entries[0].ItemIDs[0] != "r1" {
		t.Errorf("audit %+v", entries)
	}
	callWith(t, ReminderTools(f), "reminder_create", map[string]any{"title": "Call", "due": "2026-03-01T09:30:00+00:00"})
	if f.gotCreate.DueAllDay {
		t.Error("a time was taken as a date")
	}
	res, _ := callWith(t, ReminderTools(f), "reminder_create", map[string]any{"title": "Call", "due": "tomorrow"})
	if !res.IsError || !strings.Contains(res.text(), "due") {
		t.Errorf("result %q", res.text())
	}
}

func TestUpdateReminderMapsItsPatchAndIsDestructive(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1"}}
	res, entries := callWith(t, ReminderTools(f), "reminder_update", map[string]any{"id": "r1", "notes": "", "clearDue": true})
	var out reminderOut
	decode(t, res, &out)
	p := f.gotPatch
	if f.gotID != "r1" || p.Notes == nil || *p.Notes != "" || !p.ClearDue || p.Title != nil || p.Due != nil {
		t.Errorf("patch %+v", p)
	}
	if len(entries) != 1 || entries[0].Deleted || entries[0].ItemIDs[0] != "r1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestCompleteReminderDefaultsToDone(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1", Completed: true}}
	callWith(t, ReminderTools(f), "reminder_complete", map[string]any{"id": "r1"})
	if f.gotFlag == nil || !*f.gotFlag {
		t.Errorf("done %v", f.gotFlag)
	}
	callWith(t, ReminderTools(f), "reminder_complete", map[string]any{"id": "r1", "done": false})
	if *f.gotFlag {
		t.Error("done false was lost")
	}
}

func TestDeleteReminderNamesWhatWasDeletedAndIsAuditedAsPermanent(t *testing.T) {
	f := &fakeReminders{returned: eventkit.Reminder{ID: "r1", Title: "Milk"}}
	res, entries := callWith(t, ReminderTools(f), "reminder_delete", map[string]any{"id": "r1"})
	var out reminderDeletedOut
	decode(t, res, &out)
	if out.Deleted.Title != "Milk" || !out.Permanent {
		t.Errorf("result %+v", out)
	}
	if len(entries) != 1 || !entries[0].Deleted || !entries[0].Permanent || entries[0].ItemIDs[0] != "r1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestReminderPermissionAndMissingItemAreInPlainWords(t *testing.T) {
	res, _ := callWith(t, ReminderTools(&fakeReminders{err: &eventkit.PermissionError{Permission: "Reminders"}}), "reminder_find", map[string]any{})
	if !res.IsError || !strings.Contains(res.text(), "Reminders") {
		t.Errorf("result %q", res.text())
	}
	res, _ = callWith(t, ReminderTools(&fakeReminders{err: Problem("that reminder no longer exists")}), "reminder_delete", map[string]any{"id": "gone"})
	if res.text() != "that reminder no longer exists" {
		t.Errorf("result %q", res.text())
	}
}

func TestFindRemindersSaysWhenTheStoreCutTheMatchesShort(t *testing.T) {
	f := &fakeReminders{found: []eventkit.Reminder{{ID: "a"}}, incomplete: true}
	res, _ := callWith(t, ReminderTools(f), "reminder_find", map[string]any{})
	var out findRemindersOut
	decode(t, res, &out)
	if !out.More || !strings.Contains(out.Note, "narrower") {
		t.Errorf("more %v, note %q", out.More, out.Note)
	}
	f.incomplete = false
	res, _ = callWith(t, ReminderTools(f), "reminder_find", map[string]any{})
	out = findRemindersOut{}
	decode(t, res, &out)
	if out.More || out.Note != "" {
		t.Errorf("a complete answer carries more %v, note %q", out.More, out.Note)
	}
}
