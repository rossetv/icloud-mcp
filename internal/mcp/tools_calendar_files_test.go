package mcp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/waiting"
)

// fakeFiles stands for iCloud Drive, the mail store and the staging folder at once.
type fakeFiles struct {
	data   []byte
	name   string
	err    error
	staged []string
	copied []string // what the staged files hold
	handed *waiting.Store
	// what was deleted once it had done its work
	removed, copiesRemoved []string
}

func (f *fakeFiles) CopyTo(_ context.Context, _, dst string) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	return int64(len(f.data)), os.WriteFile(dst, f.data, 0o600)
}

func (f *fakeFiles) AttachmentBytes(_ context.Context, id int64, index int) ([]byte, string, error) {
	if id != 7 || index != 2 {
		return nil, "", mail.ErrNoAttachment
	}
	return f.data, f.name, f.err
}

func (f *fakeFiles) stage(name string, fill func(string) error) (string, func(), error) {
	dir, err := os.MkdirTemp("", "fake-stage-")
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	p := filepath.Join(dir, "file")
	if err := fill(p); err != nil {
		return "", nil, err
	}
	data, err := os.ReadFile(p)
	f.staged, f.copied = append(f.staged, name), append(f.copied, string(data))
	return "/staged/" + name, func() { f.removed = append(f.removed, name) }, err
}

func (f *fakeFiles) tools(s CalendarStore) Register {
	return CalendarTools(s, noPlaces, EventFiles{Drive: f, Mail: f, Handed: f.handed, Stage: f.stage,
		RemoveCopy: func(p string) { f.copiesRemoved = append(f.copiesRemoved, p) }})
}

func TestBothCopiesGoOnlyOnceTheFilesAreSurelyOnTheEvent(t *testing.T) {
	args := m{"id": "ev1", "files": []m{{"path": "Trip/map.pdf"}, {"message_id": 7, "index": 2}}}
	for name, c := range map[string]struct {
		err  error
		gone bool
	}{"attached": {nil, true}, "out of time": {context.DeadlineExceeded, false}, "an unclear end": {errors.New("boom"), false}} {
		f := &fakeFiles{data: []byte("x"), name: "ticket.pdf"}
		s := &fakeCalendar{err: c.err, returnedEv: eventkit.Event{ID: "ev1", Copies: []string{"/t/NSIRD_a/map.pdf", "/t/NSIRD_b/ticket.pdf"}}}
		callWith(t, f.tools(s), "calendar_add_attachments", args)
		var staged, copies []string
		if c.gone {
			staged, copies = []string{"map.pdf", "ticket.pdf"}, s.returnedEv.Copies
		}
		if !slices.Equal(f.removed, staged) || !slices.Equal(f.copiesRemoved, copies) {
			t.Errorf("%s: removed %q and %q", name, f.removed, f.copiesRemoved)
		}
	}
}

func TestFilesOfDriveAndMailReachTheEventUnderTheirNames(t *testing.T) {
	f := &fakeFiles{data: []byte("x"), name: "ticket (1).pdf"}
	s := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1", Also: "guests may be told"}}
	res, entries := callWith(t, f.tools(s), "calendar_add_attachments", map[string]any{"id": "ev1", "guests": 3, "unknownGuests": true,
		"files": []map[string]any{{"path": "Trip/ticket (1).pdf"}, {"message_id": 7, "index": 2}}})
	var out eventOut
	decode(t, res, &out)
	if want := []string{"/staged/ticket (1).pdf", "/staged/ticket (1).pdf"}; !slices.Equal(s.gotFiles, want) || s.gotGuests != (eventkit.Guests{Known: 3, Unsure: true}) || s.gotID != "ev1" {
		t.Errorf("attached %q to %q for %+v", s.gotFiles, s.gotID, s.gotGuests)
	}
	if !strings.Contains(out.Note, "guests may be told") {
		t.Errorf("note %q", out.Note)
	}
	if len(entries) != 1 || entries[0].Recipients != 3 || !slices.Equal(entries[0].ItemIDs, []string{"ev1"}) {
		t.Errorf("audit %+v", entries)
	}
}

func TestAFileNameKeepsAllThatICloudSyncs(t *testing.T) {
	for name, want := range map[string]string{"Билет №2.pdf": "Билет №2.pdf", `a/b\c:d*e?f"g<h>i|j.txt`: "a_b_c_d_e_f_g_h_i_j.txt"} {
		if got := syncedName(name); got != want {
			t.Errorf("%q became %q", name, got)
		}
	}
}

