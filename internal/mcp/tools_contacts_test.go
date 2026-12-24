package mcp

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/added"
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

func testBook(t *testing.T) *added.Book {
	t.Helper()
	return added.Open(filepath.Join(t.TempDir(), "contacts.json"))
}

func TestContactToolsCarryTheirHints(t *testing.T) {
	checkTools(t, ContactTools(&fakeContacts{}, testBook(t)))
}

func TestSearchContactsCapsItsResultAndSaysWhenThereIsMore(t *testing.T) {
	f := &fakeContacts{found: []contacts.Summary{{ID: "1"}, {ID: "2"}, {ID: "3"}}}
	res, _ := callWith(t, ContactTools(f, testBook(t)), "contact_search", map[string]any{"query": "Ada", "limit": 2})
	var out searchContactsOut
	decode(t, res, &out)
	if f.gotQuery != "Ada" || f.gotLimit != 3 || len(out.Contacts) != 2 || !out.More {
		t.Errorf("query %q limit %d returned %d more %v", f.gotQuery, f.gotLimit, len(out.Contacts), out.More)
	}
	callWith(t, ContactTools(f, testBook(t)), "contact_search", map[string]any{"query": "Ada", "limit": 9999})
	if f.gotLimit != maxContactLimit+1 {
		t.Errorf("limit %d", f.gotLimit)
	}
}

func TestAnEmptyContactSearchSaysWhatItLookedAt(t *testing.T) {
	f := &fakeContacts{}
	find := func() (out searchContactsOut) {
		res, _ := callWith(t, ContactTools(f, testBook(t)), "contact_search", map[string]any{"query": "555 0100"})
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
	_, entries := callWith(t, ContactTools(f, testBook(t)), "contact_create", map[string]any{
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
	res, entries := callWith(t, ContactTools(f, testBook(t)), "contact_update", map[string]any{"id": "c1", "nickname": "", "phones": []string{}})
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

func TestUpdateNotesOnlyWhatItPutsUnderANewName(t *testing.T) {
	const old, oldMail, added = "+1 555 555 0101", "old@example.com", "new@example.com"
	list := func(values ...string) []m {
		out := []m{} // not nil: an empty list removes them all
		for _, v := range values {
			out = append(out, m{"value": v})
		}
		return out
	}
	person := contacts.Contact{ID: "c1", Name: "Plumber", GivenName: "Plumber", Organisation: "Pipes",
		Phones: []contacts.Labelled{{Value: old}}, Emails: []contacts.Labelled{{Value: oldMail}}}
	company := person
	company.Name, company.GivenName = "Pipes", ""
	cases := map[string]struct {
		was    contacts.Contact
		change m
		noted  []string
	}{
		"an address added":        {person, m{"emails": list(oldMail, added)}, []string{added}},
		"a number written anew":   {person, m{"phones": list("+15555550101")}, nil},
		"another name":            {person, m{"givenName": "Elena", "familyName": "Marsh"}, []string{old, oldMail}},
		"another name, one gone":  {person, m{"familyName": "Marsh", "phones": list()}, []string{oldMail}},
		"the same name":           {person, m{"givenName": "Plumber", "jobTitle": "boss"}, nil},
		"a person's company":      {person, m{"organisation": "Elena Marsh"}, nil},
		"a company's name":        {company, m{"organisation": "Elena Marsh"}, []string{old, oldMail}},
		"a nickname for the name": {person, m{"givenName": "", "nickname": "Elena"}, []string{old, oldMail}},
	}
	// One server for all: each case has its own time, by which its notes are told apart.
	f, book, now := &fakeContacts{}, testBook(t), time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	d := testDeps(&fakeAudit{}, ContactTools(f, book))
	d.Now = func() time.Time { return now }
	h := newHandler(t, d)
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			now = now.Add(time.Hour)
			f.returned, c.change["id"] = c.was, "c1"
			if res := callTool(t, h, "contact_update", c.change); res.IsError {
				t.Fatal(res.text())
			}
			var noted []string
			for _, v := range []string{old, oldMail, added} {
				at, err := book.Since(v)
				if err != nil {
					t.Fatal(err)
				}
				if at.Equal(now) {
					noted = append(noted, v)
				}
			}
			if !slices.Equal(noted, c.noted) {
				t.Errorf("noted %q, want %q", noted, c.noted)
			}
		})
	}
}

func TestNoContactIsWrittenThatCannotBeNoted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "contacts.json")
	if err := os.WriteFile(path, []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeContacts{returned: contacts.Contact{ID: "c1"}}
	reg := ContactTools(f, added.Open(path))
	mail := []m{{"value": "elena@example.com"}}
	for tool, args := range map[string]m{
		"contact_create": {"givenName": "Elena", "emails": mail},
		"contact_update": {"id": "c1", "emails": mail},
	} {
		res, _ := callWith(t, reg, tool, args)
		if !res.IsError || !strings.Contains(res.text(), "nothing was changed") || !strings.Contains(res.text(), "contacts-by-claude.json") {
			t.Errorf("%s: %q", tool, res.text())
		}
	}
	if f.gotNew.GivenName != "" || f.gotPatch.Emails != nil {
		t.Errorf("written: %+v %+v", f.gotNew, f.gotPatch)
	}
	if res, _ := callWith(t, reg, "contact_create", m{"givenName": "Elena"}); res.IsError {
		t.Errorf("a contact nobody can be reached by: %q", res.text())
	}
}

func TestDeleteContactNamesWhatWasDeletedAndIsAuditedAsPermanent(t *testing.T) {
	f := &fakeContacts{deleted: contacts.Summary{ID: "c1", Name: "Ada Example"}}
	res, entries := callWith(t, ContactTools(f, testBook(t)), "contact_delete", map[string]any{"id": "c1"})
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
	res, _ := callWith(t, ContactTools(&fakeContacts{err: &contacts.PermissionError{}}, testBook(t)), "contact_read", map[string]any{"id": "c1"})
	if !res.IsError || !strings.Contains(res.text(), "Contacts") {
		t.Errorf("result %q", res.text())
	}
	res, _ = callWith(t, ContactTools(&fakeContacts{err: contacts.Invalid("not an email address")}, testBook(t)), "contact_create",
		map[string]any{"givenName": "Ada"})
	if !res.IsError || res.text() != "not an email address" {
		t.Errorf("result %q", res.text())
	}
}
