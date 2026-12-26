package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/mail"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/marker"
	"github.com/rossetv/icloud-mcp/internal/mime"
)

type fakeMailStore struct {
	boxes   []mail.Mailbox
	page    mail.Page
	query   mail.Query
	message mail.Message
	raw     map[int64][]byte
	opened  attach.Result
	partial func(id int64, index int) ([]byte, string, error)
	err     error
	noFile  bool // Inspect finds no file of the message
	inPart  bool // and here, only part of it

	partialIDs  []int64
	noFileIDs   []int64
	originalErr map[int64]error
	rawFails    int // Raw fails this many times before it answers
	rawReads    int

	lookupErr  error // Lookup answers this alone, as the database does for a message it does not have
	newest     int64 // the highest message id the database holds
	recipients int   // To and Cc rows of any message
	fullParses int
	newItems   []mail.Summary // NewSince serves these, oldest first
	newLimit   int
}

func (f *fakeMailStore) Mailboxes(context.Context) ([]mail.Mailbox, error) { return f.boxes, f.err }

func (f *fakeMailStore) Search(_ context.Context, q mail.Query) (mail.Page, error) {
	f.query = q
	return f.page, f.err
}

func (f *fakeMailStore) Message(context.Context, int64) (mail.Message, error) {
	f.fullParses++
	return f.message, f.err
}

// Inspect reads the stored raw bytes with the real reader.
func (f *fakeMailStore) Inspect(_ context.Context, id int64) (mail.Inspection, error) {
	if f.noFile {
		return mail.Inspection{Mailbox: "Junk"}, f.err
	}
	raw, ok := f.raw[id]
	if !ok {
		return mail.Inspection{}, mail.ErrNotFound
	}
	return mail.Inspection{Mailbox: "Junk", Stored: true, Complete: !f.inPart, Inspection: mime.Inspect(raw)}, f.err
}

func (f *fakeMailStore) Lookup(context.Context, int64) (mail.Summary, error) {
	if f.lookupErr != nil {
		return mail.Summary{}, f.lookupErr
	}
	s := f.message.Summary
	s.To = append(slices.Clone(s.To), f.message.Cc...)
	return s, f.err
}

func (f *fakeMailStore) RecipientCount(context.Context, int64) (int, error) {
	return f.recipients, f.err
}

func (f *fakeMailStore) NewestID(context.Context) (int64, error) { return f.newest, f.err }

func (f *fakeMailStore) Thread(context.Context, int64) ([]mail.Summary, error) {
	return f.page.Items, f.err
}

func (f *fakeMailStore) Original(ctx context.Context, id int64) ([]byte, error) {
	if err := f.originalErr[id]; err != nil {
		return nil, err
	}
	switch {
	case slices.Contains(f.partialIDs, id):
		return nil, mail.ErrPartial
	case slices.Contains(f.noFileIDs, id):
		return nil, mail.ErrNotDownloaded
	}
	raw, ok := f.raw[id]
	if !ok {
		return nil, mail.ErrNotFound
	}
	return raw, f.err
}

func (f *fakeMailStore) Raw(_ context.Context, id int64) ([]byte, error) {
	f.rawReads++
	if f.rawReads <= f.rawFails {
		return nil, mail.ErrNotFound
	}
	if f.err != nil {
		return nil, f.err
	}
	raw, ok := f.raw[id]
	if !ok {
		return nil, mail.ErrNotFound
	}
	return raw, nil
}

func (f *fakeMailStore) Attachment(context.Context, int64, int) (attach.Result, error) {
	return f.opened, f.err
}

func (f *fakeMailStore) AttachmentBytes(ctx context.Context, id int64, index int) ([]byte, string, error) {
	if f.partial != nil {
		return f.partial(id, index)
	}
	raw, err := f.Raw(ctx, id)
	if err != nil {
		return nil, "", err
	}
	msg, err := mime.Parse(bytes.NewReader(raw), mime.Limits{})
	if err != nil {
		return nil, "", err
	}
	if index < 0 || index >= len(msg.Parts) {
		return nil, "", mail.ErrNoAttachment
	}
	data, _, err := mime.Attachment(raw, msg.Parts[index].Index, mime.Limits{})
	if errors.Is(err, mime.ErrMissing) {
		return nil, "", mail.ErrNotDownloaded
	}
	return data, msg.Parts[index].Filename, err
}

// NewSince keeps the contract of the real store: the marker moves only past what it returns.
func (f *fakeMailStore) NewSince(_ context.Context, markers *marker.Store, limit int) (mail.Page, error) {
	f.newLimit = limit
	pos, _, err := markers.Get("mail")
	if err != nil {
		return mail.Page{}, err
	}
	var page mail.Page
	for _, s := range f.newItems {
		if s.ID <= pos.ID {
			continue
		}
		if len(page.Items) == limit {
			page.More = true
			break
		}
		page.Items = append(page.Items, s)
	}
	if n := len(page.Items); n > 0 {
		last := page.Items[n-1]
		err = markers.Set("mail", marker.Position{Time: last.Date, ID: last.ID})
	}
	return page, err
}

type fakeMailApp struct {
	mu       sync.Mutex
	acted    mailapp.Acted
	err      error
	accounts []mailapp.Account
	asked    int // times Accounts was called
	sentOwn  []string
	mails    int // as SendDraft was told

	calls    []string
	ref      mailapp.Ref
	draft    mailapp.Draft
	reply    mailapp.ReplyOpts
	forward  mailapp.ForwardOpts
	target   string
	flag     bool
	staged   map[string]string // file name to content, read while the call ran
	cleanups int
}

func (f *fakeMailApp) record(call string, ref mailapp.Ref) (mailapp.Acted, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	f.ref = ref
	return f.acted, f.err
}

func (f *fakeMailApp) read(paths []string) {
	f.staged = map[string]string{}
	for _, p := range paths {
		b, _ := os.ReadFile(p)
		f.staged[filepath.Base(p)] = string(b)
	}
}

func (f *fakeMailApp) Accounts(context.Context) ([]mailapp.Account, error) {
	f.asked++
	return f.accounts, nil
}

func (f *fakeMailApp) Compose(_ context.Context, d mailapp.Draft) (mailapp.Acted, error) {
	f.draft = d
	f.read(d.Attachments)
	return f.record("compose", mailapp.Ref{})
}

func (f *fakeMailApp) Reply(_ context.Context, r mailapp.Ref, o mailapp.ReplyOpts) (mailapp.Acted, error) {
	f.reply = o
	f.read(o.Attachments)
	return f.record("reply", r)
}

func (f *fakeMailApp) Forward(_ context.Context, r mailapp.Ref, o mailapp.ForwardOpts) (mailapp.Acted, error) {
	f.forward = o
	f.read(o.Attachments)
	return f.record("forward", r)
}

func (f *fakeMailApp) SendDraft(_ context.Context, r mailapp.Ref, own []string, mails int) (mailapp.Acted, error) {
	f.sentOwn, f.mails = own, mails
	return f.record("senddraft", r)
}

func (f *fakeMailApp) SetRead(_ context.Context, r mailapp.Ref, read bool) (mailapp.Acted, error) {
	f.flag = read
	return f.record("setread", r)
}

func (f *fakeMailApp) SetFlagged(_ context.Context, r mailapp.Ref, flagged bool) (mailapp.Acted, error) {
	f.flag = flagged
	return f.record("setflagged", r)
}

func (f *fakeMailApp) Move(_ context.Context, r mailapp.Ref, mailbox string) (mailapp.Acted, error) {
	f.target = mailbox
	return f.record("move", r)
}

func (f *fakeMailApp) Archive(_ context.Context, r mailapp.Ref) (mailapp.Acted, error) {
	return f.record("archive", r)
}

func (f *fakeMailApp) Delete(_ context.Context, r mailapp.Ref) (mailapp.Acted, error) {
	return f.record("delete", r)
}

func (f *fakeMailApp) Sync(context.Context) (int, error) {
	f.calls = append(f.calls, "sync")
	return len(f.accounts), f.err
}

// AfterCall runs the cleanup at once, as the real one does when the call ended in time.
func (f *fakeMailApp) AfterCall(_ context.Context, cleanup func()) {
	f.cleanups++
	cleanup()
}