func TestNoFileIsAttachedWhenOneCannotBeRead(t *testing.T) {
	one := []map[string]any{{"path": "a.pdf"}}
	for name, c := range map[string]struct {
		files fakeFiles
		in    []map[string]any
		want  string
	}{
		"not downloaded": {fakeFiles{err: drive.ErrDownload}, one, "downloading"},
		"a link":         {fakeFiles{err: drive.ErrLinks}, one, "link"},
		"outside":        {fakeFiles{err: drive.ErrBadPath}, one, "path"},
		"no such part":   {fakeFiles{}, []map[string]any{{"message_id": 8}}, "no such attachment"},
		"neither":        {fakeFiles{}, []map[string]any{{"index": 1}}, "exactly one"},
		"both":           {fakeFiles{}, []map[string]any{{"path": "a", "message_id": 7}}, "exactly one"},
		"all three":      {fakeFiles{}, []map[string]any{{"path": "a", "message_id": 7, "file_id": "x"}}, "exactly one"},
		"too big in all": {fakeFiles{data: make([]byte, maxEventBytes/2+1), name: "a"}, slices.Repeat(one, 2), "20 MB"},
		"too many":       {fakeFiles{}, slices.Repeat(one, 11), "1 to 10"},
		"none":           {fakeFiles{}, []map[string]any{}, "1 to 10"},
	} {
		s := &fakeCalendar{}
		res, entries := callWith(t, c.files.tools(s), "calendar_add_attachments", map[string]any{"id": "ev1", "files": c.in})
		if !res.IsError || !strings.Contains(res.text(), c.want) || s.gotID != "" || entries[0].Outcome != audit.OutcomeRefused {
			t.Errorf("%s: %q, store reached %q, audited as %q", name, res.text(), s.gotID, entries[0].Outcome)
		}
	}
}

// A file must not come before the eyes of guests the owner was not told about.
func TestAnEventWithGuestsTakesNoFileUntilTheCallSaysHowMany(t *testing.T) {
	f := &fakeFiles{data: []byte("x"), name: "a.pdf"}
	for g, want := range map[eventkit.Guests][]string{{Known: 4}: {"4 guests", "guests 4", "Tell the owner"},
		{Known: 2, Unsure: true}: {"2 guests were found", "there may be more", "guests 2 and unknownGuests true"}, {Unsure: true}: {"0 guests were found", "guests 0 and unknownGuests true"},
		{}: {"no guests"}} {
		res, entries := callWith(t, f.tools(&fakeCalendar{err: g}), "calendar_add_attachments", map[string]any{"id": "ev1", "files": []map[string]any{{"path": "a.pdf"}}})
		for _, w := range want {
			if !res.IsError || !strings.Contains(res.text(), w) || entries[0].Outcome != audit.OutcomeRefused {
				t.Errorf("%+v: result %q, audit %+v", g, res.text(), entries)
			}
		}
	}
}

func standing(store *waiting.Store, id string) waiting.Status {
	_, status := store.Lookup(id)
	return status
}

func TestAHandedOverFileIsAttachedBesideOneFromDriveAndThenGone(t *testing.T) {
	dir := t.TempDir()
	store, err := waiting.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeFiles{data: []byte("x"), name: "map.pdf", handed: store}
	id := hand(t, store, "ticket|1.pdf", pdf, longAgo)
	s := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1"}}
	res, entries := callWith(t, f.tools(s), "calendar_add_attachments", m{"id": "ev1", "files": []m{{"file_id": id}, {"path": "map.pdf"}}})
	if !slices.Equal(entries[0].ItemIDs, []string{"ev1", id}) {
		t.Errorf("audit %+v", entries)
	}
	if res.IsError || !slices.Equal(s.gotFiles, []string{"/staged/ticket_1.pdf", "/staged/map.pdf"}) || !slices.Equal(f.copied, []string{pdf, "x"}) {
		t.Errorf("result %q, attached %q holding %q", res.text(), s.gotFiles, f.copied)
	}
	left, err := filepath.Glob(filepath.Join(dir, "*", id))
	if got := standing(store, id); got != waiting.NotThere || err != nil || len(left) != 0 {
		t.Errorf("status afterwards %v, on disk %q, %v", got, left, err)
	}
}

func TestAHandedOverFileWaitsOnWhenNothingWasAttached(t *testing.T) {
	f := &fakeFiles{data: []byte("x"), name: "map.pdf", handed: testWaiting(t)}
	id := hand(t, f.handed, "a.pdf", pdf, longAgo)
	s := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1"}}
	args := m{"id": "ev1", "files": []m{{"file_id": id}, {"path": "map.pdf"}}}
	for name, c := range map[string]struct{ drive, calendar error }{
		"the Drive file cannot be read": {drive: drive.ErrDownload},
		"the event has guests":          {calendar: eventkit.Guests{Known: 4}},
		"Calendar fails":                {calendar: errors.New("boom")},
	} {
		f.err, s.err = c.drive, c.calendar
		res, entries := callWith(t, f.tools(s), "calendar_add_attachments", args)
		if got := standing(f.handed, id); !res.IsError || got != waiting.Here {
			t.Errorf("%s: result %q, status %v", name, res.text(), got)
		}
		if !slices.Equal(entries[0].ItemIDs, []string{"ev1", id}) {
			t.Errorf("%s: audit %+v", name, entries)
		}
	}
	f.err, s.err = nil, nil
	args["guests"] = 4
	if res, _ := callWith(t, f.tools(s), "calendar_add_attachments", args); res.IsError || standing(f.handed, id) != waiting.NotThere {
		t.Errorf("the call after the refusals: %q", res.text())
	}
}

