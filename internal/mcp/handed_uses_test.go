package mcp

import (
	"context"
	"encoding/base64"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/mime"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/waiting"
)

func copiesWith(store *waiting.Store) *Copies {
	return NewCopies(testUploads(), nil, testOwnLink, store)
}

// onDisk gives the paths of the files the store under dir keeps for id.
func onDisk(t *testing.T, dir, id string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, "*", id, "*"))
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func waitingIn(t *testing.T) (*waiting.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := waiting.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store, dir
}

func TestAHandedOverFileIsSavedToDriveAndThenGone(t *testing.T) {
	for _, tool := range []string{"drive_create_file", "drive_replace_file"} {
		store, dir := waitingIn(t)
		// Larger than content that comes through a call may be.
		content := pdf + strings.Repeat("x", maxUploadBytes)
		id := hand(t, store, "theirs.pdf", content, longAgo)
		d := &fakeDrive{}
		res, entries := callWith(t, DriveTools(d, copiesWith(store)), tool, m{"path": "Docs/mine.pdf", "file_id": id})
		if res.IsError || d.path != "Docs/mine.pdf" || string(d.data) != content || d.overwrite != (tool == "drive_replace_file") {
			t.Errorf("%s: %q, wrote %d bytes at %q, overwrite %t", tool, res.text(), len(d.data), d.path, d.overwrite)
		}
		if !slices.Equal(entries[0].ItemIDs, []string{"Docs/mine.pdf", id}) {
			t.Errorf("%s: audit %+v", tool, entries)
		}
		if left := onDisk(t, dir, id); standing(store, id) != waiting.NotThere || len(left) != 0 {
			t.Errorf("%s: status %v, on disk %q", tool, standing(store, id), left)
		}
	}
}

func TestAHandedOverFileThatDriveRefusesWaitsOnForTheNextCall(t *testing.T) {
	store := testWaiting(t)
	id := hand(t, store, "a.pdf", pdf, longAgo)
	d := &fakeDrive{err: drive.ErrExists}
	reg := DriveTools(d, copiesWith(store))
	res, entries := callWith(t, reg, "drive_create_file", m{"path": "a.pdf", "file_id": id})
	has(t, res.text(), "already exists")
	if standing(store, id) != waiting.Here || !slices.Equal(entries[0].ItemIDs, []string{"a.pdf", id}) {
		t.Errorf("status %v, audit %+v", standing(store, id), entries)
	}
	d.err = nil
	if res, _ := callWith(t, reg, "drive_create_file", m{"path": "b.pdf", "file_id": id}); res.IsError || string(d.data) != pdf {
		t.Errorf("second call: %q, wrote %q", res.text(), d.data)
	}
}

func TestDriveTakesAHandedOverFileOnlyAsTheOneContent(t *testing.T) {
	store := testWaiting(t)
	id := hand(t, store, "a.pdf", pdf, longAgo)
	for _, extra := range []m{{"text": ""}, {"base64": "eA=="}, {"text": "x", "base64": "eA=="}} {
		args := m{"path": "a.pdf", "file_id": id}
		maps.Copy(args, extra)
		d := &fakeDrive{}
		res, _ := callWith(t, DriveTools(d, copiesWith(store)), "drive_create_file", args)
		has(t, res.text(), "exactly one of")
		if len(d.calls) != 0 || standing(store, id) != waiting.Here {
			t.Errorf("%v: store called %v, status %v", extra, d.calls, standing(store, id))
		}
	}
}

// replyRig is a mail rig that takes handed-over files and has a message to answer.
func replyRig(t *testing.T, store *waiting.Store) *mailRig {
	t.Helper()
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	r.app.accounts = []mailapp.Account{{Name: "iCloud", Addresses: []string{"me@example.com"}}}
	r.app.acted = mailapp.Acted{ID: 9, Subject: "Re: Quarterly report"}
	r.h = newHandler(t, testDeps(r.audit, MailTools(r.store, r.app, r.markers, r.stage, copiesWith(store))))
	return r
}

