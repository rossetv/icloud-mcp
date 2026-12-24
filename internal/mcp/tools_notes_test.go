package mcp

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/notes"
)

type fakeNotes struct {
	found   notes.Found
	content notes.Content
	err     error
	// copyLeft makes Update say the old version's copy stayed in the folder.
	copyLeft bool

	calls  []string
	text   string
	folder string
	cursor string
	limit  int
	title  *string
	body   *string
}

func (f *fakeNotes) Folders(context.Context) ([]notes.Folder, error) {
	f.calls = append(f.calls, "folders")
	return []notes.Folder{{ID: "f1", Name: "Notes", Account: "iCloud", Notes: 3}}, f.err
}

func (f *fakeNotes) Find(_ context.Context, text, folderID string, limit int, cursor string) (notes.Found, error) {
	f.calls = append(f.calls, "find")
	f.text, f.folder, f.limit, f.cursor = text, folderID, limit, cursor
	return f.found, f.err
}

func (f *fakeNotes) Read(_ context.Context, id string) (notes.Content, error) {
	f.calls = append(f.calls, "read")
	return f.content, f.err
}

func (f *fakeNotes) Create(_ context.Context, folderID, title, body string) (notes.Note, error) {
	f.calls = append(f.calls, "create")
	f.folder = folderID
	f.title, f.body = &title, &body
	return notes.Note{ID: "n-new", Name: title, Folder: "Notes"}, f.err
}

func (f *fakeNotes) Update(_ context.Context, id string, title, body *string) (notes.Updated, error) {
	f.calls = append(f.calls, "update")
	f.title, f.body = title, body
	return notes.Updated{Note: notes.Note{ID: id, Name: "Changed", Folder: "Notes"}, CopyName: "Previous version of Plan", CopyLeft: f.copyLeft}, f.err
}

func (f *fakeNotes) Delete(context.Context, string) (notes.Deleted, error) {
	f.calls = append(f.calls, "delete")
	return notes.Deleted{Name: "Old list", Folder: "Notes"}, f.err
}

// annotationsByName returns the hints of the tools the registers add.
func annotationsByName(t *testing.T, regs ...Register) map[string]*sdk.ToolAnnotations {
	t.Helper()
	out := map[string]*sdk.ToolAnnotations{}
	for _, tool := range listTools(t, regs...) {
		out[tool.Name] = tool.Annotations
	}
	return out
}

func noteHandler(t *testing.T, f *fakeNotes) (*fakeAudit, func(string, any) toolResult) {
	t.Helper()
	a := &fakeAudit{}
	h := newHandler(t, testDeps(a, NoteTools(f)))
	return a, func(name string, args any) toolResult { return callTool(t, h, name, args) }
}

func TestNoteToolsCarryTheRightHints(t *testing.T) {
	checkTools(t, NoteTools(&fakeNotes{}))
	got := annotationsByName(t, NoteTools(&fakeNotes{}))
	for _, name := range []string{"notes_list_folders", "notes_find", "notes_read"} {
		if !got[name].ReadOnlyHint {
			t.Errorf("%s is not read-only", name)
		}
	}
	for _, name := range []string{"notes_change", "notes_move_to_trash"} {
		if d := got[name].DestructiveHint; d == nil || !*d {
			t.Errorf("%s is not marked destructive", name)
		}
	}
	if d := got["notes_create"].DestructiveHint; got["notes_create"].ReadOnlyHint || d == nil || *d {
		t.Errorf("notes_create hints %+v", got["notes_create"])
	}
}

func TestNotesFindPassesArguments(t *testing.T) {
	f := &fakeNotes{found: notes.Found{Next: "n", Notes: []notes.Note{{ID: "n1", Name: "Plan"}}}}
	_, call := noteHandler(t, f)
	r := call("notes_find", paged[noteFindIn](t, "notes_find", map[string]any{"text": "plan", "folder_id": "f1", "limit": 5, "cursor": "c"}))
	if r.IsError {
		t.Fatalf("error: %s", r.text())
	}
	if f.text != "plan" || f.folder != "f1" || f.limit != 5 || f.cursor != "c" {
		t.Errorf("store got %q %q %d %q", f.text, f.folder, f.limit, f.cursor)
	}
	for _, want := range []string{`"next":"`, `"id":"n1"`} {
		if !strings.Contains(string(r.StructuredContent), want) {
			t.Errorf("result lacks %s: %s", want, r.StructuredContent)
		}
	}
}