type mailRig struct {
	store   *fakeMailStore
	app     *fakeMailApp
	audit   *fakeAudit
	markers *marker.Store
	stage   string
	h       http.Handler
}

func newMailRig(t *testing.T) *mailRig {
	t.Helper()
	markers, err := marker.Open(filepath.Join(t.TempDir(), "markers"))
	if err != nil {
		t.Fatal(err)
	}
	r := &mailRig{store: &fakeMailStore{}, app: &fakeMailApp{}, audit: &fakeAudit{}, markers: markers, stage: t.TempDir()}
	m := newMailTools(r.store, r.app, markers, r.stage, testCopies())
	m.pause = 0
	r.h = newHandler(t, testDeps(r.audit, m.register))
	return r
}

func (r *mailRig) call(t *testing.T, name string, args any) toolResult {
	t.Helper()
	return callTool(t, r.h, name, args)
}

func (r *mailRig) lastAudit(t *testing.T) audit.Entry {
	t.Helper()
	all := r.audit.all()
	if len(all) == 0 {
		t.Fatal("nothing was audited")
	}
	return all[len(all)-1]
}

func rfc822(s string) []byte {
	return []byte(strings.ReplaceAll(strings.TrimLeft(s, "\n"), "\n", "\r\n"))
}

const mailOriginal = `
From: Alex Sender <alex@example.org>
To: Me <me@example.com>, Sam <sam@example.net>
Cc: Pat <pat@example.net>
Date: Mon, 02 Jan 2026 10:00:00 +0000
Subject: Quarterly report
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="b"

--b
Content-Type: text/plain; charset=utf-8

Please review the figures.
--b
Content-Type: application/octet-stream; name="data.bin"
Content-Disposition: attachment; filename="data.bin"
Content-Transfer-Encoding: base64

aGVsbG8=
--b--
`

func TestMailToolsCarryTheRightHints(t *testing.T) {
	r := MailTools(&fakeMailStore{}, &fakeMailApp{}, nil, t.TempDir(), testCopies())
	checkTools(t, r)
	type hints struct{ readOnly, destructive bool }
	want := map[string]hints{
		"mail_list_mailboxes": {true, false}, "mail_search": {true, false}, "mail_read": {true, false},
		"mail_thread": {true, false}, "mail_open_attachment": {true, false}, "mail_inspect": {true, false}, "mail_sync": {true, false},
		"mail_new_since": {true, false}, "mail_draft_new": {false, false}, "mail_draft_reply": {false, false},
		"mail_draft_forward": {false, false}, "mail_mark_read": {false, false}, "mail_flag": {false, false},
		"mail_move": {false, false}, "mail_archive": {false, false}, "mail_copy_attachment_to_app": {false, false},
		"mail_send_new": {false, true}, "mail_send_reply": {false, true}, "mail_send_forward": {false, true},
		"mail_send_draft": {false, true}, "mail_move_to_trash": {false, true},
	}
	got := map[string]hints{}
	for _, tool := range listTools(t, r) {
		a := tool.Annotations
		got[tool.Name] = hints{a.ReadOnlyHint, a.DestructiveHint != nil && *a.DestructiveHint}
		if (strings.HasPrefix(tool.Name, "mail_send_") || tool.Name == "mail_copy_attachment_to_app") && !*a.OpenWorldHint {
			t.Errorf("%s: sending is not marked open-world", tool.Name)
		}
		if tool.Name == "mail_move_to_trash" && !strings.Contains(tool.Description, "Trash") {
			t.Errorf("%s: description does not say what is removed: %q", tool.Name, tool.Description)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%d tools, want %d", len(got), len(want))
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s: got %+v, want %+v", name, got[name], w)
		}
	}
}

func TestMailSearchMapsItsArguments(t *testing.T) {
	r := newMailRig(t)
	r.store.boxes = []mail.Mailbox{
		{ID: 1, Account: "a1", Name: "INBOX", Role: mail.RoleInbox},
		{ID: 2, Account: "a2", Name: "INBOX", Role: mail.RoleInbox},
		{ID: 3, Account: "a1", Name: "Other", Role: mail.RoleOther},
		{ID: 4, Account: "a1", Name: "Work/Projects", Role: mail.RoleOther},
	}
	r.store.page = mail.Page{NextCursor: "next", Partial: true, Items: []mail.Summary{{ID: 9, Subject: "Hi", From: "x@example.org", Date: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Unread: true}}}
	res := r.call(t, "mail_search", paged[mailSearchIn](t, "mail_search", map[string]any{
		"mailbox": "inbox", "from": "alex", "to": "me", "subject": "report", "text": "figures",
		"since": "2026-01-01", "before": "2026-02-01T00:00:00Z", "unread": true, "flagged": false, "limit": 5, "cursor": "c",
	}))
	if res.IsError {
		t.Fatal(res.text())
	}
	q := r.store.query
	if !slices.Equal(q.MailboxIDs, []int64{1, 2}) || q.From != "alex" || q.To != "me" || q.Subject != "report" || q.Text != "figures" ||
		q.Limit != 5 || q.Cursor != "c" || !q.Since.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) ||
		!q.Before.Equal(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("query %+v", q)
	}
	if q.Unread == nil || !*q.Unread || q.Flagged == nil || *q.Flagged {
		t.Errorf("flags %v %v", q.Unread, q.Flagged)
	}
	var out struct {
		Messages   []struct{ ID int64 } `json:"messages"`
		NextCursor string               `json:"next_cursor"`
		Note       string               `json:"note"`
	}
	if err := json.Unmarshal(res.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Messages) != 1 || out.Messages[0].ID != 9 || out.NextCursor == "" || out.Note == "" {
		t.Errorf("result %s", res.StructuredContent)
	}

	// A mailbox by exact name, and the role "other" never stands for every unlisted mailbox.
	r.call(t, "mail_search", map[string]any{"mailbox": "work/projects"})
	if !slices.Equal(r.store.query.MailboxIDs, []int64{4}) {
		t.Errorf("by name: %v", r.store.query.MailboxIDs)
	}
	r.call(t, "mail_search", map[string]any{"mailbox": "other"})
	if !slices.Equal(r.store.query.MailboxIDs, []int64{3}) {
		t.Errorf("other: %v", r.store.query.MailboxIDs)
	}
	if res := r.call(t, "mail_search", map[string]any{"mailbox": "other", "account": "a2"}); !res.IsError {
		t.Error("a mailbox that does not exist was accepted")
	}
}

func TestMailSearchSaysAnUnfinishedSearchIsNotNoResults(t *testing.T) {
	noteAt := func(cursor string, p mail.Page) string {
		r := newMailRig(t)
		r.store.page = p
		var out struct{ Note string }
		if err := json.Unmarshal(r.call(t, "mail_search", paged[mailSearchIn](t, "mail_search", map[string]any{"text": "figures", "cursor": cursor})).StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		return out.Note
	}
	note := func(p mail.Page) string { return noteAt("", p) }
	empty := note(mail.Page{NextCursor: "next", Partial: true, SearchedTo: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)})
	for _, want := range []string{"not finished", "2026-01-02", "next_cursor"} {
		if !strings.Contains(empty, want) {
			t.Errorf("the note %q lacks %q", empty, want)
		}
	}
	if some := note(mail.Page{NextCursor: "next", Partial: true, Items: []mail.Summary{{ID: 9}}}); !strings.Contains(some, "next_cursor") || strings.Contains(some, "nothing") {
		t.Errorf("a page with a match says %q", some)
	}
	if done := note(mail.Page{Items: []mail.Summary{{ID: 9}}}); done != "" {
		t.Errorf("a finished search with a match says %q", done)
	}
	if none := note(mail.Page{}); !strings.Contains(none, "Mail on the server has fetched") {
		t.Errorf("a search that found nothing says %q", none)
	}
	for name, p := range map[string]mail.Page{
		"finished":        {Unsearched: 3},
		"with a match":    {Unsearched: 3, Items: []mail.Summary{{ID: 9}}},
		"out of time":     {Unsearched: 3, NextCursor: "next", Partial: true},
		"older mail left": {Unsearched: 3, NextCursor: "next", Partial: true, Items: []mail.Summary{{ID: 9}}},
	} {
		got := note(p)
		if !strings.Contains(got, "the text of 3 messages in this part of the search could not be searched in full") || strings.Contains(got, "next_cursor") != p.Partial {
			t.Errorf("%s: the note is %q", name, got)
		}
	}
	const last = "nothing more was found after the earlier pages"
	if got := noteAt("c", mail.Page{}); got != last {
		t.Errorf("an empty last page says %q", got)
	}
	if got := noteAt("c", mail.Page{Unsearched: 3}); !strings.HasPrefix(got, last) || !strings.Contains(got, "3 messages") {
		t.Errorf("an empty last page with unread mail says %q", got)
	}
	for name, p := range map[string]mail.Page{
		"last page with a match": {Items: []mail.Summary{{ID: 9}}},
		"out of time":            {NextCursor: "next", Partial: true},
	} {
		if got := noteAt("c", p); strings.Contains(got, last) {
			t.Errorf("%s: the note is %q", name, got)
		}
	}
}