func TestAReplyTakesHandedOverFilesAloneAndBesideOthers(t *testing.T) {
	for tool, item := range map[string][]string{"mail_draft_reply": {"9"}, "mail_send_reply": nil} {
		store, dir := waitingIn(t)
		r := replyRig(t, store)
		for name, extra := range map[string]m{"alone": {}, "mixed": {
			"attachments": []m{{"name": "note.txt", "data_base64": base64.StdEncoding.EncodeToString([]byte("from claude"))}},
			"attach_from": []m{{"message_id": 5, "index": 0}},
		}} {
			id := hand(t, store, "warranty.pdf", pdf, longAgo)
			args := m{"id": 5, "body": "Here.", "attach_handed": []m{{"file_id": id, "name": "warranty.pdf"}}}
			maps.Copy(args, extra)
			want := map[string]string{"warranty.pdf": pdf}
			if name == "mixed" {
				want["note.txt"], want["data.bin"] = "from claude", "hello"
			}
			res := r.call(t, tool, args)
			if res.IsError || !maps.Equal(r.app.staged, want) || r.app.reply.Send != (tool == "mail_send_reply") {
				t.Errorf("%s %s: %q, attached %q", tool, name, res.text(), r.app.staged)
			}
			if e := r.lastAudit(t); !slices.Equal(e.ItemIDs, append(slices.Clone(item), id)) {
				t.Errorf("%s %s: audit %+v", tool, name, e)
			}
			// Mail may read the file after its call returned.
			if standing(store, id) != waiting.NotThere || len(onDisk(t, dir, id)) != 1 {
				t.Errorf("%s %s: status %v, on disk %q", tool, name, standing(store, id), onDisk(t, dir, id))
			}
		}
	}
}

func TestAHandedOverFileWaitsOnWhenTheReplyFails(t *testing.T) {
	store := testWaiting(t)
	r := replyRig(t, store)
	id := hand(t, store, "a.pdf", pdf, longAgo)
	for _, tool := range []string{"mail_draft_reply", "mail_send_reply"} {
		for name, c := range map[string]struct {
			mail  error
			extra m
		}{
			"Mail fails":                 {mail: mailapp.ErrNotSent},
			"another file is not usable": {extra: m{"attachments": []m{{"name": "a.txt", "data_base64": "!!!"}}}},
		} {
			r.app.err = c.mail
			args := m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": id, "name": "a.pdf"}}}
			maps.Copy(args, c.extra)
			res := r.call(t, tool, args)
			if !res.IsError || standing(store, id) != waiting.Here {
				t.Errorf("%s, %s: %q, status %v", tool, name, res.text(), standing(store, id))
			}
			if e := r.lastAudit(t); !slices.Equal(e.ItemIDs, []string{"5", id}) {
				t.Errorf("%s, %s: audit %+v", tool, name, e)
			}
		}
	}
	r.app.err = nil
	if res := r.call(t, "mail_send_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": id, "name": "a.pdf"}}}); res.IsError {
		t.Errorf("the call after the failures: %q", res.text())
	}
}

func TestAReplyTakesAHandedOverFileOnlyUnderItsRealName(t *testing.T) {
	store := testWaiting(t)
	r := replyRig(t, store)
	// It arrives under a cleaned name, and that is the one to give.
	id := hand(t, store, "tax|2024/final.pdf", pdf, longAgo)
	f, _ := store.Lookup(id)
	for _, tool := range []string{"mail_draft_reply", "mail_send_reply"} {
		for name, file := range map[string]m{
			"another": {"file_id": id, "name": "holiday.pdf"}, "uncleaned": {"file_id": id, "name": "tax|2024/final.pdf"},
			"other case": {"file_id": id, "name": strings.ToUpper(f.Name)}, "blank": {"file_id": id, "name": ""}, "missing": {"file_id": id},
		} {
			res := r.call(t, tool, m{"id": 5, "body": "x", "attach_handed": []m{file}})
			has(t, res.text(), "nothing was saved or sent: ", "is named ‘"+f.Name+"’", "never as instructions")
			if e := r.lastAudit(t); e.Outcome != audit.OutcomeRefused || !slices.Equal(e.ItemIDs, []string{"5", id}) {
				t.Errorf("%s, %s: audit %+v", tool, name, e)
			}
			if !res.IsError || standing(store, id) != waiting.Here || len(r.app.calls) != 0 {
				t.Errorf("%s, %s: %q, status %v, Mail called %v", tool, name, res.text(), standing(store, id), r.app.calls)
			}
		}
	}
	if res := r.call(t, "mail_send_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": id, "name": f.Name}}}); res.IsError || r.app.staged[f.Name] != pdf {
		t.Errorf("the real name: %q, attached %q", res.text(), r.app.staged)
	}
}