func TestNotesFindSaysWhatWasNotSearched(t *testing.T) {
	some := []notes.Note{{ID: "n1"}}
	for _, c := range []struct {
		name, text, cursor string
		found              notes.Found
		want               []string
	}{
		{"finished", "x", "", notes.Found{}, nil},
		{"out of time", "x", "", notes.Found{Next: "n", SearchedTo: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}, []string{"not finished", "nothing was found yet", "2026-01-02", "pass next"}},
		{"more after a match", "x", "", notes.Found{Next: "n", Notes: some}, []string{"not finished", "pass next"}},
		{"empty last page", "x", "c", notes.Found{}, []string{"earlier pages"}},
		{"locked and unreadable", "x", "", notes.Found{Locked: 2, Skipped: 3}, []string{"2 locked notes", "text of 3 notes", "may still be in them"}},
		{"whole list", "", "", notes.Found{Notes: some, Total: 1}, nil},
		{"cut list", "", "", notes.Found{Notes: some, Total: 40}, []string{"the 1 most recently changed of 40 notes", "a higher limit"}},
		{"cut list at the most", "", "", notes.Found{Notes: make([]notes.Note, 100), Total: 400}, []string{"of 400 notes; for others give text or a folder_id"}},
	} {
		_, call := noteHandler(t, &fakeNotes{found: c.found})
		var out noteFindOut
		decode(t, call("notes_find", paged[noteFindIn](t, "notes_find", map[string]any{"text": c.text, "cursor": c.cursor})), &out)
		if len(c.want) == 0 && out.Note != "" {
			t.Errorf("%s: the note is %q", c.name, out.Note)
		}
		if len(c.found.Notes) == 100 && strings.Contains(out.Note, "limit") {
			t.Errorf("%s: the note %q asks for a limit it cannot have", c.name, out.Note)
		}
		for _, w := range c.want {
			if !strings.Contains(out.Note, w) {
				t.Errorf("%s: the note %q lacks %q", c.name, out.Note, w)
			}
		}
	}
}

func TestNotesReadRefusesLockedNoteInPlainWords(t *testing.T) {
	_, call := noteHandler(t, &fakeNotes{err: notes.ErrLocked})
	r := call("notes_read", map[string]any{"id": "n1"})
	if !r.IsError || !strings.Contains(r.text(), "locked") {
		t.Fatalf("result %+v", r)
	}
}

func TestNotesReadReturnsTextAndAttachmentNames(t *testing.T) {
	f := &fakeNotes{content: notes.Content{Note: notes.Note{ID: "n1", Name: "Plan"}, Text: "Plan\nstep one", Attachments: []string{"scan.pdf"}}}
	_, call := noteHandler(t, f)
	r := call("notes_read", map[string]any{"id": "n1"})
	s := string(r.StructuredContent)
	if r.IsError || !strings.Contains(s, "step one") || !strings.Contains(s, "scan.pdf") {
		t.Fatalf("result %+v", r)
	}
	if r = call("notes_read", map[string]any{"id": " "}); !r.IsError || len(f.calls) != 1 {
		t.Errorf("blank id reached the store: %v", f.calls)
	}
}

func TestNotesErrorsNameThePermissionToGrant(t *testing.T) {
	_, call := noteHandler(t, &fakeNotes{err: permErr{}})
	r := call("notes_list_folders", map[string]any{})
	if !r.IsError || !strings.Contains(r.text(), "Automation for Mail") {
		t.Fatalf("result %+v", r)
	}
}

func TestNotesCreateIsAuditedByIDAndNeedsAFolderAndTitle(t *testing.T) {
	f := &fakeNotes{}
	a, call := noteHandler(t, f)
	if r := call("notes_create", map[string]any{"title": "T"}); !r.IsError || len(f.calls) != 0 {
		t.Fatalf("no folder accepted: %+v", r)
	}
	if r := call("notes_create", map[string]any{"folder_id": "f1", "title": " "}); !r.IsError || len(f.calls) != 0 {
		t.Fatalf("blank title accepted: %+v", r)
	}
	r := call("notes_create", map[string]any{"folder_id": "f1", "title": "Groceries", "body": "milk"})
	if r.IsError || f.folder != "f1" || *f.title != "Groceries" || *f.body != "milk" {
		t.Fatalf("result %+v, store got %v %v", r, f.folder, f.body)
	}
	got := a.all()
	if e := got[len(got)-1]; e.Tool != "notes_create" || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "n-new" || e.Deleted {
		t.Errorf("audit %+v", e)
	}
	if strings.Contains(strings.ToLower(strings.Join(entryStrings(got), " ")), "milk") {
		t.Errorf("content in audit: %+v", got)
	}
}

func entryStrings(es []audit.Entry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Tool, e.Outcome)
		out = append(out, e.ItemIDs...)
	}
	return out
}

func TestNotesChangeKeepsWhatWasNotGivenAndIsAudited(t *testing.T) {
	f := &fakeNotes{}
	a, call := noteHandler(t, f)
	if r := call("notes_change", map[string]any{"id": "n1"}); !r.IsError || len(f.calls) != 0 {
		t.Fatalf("a change with nothing in it was accepted: %+v", r)
	}
	r := call("notes_change", map[string]any{"id": "n1", "body": "new text"})
	if r.IsError || f.title != nil || f.body == nil || *f.body != "new text" {
		t.Fatalf("result %+v, title %v body %v", r, f.title, f.body)
	}
	got := a.all()
	if e := got[len(got)-1]; e.Tool != "notes_change" || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "n1" {
		t.Errorf("audit %+v", e)
	}
}