func TestMailSearchRefusesABadDate(t *testing.T) {
	r := newMailRig(t)
	res := r.call(t, "mail_search", map[string]any{"since": "last week"})
	if !res.IsError || !strings.Contains(res.text(), "since") {
		t.Errorf("got %q", res.text())
	}
}

func TestMailReadListsAttachmentsByNameTypeAndSize(t *testing.T) {
	r := newMailRig(t)
	r.store.message = mail.Message{
		Summary:     mail.Summary{ID: 5, Subject: "Hi"},
		Text:        "body text",
		Attachments: []mail.AttachmentInfo{{Index: 0, Name: "a.pdf", Type: "application/pdf", Size: 12, Available: true}},
	}
	res := r.call(t, "mail_read", map[string]any{"id": 5})
	if res.IsError {
		t.Fatal(res.text())
	}
	s := string(res.StructuredContent)
	for _, want := range []string{`"id":5`, `"text":"body text"`, `"name":"a.pdf"`, `"type":"application/pdf"`, `"size":12`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	r.store.err = mail.ErrNotFound
	if res := r.call(t, "mail_read", map[string]any{"id": 5}); !res.IsError || !strings.Contains(res.text(), "not found") {
		t.Errorf("got %q", res.text())
	}
	if res := r.call(t, "mail_read", map[string]any{"id": 0}); !res.IsError {
		t.Error("id 0 accepted")
	}
}

func TestMailReadSaysWhyADownloadedMessageHasNoText(t *testing.T) {
	r := newMailRig(t)
	r.store.message = mail.Message{
		Summary:       mail.Summary{ID: 5},
		BodyAvailable: true,
		Attachments:   []mail.AttachmentInfo{{Index: 0, Name: "photo.jpg", Type: "image/jpeg"}},
	}
	res := r.call(t, "mail_read", map[string]any{"id": 5})
	if s := string(res.StructuredContent); res.IsError || !strings.Contains(s, `"note":"the message has no text`) {
		t.Errorf("got %s", s)
	}
	r.store.message.BodyAvailable = false
	if s := string(r.call(t, "mail_read", map[string]any{"id": 5}).StructuredContent); strings.Contains(s, `"note"`) {
		t.Errorf("note on a message not downloaded: %s", s)
	}
}

func TestMailReadSaysThatAttachedMailsAreNotInTheText(t *testing.T) {
	r := newMailRig(t)
	for text, c := range map[string]struct {
		mails int
		want  string
	}{
		"own words": {1, `"note":"1 mail is attached`},
		"":          {2, `"note":"the message has no text of its own; 2 mails are attached`},
	} {
		r.store.message = mail.Message{Summary: mail.Summary{ID: 5}, BodyAvailable: true, Text: text, AttachedMails: c.mails,
			Attachments: []mail.AttachmentInfo{{Index: 0, Name: "original.eml", Type: "message/rfc822"}}}
		res := r.call(t, "mail_read", map[string]any{"id": 5})
		s := string(res.StructuredContent)
		if res.IsError || !strings.Contains(s, c.want) || !strings.Contains(s, "mail_open_attachment") {
			t.Errorf("%q: got %s", text, s)
		}
	}
}

func TestMailOpenAttachmentReturnsImagesAsImagesAndTextAsText(t *testing.T) {
	r := newMailRig(t)
	r.store.opened = attach.Result{Kind: attach.Image, Bytes: []byte{1, 2, 3}, MIME: "image/png", Name: "p.png", Size: 3}
	res := r.call(t, "mail_open_attachment", map[string]any{"id": 1, "index": 0})
	var img bool
	for _, c := range res.Content {
		img = img || c.Type == "image" && c.MIMEType == "image/png" && slices.Equal(c.Data, []byte{1, 2, 3})
	}
	if res.IsError || !img {
		t.Errorf("no image in %+v", res)
	}
	r.store.opened = attach.Result{Kind: attach.Text, Text: "notes", MIME: "text/plain", Name: "n.txt", Size: 5}
	res = r.call(t, "mail_open_attachment", map[string]any{"id": 1, "index": 0})
	if !strings.Contains(res.text(), "notes") {
		t.Errorf("got %q", res.text())
	}
	r.store.opened = attach.Result{Kind: attach.Other, MIME: "application/zip", Name: "z.zip", Size: 9, Note: "a application/zip file can't be shown"}
	res = r.call(t, "mail_open_attachment", map[string]any{"id": 1, "index": 0})
	if !strings.Contains(res.text(), "z.zip") || !strings.Contains(res.text(), "application/zip") {
		t.Errorf("got %q", res.text())
	}
}

func TestMailNewSinceMovesItsMarkerOnlyPastWhatItReturned(t *testing.T) {
	r := newMailRig(t)
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for id := int64(1); id <= 3; id++ {
		r.store.newItems = append(r.store.newItems, mail.Summary{ID: id, Date: day.Add(time.Duration(id) * time.Hour), Subject: "m"})
	}
	ids := func(res toolResult) (got []int64, more bool) {
		var out struct {
			Messages []struct {
				ID int64 `json:"id"`
			} `json:"messages"`
			More bool `json:"more"`
		}
		if res.IsError {
			t.Fatal(res.text())
		}
		if err := json.Unmarshal(res.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		for _, m := range out.Messages {
			got = append(got, m.ID)
		}
		return got, out.More
	}
	got, more := ids(r.call(t, "mail_new_since", map[string]any{"limit": 2}))
	if !slices.Equal(got, []int64{1, 2}) || !more || r.store.newLimit != 2 {
		t.Fatalf("first call: %v more %v limit %d", got, more, r.store.newLimit)
	}
	if pos, _, _ := r.markers.Get("mail"); pos.ID != 2 {
		t.Errorf("marker at %d, want 2: what the cap left out must come back", pos.ID)
	}
	got, more = ids(r.call(t, "mail_new_since", map[string]any{"limit": 2}))
	if !slices.Equal(got, []int64{3}) || more {
		t.Errorf("second call: %v more %v", got, more)
	}
	if got, _ = ids(r.call(t, "mail_new_since", map[string]any{"limit": 5})); len(got) != 0 {
		t.Errorf("third call: %v", got)
	}
}

func TestMailSendsAreAuditedWithRecipientCountAndNameWhatWasSent(t *testing.T) {
	r := newMailRig(t)
	r.app.acted = mailapp.Acted{Subject: "Hello"}
	res := r.call(t, "mail_send_new", map[string]any{"to": []string{"a@example.org", "b@example.org"}, "cc": []string{"c@example.org"}, "subject": "Hello", "body": "Hi"})
	if res.IsError {
		t.Fatal(res.text())
	}
	d := r.app.draft
	if !d.Send || len(d.To) != 2 || d.Subject != "Hello" || d.Body != "Hi" {
		t.Errorf("draft %+v", d)
	}
	e := r.lastAudit(t)
	if e.Tool != "mail_send_new" || e.Recipients != 3 || e.Deleted || e.Outcome != audit.OutcomeOK {
		t.Errorf("audit %+v", e)
	}
	if s := string(res.StructuredContent); !strings.Contains(s, `"sent":true`) || !strings.Contains(s, `"subject":"Hello"`) {
		t.Errorf("result %s", s)
	}

	r.call(t, "mail_draft_new", map[string]any{"to": []string{"a@example.org"}, "subject": "Later"})
	if r.app.draft.Send {
		t.Error("a draft was sent")
	}
}

func TestMailSendErrorsAreSaidInPlainWords(t *testing.T) {
	cases := map[string]struct {
		err  error
		want string
	}{
		"cut short": {mailapp.ErrSendUnknown, "the send was cut short: it may have been sent; check Sent before trying again"},
		"not sent":  {mailapp.ErrNotSent, "not sent: Mail was busy; try again"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newMailRig(t)
			r.app.err = c.err
			for tool, args := range map[string]map[string]any{
				"mail_send_new":   {"to": []string{"a@example.org"}},
				"mail_send_draft": {"id": 1},
			} {
				res := r.call(t, tool, args)
				if !res.IsError || res.text() != c.want {
					t.Errorf("%s: got %q", tool, res.text())
				}
			}
		})
	}
}

func TestMailMoveToTrash(t *testing.T) {
	r := newMailRig(t)
	r.app.acted = mailapp.Acted{Subject: "Old", Mailbox: "Deleted Messages"}
	res := r.call(t, "mail_move_to_trash", map[string]any{"id": 42})
	if res.IsError {
		t.Fatal(res.text())
	}
	if e := r.lastAudit(t); !slices.Equal(e.ItemIDs, []string{"42"}) || !e.Deleted || e.Permanent {
		t.Errorf("trash audit %+v", e)
	}
	if s := string(res.StructuredContent); !strings.Contains(s, `"moved_to_trash":true`) || !strings.Contains(s, `"permanent":false`) || !strings.Contains(s, "Deleted Messages") || !strings.Contains(s, `"id":42`) {
		t.Errorf("trash result %s", s)
	}
	if r.app.ref.ID != 42 {
		t.Errorf("ref %+v", r.app.ref)
	}

}

func TestMailMoveToTrashErrorsAreSaidInPlainWords(t *testing.T) {
	cases := map[error]string{
		mailapp.ErrNoTrash:    "no Trash",
		mailapp.ErrInTrash:    "already in Trash, so nothing was changed",
		mailapp.ErrNotFound:   "not found",
		mailapp.ErrNoMailbox:  "no such mailbox",
		mailapp.ErrNoArchive:  "no Archive",
		mailapp.ErrSendFailed: "could not send",
	}
	for err, want := range cases {
		r := newMailRig(t)
		r.app.err = err
		res := r.call(t, "mail_move_to_trash", map[string]any{"id": 1})
		if !res.IsError || !strings.Contains(res.text(), want) {
			t.Errorf("%v: got %q, want it to say %q", err, res.text(), want)
		}
		if e := r.lastAudit(t); e.Deleted || !slices.Equal(e.ItemIDs, []string{"1"}) || e.Outcome != audit.OutcomeRefused && e.Outcome != audit.OutcomeError {
			t.Errorf("%v: failed move audited as %+v", err, e)
		}
	}
}

func TestMailMoveAndArchiveGiveNoNewIDAndAreAuditedByTheOldOne(t *testing.T) {
	r := newMailRig(t)
	r.app.acted = mailapp.Acted{Subject: "S", Mailbox: "Receipts"}
	res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": "Receipts"})
	if res.IsError || r.app.target != "Receipts" || r.app.ref.ID != 7 {
		t.Fatalf("move: %q target %q ref %+v", res.text(), r.app.target, r.app.ref)
	}
	var out map[string]any
	if err := json.Unmarshal(res.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	if _, has := out["id"]; has || out["mailbox"] != "Receipts" {
		t.Errorf("result %v", out)
	}
	if e := r.lastAudit(t); !slices.Equal(e.ItemIDs, []string{"7"}) || e.Deleted {
		t.Errorf("audit %+v", e)
	}
	if res := r.call(t, "mail_archive", map[string]any{"id": 7}); res.IsError || r.app.calls[len(r.app.calls)-1] != "archive" {
		t.Errorf("archive: %q %v", res.text(), r.app.calls)
	}
}

func TestMailMoveAndArchiveOfAMessageAlreadyThereChangeNothingAndSayWhy(t *testing.T) {
	for tool, args := range map[string]map[string]any{
		"mail_move":    {"id": 7, "mailbox": "Receipts"},
		"mail_archive": {"id": 7},
	} {
		r := newMailRig(t)
		r.app.err = mailapp.ErrInMailbox
		res := r.call(t, tool, args)
		if !res.IsError || !strings.Contains(res.text(), "already in that mailbox, so nothing was changed") {
			t.Errorf("%s: %q", tool, res.text())
		}
		if e := r.lastAudit(t); e.Outcome != audit.OutcomeRefused || !slices.Equal(e.ItemIDs, []string{"7"}) {
			t.Errorf("%s audit %+v", tool, e)
		}
	}
}

func TestMailMarkAndFlagPassTheValueGiven(t *testing.T) {
	r := newMailRig(t)
	r.app.acted = mailapp.Acted{ID: 3, Subject: "S", Mailbox: "INBOX"}
	for _, c := range []struct {
		tool, key string
		value     bool
	}{{"mail_mark_read", "read", false}, {"mail_mark_read", "read", true}, {"mail_flag", "flagged", false}, {"mail_flag", "flagged", true}} {
		r.app.flag = !c.value
		if res := r.call(t, c.tool, map[string]any{"id": 3, c.key: c.value}); res.IsError || r.app.flag != c.value {
			t.Errorf("%s %v: %q, got %v", c.tool, c.value, res.text(), r.app.flag)
		}
	}
}

func TestMailReplyQuotesTheOriginalAndDefaultsTheFromAddress(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	r.app.accounts = []mailapp.Account{{Name: "iCloud", Addresses: []string{"Other@example.com", "ME@example.com"}}}
	r.app.acted = mailapp.Acted{Subject: "Re: Quarterly report"}

	res := r.call(t, "mail_send_reply", map[string]any{"id": 5, "all": true, "body": "Looks good."})
	if res.IsError {
		t.Fatal(res.text())
	}
	o := r.app.reply
	if !o.Send || !o.All || o.From != "me@example.com" {
		t.Errorf("opts %+v", o)
	}
	if !strings.HasPrefix(o.Body, "Looks good.") || !strings.Contains(o.Body, "> Please review the figures.") || !strings.Contains(o.Body, "wrote:") {
		t.Errorf("body %q", o.Body)
	}
	// Alex, Sam and Pat; the owner's own address is not counted.
	if e := r.lastAudit(t); e.Recipients != 3 {
		t.Errorf("recipients %d", e.Recipients)
	}

	r.call(t, "mail_draft_reply", map[string]any{"id": 5, "body": "x", "from": "Other@example.com"})
	if r.app.reply.Send || r.app.reply.All || r.app.reply.From != "Other@example.com" {
		t.Errorf("draft opts %+v", r.app.reply)
	}
	if res := r.call(t, "mail_draft_reply", map[string]any{"id": 6, "body": "x"}); !res.IsError || !strings.Contains(res.text(), "not found") {
		t.Errorf("got %q", res.text())
	}
}

func TestAReplyToOnesOwnMailCountsTheAnsweredAddressOnlyWhenThereIsNobodyElse(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{
		5: rfc822("From: me@example.com\nTo: other@example.com\nSubject: Note to self\n\nMilk."),
		6: rfc822("From: me@example.com\nTo: sam@example.net\nSubject: Hello\n\nHi."),
	}
	r.app.accounts = []mailapp.Account{{Name: "iCloud", Addresses: []string{"other@example.com", "me@example.com"}}}
	for _, id := range []int{5, 6} {
		res := r.call(t, "mail_draft_reply", map[string]any{"id": id, "body": "x", "all": true})
		if res.IsError || !strings.Contains(res.text(), `"recipients":1`) {
			t.Errorf("%d: got %q", id, res.text())
		}
	}
}

func TestMailReplyAndForwardLeaveOutTheTextOfAnAttachedMail(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822("From: alex@example.org\nSubject: Look\nContent-Type: multipart/mixed; boundary=b\n\n" +
		"--b\nContent-Type: text/html\n\n<p>own words</p>\n--b\nContent-Type: message/rfc822\n\nSubject: theirs\n\nstranger's words\n--b--\n")}
	for name, body := range map[string]func() string{
		"mail_draft_reply":   func() string { return r.app.reply.Body },
		"mail_draft_forward": func() string { return r.app.forward.Body },
	} {
		res := r.call(t, name, map[string]any{"id": 5, "body": "x"})
		if res.IsError || !strings.Contains(body(), "own words") || strings.Contains(body(), "stranger") {
			t.Errorf("%s: %q %s", name, body(), res.text())
		}
	}
}

func TestMailForwardIncludesTheOriginalAndItsAttachmentsUnlessSkipped(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	res := r.call(t, "mail_send_forward", map[string]any{"id": 5, "to": []string{"z@example.org"}, "body": "FYI"})
	if res.IsError {
		t.Fatal(res.text())
	}
	o := r.app.forward
	if !o.Send || !o.IncludeAttachments || !slices.Equal(o.To, []string{"z@example.org"}) ||
		!strings.Contains(o.Body, "Please review the figures.") || !strings.Contains(o.Body, "Subject: Quarterly report") {
		t.Errorf("opts %+v", o)
	}
	if e := r.lastAudit(t); e.Recipients != 1 {
		t.Errorf("recipients %d", e.Recipients)
	}
	r.call(t, "mail_draft_forward", map[string]any{"id": 5, "skip_attachments": true})
	if r.app.forward.Send || r.app.forward.IncludeAttachments {
		t.Errorf("opts %+v", r.app.forward)
	}
}

func TestMailAttachmentsAreStagedThenCleanedUpThroughAfterCall(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	res := r.call(t, "mail_draft_new", map[string]any{
		"subject":     "Files",
		"attachments": []map[string]any{{"name": "../note.txt", "data_base64": base64.StdEncoding.EncodeToString([]byte("from claude"))}},
		"attach_from": []map[string]any{{"message_id": 5, "index": 0}},
	})
	if res.IsError {
		t.Fatal(res.text())
	}
	if got := r.app.staged["_note.txt"]; got != "from claude" {
		t.Errorf("supplied file %q in %v", got, r.app.staged)
	}
	if got := r.app.staged["data.bin"]; got != "hello" {
		t.Errorf("file from the other message %q", got)
	}
	if r.app.cleanups != 1 {
		t.Errorf("cleanup went through AfterCall %d times", r.app.cleanups)
	}
	if left, _ := os.ReadDir(r.stage); len(left) != 0 {
		t.Errorf("%d staged folders left", len(left))
	}
}

func TestAttachFromUsesTheStoreSoAnAttachmentKeptOutsideTheMessageFileIsFound(t *testing.T) {
	r := newMailRig(t)
	r.store.partial = func(id int64, index int) ([]byte, string, error) {
		if id != 5 || index != 2 {
			t.Errorf("asked for %d/%d", id, index)
		}
		return []byte("stored apart"), "figures.csv", nil
	}
	res := r.call(t, "mail_draft_new", map[string]any{"subject": "Files", "attach_from": []map[string]any{{"message_id": 5, "index": 2}}})
	if res.IsError {
		t.Fatal(res.text())
	}
	if got := r.app.staged["figures.csv"]; got != "stored apart" {
		t.Errorf("staged %v", r.app.staged)
	}
}

func TestMailBadAttachmentsAreRefusedBeforeMailIsCalled(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	many := make([]map[string]any, 11)
	for i := range many {
		many[i] = map[string]any{"name": "a.txt", "data_base64": "YQ=="}
	}
	cases := map[string]map[string]any{
		"bad base64":   {"attachments": []map[string]any{{"name": "a.txt", "data_base64": "!!!"}}},
		"no name":      {"attachments": []map[string]any{{"name": "", "data_base64": "YQ=="}}},
		"too many":     {"attachments": many},
		"no such part": {"attach_from": []map[string]any{{"message_id": 5, "index": 4}}},
		"no message":   {"attach_from": []map[string]any{{"message_id": 99, "index": 0}}},
	}
	for name, args := range cases {
		args["to"] = []string{"a@example.org"}
		res := r.call(t, "mail_send_new", args)
		if !res.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(r.app.calls) != 0 {
		t.Errorf("Mail was called: %v", r.app.calls)
	}
	if left, _ := os.ReadDir(r.stage); len(left) != 0 {
		t.Errorf("%d staged folders left", len(left))
	}
}

func TestMailSendDraftNamesTheDraftAndSaysWhenItIsKept(t *testing.T) {
	r := newMailRig(t)
	r.store.message = mail.Message{Summary: mail.Summary{To: []string{"a@example.org"}}, Cc: []string{"b@example.org"}}
	r.store.recipients = 2
	r.app.acted = mailapp.Acted{Subject: "Draft subject"}
	res := r.call(t, "mail_send_draft", map[string]any{"id": 11})
	if res.IsError {
		t.Fatal(res.text())
	}
	if e := r.lastAudit(t); !slices.Equal(e.ItemIDs, []string{"11"}) || e.Recipients != 2 || !e.Deleted || e.Permanent {
		t.Errorf("audit %+v", e)
	}
	if s := string(res.StructuredContent); !strings.Contains(s, `"draft_removed":true`) || !strings.Contains(s, "is in Trash") {
		t.Errorf("result %s", res.StructuredContent)
	}

	r.app.err = mailapp.ErrDraftKept
	res = r.call(t, "mail_send_draft", map[string]any{"id": 11})
	if res.IsError || !strings.Contains(string(res.StructuredContent), `"sent":true`) || !strings.Contains(string(res.StructuredContent), "still in Drafts") {
		t.Errorf("kept draft: %q %s", res.text(), res.StructuredContent)
	}
	if e := r.lastAudit(t); e.Deleted || e.Outcome != audit.OutcomeOK {
		t.Errorf("a sent message with a kept draft was audited as %+v", e)
	}
}

func TestMailPermissionErrorsNameThePermission(t *testing.T) {
	r := newMailRig(t)
	r.store.err = mailPermErr("Full Disk Access")
	res := r.call(t, "mail_search", map[string]any{})
	if !res.IsError || !strings.Contains(res.text(), "Full Disk Access") {
		t.Errorf("got %q", res.text())
	}
}

type mailPermErr string

func (p mailPermErr) Error() string             { return "denied" }
func (p mailPermErr) MissingPermission() string { return string(p) }

type mailNoRunner struct{}

func (mailNoRunner) Call(context.Context, string, ...any) (any, error) {
	return nil, errors.New("the script must not run")
}

func TestMailPackageErrorsReachClaudeInPlainWords(t *testing.T) {
	r := newMailRig(t)
	r.store.err = mail.ErrNotDownloaded
	if res := r.call(t, "mail_open_attachment", map[string]any{"id": 1, "index": 0}); res.text() != "message is not downloaded; open it in Mail first" {
		t.Errorf("store: got %q", res.text())
	}

	app := mailapp.New(mailNoRunner{})
	h := newHandler(t, testDeps(&fakeAudit{}, MailTools(r.store, app, r.markers, r.stage, testCopies())))
	res := callTool(t, h, "mail_send_new", map[string]any{"to": []string{"not an address"}})
	if !res.IsError || res.text() != "not a valid email address" {
		t.Errorf("address: got %q", res.text())
	}
	res = callTool(t, h, "mail_send_new", map[string]any{"subject": "x"})
	if !res.IsError || res.text() != "no recipient" {
		t.Errorf("no recipient: got %q", res.text())
	}
}

func TestMailFailedDestructiveCallsStillRecordTheirTarget(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	r.app.err = mailapp.ErrSendUnknown
	for tool, args := range map[string]map[string]any{
		"mail_send_draft":    {"id": 5},
		"mail_send_reply":    {"id": 5, "body": "x"},
		"mail_send_forward":  {"id": 5, "to": []string{"a@example.org"}},
		"mail_move_to_trash": {"id": 5},
	} {
		if res := r.call(t, tool, args); !res.IsError {
			t.Fatalf("%s: no error", tool)
		}
		if e := r.lastAudit(t); e.Tool != tool || !slices.Equal(e.ItemIDs, []string{"5"}) {
			t.Errorf("%s: audit %+v", tool, e)
		}
	}
}

func TestAFailureToStageAFileIsLoggedByKindWithoutItsPath(t *testing.T) {
	var logs bytes.Buffer
	missing := filepath.Join(t.TempDir(), "secret-folder")
	d := testDeps(&fakeAudit{}, MailTools(&fakeMailStore{}, &fakeMailApp{}, nil, missing, testCopies()),
		MessageTools(&fakeMessages{}, &fakeSender{}, nil, func(name string, data []byte) (string, func(), error) {
			return mailapp.Stage(missing, name, data)
		}, nil))
	d.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	h := newHandler(t, d)
	data := base64.StdEncoding.EncodeToString([]byte("x"))
	for tool, args := range map[string]map[string]any{
		"mail_draft_new":     {"attachments": []map[string]any{{"name": "secret-name.txt", "data_base64": data}}},
		"messages_send_file": {"to": "a@example.com", "name": "secret-name.txt", "base64": data},
	} {
		logs.Reset()
		res := callTool(t, h, tool, args)
		if !res.IsError || !strings.HasPrefix(res.text(), "could not prepare the") || strings.Contains(res.text(), "secret") {
			t.Errorf("%s: got %q", tool, res.text())
		}
		if l := logs.String(); !strings.Contains(l, "no such file or directory") || strings.Contains(l, "secret") {
			t.Errorf("%s: logged %s", tool, l)
		}
	}
}

func TestMailRefusesASenderThatIsNotOneOfMailsOwnAddresses(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	r.app.accounts = []mailapp.Account{{Name: "iCloud", Addresses: []string{"me@example.com"}}}
	for tool, args := range map[string]map[string]any{
		"mail_send_new":      {"to": []string{"a@example.org"}, "from": "boss@example.net"},
		"mail_draft_new":     {"from": "Me <boss@example.net>"},
		"mail_send_reply":    {"id": 5, "body": "x", "from": "boss@example.net"},
		"mail_draft_reply":   {"id": 5, "body": "x", "from": "boss@example.net"},
		"mail_send_forward":  {"id": 5, "to": []string{"a@example.org"}, "from": "boss@example.net"},
		"mail_draft_forward": {"id": 5, "from": "boss@example.net"},
	} {
		if res := r.call(t, tool, args); !res.IsError || !strings.Contains(res.text(), "from is not an address") {
			t.Errorf("%s: %+v", tool, res)
		}
	}
	if len(r.app.calls) != 0 {
		t.Errorf("Mail was called: %v", r.app.calls)
	}
	if res := r.call(t, "mail_draft_new", map[string]any{"from": "Me <ME@example.com>"}); res.IsError {
		t.Errorf("own address refused: %s", res.text())
	}
}

func TestMailNamesWhereTheStoreHasAMessageSoMailNeedNotScan(t *testing.T) {
	r := newMailRig(t)
	r.store.message = mail.Message{Summary: mail.Summary{ID: 7, MailboxID: 3}}
	r.store.boxes = []mail.Mailbox{{ID: 2, Account: "OTHER-ID", Name: "INBOX"}, {ID: 3, Account: "acct-id", Name: "Work/Projects"}}
	r.app.accounts = []mailapp.Account{{Name: "Work", ID: "ACCT-ID"}, {Name: "Home", ID: "OTHER-ID"}}
	r.call(t, "mail_flag", map[string]any{"id": 7, "flagged": true})
	if want := (mailapp.Ref{ID: 7, Account: "Work", Mailbox: "Work/Projects"}); r.app.ref != want {
		t.Errorf("ref %+v, want %+v", r.app.ref, want)
	}
	r.store.message.MailboxID = 99
	r.call(t, "mail_flag", map[string]any{"id": 7, "flagged": true})
	if r.app.ref != (mailapp.Ref{ID: 7}) {
		t.Errorf("a mailbox the store does not list still got a place: %+v", r.app.ref)
	}
}

func TestMailSaysLocalMailboxesAreNotSupportedWhenMailCannotFindThatMessage(t *testing.T) {
	r := newMailRig(t)
	r.store.message = mail.Message{Summary: mail.Summary{ID: 7, MailboxID: 3}}
	r.store.boxes = []mail.Mailbox{{ID: 3, Account: "local-id", Name: "Archive", Local: true}}
	r.app.accounts = []mailapp.Account{{Name: "Work", ID: "ACCT-ID"}}
	r.app.err = mailapp.ErrNotFound
	res := r.call(t, "mail_archive", map[string]any{"id": 7})
	if !res.IsError || !strings.Contains(res.text(), "local") {
		t.Errorf("got %q", res.text())
	}
	r.store.boxes[0].Account = "acct-id"
	if res := r.call(t, "mail_archive", map[string]any{"id": 7}); !strings.Contains(res.text(), "not found") {
		t.Errorf("a message of an account is not local: %q", res.text())
	}
	r.store.boxes[0].Account = "unknown-id"
	r.store.boxes[0].Local = false
	if res := r.call(t, "mail_archive", map[string]any{"id": 7}); !strings.Contains(res.text(), "not found") {
		t.Errorf("an account id Mail does not list is not proof of a local mailbox: %q", res.text())
	}
}

func TestMailForwardAttachesTheFilesGiven(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	res := r.call(t, "mail_draft_forward", map[string]any{
		"id":          5,
		"attachments": []map[string]any{{"name": "extra.txt", "data_base64": base64.StdEncoding.EncodeToString([]byte("more"))}},
		"attach_from": []map[string]any{{"message_id": 5, "index": 0}},
	})
	if res.IsError {
		t.Fatal(res.text())
	}
	if r.app.staged["extra.txt"] != "more" || r.app.staged["data.bin"] != "hello" || len(r.app.forward.Attachments) != 2 {
		t.Errorf("staged %v, opts %+v", r.app.staged, r.app.forward)
	}
	if left, _ := os.ReadDir(r.stage); len(left) != 0 {
		t.Errorf("%d staged folders left", len(left))
	}
	tooMany := make([]map[string]any, 11)
	for i := range tooMany {
		tooMany[i] = map[string]any{"name": "a.txt", "data_base64": ""}
	}
	if res := r.call(t, "mail_draft_forward", map[string]any{"id": 5, "attachments": tooMany}); !res.IsError {
		t.Error("eleven files were accepted")
	}
}

func TestMailMoveRefusesTrashByRoleButFilesIntoJunk(t *testing.T) {
	r := newMailRig(t)
	r.store.boxes = []mail.Mailbox{
		{ID: 1, Name: "Papierkorb", Role: mail.RoleOther}, // the store knows only English trash names
		{ID: 2, Name: "[Gmail]/Bin", Role: mail.RoleTrash},
		{ID: 3, Name: "[Gmail]/Spam", Role: mail.RoleJunk},
		{ID: 4, Name: "Receipts", Role: mail.RoleOther},
	}
	for _, name := range []string{"Trash", "deleted messages", "Deleted Items", "Bin", "[Gmail]/Bin", "Other/Bin", " trash "} {
		res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": name})
		if !res.IsError || !strings.Contains(res.text(), "mail_move_to_trash") {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if len(r.app.calls) != 0 {
		t.Errorf("Mail was called: %v", r.app.calls)
	}
	// A localised Trash gets through here and is refused by the Mail script.
	for _, name := range []string{"Junk", "[Gmail]/Spam", "Receipts", "Papierkorb"} {
		if res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": name}); res.IsError {
			t.Errorf("%s: %s", name, res.text())
		}
	}
}

func TestMailMoveToALocalisedTrashSaysToUseTheTrashTool(t *testing.T) {
	r := newMailRig(t)
	r.app.err = mailapp.ErrIsTrash
	res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": "Papierkorb"})
	if !res.IsError || !strings.Contains(res.text(), "mail_move_to_trash") {
		t.Errorf("%+v", res)
	}
}

func TestMailMoveRefusesWhenTheMailboxListCannotBeRead(t *testing.T) {
	r := newMailRig(t)
	r.store.err = errors.New("mail database is busy")
	res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": "Receipts"})
	if !res.IsError || len(r.app.calls) != 0 {
		t.Errorf("a move went ahead without knowing the Trash: %+v %v", res, r.app.calls)
	}
}

func TestNewMailIsStillReturnedWhenTheAuditEntryCannotBeWritten(t *testing.T) {
	r := newMailRig(t)
	r.store.newItems = []mail.Summary{{ID: 1, Date: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Subject: "m"}}
	r.audit.err = errors.New("disk full")
	res := r.call(t, "mail_new_since", map[string]any{"limit": 5})
	if res.IsError || !strings.Contains(string(res.StructuredContent), `"id":1`) {
		t.Errorf("the mail the marker moved past was dropped: %+v", res)
	}
}

func TestNewMailTellsClaudeWhenTheAuditEntryCannotBeWritten(t *testing.T) {
	r := newMailRig(t)
	r.store.newItems = []mail.Summary{{ID: 1, Date: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Subject: "m"}}
	r.audit.err = errors.New("disk full")
	res := r.call(t, "mail_new_since", map[string]any{"limit": 5})
	if !strings.Contains(string(res.StructuredContent), "audit log") {
		t.Errorf("no note about the audit log: %s", res.StructuredContent)
	}
}

func TestMailMoveRefusesDraftsByNameAndByRole(t *testing.T) {
	r := newMailRig(t)
	r.store.boxes = []mail.Mailbox{{ID: 1, Account: "A", Name: "Entwuerfe/Alt", Role: mail.RoleDrafts}}
	for _, name := range []string{"Drafts", "drafts", "Work/Drafts", "Alt"} {
		res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": name})
		if !res.IsError || !strings.Contains(res.text(), "Drafts") {
			t.Errorf("%s: %+v", name, res)
		}
	}
	if len(r.app.calls) != 0 {
		t.Errorf("Mail was called: %v", r.app.calls)
	}
}

func TestMailMoveToALocalisedDraftsSaysItIsRefused(t *testing.T) {
	r := newMailRig(t)
	r.app.err = mailapp.ErrIsDrafts
	res := r.call(t, "mail_move", map[string]any{"id": 7, "mailbox": "Entwuerfe"})
	if !res.IsError || !strings.Contains(res.text(), "does not file into Drafts") {
		t.Errorf("%+v", res)
	}
}

func TestMailSendDraftRefusesASenderThatIsNotMailsOwn(t *testing.T) {
	r := newMailRig(t)
	r.app.accounts = []mailapp.Account{{Name: "iCloud", Addresses: []string{"me@example.com"}}}
	r.store.message = mail.Message{Summary: mail.Summary{From: "Eve <eve@example.net>", To: []string{"a@example.org"}}}
	res := r.call(t, "mail_send_draft", map[string]any{"id": 11})
	if !res.IsError || !strings.Contains(res.text(), "sender") {
		t.Errorf("%+v", res)
	}
	if len(r.app.calls) != 0 {
		t.Errorf("Mail was called: %v", r.app.calls)
	}
	r.store.message.From = "Me <ME@example.com>"
	if res := r.call(t, "mail_send_draft", map[string]any{"id": 11}); res.IsError {
		t.Error(res.text())
	}
	if !slices.Equal(r.app.sentOwn, []string{"me@example.com"}) {
		t.Errorf("Mail was given %v to check the draft against", r.app.sentOwn)
	}
}

func TestMailSendDraftSaysMailsOwnCheckRefusedTheSender(t *testing.T) {
	r := newMailRig(t)
	r.app.err = mailapp.ErrNotOwnSender
	res := r.call(t, "mail_send_draft", map[string]any{"id": 11})
	if !res.IsError || !strings.Contains(res.text(), "sender") {
		t.Errorf("%+v", res)
	}
}

func TestMailAMessageTheDatabaseDoesNotHaveIsNotFoundWithoutAskingMail(t *testing.T) {
	for tool, args := range map[string]map[string]any{
		"mail_mark_read": {"id": 5, "read": true}, "mail_send_draft": {"id": 5},
		"mail_move_to_trash": {"id": 5}, "mail_draft_reply": {"id": 5, "body": "x"},
	} {
		r := newMailRig(t)
		r.store.lookupErr = mail.ErrNotFound
		r.store.newest = 5
		res := r.call(t, tool, args)
		if !res.IsError || !strings.Contains(res.text(), "message not found") {
			t.Errorf("%s: %+v", tool, res)
		}
		if len(r.app.calls) != 0 || r.app.asked != 0 {
			t.Errorf("%s: Mail was asked: %v", tool, r.app.calls)
		}
	}
}

func TestMailAnIdAboveTheNewestInTheDatabaseGoesToMail(t *testing.T) {
	r := newMailRig(t)
	r.store.lookupErr = mail.ErrNotFound
	r.store.newest = 4
	if res := r.call(t, "mail_mark_read", map[string]any{"id": 5, "read": true}); res.IsError {
		t.Error(res.text())
	}
	if len(r.app.calls) == 0 {
		t.Error("Mail was not asked")
	}
}

func TestMailAnIdFarAboveTheNewestInTheDatabaseIsNotFoundWithoutAskingMail(t *testing.T) {
	for _, id := range []int{4 + newDraftMargin + 1, 999999999} {
		r := newMailRig(t)
		r.store.lookupErr = mail.ErrNotFound
		r.store.newest = 4
		res := r.call(t, "mail_mark_read", map[string]any{"id": id, "read": true})
		if !res.IsError || !strings.Contains(res.text(), "message not found") {
			t.Errorf("id %d: %+v", id, res)
		}
		if len(r.app.calls) != 0 || r.app.asked != 0 {
			t.Errorf("id %d: Mail was asked: %v", id, r.app.calls)
		}
	}
}

func TestMailAnIdJustInsideTheMarginAboveTheNewestGoesToMail(t *testing.T) {
	r := newMailRig(t)
	r.store.lookupErr = mail.ErrNotFound
	r.store.newest = 4
	if res := r.call(t, "mail_mark_read", map[string]any{"id": 4 + newDraftMargin, "read": true}); res.IsError {
		t.Error(res.text())
	}
	if len(r.app.calls) == 0 {
		t.Error("Mail was not asked")
	}
}

func TestMailSendDraftGivesMailItsAddressesAsMailListsThem(t *testing.T) {
	r := newMailRig(t)
	r.app.accounts = []mailapp.Account{{Name: "iCloud", Addresses: []string{"Alex.Me@Example.com", "other@example.com"}}}
	r.store.message = mail.Message{Summary: mail.Summary{MailboxID: 1, From: "Alex <alex.me@example.com>"}}
	if res := r.call(t, "mail_send_draft", map[string]any{"id": 5}); res.IsError {
		t.Fatal(res.text())
	}
	if want := []string{"Alex.Me@Example.com", "other@example.com"}; !slices.Equal(r.app.sentOwn, want) {
		t.Errorf("sent own %v, want %v", r.app.sentOwn, want)
	}
}

func TestMailSendDraftCountsEveryToAndCcRecipient(t *testing.T) {
	r := newMailRig(t)
	r.store.recipients = 150
	r.store.message = mail.Message{Summary: mail.Summary{MailboxID: 1}}
	if res := r.call(t, "mail_send_draft", map[string]any{"id": 5}); res.IsError {
		t.Fatal(res.text())
	}
	if got := r.lastAudit(t).Recipients; got != 150 {
		t.Errorf("audit counted %d recipients, want 150", got)
	}
}

func TestMailAFailedDatabaseReadStillLetsMailLookForTheMessage(t *testing.T) {
	r := newMailRig(t)
	r.store.lookupErr = errors.New("database is busy")
	if res := r.call(t, "mail_mark_read", map[string]any{"id": 5, "read": true}); res.IsError {
		t.Error(res.text())
	}
}

func TestMailReplyAndSendDraftReadTheMessageFileAtMostOnceAndAskForAccountsOnce(t *testing.T) {
	r := newMailRig(t)
	r.app.accounts = []mailapp.Account{{Name: "iCloud", ID: "A", Addresses: []string{"me@example.com"}}}
	r.store.boxes = []mail.Mailbox{{ID: 1, Account: "A", Name: "INBOX"}}
	r.store.message = mail.Message{Summary: mail.Summary{MailboxID: 1}}
	r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
	if res := r.call(t, "mail_draft_reply", map[string]any{"id": 5, "body": "x"}); res.IsError {
		t.Fatal(res.text())
	}
	if r.store.fullParses != 0 || r.app.asked != 1 {
		t.Errorf("reply: %d full parses, %d account asks", r.store.fullParses, r.app.asked)
	}
	r.app.asked = 0
	if res := r.call(t, "mail_send_draft", map[string]any{"id": 5}); res.IsError {
		t.Fatal(res.text())
	}
	if r.store.fullParses != 0 || r.app.asked != 1 {
		t.Errorf("send draft: %d full parses, %d account asks", r.store.fullParses, r.app.asked)
	}
}

const mailWithMail = `
From: Me <me@example.com>
To: abuse@example.org
Subject: Report
MIME-Version: 1.0
Content-Type: multipart/mixed; boundary="o"

--o
Content-Type: text/plain

See attached.
--o
Content-Type: message/rfc822
Content-Disposition: attachment; filename="original.eml"

From: x@example.net
Content-Type: multipart/mixed; boundary="i"

--i
Content-Type: message/rfc822

Subject: inner

nested
--i--
--o
Content-Type: application/octet-stream; name="Second.EML"

raw
--o--
`

func TestMailAttachMessageStagesTheWholeOriginalUnderANeutralName(t *testing.T) {
	r := newMailRig(t)
	raw := rfc822(mailOriginal)
	r.store.raw = map[int64][]byte{5: raw, 6: rfc822(phish)}
	for _, tool := range []string{"mail_draft_new", "mail_send_new"} {
		res := r.call(t, tool, map[string]any{"to": []string{"abuse@example.org"}, "attach_message": []int{5, 6}})
		if res.IsError {
			t.Fatal(res.text())
		}
		if r.app.staged["original.eml"] != string(raw) || r.app.staged["original-2.eml"] != string(rfc822(phish)) {
			t.Errorf("%s: staged %v", tool, r.app.staged)
		}
	}
}

func TestMailAttachMessageRefusesTheWholeCallBeforeMailIsAsked(t *testing.T) {
	big := append(rfc822("Subject: big\n\n"), make([]byte, 16<<20)...)
	eleven := make([]int, 11)
	for i := range eleven {
		eleven[i] = 5
	}
	for name, c := range map[string]struct {
		ids  []int
		want string
	}{
		"eleven files":            {eleven, "at most 10"},
		"too large":               {[]int{7, 7}, "too large"},
		"partly downloaded":       {[]int{5, 12}, "message 12 is only partly downloaded"},
		"cut short":               {[]int{5, 14}, "message 14 is cut short on the server"},
		"over the size limit":     {[]int{5, 15}, "message 15 is too large to be read whole"},
		"not downloaded":          {[]int{5, 13}, "message 13 is not downloaded"},
		"no such message":         {[]int{5, 99}, "message 99 was not found"},
		"a good file beside it":   {[]int{12}, "nothing was saved or sent"},
		"an id that is no number": {[]int{5, 0}, "a message id is required"},
	} {
		r := newMailRig(t)
		r.store.raw = map[int64][]byte{5: rfc822(mailOriginal), 7: big, 12: rfc822(mailOriginal)}
		r.store.partialIDs, r.store.noFileIDs = []int64{12}, []int64{13}
		r.store.originalErr = map[int64]error{14: mail.ErrCutShort, 15: mail.ErrTooLarge}
		res := r.call(t, "mail_send_new", map[string]any{"to": []string{"a@example.org"}, "attach_message": c.ids,
			"attachments": []map[string]any{{"name": "a.txt", "data_base64": "YQ=="}}})
		if !res.IsError || !strings.Contains(res.text(), c.want) {
			t.Errorf("%s: %s", name, res.text())
		}
		if len(r.app.calls) != 0 {
			t.Errorf("%s: Mail was asked: %v", name, r.app.calls)
		}
		if left, _ := os.ReadDir(r.stage); len(left) != 0 {
			t.Errorf("%s: %d staged folders left", name, len(left))
		}
	}
}

func TestOnlyNewMessagesTakeAttachMessage(t *testing.T) {
	for _, tool := range listTools(t, MailTools(&fakeMailStore{}, &fakeMailApp{}, nil, t.TempDir(), testCopies())) {
		schema, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		want := tool.Name == "mail_draft_new" || tool.Name == "mail_send_new"
		if strings.Contains(string(schema), "attach_message") != want {
			t.Errorf("%s: takes attach_message: %v", tool.Name, !want)
		}
	}
}

func TestMailSendDraftTellsMailHowManyMailsTheDraftAttaches(t *testing.T) {
	for name, c := range map[string]struct {
		raw      []byte
		rawFails int
		mails    int
		unread   bool
	}{
		"two mails, one inside another": {raw: rfc822(mailWithMail), mails: 2},
		"an ordinary draft":             {raw: rfc822(mailOriginal), mails: 0},
		"readable at the third look":    {raw: rfc822(mailWithMail), rawFails: 2, mails: 2},
		"never readable":                {rawFails: 100, mails: 0, unread: true},
	} {
		r := newMailRig(t)
		r.store.raw = map[int64][]byte{5: c.raw}
		r.store.rawFails = c.rawFails
		res := r.call(t, "mail_send_draft", map[string]any{"id": 5})
		if res.IsError {
			t.Fatalf("%s: %s", name, res.text())
		}
		if r.app.mails != c.mails {
			t.Errorf("%s: Mail was told of %d attached mails, want %d", name, r.app.mails, c.mails)
		}
		if strings.Contains(res.text(), "could not be read before it was sent") != c.unread {
			t.Errorf("%s: %s", name, res.text())
		}
		if !strings.Contains(res.text(), "is in Trash") {
			t.Errorf("%s: the draft's own note is gone: %s", name, res.text())
		}
		if c.unread && r.store.rawReads != 1+draftLooks {
			t.Errorf("%s: looked %d times", name, r.store.rawReads)
		}
	}
}

func TestMailSendDraftSaysAnAttachedMailWouldBeLost(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailWithMail)}
	r.app.err = mailapp.ErrMailNotCarried
	res := r.call(t, "mail_send_draft", map[string]any{"id": 5})
	if !res.IsError || !strings.Contains(res.text(), "a draft can be sent from the Mail app") {
		t.Errorf("%s", res.text())
	}
}

func TestMailToolsSayWhenTheTextIsShownAsAQuotation(t *testing.T) {
	args := map[string]any{"to": []string{"a@example.org"}, "subject": "s", "body": "text"}
	for _, tool := range []string{"mail_draft_new", "mail_send_new"} {
		for _, quoted := range []bool{false, true} {
			r := newMailRig(t)
			r.app.acted = mailapp.Acted{Quoted: quoted}
			res := r.call(t, tool, args)
			if res.IsError || strings.Contains(string(res.StructuredContent), "as a quotation") != quoted {
				t.Errorf("%s, quoted %v: %q %s", tool, quoted, res.text(), res.StructuredContent)
			}
		}
	}
}

func TestMailForwardTellsMailOfTheAttachedMailsAndSaysWhenOneWouldBeLost(t *testing.T) {
	r := newMailRig(t)
	r.store.raw = map[int64][]byte{5: rfc822(mailWithMail)}
	args := map[string]any{"id": 5, "to": []string{"z@example.org"}, "body": "FYI"}
	if res := r.call(t, "mail_send_forward", args); res.IsError || r.app.forward.Mails != 2 {
		t.Errorf("told of %d mails: %s", r.app.forward.Mails, res.text())
	}
	r.app.err = mailapp.ErrMailNotCarried
	res := r.call(t, "mail_send_forward", args)
	if !res.IsError || !strings.Contains(res.text(), "nothing was saved or sent") || strings.Contains(res.text(), "this draft") ||
		!strings.Contains(res.text(), "skip_attachments") || !strings.Contains(res.text(), "attach_message") {
		t.Errorf("%s", res.text())
	}
}
