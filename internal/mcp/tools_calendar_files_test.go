package mcp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
)

// fakeFiles stands for iCloud Drive, the mail store and the staging folder at once.
type fakeFiles struct {
	data   []byte
	name   string
	err    error
	staged []string
}

func (f *fakeFiles) File(context.Context, string) ([]byte, string, error) {
	return f.data, f.name, f.err
}

func (f *fakeFiles) AttachmentBytes(_ context.Context, id int64, index int) ([]byte, string, error) {
	if id != 7 || index != 2 {
		return nil, "", mail.ErrNoAttachment
	}
	return f.data, f.name, f.err
}

func (f *fakeFiles) stage(name string, _ []byte) (string, func(), error) {
	f.staged = append(f.staged, name)
	return "/staged/" + name, func() { panic("a file was removed while Calendar may still read it") }, nil
}

func (f *fakeFiles) tools(s CalendarStore) Register {
	return CalendarTools(s, noPlaces, EventFiles{Drive: f, Mail: f, Stage: f.stage})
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
		"neither":        {fakeFiles{}, []map[string]any{{"index": 1}}, "either"},
		"both":           {fakeFiles{}, []map[string]any{{"path": "a", "message_id": 7}}, "either"},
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