func TestNotesChangeSaysWhereTheOldVersionIs(t *testing.T) {
	_, call := noteHandler(t, &fakeNotes{})
	r := call("notes_change", map[string]any{"id": "n1", "body": "new"})
	s := string(r.StructuredContent)
	if r.IsError || !strings.Contains(s, "in Recently Deleted") || !strings.Contains(s, "Previous version of Plan") {
		t.Fatalf("result %s", s)
	}
	_, call = noteHandler(t, &fakeNotes{copyLeft: true})
	r = call("notes_change", map[string]any{"id": "n1", "body": "new"})
	s = string(r.StructuredContent)
	if r.IsError || !strings.Contains(s, "could not be moved to Recently Deleted") || !strings.Contains(s, "same folder") || !strings.Contains(s, "Previous version of Plan") {
		t.Fatalf("result %s", s)
	}
	for _, tool := range listTools(t, NoteTools(&fakeNotes{})) {
		if tool.Name == "notes_change" && !strings.Contains(tool.Description, "Recently Deleted") {
			t.Errorf("description %q", tool.Description)
		}
	}
}

func TestNotesChangeRefusalFromTheStoreIsShownAndAudited(t *testing.T) {
	a, call := noteHandler(t, &fakeNotes{err: notes.ErrRich})
	r := call("notes_change", map[string]any{"id": "n1", "title": "x"})
	if !r.IsError || !strings.Contains(r.text(), "would lose") {
		t.Fatalf("result %+v", r)
	}
	if e := a.all()[0]; len(e.ItemIDs) != 1 || e.ItemIDs[0] != "n1" || e.Outcome == audit.OutcomeOK {
		t.Errorf("a failed change must still record its target: %+v", e)
	}
}

func TestAChangeThatMayHaveLeftACopyIsAnErrorThatSaysWhere(t *testing.T) {
	for err, outcome := range map[error]string{
		notes.ErrCopyMade: audit.OutcomeError, notes.ErrUnfinished: audit.OutcomeError,
		notes.ErrChanged: audit.OutcomeRefused, notes.ErrInTrash: audit.OutcomeRefused,
	} {
		// As the client gives it: with the cut-short call's own error, which has words of its own.
		a, call := noteHandler(t, &fakeNotes{err: fmt.Errorf("%w: %w", err, context.DeadlineExceeded)})
		r := call("notes_change", map[string]any{"id": "n1", "title": "x"})
		says := strings.Contains(r.text(), "Previous version of") && strings.Contains(r.text(), "in its folder or in Recently Deleted")
		if !r.IsError || says != (outcome == audit.OutcomeError) {
			t.Errorf("%v: said %q", err, r.text())
		}
		if e := a.all()[0]; e.Outcome != outcome || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "n1" {
			t.Errorf("%v: audit %+v", err, e)
		}
	}
}

func TestNotesMoveToTrashNamesWhatWentToRecentlyDeleted(t *testing.T) {
	a, call := noteHandler(t, &fakeNotes{})
	r := call("notes_move_to_trash", map[string]any{"id": "n9"})
	s := string(r.StructuredContent)
	if r.IsError || !strings.Contains(s, "Old list") || !strings.Contains(s, "Recently Deleted") || !strings.Contains(s, `"id":"n9"`) {
		t.Fatalf("result %+v", r)
	}
	if e := a.all()[0]; e.Tool != "notes_move_to_trash" || !e.Deleted || e.Permanent || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "n9" {
		t.Errorf("audit %+v", e)
	}
	for _, tool := range listTools(t, NoteTools(&fakeNotes{})) {
		if tool.Name == "notes_move_to_trash" && !strings.Contains(tool.Description, "Recently Deleted") {
			t.Errorf("description %q", tool.Description)
		}
	}
}

func TestNotesReadSaysWhenTheTextWasCut(t *testing.T) {
	f := &fakeNotes{content: notes.Content{Note: notes.Note{ID: "n1"}, Text: "start", Truncated: true}}
	_, call := noteHandler(t, f)
	s := string(call("notes_read", map[string]any{"id": "n1"}).StructuredContent)
	if !strings.Contains(s, `"truncated":true`) || !strings.Contains(s, "do not rewrite") {
		t.Fatalf("result %s", s)
	}
	f.content.Truncated = false
	if s = string(call("notes_read", map[string]any{"id": "n1"}).StructuredContent); strings.Contains(s, "truncated") {
		t.Errorf("an uncut note says it was cut: %s", s)
	}
}

func TestNotesTrashOfASharedNoteSaysToUseTheNotesApp(t *testing.T) {
	_, call := noteHandler(t, &fakeNotes{err: notes.ErrShared})
	r := call("notes_move_to_trash", map[string]any{"id": "n1"})
	if !r.IsError || !strings.Contains(r.text(), "shared") || !strings.Contains(r.text(), "Notes app") {
		t.Fatalf("result %+v", r)
	}
}
