package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/drive"
)

type fakeDrive struct {
	file  []byte
	since time.Time
	found drive.Found
	read  attach.Result
	err   error

	calls     []string
	path      string
	to        string
	data      []byte
	overwrite bool
	limit     int
	cursor    string
}

func (f *fakeDrive) List(_ context.Context, p string, limit int, cursor string) (drive.Page, error) {
	f.calls = append(f.calls, "list")
	f.path, f.limit, f.cursor = p, limit, cursor
	return drive.Page{Entries: []drive.Entry{{Name: "a.txt", Path: "Docs/a.txt", Size: 4, CloudOnly: true}, {Name: "Desktop", Path: "Desktop", Folder: true, Unavailable: "needs Full Disk Access to be granted"}}, Next: "100"}, f.err
}

func (f *fakeDrive) Search(_ context.Context, name, under string, limit int, cursor string) (drive.Found, error) {
	f.calls = append(f.calls, "search")
	f.path, f.limit, f.cursor = name, limit, cursor
	return f.found, f.err
}

func (f *fakeDrive) Read(_ context.Context, p string) (attach.Result, error) {
	f.calls = append(f.calls, "read")
	f.path = p
	return f.read, f.err
}

func (f *fakeDrive) FileSince(_ context.Context, p string) ([]byte, string, time.Time, error) {
	f.calls = append(f.calls, "file")
	f.path = p
	return f.file, path.Base(p), f.since, f.err
}

func (f *fakeDrive) Write(_ context.Context, p string, data []byte, overwrite bool) (drive.Written, error) {
	f.calls = append(f.calls, "write")
	f.path, f.data, f.overwrite = p, data, overwrite
	w := drive.Written{Path: p, Size: len(data), Replaced: overwrite}
	if overwrite {
		w.TrashedTo = ".Trash/" + p
	}
	return w, f.err
}

func (f *fakeDrive) WriteFrom(ctx context.Context, p string, r io.Reader, size int64, overwrite bool) (drive.Written, error) {
	data, err := io.ReadAll(r)
	if err != nil || int64(len(data)) != size {
		return drive.Written{}, fmt.Errorf("%d bytes of %d: %w", len(data), size, err)
	}
	return f.Write(ctx, p, data, overwrite)
}

func (f *fakeDrive) MakeFolder(_ context.Context, p string) (string, error) {
	f.calls = append(f.calls, "mkdir")
	return p, f.err
}

func (f *fakeDrive) Move(_ context.Context, from, to string) (drive.Written, error) {
	f.calls = append(f.calls, "move")
	f.path, f.to = from, to
	return drive.Written{Path: to}, f.err
}

func (f *fakeDrive) Delete(_ context.Context, p string) (drive.Deleted, error) {
	f.calls = append(f.calls, "delete")
	return drive.Deleted{Path: p, Folder: true, TrashedTo: ".Trash/" + p}, f.err
}

func driveHandler(t *testing.T, f *fakeDrive) (*fakeAudit, func(string, any) toolResult) {
	t.Helper()
	a := &fakeAudit{}
	h := newHandler(t, testDeps(a, DriveTools(f, nil)))
	return a, func(name string, args any) toolResult { return callTool(t, h, name, args) }
}

func lastAudit(a *fakeAudit) audit.Entry {
	got := a.all()
	return got[len(got)-1]
}

func TestDriveToolsCarryTheRightHints(t *testing.T) {
	checkTools(t, DriveTools(&fakeDrive{}, nil))
	got := annotationsByName(t, DriveTools(&fakeDrive{}, nil))
	for _, name := range []string{"drive_list", "drive_search", "drive_read"} {
		if !got[name].ReadOnlyHint {
			t.Errorf("%s is not read-only", name)
		}
	}
	for _, name := range []string{"drive_replace_file", "drive_move_to_trash"} {
		if d := got[name].DestructiveHint; d == nil || !*d {
			t.Errorf("%s is not marked destructive", name)
		}
	}
	for _, name := range []string{"drive_create_file", "drive_create_folder", "drive_move"} {
		if d := got[name].DestructiveHint; got[name].ReadOnlyHint || d == nil || *d {
			t.Errorf("%s hints %+v", name, got[name])
		}
	}
}

func TestDriveListPassesArgumentsAndShowsCloudOnlyAndUnavailable(t *testing.T) {
	f := &fakeDrive{}
	_, call := driveHandler(t, f)
	r := call("drive_list", paged[driveListIn](t, "drive_list", map[string]any{"path": "Docs", "limit": 10, "cursor": "5"}))
	if r.IsError || f.path != "Docs" || f.limit != 10 || f.cursor != "5" {
		t.Fatalf("result %+v, store got %q %d %q", r, f.path, f.limit, f.cursor)
	}
	for _, want := range []string{`"cloud_only":true`, `"next":"`, `"unavailable":"needs Full Disk Access to be granted"`} {
		if !strings.Contains(string(r.StructuredContent), want) {
			t.Errorf("result lacks %s: %s", want, r.StructuredContent)
		}
	}
}