func TestAHandedOverFileThatCannotBeTakenIsRefusedInWords(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := &fakeFiles{handed: testWaiting(t)}
		expired := hand(t, f.handed, "old.pdf", pdf, longAgo)
		time.Sleep(waiting.TTL)
		here := hand(t, f.handed, "a.pdf", pdf, longAgo)
		_, awaited, _, err := f.handed.Create()
		if err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{awaited: "has not arrived yet", expired: "time is up", "nothing": "sent, attached or saved", here: "named twice"} {
			s := &fakeCalendar{}
			res, _ := callWith(t, f.tools(s), "calendar_add_attachments", m{"id": "ev1", "files": []m{{"file_id": here}, {"file_id": id}}})
			has(t, res.text(), "nothing was attached: file 2: ", want)
			if s.gotID != "" || standing(f.handed, here) != waiting.Here {
				t.Errorf("%s: store reached %q, the other file %v", want, s.gotID, standing(f.handed, here))
			}
		}
	})
}

func TestHandedOverFilesTooLargeForAnEventAreRefusedUnread(t *testing.T) {
	dir := t.TempDir()
	store, err := waiting.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	half := strings.Repeat("x", maxEventBytes/2+1)
	f := &fakeFiles{data: []byte(half), name: "map.pdf", handed: store}
	a, b := hand(t, store, "a.txt", half, longAgo), hand(t, store, "b.txt", half, longAgo)
	refused := func(files ...m) {
		t.Helper()
		res, _ := callWith(t, f.tools(&fakeCalendar{}), "calendar_add_attachments", m{"id": "ev1", "files": files})
		has(t, res.text(), "20 MB")
		if standing(store, a) != waiting.Here || standing(store, b) != waiting.Here {
			t.Errorf("status %v and %v", standing(store, a), standing(store, b))
		}
	}
	refused(m{"file_id": a}, m{"path": "map.pdf"})

	// A claim would read this changed file and delete it.
	found, err := filepath.Glob(filepath.Join(dir, "*", a, "a.txt"))
	if err != nil || len(found) != 1 {
		t.Fatalf("found %q, %v", found, err)
	}
	if err := os.WriteFile(found[0], []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	refused(m{"file_id": a}, m{"file_id": b})
}

func TestAServerThatTakesNoHandedOverFilesSaysSo(t *testing.T) {
	f := &fakeFiles{}
	res, _ := callWith(t, f.tools(&fakeCalendar{}), "calendar_add_attachments", m{"id": "ev1", "files": []m{{"file_id": "x"}}})
	has(t, res.text(), "nothing was attached: file 1: ", "takes no handed-over files")
	for _, store := range []*waiting.Store{nil, testWaiting(t)} {
		f.handed = store
		for _, tool := range listTools(t, f.tools(&fakeCalendar{})) {
			if tool.Name == "calendar_add_attachments" && strings.Contains(tool.Description, "one-time link") != (store != nil) {
				t.Errorf("with a store %t: %q", store != nil, tool.Description)
			}
			// Either door may be the only one.
			if strings.Contains(tool.Description, "upload") || strings.Contains(tool.Description, handedLinkTool) {
				t.Errorf("names a door that may not be there: %q", tool.Description)
			}
		}
	}
}

func TestAnAttachmentIsRemovedByItsID(t *testing.T) {
	s := &fakeCalendar{returnedEv: eventkit.Event{ID: "ev1"}}
	res, entries := callWith(t, CalendarTools(s, noPlaces, EventFiles{}), "calendar_remove_attachment", map[string]any{"id": "ev1", "attachmentId": "at1", "span": "all"})
	if res.IsError || !slices.Equal(s.gotFiles, []string{"at1"}) || s.gotSpan != eventkit.FutureEvents || entries[0].Span != "all" {
		t.Errorf("result %q, removed %q, audit %+v", res.text(), s.gotFiles, entries)
	}
	s.err = errors.New("boom")
	if _, entries = callWith(t, CalendarTools(s, noPlaces, EventFiles{}), "calendar_remove_attachment", map[string]any{"id": "ev1", "attachmentId": "at1"}); !slices.Equal(entries[0].ItemIDs, []string{"ev1"}) {
		t.Errorf("a failed call is audited as %+v", entries)
	}
}
