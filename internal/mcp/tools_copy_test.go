package mcp

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/messages"
	"github.com/rossetv/icloud-mcp/internal/upload"
	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	jpegApp  = "https://budget.example.com/drop#"
	plainApp = "https://archive.example.com/drop#"
	ownApp   = "https://mac.example.com/drop#"
)

type gotFile struct {
	header http.Header
	body   []byte
}

type copyRig struct {
	mail     *mailRig
	drive    *fakeDrive
	messages *fakeMessages
	h        http.Handler

	mu  sync.Mutex
	got []gotFile
}

func (r *copyRig) received() []gotFile {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.got)
}

// newCopyRig serves the three sources. Every listed address, and this app's own
// when listOwn is set, leads to a server that keeps what it is sent.
func newCopyRig(t *testing.T, store *waiting.Store, listOwn bool) *copyRig {
	t.Helper()
	r := &copyRig{mail: newMailRig(t), drive: &fakeDrive{}, messages: &fakeMessages{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.got = append(r.got, gotFile{req.Header, b})
		r.mu.Unlock()
		_, _ = io.WriteString(w, `{"id":7}`)
	}))
	t.Cleanup(srv.Close)
	listed := []string{jpegApp, plainApp}
	if listOwn {
		listed = append(listed, ownApp)
	}
	local := map[string]string{}
	for _, p := range listed {
		local[p] = srv.URL + "/drop"
	}
	jpeg := config.Config{UploadJPEG: map[string]config.JPEG{jpegApp: {MaxSide: 64}}}.JPEGFor
	c := NewCopies(upload.New(listed, local), jpeg, ownApp, store)
	r.h = newHandler(t, testDeps(r.mail.audit,
		MailTools(r.mail.store, r.mail.app, r.mail.markers, r.mail.stage, c),
		DriveTools(r.drive, c),
		MessageTools(r.messages, &fakeSender{}, r.mail.markers, (&fakeStage{}).stage, c)))
	return r
}