func TestDriveSearchSaysWhatWasNotSearched(t *testing.T) {
	f := &fakeDrive{}
	_, call := driveHandler(t, f)
	if r := call("drive_search", map[string]any{"name": " "}); !r.IsError || len(f.calls) != 0 {
		t.Fatalf("blank name reached the store: %+v", r)
	}
	find := func(found drive.Found, cursor string) (out driveSearchOut) {
		f.found = found
		decode(t, call("drive_search", paged[driveSearchIn](t, "drive_search", map[string]any{"name": "report", "limit": 5, "cursor": cursor})), &out)
		if f.path != "report" || f.limit != 5 || f.cursor != cursor {
			t.Errorf("store got %q %d %q", f.path, f.limit, f.cursor)
		}
		return out
	}
	if out := find(drive.Found{}, ""); out.Note != "" {
		t.Errorf("finished: %q", out.Note)
	}
	if out := find(drive.Found{Next: "n", SearchedTo: "a/b"}, ""); out.Next == "" || out.SearchedTo != "a/b" || !strings.Contains(out.Note, "nothing was found yet") {
		t.Errorf("out of time: %+v", out)
	}
	if out := find(drive.Found{}, "c"); !strings.Contains(out.Note, "earlier pages") {
		t.Errorf("empty last page: %q", out.Note)
	}
	if out := find(drive.Found{InCloud: []string{"Old"}, Unreadable: []string{"Work"}}, ""); !slices.Equal(out.InCloud, []string{"Old"}) ||
		!strings.Contains(out.Note, "1 folders are not downloaded") || !strings.Contains(out.Note, "1 folders could not be opened") {
		t.Errorf("not on this Mac: %+v", out)
	}
	if out := find(drive.Found{Unreadable: make([]string, 30)}, ""); len(out.Unreadable) != maxNamed || !strings.Contains(out.Note, "30 folders could not be opened") {
		t.Errorf("unreadable: %+v", out)
	}
}

func TestDriveReadGivesTextAsTextAndImagesAsImages(t *testing.T) {
	f := &fakeDrive{read: attach.Result{Kind: attach.Text, Name: "a.txt", MIME: "text/plain", Size: 5, Text: "hello"}}
	_, call := driveHandler(t, f)
	r := call("drive_read", map[string]any{"path": "a.txt"})
	if r.IsError || !strings.Contains(r.text(), "hello") {
		t.Fatalf("text result %+v", r)
	}

	png := []byte{0x89, 'P', 'N', 'G'}
	f.read = attach.Result{Kind: attach.Image, Name: "p.png", MIME: "image/png", Size: 4, Bytes: png}
	r = call("drive_read", map[string]any{"path": "p.png"})
	var img bool
	for _, c := range r.Content {
		if c.Type == "image" && string(c.Data) == string(png) && c.MIMEType == "image/png" {
			img = true
		}
		if strings.Contains(string(c.Data), "PNG") && c.Type != "image" {
			t.Errorf("image bytes sent as %s", c.Type)
		}
	}
	if r.IsError || !img {
		t.Fatalf("image result %+v", r)
	}

	f.read = attach.Result{Kind: attach.Other, Name: "x.zip", MIME: "application/zip", Size: 99, Note: "a application/zip file can't be shown"}
	r = call("drive_read", map[string]any{"path": "x.zip"})
	if r.IsError || !strings.Contains(r.text(), "x.zip") || !strings.Contains(r.text(), "99") {
		t.Fatalf("other result %+v", r)
	}
}

func TestDriveReadOfAFileStillInTheCloudSaysSo(t *testing.T) {
	_, call := driveHandler(t, &fakeDrive{err: fmt.Errorf("%w: /Users/example/secret.txt", drive.ErrDownload)})
	r := call("drive_read", map[string]any{"path": "big.pdf"})
	if !r.IsError || !strings.Contains(r.text(), "still downloading") {
		t.Fatalf("result %+v", r)
	}
}

func TestDriveCreateFileTakesTextOrBase64ButNeverReplaces(t *testing.T) {
	f := &fakeDrive{}
	a, call := driveHandler(t, f)
	r := call("drive_create_file", map[string]any{"path": "n.txt", "text": "héllo"})
	if r.IsError || string(f.data) != "héllo" || f.overwrite {
		t.Fatalf("text: %+v, got %q overwrite %v", r, f.data, f.overwrite)
	}
	if e := lastAudit(a); e.Tool != "drive_create_file" || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "n.txt" || e.Deleted {
		t.Errorf("audit %+v", e)
	}

	r = call("drive_create_file", map[string]any{"path": "b.bin", "base64": base64.StdEncoding.EncodeToString([]byte{0, 1, 2})})
	if r.IsError || string(f.data) != "\x00\x01\x02" {
		t.Fatalf("base64: %+v, got %v", r, f.data)
	}

	r = call("drive_create_file", map[string]any{"path": "e.txt", "text": ""})
	if r.IsError || len(f.data) != 0 || f.path != "e.txt" {
		t.Fatalf("empty file: %+v", r)
	}
}

