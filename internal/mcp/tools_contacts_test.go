package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/native/contacts"
)

type fakeContacts struct {
	err error

	found    []contacts.Summary
	gotQuery string
	gotLimit int
	gotID    string
	gotNew   contacts.ContactInput
	gotPatch contacts.ContactPatch
	returned contacts.Contact
	deleted  contacts.Summary
}

func (f *fakeContacts) Search(_ context.Context, q string, limit int) ([]contacts.Summary, error) {
	f.gotQuery, f.gotLimit = q, limit
	return f.found, f.err
}

func (f *fakeContacts) Get(_ context.Context, id string) (contacts.Contact, error) {
	f.gotID = id
	return f.returned, f.err
}

func (f *fakeContacts) Create(_ context.Context, in contacts.ContactInput) (contacts.Contact, error) {
	f.gotNew = in
	return f.returned, f.err
}

func (f *fakeContacts) Update(_ context.Context, id string, p contacts.ContactPatch) (contacts.Contact, error) {
	f.gotID, f.gotPatch = id, p
	return f.returned, f.err
}

func (f *fakeContacts) Delete(_ context.Context, id string) (contacts.Summary, error) {
	f.gotID = id
	return f.deleted, f.err
}

func TestContactToolsCarryTheirHints(t *testing.T) { checkTools(t, ContactTools(&fakeContacts{})) }

func TestSearchContactsCapsItsResultAndSaysWhenThereIsMore(t *testing.T) {
	f := &fakeContacts{found: []contacts.Summary{{ID: "1"}, {ID: "2"}, {ID: "3"}}}
	res, _ := callWith(t, ContactTools(f), "contact_search", map[string]any{"query": "Ada", "limit": 2})
	var out searchContactsOut
	decode(t, res, &out)
	if f.gotQuery != "Ada" || f.gotLimit != 3 || len(out.Contacts) != 2 || !out.More {
		t.Errorf("query %q limit %d returned %d more %v", f.gotQuery, f.gotLimit, len(out.Contacts), out.More)
	}
	callWith(t, ContactTools(f), "contact_search", map[string]any{"query": "Ada", "limit": 9999})
	if f.gotLimit != maxContactLimit+1 {
		t.Errorf("limit %d", f.gotLimit)
	}
}

func TestAnEmptyContactSearchSaysWhatItLookedAt(t *testing.T) {
	f := &fakeContacts{}
	find := func() (out searchContactsOut) {
		res, _ := callWith(t, ContactTools(f), "contact_search", map[string]any{"query": "555 0100"})
		decode(t, res, &out)
		return out
	}
	if out := find(); !strings.Contains(out.Note, "other fields were not searched") || !strings.Contains(out.Note, "country code") {
		t.Errorf("nothing found: the note is %q", out.Note)
	}
	f.found = []contacts.Summary{{ID: "1"}}
	if out := find(); out.Note != "" {
		t.Errorf("found: the note is %q", out.Note)
	}
}

func TestCreateContactPassesItsFieldsAndIsAudited(t *testing.T) {
	f := &fakeContacts{returned: contacts.Contact{ID: "c1"}}
	_, entries := callWith(t, ContactTools(f), "contact_create", map[string]any{
		"givenName": "Ada", "emails": []map[string]string{{"label": "work", "value": "ada@example.com"}}})
	if f.gotNew.GivenName != "Ada" || len(f.gotNew.Emails) != 1 || f.gotNew.Emails[0].Label != "work" {
		t.Errorf("input %+v", f.gotNew)
	}
	if len(entries) != 1 || entries[0].Tool != "contact_create" || entries[0].ItemIDs[0] != "c1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestUpdateContactKeepsWhatIsLeftOutAndClearsAnEmptyList(t *testing.T) {
	f := &fakeContacts{returned: contacts.Contact{ID: "c1"}}
	res, entries := callWith(t, ContactTools(f), "contact_update", map[string]any{"id": "c1", "nickname": "", "phones": []string{}})
	var out contactOut
	decode(t, res, &out)
	p := f.gotPatch
	if f.gotID != "c1" || p.Nickname == nil || *p.Nickname != "" || p.GivenName != nil {
		t.Errorf("patch %+v", p)
	}
	if p.Phones == nil || len(p.Phones) != 0 || p.Emails != nil {
		t.Errorf("phones %#v emails %#v", p.Phones, p.Emails)
	}
	if len(entries) != 1 || entries[0].Deleted || entries[0].ItemIDs[0] != "c1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestDeleteContactNamesWhatWasDeletedAndIsAuditedAsPermanent(t *testing.T) {
	f := &fakeContacts{deleted: contacts.Summary{ID: "c1", Name: "Ada Example"}}
	res, entries := callWith(t, ContactTools(f), "contact_delete", map[string]any{"id": "c1"})
	var out contactDeletedOut
	decode(t, res, &out)
	if out.Deleted.Name != "Ada Example" || !out.Permanent {
		t.Errorf("result %+v", out)
	}
	if len(entries) != 1 || !entries[0].Deleted || !entries[0].Permanent || entries[0].ItemIDs[0] != "c1" {
		t.Errorf("audit %+v", entries)
	}
}

func TestContactErrorsAreInPlainWords(t *testing.T) {
	res, _ := callWith(t, ContactTools(&fakeContacts{err: &contacts.PermissionError{}}), "contact_read", map[string]any{"id": "c1"})
	if !res.IsError || !strings.Contains(res.text(), "Contacts") {
		t.Errorf("result %q", res.text())
	}
	res, _ = callWith(t, ContactTools(&fakeContacts{err: contacts.Invalid("not an email address")}), "contact_create",
		map[string]any{"givenName": "Ada"})
	if !res.IsError || res.text() != "not an email address" {
		t.Errorf("result %q", res.text())
	}
}