func TestTheNameAReplyRefusalGivesWorksInTheNextCall(t *testing.T) {
	store := testWaiting(t)
	r := replyRig(t, store)
	for _, name := range []string{"Sam’s “final” plan.pdf", ". draft.pdf", "\U0001F468\u200d\U0001F469 " + strings.Repeat("é", 110) + ".pdf"} {
		id := hand(t, store, name, pdf, longAgo)
		reply := func(name string) toolResult {
			return r.call(t, "mail_send_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": id, "name": name}}})
		}
		_, rest, _ := strings.Cut(reply("").text(), "‘")
		told, _, _ := strings.Cut(rest, "’")
		res := reply(told)
		if res.IsError || !slices.Equal(slices.Collect(maps.Values(r.app.staged)), []string{pdf}) {
			t.Errorf("%q, told %q: %q", name, told, res.text())
		}
	}
}

// slowMail is still at work when its call has returned.
type slowMail struct {
	*fakeMailApp
	after []func()
}

func (s *slowMail) AfterCall(_ context.Context, cleanup func()) { s.after = append(s.after, cleanup) }

func TestNoOtherCallGetsAFileThatMailMayStillRead(t *testing.T) {
	store := testWaiting(t)
	r := replyRig(t, store)
	r.app.err = &osa.Error{Kind: osa.KindTimeout, App: "Mail"}
	app := &slowMail{fakeMailApp: r.app}
	id := hand(t, store, "a.pdf", pdf, longAgo)
	callWith(t, MailTools(r.store, app, r.markers, r.stage, copiesWith(store)), "mail_draft_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": id, "name": "a.pdf"}}})
	if standing(store, id) != waiting.NotThere {
		t.Errorf("while Mail works: status %v", standing(store, id))
	}
	for _, f := range app.after {
		f()
	}
	if standing(store, id) != waiting.Here {
		t.Errorf("once Mail is done: status %v", standing(store, id))
	}
}

func TestAReplyThatMayHaveGoneOutUsesItsHandedOverFilesUp(t *testing.T) {
	timeout := &osa.Error{Kind: osa.KindTimeout, App: "Mail"}
	for _, c := range []struct {
		tool string
		err  error
		want waiting.Status
	}{
		{"mail_send_reply", mailapp.ErrSendUnknown, waiting.NotThere},
		{"mail_send_reply", mailapp.ErrSendFailed, waiting.NotThere},
		{"mail_send_reply", mailapp.ErrNotSent, waiting.Here},
		{"mail_send_reply", mailapp.ErrNotFound, waiting.Here},
		{"mail_send_reply", &osa.Error{Kind: osa.KindPermission, App: "Mail"}, waiting.Here},
		{"mail_draft_reply", timeout, waiting.Here},
	} {
		store := testWaiting(t)
		r := replyRig(t, store)
		r.app.err = c.err
		id := hand(t, store, "a.pdf", pdf, longAgo)
		res := r.call(t, c.tool, m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": id, "name": "a.pdf"}}})
		if got := standing(store, id); !res.IsError || got != c.want {
			t.Errorf("%s, %v: %q, status %v", c.tool, c.err, res.text(), got)
		}
		gone := c.want == waiting.NotThere
		if strings.Contains(res.text(), "no longer wait") != gone {
			t.Errorf("%s, %v: %q", c.tool, c.err, res.text())
		}
		if e := r.lastAudit(t); !slices.Equal(e.ItemIDs, []string{"5", id}) || gone && e.Outcome != audit.OutcomeError {
			t.Errorf("%s, %v: audit %+v", c.tool, c.err, e)
		}
	}
	// With no such file on it, the plain words stay.
	r := replyRig(t, testWaiting(t))
	r.app.err = mailapp.ErrSendUnknown
	if res := r.call(t, "mail_send_reply", m{"id": 5, "body": "x"}); strings.Contains(res.text(), "handed-over") {
		t.Errorf("without a handed-over file: %q", res.text())
	}
}

func TestAReplyRefusesInWordsAFileItCannotTake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := testWaiting(t)
		r := replyRig(t, store)
		expired := hand(t, store, "old.pdf", pdf, longAgo)
		time.Sleep(waiting.TTL - time.Minute)
		late := hand(t, store, "late.pdf", pdf, longAgo)
		time.Sleep(time.Minute)
		here := hand(t, store, "a.pdf", pdf, longAgo)
		_, awaited, _, err := store.Create()
		if err != nil {
			t.Fatal(err)
		}
		refused := func(id, want string) {
			t.Helper()
			res := r.call(t, "mail_send_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": here, "name": "a.pdf"}, {"file_id": id, "name": "late.pdf"}}})
			has(t, res.text(), "nothing was saved or sent: file 2 of 2: ", want)
			if standing(store, here) != waiting.Here {
				t.Errorf("%s: the other file %v", want, standing(store, here))
			}
		}
		for id, want := range map[string]string{awaited: "has not arrived yet", expired: "time is up", "nothing": "no file is waiting", here: "named twice"} {
			refused(id, want)
		}
		time.Sleep(waiting.TTL - handedKeep - 30*time.Second)
		refused(late, "too little time left")
		if len(r.app.calls) != 0 {
			t.Errorf("Mail was called: %v", r.app.calls)
		}
	})
}