func TestDriveWriteRefusesBadContentBeforeTheStore(t *testing.T) {
	f := &fakeDrive{}
	_, call := driveHandler(t, f)
	cases := map[string]map[string]any{
		"neither":    {"path": "a"},
		"both":       {"path": "a", "text": "x", "base64": "eA=="},
		"bad base64": {"path": "a", "base64": "!!!"},
		"no path":    {"path": " ", "text": "x"},
	}
	for name, args := range cases {
		for _, tool := range []string{"drive_create_file", "drive_replace_file"} {
			if r := call(tool, args); !r.IsError {
				t.Errorf("%s %s: accepted", tool, name)
			}
		}
	}
	// Called directly: the same checks without pushing megabytes through HTTP.
	text := strings.Repeat("a", maxUploadBytes+1)
	if _, err := writeDriveFile(context.Background(), f, nil, driveWriteIn{Path: "a", Text: &text}, false); !errors.Is(err, errTooLarge) {
		t.Errorf("text too big: %v", err)
	}
	if _, err := decodeBase64(strings.Repeat("QUFB", base64.StdEncoding.EncodedLen(maxUploadBytes)/4+1)); !errors.Is(err, errTooLarge) {
		t.Errorf("base64 too big: %v", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("store was called: %v", f.calls)
	}
}

func TestDriveReplaceOverwritesAndIsAudited(t *testing.T) {
	f := &fakeDrive{}
	a, call := driveHandler(t, f)
	r := call("drive_replace_file", map[string]any{"path": "a.txt", "text": "new"})
	s := string(r.StructuredContent)
	if r.IsError || !f.overwrite || !strings.Contains(s, `"replaced":true`) || !strings.Contains(s, "the old version is in the Trash") || !strings.Contains(s, `"trashed_to":".Trash/a.txt"`) {
		t.Fatalf("result %+v overwrite %v", r, f.overwrite)
	}
	if e := lastAudit(a); e.Tool != "drive_replace_file" || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "a.txt" || !e.Deleted {
		t.Errorf("audit %+v", e)
	}
	for _, tool := range listTools(t, DriveTools(f, nil)) {
		if tool.Name == "drive_replace_file" && !strings.Contains(tool.Description, "Trash") {
			t.Errorf("description %q", tool.Description)
		}
	}
}

func TestAReplaceThatOnlyTrashedTheOldFileIsAuditedAsAnErrorThatDeleted(t *testing.T) {
	for _, tt := range []struct {
		err     error
		outcome string
		deleted bool
	}{
		{drive.ErrTaken, audit.OutcomeError, true},
		{drive.ErrNotPlaced, audit.OutcomeError, true},
		{drive.ErrNoTrash, audit.OutcomeRefused, false},
	} {
		a, call := driveHandler(t, &fakeDrive{err: fmt.Errorf("write: %w", tt.err)})
		r := call("drive_replace_file", map[string]any{"path": "a.txt", "text": "new"})
		if e := lastAudit(a); !r.IsError || e.Outcome != tt.outcome || e.Deleted != tt.deleted || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "a.txt" {
			t.Errorf("%v: audit %+v", tt.err, e)
		}
	}
}

func TestDriveMoveNamesBothPathsAndIsAudited(t *testing.T) {
	f := &fakeDrive{}
	a, call := driveHandler(t, f)
	r := call("drive_move", map[string]any{"from": "a.txt", "to": "b.txt"})
	if r.IsError {
		t.Fatalf("result %+v", r)
	}
	if f.path != "a.txt" || f.to != "b.txt" {
		t.Errorf("store got %q -> %q", f.path, f.to)
	}
	if e := lastAudit(a); len(e.ItemIDs) != 2 || e.ItemIDs[0] != "a.txt" || e.ItemIDs[1] != "b.txt" {
		t.Errorf("audit %+v", e)
	}
}

func TestDriveMoveToTrashGoesToTheTrashAndNamesWhatWasDeleted(t *testing.T) {
	a, call := driveHandler(t, &fakeDrive{})
	r := call("drive_move_to_trash", map[string]any{"path": "Old"})
	s := string(r.StructuredContent)
	if r.IsError || !strings.Contains(s, `"path":"Old"`) || !strings.Contains(s, "Trash") {
		t.Fatalf("result %+v", r)
	}
	if e := lastAudit(a); e.Tool != "drive_move_to_trash" || !e.Deleted || e.Permanent || len(e.ItemIDs) != 1 || e.ItemIDs[0] != "Old" {
		t.Errorf("audit %+v", e)
	}
	if r := call("drive_move_to_trash", map[string]any{"path": ""}); !r.IsError {
		t.Error("empty path accepted")
	}
}

func TestDriveErrorsAreShortAndPlain(t *testing.T) {
	_, call := driveHandler(t, &fakeDrive{err: drive.ErrBadPath})
	r := call("drive_create_folder", map[string]any{"path": "../x"})
	if !r.IsError || !strings.Contains(r.text(), "relative to iCloud Drive") {
		t.Fatalf("result %+v", r)
	}
}