func heicPhoto(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("../native/heic/testdata/corners.heic")
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func sentSum(t *testing.T, r toolResult) string {
	t.Helper()
	var out copiedOut
	decode(t, r, &out)
	return out.SHA256
}

func TestALinkOfThisAppThatStoredNoFileIsTriedAgain(t *testing.T) {
	store := testWaiting(t)
	code, id, _, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	r := newCopyRig(t, store, true)
	args := map[string]any{"path": "a.pdf", "link": ownApp + code}
	r.drive.file = []byte{}
	text := callTool(t, r.h, driveCopyTool, args).text()
	if !strings.Contains(text, "same link still works") || strings.Contains(text, "new link") {
		t.Errorf("after a try that stored nothing: %q", text)
	}
	r.drive.file = []byte(pdf)
	res := callTool(t, r.h, driveCopyTool, args)
	if sum := sentSum(t, res); sum != fmt.Sprintf("%x", sha256.Sum256([]byte(pdf))) || standing(store, id) != waiting.Here {
		t.Errorf("the same link again: %q, %s", sum, res.text())
	}
}

func TestEveryCopyToolSaysWhatTheFileIsAndWhereItWas(t *testing.T) {
	when := time.Date(2025, 3, 3, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		tool, place, name, item string
		args                    map[string]any
	}{
		{uploadTool, "mail", "data.bin", "7", map[string]any{"id": 7, "index": 0}},
		{driveCopyTool, "drive", "warranty.pdf", "Docs/warranty.pdf", map[string]any{"path": "Docs/warranty.pdf"}},
		{messageCopyTool, "messages", "_.ssh_x.pdf", "9", map[string]any{"id": 9}},
	} {
		r := newCopyRig(t, nil, false)
		r.mail.store.raw = map[int64][]byte{7: rfc822(mailOriginal)}
		r.mail.store.message.Date = when
		r.drive.file, r.drive.since = []byte("hello"), when
		r.messages.file = messages.File{Name: "../.ssh/x.pdf", Data: []byte("hello"), Date: when}
		tc.args["link"] = plainApp + uploadToken
		res := callTool(t, r.h, tc.tool, tc.args)
		got := r.received()
		if res.IsError || len(got) != 1 {
			t.Fatalf("%s: %d sent: %s", tc.tool, len(got), res.text())
		}
		h := got[0].header
		if string(got[0].body) != "hello" || h.Get("X-Drop-Name") != tc.name || h.Get("X-Drop-Place") != tc.place || h.Get("X-Drop-Since") != "2025-03-03T12:00:00Z" {
			t.Errorf("%s: sent %q with %v", tc.tool, got[0].body, h)
		}
		if e := lastAudit(r.mail.audit); !slices.Equal(e.ItemIDs, []string{tc.item}) {
			t.Errorf("%s: audit %+v", tc.tool, e)
		}
		if sum := sentSum(t, res); sum != fmt.Sprintf("%x", sha256.Sum256(got[0].body)) {
			t.Errorf("%s: answers sha256 %q", tc.tool, sum)
		}
	}
}

func TestALinkOutsideTheListSendsNothing(t *testing.T) {
	r := newCopyRig(t, nil, false)
	r.drive.file = []byte("hello")
	r.messages.file = messages.File{Name: "a.pdf", Data: []byte("hello")}
	for tool, args := range map[string]map[string]any{
		driveCopyTool:   {"path": "a.pdf"},
		messageCopyTool: {"id": 9},
	} {
		args["link"] = "https://elsewhere.example.com/drop#" + uploadToken
		text := callTool(t, r.h, tool, args).text()
		if !strings.Contains(text, "nothing was sent") || strings.Contains(text, uploadToken) {
			t.Errorf("%s: %q", tool, text)
		}
	}
	if n := len(r.received()); n != 0 {
		t.Errorf("%d files went out", n)
	}
}

func TestAHEICPhotoBecomesAJPEGOnlyForAnAppThatWantsOne(t *testing.T) {
	photo := heicPhoto(t)
	r := newCopyRig(t, nil, false)
	r.drive.file = photo
	var sums []string
	for _, app := range []string{jpegApp, plainApp} {
		res := callTool(t, r.h, driveCopyTool, map[string]any{"path": "IMG_1.HEIC", "link": app + uploadToken})
		if res.IsError {
			t.Fatal(res.text())
		}
		sums = append(sums, sentSum(t, res))
	}
	got := r.received()
	// The sum is of the JPEG that went, not of the photo it was made from.
	if sums[0] != fmt.Sprintf("%x", sha256.Sum256(got[0].body)) {
		t.Errorf("answers sha256 %q", sums[0])
	}
	if name := got[0].header.Get("X-Drop-Name"); name != "IMG_1.jpg" || http.DetectContentType(got[0].body) != "image/jpeg" {
		t.Errorf("wants JPEG: got %s %q", http.DetectContentType(got[0].body), name)
	}
	if name := got[1].header.Get("X-Drop-Name"); name != "IMG_1.HEIC" || string(got[1].body) != string(photo) {
		t.Errorf("takes HEIC: got %d bytes called %q", len(got[1].body), name)
	}

	r.drive.file = photo[:100]
	text := callTool(t, r.h, driveCopyTool, map[string]any{"path": "IMG_1.HEIC", "link": jpegApp + uploadToken}).text()
	if !strings.Contains(text, "nothing was sent") || len(r.received()) != 2 {
		t.Errorf("a broken photo: %q", text)
	}
}

func TestAFileForThisAppWaitsHereAndNeverGoesOnTheNetwork(t *testing.T) {
	dir := t.TempDir()
	store, err := waiting.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	code, id, _, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	r := newCopyRig(t, store, true)
	photo, when := heicPhoto(t), time.Date(2025, 3, 3, 12, 0, 0, 0, time.UTC)
	r.messages.file = messages.File{Name: "IMG_1.HEIC", Data: photo, Date: when}

	res := callTool(t, r.h, messageCopyTool, map[string]any{"id": 9, "link": ownApp + code})
	var out copiedOut
	if err := json.Unmarshal(res.StructuredContent, &out); err != nil || res.IsError {
		t.Fatalf("%v: %s", err, res.text())
	}
	if out.FileID != id || !strings.Contains(out.Note, "nothing has been sent") || strings.Contains(string(res.StructuredContent), code) {
		t.Errorf("result %s", res.StructuredContent)
	}
	if n := len(r.received()); n != 0 {
		t.Errorf("%d files went out", n)
	}
	// The sweep of staged files leaves the waiting ones alone.
	if err := mailapp.ClearStale(dir); err != nil {
		t.Fatal(err)
	}
	files, err := store.Claim(id)
	if err != nil {
		t.Fatal(err)
	}
	if f := files[0]; f.From != (waiting.Source{App: "icloud", Place: "messages", Since: when}) || f.Name != "IMG_1.HEIC" || f.Size != int64(len(photo)) {
		t.Errorf("waiting %+v", f)
	}

	text := callTool(t, r.h, messageCopyTool, map[string]any{"id": 9, "link": ownApp + code}).text()
	if !strings.Contains(text, "create_handed_file_link") || strings.Contains(text, code) || len(r.received()) != 0 {
		t.Errorf("a used link: %q", text)
	}
}

func TestAStoreWithNoDropLinksTakesNoCopiesYetItsFilesCanBeUsed(t *testing.T) {
	store, d := testWaiting(t), &fakeDrive{}
	c := NewCopies(upload.New(nil, nil), config.Config{}.JPEGFor, "", store)
	if c.offered() {
		t.Error("copies are offered although there is no link for them")
	}
	id := hand(t, store, "a.pdf", pdf, longAgo)
	h := newHandler(t, testDeps(&fakeAudit{}, DriveTools(d, c)))
	if res := callTool(t, h, "drive_create_file", m{"path": "a.pdf", "file_id": id}); res.IsError || standing(store, id) != waiting.NotThere {
		t.Errorf("saving a waiting file: %q", res.text())
	}
}

func TestThisAppsOwnLinkIsRefusedWhenItTakesNoFiles(t *testing.T) {
	r := newCopyRig(t, nil, false)
	r.drive.file = []byte("hello")
	text := callTool(t, r.h, driveCopyTool, map[string]any{"path": "a.pdf", "link": ownApp + uploadToken}).text()
	if !strings.Contains(text, "nothing was sent") || !strings.Contains(text, "not accepted") || len(r.received()) != 0 {
		t.Errorf("got %q", text)
	}
}