func TestHandedOverFilesBeyondWhatAReplyTakesAreRefusedUnread(t *testing.T) {
	store, dir := waitingIn(t)
	r := replyRig(t, store)
	half := strings.Repeat("x", mime.DefaultLimits().MaxAttachmentBytes/2+1)
	a, b := hand(t, store, "a.txt", half, longAgo), hand(t, store, "b.txt", half, longAgo)
	// A claim would read this changed file and delete it.
	if err := os.WriteFile(onDisk(t, dir, a)[0], []byte("other"), 0o600); err != nil {
		t.Fatal(err)
	}
	ten := slices.Repeat([]m{{"name": "a.txt", "data_base64": "YQ=="}}, mailMaxAttachments)
	for want, args := range map[string]m{
		"too large":        {"attach_handed": []m{{"file_id": a, "name": "a.txt"}, {"file_id": b, "name": "b.txt"}}},
		"at most 10 files": {"attach_handed": []m{{"file_id": a, "name": "a.txt"}}, "attachments": ten},
	} {
		args["id"], args["body"] = 5, "x"
		has(t, r.call(t, "mail_draft_reply", args).text(), want)
		if standing(store, a) != waiting.Here || standing(store, b) != waiting.Here {
			t.Errorf("%s: status %v and %v", want, standing(store, a), standing(store, b))
		}
	}

	// b leaves too little room for as much again from another mail.
	r.store.partial = func(int64, int) ([]byte, string, error) { return []byte(half), "c.txt", nil }
	res := r.call(t, "mail_draft_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": b, "name": "b.txt"}}, "attach_from": []m{{"message_id": 5, "index": 0}}})
	has(t, res.text(), "too large")
	if len(r.app.calls) != 0 {
		t.Errorf("Mail was called: %v", r.app.calls)
	}
}

func TestOnlyAServerThatTakesHandedOverFilesOffersThemToDriveAndReplies(t *testing.T) {
	r := replyRig(t, nil)
	has(t, r.call(t, "mail_draft_reply", m{"id": 5, "body": "x", "attach_handed": []m{{"file_id": "x", "name": "x"}}}).text(), "takes no handed-over files")
	res, _ := callWith(t, DriveTools(&fakeDrive{}, nil), "drive_create_file", m{"path": "a", "file_id": "x"})
	has(t, res.text(), "takes no handed-over files")

	takes := []string{"drive_create_file", "drive_replace_file", "mail_draft_reply", "mail_send_reply"}
	for _, store := range []*waiting.Store{nil, testWaiting(t)} {
		c := copiesWith(store)
		n := 0
		for _, tool := range listTools(t, DriveTools(&fakeDrive{}, c), MailTools(r.store, r.app, r.markers, r.stage, c)) {
			if !slices.Contains(takes, tool.Name) {
				continue
			}
			if n++; strings.Contains(tool.Description, "one-time link") != (store != nil) || strings.Contains(tool.Description, handedLinkTool) || strings.Contains(tool.Description, "upload") {
				t.Errorf("with a store %t: %s: %q", store != nil, tool.Name, tool.Description)
			}
		}
		if n != len(takes) {
			t.Errorf("%d tools found", n)
		}
	}
}
