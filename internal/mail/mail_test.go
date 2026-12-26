package mail

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/marker"
)

const acct = "11111111-2222-3333-4444-555555555555"

var noon = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)

type msg struct {
	id             int64
	box            int64
	from, fromName string
	to             []string
	subject        string
	summary        string
	date           time.Time
	read, flagged  bool
	conv           int64
	body           string // when set, an emlx file is written
	raw            string // full rfc822 text instead of a generated one
	partial        bool
	elsewhere      bool // stored where a direct lookup does not look
	att            bool
	labels         []int64 // mailboxes the message is attached to by label
}

type fixture struct {
	t     *testing.T
	home  string
	sql   strings.Builder
	addrs map[string]int
	subjs map[string]int
}

var boxes = []struct {
	id  int64
	url string
}{
	{1, "imap://" + acct + "/INBOX"},
	{2, "imap://" + acct + "/Sent%20Messages"},
	{3, "imap://" + acct + "/Drafts"},
	{4, "imap://" + acct + "/Deleted%20Messages"},
	{5, "imap://" + acct + "/Junk"},
	{6, "imap://" + acct + "/Archive"},
	{7, "imap://" + acct + "/Work/Projects%20X"},
	{8, "imap://" + acct + "/%5BGmail%5D/All%20Mail"},
}

func q(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func newFixture(t *testing.T, conversationColumn bool) *fixture {
	f := &fixture{t: t, home: t.TempDir(), addrs: map[string]int{}, subjs: map[string]int{}}
	conv := ", conversation_id INTEGER"
	if !conversationColumn {
		conv = ""
	}
	f.sql.WriteString(`CREATE TABLE mailboxes(ROWID INTEGER PRIMARY KEY, url TEXT, total_count INTEGER, unread_count INTEGER);
CREATE TABLE addresses(ROWID INTEGER PRIMARY KEY, address TEXT, comment TEXT);
CREATE TABLE subjects(ROWID INTEGER PRIMARY KEY, subject TEXT);
CREATE TABLE summaries(ROWID INTEGER PRIMARY KEY, summary TEXT);
CREATE TABLE messages(ROWID INTEGER PRIMARY KEY, sender INTEGER, subject INTEGER, summary INTEGER,
	date_received INTEGER, mailbox INTEGER, read INTEGER, flagged INTEGER, deleted INTEGER` + conv + `);
CREATE TABLE recipients(ROWID INTEGER PRIMARY KEY, message INTEGER, address INTEGER, type INTEGER, position INTEGER);
CREATE TABLE attachments(ROWID INTEGER PRIMARY KEY, message INTEGER, attachment_id TEXT, name TEXT);
CREATE TABLE labels(message_id INTEGER, mailbox_id INTEGER, PRIMARY KEY(message_id, mailbox_id)) WITHOUT ROWID;
`)
	for _, b := range boxes {
		fmt.Fprintf(&f.sql, "INSERT INTO mailboxes VALUES(%d,%s,10,3);\n", b.id, q(b.url))
	}
	return f
}

func (f *fixture) addr(a, name string) int {
	k := a + "|" + name
	if id, ok := f.addrs[k]; ok {
		return id
	}
	id := len(f.addrs) + 1
	f.addrs[k] = id
	fmt.Fprintf(&f.sql, "INSERT INTO addresses VALUES(%d,%s,%s);\n", id, q(a), q(name))
	return id
}

func (f *fixture) add(m msg) {
	if m.box == 0 {
		m.box = 1
	}
	if m.from == "" {
		m.from = "sender@example.com"
	}
	if m.date.IsZero() {
		m.date = noon
	}
	sid, ok := f.subjs[m.subject]
	if !ok {
		sid = len(f.subjs) + 1
		f.subjs[m.subject] = sid
		fmt.Fprintf(&f.sql, "INSERT INTO subjects VALUES(%d,%s);\n", sid, q(m.subject))
	}
	fmt.Fprintf(&f.sql, "INSERT INTO summaries VALUES(%d,%s);\n", m.id, q(m.summary))
	cols, val := "", ""
	if strings.Contains(f.sql.String(), "conversation_id") {
		cols, val = ",conversation_id", fmt.Sprintf(",%d", m.conv)
	}
	fmt.Fprintf(&f.sql, "INSERT INTO messages(ROWID,sender,subject,summary,date_received,mailbox,read,flagged,deleted%s) VALUES(%d,%d,%d,%d,%d,%d,%d,%d,0%s);\n",
		cols, m.id, f.addr(m.from, m.fromName), sid, m.id, m.date.Unix(), m.box, b2i(m.read), b2i(m.flagged), val)
	for i, to := range m.to {
		fmt.Fprintf(&f.sql, "INSERT INTO recipients(message,address,type,position) VALUES(%d,%d,0,%d);\n", m.id, f.addr(to, ""), i)
	}
	for _, l := range m.labels {
		fmt.Fprintf(&f.sql, "INSERT INTO labels VALUES(%d,%d);\n", m.id, l)
	}
	if m.att {
		fmt.Fprintf(&f.sql, "INSERT INTO attachments(message,name) VALUES(%d,'a.txt');\n", m.id)
	}
	if m.body == "" && m.raw == "" {
		return
	}
	raw := m.raw
	if raw == "" {
		raw = fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nDate: Tue, 10 Mar 2026 12:00:00 +0000\r\nContent-Type: text/plain\r\n\r\n%s\r\n",
			m.from, strings.Join(m.to, ", "), strings.ReplaceAll(m.subject, "\n", " "), m.body)
	}
	var url string
	for _, b := range boxes {
		if b.id == m.box {
			url = b.url
		}
	}
	_, parts := mailboxParts(url)
	dir := filepath.Join(f.home, "Library", "Mail", "V10", acct)
	for _, p := range parts {
		dir = filepath.Join(dir, p+".mbox")
	}
	dir = filepath.Join(dir, "UUID", "Data")
	if m.elsewhere {
		dir = filepath.Join(dir, "1", "2")
	} else {
		dir = filepath.Join(append([]string{dir}, dataFolders(m.id)...)...)
	}
	name := fmt.Sprintf("%d.emlx", m.id)
	if m.partial {
		name = fmt.Sprintf("%d.partial.emlx", m.id)
	}
	f.write(filepath.Join(dir, "Messages", name), fmt.Sprintf("%d\n%s<?xml version=\"1.0\"?><plist/>\n", len(raw), raw))
}

func (f *fixture) write(path, content string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

// run changes the database as Mail would.
func (f *fixture) run(sql string) {
	f.t.Helper()
	cmd := exec.Command("/usr/bin/sqlite3", filepath.Join(f.home, "Library", "Mail", "V10", "MailData", "Envelope Index"))
	cmd.Stdin = strings.NewReader(sql)
	if out, err := cmd.CombinedOutput(); err != nil {
		f.t.Fatalf("sqlite3: %v %s", err, out)
	}
}

func (f *fixture) open() *Store {
	f.t.Helper()
	data := filepath.Join(f.home, "Library", "Mail", "V10", "MailData")
	if err := os.MkdirAll(data, 0o700); err != nil {
		f.t.Fatal(err)
	}
	// an older version must not be picked
	if err := os.MkdirAll(filepath.Join(f.home, "Library", "Mail", "V9"), 0o700); err != nil {
		f.t.Fatal(err)
	}
	f.run(f.sql.String())
	s, err := Open(f.home)
	if err != nil {
		f.t.Fatal(err)
	}
	s.now = func() time.Time { return noon }
	f.t.Cleanup(func() { _ = s.Close() })
	return s
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func ids(items []Summary) []int64 {
	var out []int64
	for _, m := range items {
		out = append(out, m.ID)
	}
	return out
}

func ptr(b bool) *bool { return &b }

func TestMailboxRoles(t *testing.T) {
	s := newFixture(t, true).open()
	got, err := s.Mailboxes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		name string
		role Role
	}{{"INBOX", RoleInbox}, {"Sent Messages", RoleSent}, {"Drafts", RoleDrafts}, {"Deleted Messages", RoleTrash},
		{"Junk", RoleJunk}, {"Archive", RoleArchive}, {"Work/Projects X", RoleOther}, {"[Gmail]/All Mail", RoleOther}}
	if len(got) != len(want) {
		t.Fatalf("got %d mailboxes", len(got))
	}
	for i, w := range want {
		if got[i].Name != w.name || got[i].Role != w.role || got[i].Account != acct || got[i].Unread != 3 || got[i].Total != 10 {
			t.Errorf("mailbox %d = %+v, want %+v", i, got[i], w)
		}
	}
}

func TestMailboxesFlagOnlyLocalURLsAsLocal(t *testing.T) {
	f := newFixture(t, true)
	f.sql.WriteString(`INSERT INTO mailboxes VALUES(20,'local://` + acct + `/Archive',1,0);
INSERT INTO mailboxes VALUES(21,'ews://` + acct + `/Inbox',1,0);
`)
	got, err := f.open().Mailboxes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	local := map[int64]bool{}
	for _, b := range got {
		local[b.ID] = b.Local
	}
	for id, want := range map[int64]bool{1: false, 7: false, 20: true, 21: false} {
		if local[id] != want {
			t.Errorf("mailbox %d: Local = %v, want %v", id, local[id], want)
		}
	}
}

func TestSearchFilters(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, from: "ann@example.com", fromName: "Ann Lee", to: []string{"bob@example.com"}, subject: "Lunch plans", summary: "noodles", date: noon.Add(-1 * time.Hour), read: true})
	f.add(msg{id: 2, from: "carl@example.org", to: []string{"dee@example.org"}, subject: "Invoice", summary: "pay soon", date: noon.Add(-48 * time.Hour), flagged: true, att: true, box: 6})
	f.add(msg{id: 3, from: "ann@example.com", to: []string{"bob@example.com"}, subject: "Re: Lunch plans", summary: "rice", date: noon.Add(-72 * time.Hour)})
	s := f.open()
	ctx := context.Background()
	cases := []struct {
		name string
		q    Query
		want []int64
	}{
		{"all newest first", Query{}, []int64{1, 2, 3}},
		{"from address", Query{From: "carl@"}, []int64{2}},
		{"from display name", Query{From: "ann lee"}, []int64{1}},
		{"to", Query{To: "dee@"}, []int64{2}},
		{"subject", Query{Subject: "lunch"}, []int64{1, 3}},
		{"text in summary", Query{Text: "noodles"}, []int64{1}},
		{"text in recipient", Query{Text: "dee@example.org"}, []int64{2}},
		{"text in sender", Query{Text: "carl"}, []int64{2}},
		{"unread", Query{Unread: ptr(true)}, []int64{2, 3}},
		{"read", Query{Unread: ptr(false)}, []int64{1}},
		{"flagged", Query{Flagged: ptr(true)}, []int64{2}},
		{"not flagged", Query{Flagged: ptr(false)}, []int64{1, 3}},
		{"since", Query{Since: noon.Add(-50 * time.Hour)}, []int64{1, 2}},
		{"before", Query{Before: noon.Add(-50 * time.Hour)}, []int64{3}},
		{"mailbox", Query{MailboxIDs: []int64{6}}, []int64{2}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := s.Search(ctx, c.q)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(p.Items); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
	p, _ := s.Search(ctx, Query{Subject: "invoice"})
	m := p.Items[0]
	if !m.HasAttachments || !m.Unread || !m.Flagged || m.Mailbox != "Archive" || m.From != "carl@example.org" ||
		!slices.Equal(m.To, []string{"dee@example.org"}) || m.Snippet != "pay soon" || !m.Date.Equal(noon.Add(-48*time.Hour)) {
		t.Errorf("summary = %+v", m)
	}
}

func TestSearchEscapesLikeWildcards(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "100% sure"})
	f.add(msg{id: 2, subject: "a_b"})
	f.add(msg{id: 3, subject: "axb"})
	f.add(msg{id: 4, subject: `back\slash`})
	s := f.open()
	for sub, want := range map[string][]int64{"%": {1}, "_": {2}, "a_b": {2}, `\`: {4}} {
		p, err := s.Search(context.Background(), Query{Subject: sub})
		if err != nil {
			t.Fatal(err)
		}
		if got := ids(p.Items); !slices.Equal(got, want) {
			t.Errorf("subject %q: got %v, want %v", sub, got, want)
		}
	}
}

func TestSearchTreatsHostileTextAsData(t *testing.T) {
	f := newFixture(t, true)
	hostile := `x'); DROP TABLE messages;-- "quoted"`
	f.add(msg{id: 1, subject: hostile, from: `o'brien@example.com`})
	f.add(msg{id: 2, subject: "plain"})
	s := f.open()
	ctx := context.Background()
	for _, qy := range []Query{{Subject: hostile}, {Text: hostile}, {From: "o'brien"}} {
		p, err := s.Search(ctx, qy)
		if err != nil || !slices.Equal(ids(p.Items), []int64{1}) {
			t.Errorf("query %+v: %v %v", qy, ids(p.Items), err)
		}
	}
	p, err := s.Search(ctx, Query{Subject: "' OR '1'='1"})
	if err != nil || len(p.Items) != 0 {
		t.Errorf("injection matched %v %v", ids(p.Items), err)
	}
	if p, _ := s.Search(ctx, Query{}); len(p.Items) != 2 {
		t.Error("messages table damaged")
	}
}

func TestSearchPages(t *testing.T) {
	f := newFixture(t, true)
	for i := int64(1); i <= 5; i++ {
		d := noon.Add(-time.Duration(i/2) * time.Hour) // ties on date
		f.add(msg{id: i, subject: "s", date: d})
	}
	s := f.open()
	var got []int64
	cursor := ""
	for range 5 {
		p, err := s.Search(context.Background(), Query{Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ids(p.Items)...)
		if cursor = p.NextCursor; cursor == "" {
			break
		}
	}
	if want := []int64{1, 3, 2, 5, 4}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if _, err := s.Search(context.Background(), Query{Cursor: "!!"}); err == nil {
		t.Error("bad cursor accepted")
	}
}

func TestSearchTextScansBodiesWithinCap(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "a", body: "the needle is here", date: noon.Add(-3 * time.Hour)})
	f.add(msg{id: 2, subject: "b", body: "nothing", date: noon.Add(-2 * time.Hour)})
	f.add(msg{id: 3, subject: "c", body: "nothing", date: noon.Add(-1 * time.Hour)})
	f.add(msg{id: 4, subject: "needle in subject", date: noon})
	s := f.open()
	ctx := context.Background()

	p, err := s.Search(ctx, Query{Text: "NEEDLE"})
	if err != nil || p.Partial || !slices.Equal(ids(p.Items), []int64{4, 1}) {
		t.Fatalf("full scan: %v partial=%v %v", ids(p.Items), p.Partial, err)
	}

	s.maxScan = 2
	p, err = s.Search(ctx, Query{Text: "needle"})
	if err != nil || !p.Partial || !slices.Equal(ids(p.Items), []int64{4}) || p.NextCursor == "" {
		t.Fatalf("capped scan: %v partial=%v cursor=%q %v", ids(p.Items), p.Partial, p.NextCursor, err)
	}
	p, err = s.Search(ctx, Query{Text: "needle", Cursor: p.NextCursor})
	if err != nil || !slices.Equal(ids(p.Items), []int64{1}) {
		t.Fatalf("next page: %v %v", ids(p.Items), err)
	}

	s.maxScan = 200
	dead, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Search(dead, Query{Text: "needle"}); err == nil {
		t.Error("cancelled search returned no error")
	}
}

func TestMessageRead(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, from: "ann@example.com", to: []string{"bob@example.com"}, subject: "Hi", summary: "s", body: "Hello Bob.", read: true})
	f.add(msg{id: 2, subject: "header only", to: []string{"x@example.com", "y@example.com"}})
	s := f.open()
	ctx := context.Background()
	m, err := s.Message(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !m.BodyAvailable || !strings.Contains(m.Text, "Hello Bob.") || m.Subject != "Hi" || m.Unread || !slices.Equal(m.To, []string{"bob@example.com"}) {
		t.Errorf("message = %+v", m)
	}
	h, err := s.Message(ctx, 2)
	if err != nil || h.BodyAvailable || len(h.To) != 2 {
		t.Errorf("header-only = %+v %v", h, err)
	}
	if _, err := s.Message(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("err = %v", err)
	}
	raw, err := s.Raw(ctx, 1)
	if err != nil || !strings.HasPrefix(string(raw), "From: ann@example.com") {
		t.Errorf("raw = %q %v", raw, err)
	}
}

func TestThreadAcrossMailboxes(t *testing.T) {
	for _, withConv := range []bool{true, false} {
		t.Run(fmt.Sprintf("conversation column %v", withConv), func(t *testing.T) {
			f := newFixture(t, withConv)
			f.add(msg{id: 1, subject: "Plan", conv: 7, date: noon.Add(-3 * time.Hour)})
			f.add(msg{id: 2, subject: "Plan", conv: 7, box: 2, date: noon.Add(-2 * time.Hour)}) // own reply in Sent
			f.add(msg{id: 3, subject: "Other", conv: 8, date: noon.Add(-1 * time.Hour)})
			f.add(msg{id: 4, subject: "Plan", conv: 7, date: noon})
			s := f.open()
			th, err := s.Thread(context.Background(), 4)
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(th); !slices.Equal(got, []int64{1, 2, 4}) {
				t.Errorf("thread = %v", got)
			}
			if _, err := s.Thread(context.Background(), 99); !errors.Is(err, ErrNotFound) {
				t.Errorf("err = %v", err)
			}
		})
	}
}

const mixedHead = "From: a@example.com\r\nSubject: files\r\nContent-Type: multipart/mixed; boundary=\"b\"\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nSee file.\r\n--b\r\n"

func TestAttachments(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "full", raw: mixedHead +
		"Content-Type: text/plain; name=\"note.txt\"\r\nContent-Disposition: attachment; filename=\"note.txt\"\r\nContent-Transfer-Encoding: base64\r\n\r\naGVsbG8gd29ybGQ=\r\n--b--\r\n"})
	partialRaw := mixedHead + "Content-Type: text/plain; name=\"note.txt\"\r\nContent-Disposition: attachment; filename=\"note.txt\"\r\nContent-Transfer-Encoding: base64\r\n\r\n\r\n--b--\r\n"
	f.add(msg{id: 2, subject: "partial", partial: true, raw: partialRaw})
	f.add(msg{id: 3, subject: "partial missing", partial: true, raw: partialRaw})
	dir := filepath.Join(f.home, "Library", "Mail", "V10", acct, "INBOX.mbox", "UUID", "Data")
	f.write(filepath.Join(dir, "Attachments", "2", "2", "note.txt"), "stored elsewhere")
	s := f.open()
	ctx := context.Background()

	r, err := s.Attachment(ctx, 1, 0)
	if err != nil || r.Kind != attach.Text || r.Text != "hello world" || r.Name != "note.txt" {
		t.Errorf("full = %+v %v", r, err)
	}
	r, err = s.Attachment(ctx, 2, 0)
	if err != nil || r.Text != "stored elsewhere" {
		t.Errorf("partial = %+v %v", r, err)
	}
	r, err = s.Attachment(ctx, 3, 0)
	if err != nil || r.Kind != attach.Other || r.Note != "not downloaded" || r.Name != "note.txt" || r.MIME != "text/plain" {
		t.Errorf("not downloaded = %+v %v", r, err)
	}
	if _, err := s.Attachment(ctx, 1, 5); err == nil {
		t.Error("bad index accepted")
	}
	for id, want := range map[int64]string{1: "hello world", 2: "stored elsewhere"} {
		data, name, err := s.AttachmentBytes(ctx, id, 0)
		if err != nil || string(data) != want || name != "note.txt" {
			t.Errorf("bytes of %d = %q %q %v", id, data, name, err)
		}
	}
	if _, _, err := s.AttachmentBytes(ctx, 3, 0); !errors.Is(err, ErrNotDownloaded) {
		t.Errorf("not downloaded bytes: %v", err)
	}
	if _, _, err := s.AttachmentBytes(ctx, 1, 5); !errors.Is(err, ErrNoAttachment) {
		t.Errorf("bad index bytes: %v", err)
	}
	for id, want := range map[int64]bool{1: true, 2: true, 3: false} {
		m, err := s.Message(ctx, id)
		if err != nil || len(m.Attachments) != 1 || m.Attachments[0].Available != want {
			t.Errorf("message %d attachments = %+v %v", id, m.Attachments, err)
		}
	}
}

func TestNewSince(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "too old", date: noon.Add(-30 * time.Hour)})
	f.add(msg{id: 2, subject: "a", date: noon.Add(-5 * time.Hour)})
	f.add(msg{id: 3, subject: "sent", box: 2, date: noon.Add(-4 * time.Hour)})
	f.add(msg{id: 4, subject: "draft", box: 3})
	f.add(msg{id: 5, subject: "trash", box: 4})
	f.add(msg{id: 6, subject: "junk", box: 5})
	f.add(msg{id: 7, subject: "b", box: 6, date: noon.Add(-3 * time.Hour)})
	f.add(msg{id: 8, subject: "c", box: 7, date: noon.Add(-2 * time.Hour)})
	s := f.open()
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	p, err := s.NewSince(ctx, markers, 2)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2, 7}) || !p.More {
		t.Fatalf("first = %v more=%v %v", ids(p.Items), p.More, err)
	}
	if pos, ok, _ := markers.Get("mail"); !ok || pos.ID != 7 {
		t.Fatalf("marker = %+v", pos)
	}
	p, err = s.NewSince(ctx, markers, 2)
	if err != nil || !slices.Equal(ids(p.Items), []int64{8}) || p.More {
		t.Fatalf("second = %v more=%v %v", ids(p.Items), p.More, err)
	}
	p, err = s.NewSince(ctx, markers, 2)
	if err != nil || len(p.Items) != 0 {
		t.Fatalf("third = %v %v", ids(p.Items), err)
	}
	if pos, _, _ := markers.Get("mail"); pos.ID != 8 {
		t.Errorf("marker moved on an empty call: %+v", pos)
	}
}

func TestNewSinceRemembersAFirstCallThatFoundNothing(t *testing.T) {
	old := msg{id: 1, subject: "ancient", date: noon.Add(-30 * time.Hour)}
	f := newFixture(t, true)
	f.add(old)
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if p, err := f.open().NewSince(ctx, markers, 5); err != nil || len(p.Items) != 0 {
		t.Fatalf("first = %v %v", ids(p.Items), err)
	}
	f = newFixture(t, true)
	f.add(old)
	f.add(msg{id: 2, subject: "soon after", read: true, date: noon.Add(2 * time.Hour)})
	s := f.open()
	s.now = func() time.Time { return noon.Add(7 * 24 * time.Hour) }
	if p, err := s.NewSince(ctx, markers, 5); err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Errorf("a week later = %v %v", ids(p.Items), err)
	}
}

func TestSearchMailboxIncludesLabelledMessages(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "gmail inbox", box: 8, labels: []int64{1}, date: noon.Add(-1 * time.Hour)})
	f.add(msg{id: 2, subject: "gmail sent", box: 8, labels: []int64{2}, date: noon.Add(-2 * time.Hour)})
	f.add(msg{id: 3, subject: "inbox and also labelled inbox", box: 1, labels: []int64{1}, date: noon.Add(-3 * time.Hour)})
	f.add(msg{id: 4, subject: "plain icloud inbox", box: 1, date: noon.Add(-4 * time.Hour)})
	f.add(msg{id: 5, subject: "gmail inbox and sent", box: 8, labels: []int64{1, 2}, date: noon.Add(-5 * time.Hour)})
	s := f.open()
	cases := []struct {
		name  string
		boxes []int64
		want  []int64
	}{
		{"stored, labelled or both, each once", []int64{1}, []int64{1, 3, 4, 5}},
		{"several mailboxes list a message once", []int64{1, 2}, []int64{1, 2, 3, 4, 5}},
		{"stored mailbox still matches", []int64{8}, []int64{1, 2, 5}},
		{"unlabelled mailbox", []int64{6}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := s.Search(context.Background(), Query{MailboxIDs: c.boxes})
			if err != nil {
				t.Fatal(err)
			}
			if got := ids(p.Items); !slices.Equal(got, c.want) {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}

// dbOnlyCtx lets the database run but reports a cancelled context to everything else, as a call
// whose time ran out just after its query. Done never closes, so nothing is interrupted.
type dbOnlyCtx struct{ context.Context }

func (dbOnlyCtx) Err() error {
	if pc, _, _, ok := runtime.Caller(1); ok && strings.Contains(runtime.FuncForPC(pc).Name(), "/sqlite.") {
		return nil
	}
	return context.Canceled
}

func TestNewSinceDoesNotMoveTheMarkerWhenTheCallEndsBeforeItReturns(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 2, subject: "a", date: noon.Add(-5 * time.Hour)})
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.open().NewSince(dbOnlyCtx{context.Background()}, markers, 5); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if pos, ok, _ := markers.Get("mail"); ok {
		t.Errorf("the marker moved to %+v past mail that was not returned", pos)
	}
}

func TestNewSinceSkipsLabelledSentAndJunk(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "gmail inbox", box: 8, labels: []int64{1}, date: noon.Add(-6 * time.Hour)})
	f.add(msg{id: 2, subject: "gmail sent", box: 8, labels: []int64{2}, date: noon.Add(-5 * time.Hour)})
	f.add(msg{id: 3, subject: "gmail spam", box: 8, labels: []int64{5}, date: noon.Add(-4 * time.Hour)})
	f.add(msg{id: 4, subject: "gmail trash", box: 8, labels: []int64{4}, date: noon.Add(-3 * time.Hour)})
	f.add(msg{id: 5, subject: "gmail draft", box: 8, labels: []int64{3}, date: noon.Add(-2 * time.Hour)})
	f.add(msg{id: 6, subject: "gmail unlabelled", box: 8, date: noon.Add(-1 * time.Hour)})
	f.add(msg{id: 7, subject: "icloud inbox", box: 1, date: noon.Add(-30 * time.Minute)})
	s := f.open()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.NewSince(context.Background(), markers, 10)
	if err != nil || !slices.Equal(ids(p.Items), []int64{1, 6, 7}) {
		t.Fatalf("got %v %v", ids(p.Items), err)
	}
}

func TestDataFolders(t *testing.T) {
	for _, c := range []struct {
		id   int64
		want []string
	}{
		{1, nil},
		{999, nil},
		{1000, []string{"1"}},
		{49123, []string{"9", "4"}},
		{123456, []string{"3", "2", "1"}},
		{1020304, []string{"0", "2", "0", "1"}},
	} {
		if got := dataFolders(c.id); !slices.Equal(got, c.want) {
			t.Errorf("dataFolders(%d) = %v, want %v", c.id, got, c.want)
		}
	}
}

func TestMessageFileLookup(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 5, body: "small"})
	f.add(msg{id: 123456, body: "deep"})
	f.add(msg{id: 7, body: "odd place", elsewhere: true})
	f.add(msg{id: 8, body: "partial", partial: true})
	f.add(msg{id: 9})
	s := f.open()
	ctx := context.Background()
	for _, c := range []struct {
		id      int64
		suffix  string
		partial bool
		missing bool
	}{
		{5, filepath.Join("Data", "Messages", "5.emlx"), false, false},
		{123456, filepath.Join("Data", "3", "2", "1", "Messages", "123456.emlx"), false, false},
		{7, filepath.Join("Data", "1", "2", "Messages", "7.emlx"), false, false},
		{8, filepath.Join("Data", "Messages", "8.partial.emlx"), true, false},
		{9, "", false, true},
	} {
		url := "imap://" + acct + "/INBOX"
		p, partial, err := s.emlxPath(ctx, nil, c.id, url)
		if c.missing {
			if !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("id %d: err = %v", c.id, err)
			}
			continue
		}
		if err != nil || !strings.HasSuffix(p, c.suffix) || partial != c.partial {
			t.Errorf("id %d: %q %v %v", c.id, p, partial, err)
		}
	}
	if _, _, err := s.emlxPath(ctx, nil, 5, "imap://"+acct+"/..%2F..%2Fx"); err == nil {
		t.Error("path escaping the mailbox folder accepted")
	}
}

func TestMessageFileWalkStopsWithContext(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 7, body: "odd place", elsewhere: true})
	s := f.open()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.emlxPath(ctx, nil, 7, "imap://"+acct+"/INBOX"); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestAttachmentStoredBesideMessageListsItsFileSize(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 2, subject: "partial", partial: true, raw: mixedHead +
		"Content-Type: application/pdf; name=\"a.pdf\"\r\nContent-Disposition: attachment; filename=\"a.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n\r\n--b--\r\n"})
	dir := filepath.Join(f.home, "Library", "Mail", "V10", acct, "INBOX.mbox", "UUID", "Data")
	f.write(filepath.Join(dir, "Attachments", "2", "2", "a.pdf"), "%PDF-1.4 stand-in")
	m, err := f.open().Message(context.Background(), 2)
	if err != nil || len(m.Attachments) != 1 || !m.Attachments[0].Available || m.Attachments[0].Size != len("%PDF-1.4 stand-in") {
		t.Errorf("attachments = %+v %v", m.Attachments, err)
	}
}

func TestAnAttachedMailKeptAsAStubHasTheSizeOfItsStoredFile(t *testing.T) {
	raw := mixedHead + "Content-Type: message/rfc822\r\nContent-Disposition: attachment; filename=\"original.eml\"\r\n\r\n" +
		"--i\r\nContent-Type: text/plain\r\n\r\n\r\n--i--\r\n\r\n--b--\r\n"
	f := newFixture(t, true)
	f.add(msg{id: 2, subject: "stored", partial: true, raw: raw})
	f.add(msg{id: 3, subject: "not stored", partial: true, raw: raw})
	stored := "Subject: theirs\r\n\r\nstranger's words\r\n"
	dir := filepath.Join(f.home, "Library", "Mail", "V10", acct, "INBOX.mbox", "UUID", "Data")
	f.write(filepath.Join(dir, "Attachments", "2", "2", "original.eml"), stored)
	s := f.open()
	ctx := context.Background()
	for id, size := range map[int64]int{2: len(stored), 3: 0} {
		m, err := s.Message(ctx, id)
		if err != nil || len(m.Attachments) != 1 {
			t.Fatalf("%d: %+v %v", id, m.Attachments, err)
		}
		if a := m.Attachments[0]; a.Size != size || a.Available != (size > 0) {
			t.Errorf("%d: %+v", id, a)
		}
		if m.Text != "See file." || !m.HasAttachments || m.AttachedMails != 1 {
			t.Errorf("%d: text %q, has attachments %v, attached mails %d", id, m.Text, m.HasAttachments, m.AttachedMails)
		}
	}
	if data, _, err := s.AttachmentBytes(ctx, 2, 0); err != nil || string(data) != stored {
		t.Errorf("stored: %q %v", data, err)
	}
	if _, _, err := s.AttachmentBytes(ctx, 3, 0); !errors.Is(err, ErrNotDownloaded) {
		t.Errorf("not stored: %v", err)
	}
	p, err := s.Search(ctx, Query{Text: "See file"})
	if err != nil || len(p.Items) != 2 {
		t.Errorf("search: %v %v", ids(p.Items), err)
	}
}

func TestSearchFindsTextInsideAnAttachedMail(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "a", raw: mixedHead + "Content-Type: message/rfc822\r\n\r\nSubject: theirs\r\n\r\nthe needle\r\n--b--\r\n"})
	p, err := f.open().Search(context.Background(), Query{Text: "needle"})
	if err != nil || !slices.Equal(ids(p.Items), []int64{1}) {
		t.Errorf("got %v %v", ids(p.Items), err)
	}
}

func TestEachPartOpensItsOwnStoredFile(t *testing.T) {
	missing := func(name string) string {
		return "Content-Type: text/plain; name=\"" + name + "\"\r\nContent-Disposition: attachment; filename=\"" + name + "\"\r\nContent-Transfer-Encoding: base64\r\n\r\n\r\n"
	}
	f := newFixture(t, true)
	f.add(msg{id: 2, subject: "nested", partial: true, raw: "Subject: nested\r\nContent-Type: multipart/mixed; boundary=\"b\"\r\n\r\n" +
		"--b\r\nContent-Type: multipart/related; boundary=\"r\"\r\n\r\n--r\r\nContent-Type: text/html\r\n\r\n<p>Hi</p>\r\n--r\r\n" + missing("logo.txt") + "--r--\r\n" +
		"--b\r\n" + missing("invoice.txt") +
		"--b\r\n" + missing("gone.txt") +
		"--b\r\nContent-Type: message/rfc822\r\n\r\nSubject: inner\r\nContent-Type: multipart/mixed; boundary=\"i\"\r\n\r\n--i\r\nContent-Type: text/plain\r\n\r\ninner\r\n--i\r\n" + missing("inner.txt") + "--i--\r\n" +
		"--b--\r\n"})
	f.add(msg{id: 3, subject: "single", partial: true, raw: "Subject: single\r\n" + missing("only.txt")})
	atts := filepath.Join(f.home, "Library", "Mail", "V10", acct, "INBOX.mbox", "UUID", "Data", "Attachments")
	// Mail leaves the message itself out of a part's number: the logo is 1.2 and the invoice 2.
	f.write(filepath.Join(atts, "2", "1.2", "logo.txt"), "logo")
	f.write(filepath.Join(atts, "2", "2", "invoice.txt"), "invoice")
	f.write(filepath.Join(atts, "2", "1.3", "other.txt"), "not gone.txt")
	f.write(filepath.Join(atts, "2", "4.1.2", "other.txt"), "not inner.txt")
	f.write(filepath.Join(atts, "3", "1", "only.txt"), "only")
	s := f.open()
	ctx := context.Background()

	m, err := s.Message(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"logo.txt": "logo", "invoice.txt": "invoice", "gone.txt": "", "inner.txt": ""}
	seen := 0
	for _, a := range m.Attachments {
		w, ok := want[a.Name]
		if !ok {
			continue
		}
		seen++
		data, _, err := s.AttachmentBytes(ctx, 2, a.Index)
		if string(data) != w || a.Available != (w != "") || (w == "") != errors.Is(err, ErrNotDownloaded) {
			t.Errorf("%s: %q, available %v, %v; want %q", a.Name, data, a.Available, err, w)
		}
	}
	if seen != len(want) {
		t.Errorf("listed %+v", m.Attachments)
	}
	if data, _, err := s.AttachmentBytes(ctx, 3, 0); err != nil || string(data) != "only" {
		t.Errorf("single part: %q %v", data, err)
	}
}

func TestOverlappingNewSinceCallsNeverRepeatAMessage(t *testing.T) {
	f := newFixture(t, true)
	for i := int64(1); i <= 30; i++ {
		f.add(msg{id: i, subject: "m", date: noon.Add(-time.Duration(40-i) * time.Minute)})
	}
	s := f.open()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for {
				p, err := s.NewSince(context.Background(), markers, 1)
				if err != nil || len(p.Items) == 0 {
					return
				}
				mu.Lock()
				seen[p.Items[0].ID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if len(seen) != 30 {
		t.Fatalf("saw %d of 30", len(seen))
	}
	for id, n := range seen {
		if n != 1 {
			t.Fatalf("message %d returned %d times", id, n)
		}
	}
}

func TestNewSinceIgnoresAnOldMessageMailMovedToANewRowID(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "first", date: noon.Add(-5 * time.Hour)})
	f.add(msg{id: 2, subject: "second", date: noon.Add(-2 * time.Hour)})
	s := f.open()
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.NewSince(ctx, markers, 10); err != nil || len(p.Items) != 2 {
		t.Fatalf("first = %v %v", ids(p.Items), err)
	}
	// Archiving gives a two-year-old message a new row id and keeps its date.
	f2 := newFixture(t, true)
	f2.add(msg{id: 1, subject: "first", date: noon.Add(-5 * time.Hour)})
	f2.add(msg{id: 2, subject: "second", date: noon.Add(-2 * time.Hour)})
	f2.add(msg{id: 3, subject: "archived", box: 6, read: true, date: noon.Add(-2 * 365 * 24 * time.Hour)})
	f2.add(msg{id: 4, subject: "fresh", date: noon.Add(-30 * time.Minute)})
	s2 := f2.open()
	p, err := s2.NewSince(ctx, markers, 10)
	if err != nil || !slices.Equal(ids(p.Items), []int64{4}) {
		t.Fatalf("after = %v %v", ids(p.Items), err)
	}
}

func TestNewSinceKeepsAMessageDatedBeforeAnEarlierPagesLastOne(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "recent", date: noon.Add(-time.Hour)})
	f.add(msg{id: 2, subject: "older", date: noon.Add(-60 * time.Hour)})
	s := f.open()
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := markers.Set("mail", marker.Position{Time: noon.Add(-48 * time.Hour), ID: 0}); err != nil {
		t.Fatal(err)
	}
	p, err := s.NewSince(ctx, markers, 1)
	if err != nil || !slices.Equal(ids(p.Items), []int64{1}) || !p.More {
		t.Fatalf("first = %v more=%v %v", ids(p.Items), p.More, err)
	}
	p, err = s.NewSince(ctx, markers, 1)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Fatalf("second = %v %v", ids(p.Items), err)
	}
}

func TestNewSinceDeliversMailAnAccountSyncedHoursLate(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "first", date: noon.Add(-time.Hour)})
	s := f.open()
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if p, err := s.NewSince(ctx, markers, 10); err != nil || len(p.Items) != 1 {
		t.Fatalf("first = %v %v", ids(p.Items), err)
	}
	f2 := newFixture(t, true)
	f2.add(msg{id: 1, subject: "first", date: noon.Add(-time.Hour)})
	f2.add(msg{id: 2, subject: "late", box: 6, date: noon.Add(-10 * time.Hour)})
	p, err := f2.open().NewSince(ctx, markers, 10)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Fatalf("after = %v %v", ids(p.Items), err)
	}
}

func TestNewSinceDeliversUnreadMailDatedMoreThanADayBeforeThePosition(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "first", date: noon.Add(-time.Hour)})
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if p, err := f.open().NewSince(ctx, markers, 10); err != nil || len(p.Items) != 1 {
		t.Fatalf("first = %v %v", ids(p.Items), err)
	}
	// An account that stopped syncing for over a day brings mail with new row ids and old dates.
	f2 := newFixture(t, true)
	f2.add(msg{id: 1, subject: "first", date: noon.Add(-time.Hour)})
	f2.add(msg{id: 2, subject: "very late", box: 6, date: noon.Add(-30 * time.Hour)})
	p, err := f2.open().NewSince(ctx, markers, 10)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Fatalf("after = %v %v", ids(p.Items), err)
	}
}

func TestOpeningALargeAttachmentDecodesTheMessageOnce(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 2<<20/16)
	enc := base64.StdEncoding.EncodeToString(payload)
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "big", raw: mixedHead +
		"Content-Type: application/zip\r\nContent-Disposition: attachment; filename=\"a.zip\"\r\nContent-Transfer-Encoding: base64\r\n\r\n" + enc + "\r\n--b--\r\n"})
	s := f.open()
	ctx := context.Background()
	var data []byte
	var err error
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	data, _, err = s.AttachmentBytes(ctx, 1, 0)
	runtime.ReadMemStats(&after)
	if err != nil || !bytes.Equal(data, payload) {
		t.Fatalf("got %d bytes, %v", len(data), err)
	}
	got := after.TotalAlloc - before.TotalAlloc
	t.Logf("allocated %d KB for a %d KB message", got>>10, len(enc)>>10)
	// The file once, its decoded part once, and the small amount left over.
	if limit := uint64(len(enc)+len(payload)) * 3 / 2; got > limit {
		t.Errorf("allocated %d KB, want under %d KB", got>>10, limit>>10)
	}
}

func TestNewSinceLateUnreadMailWithAnOldDateDoesNotWidenTheWindow(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "delivered", read: true, date: noon.Add(-1 * time.Hour)})
	f.add(msg{id: 2, subject: "late unread", date: noon.Add(-21 * 24 * time.Hour)})
	f.add(msg{id: 3, subject: "archived long ago", read: true, date: noon.Add(-10 * 24 * time.Hour)})
	s := f.open()
	ctx := context.Background()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := markers.Set("mail", marker.Position{Time: noon.Add(-1 * time.Hour), ID: 1}); err != nil {
		t.Fatal(err)
	}

	p, err := s.NewSince(ctx, markers, 5)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Fatalf("first = %v %v", ids(p.Items), err)
	}
	p, err = s.NewSince(ctx, markers, 5)
	if err != nil || len(p.Items) != 0 {
		t.Fatalf("a read message older than the window was reported: %v %v", ids(p.Items), err)
	}
}

func TestNewSinceMessageDatedInTheFutureDoesNotPushTheMarkerPastNow(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "delivered", read: true, date: noon.Add(-1 * time.Hour)})
	f.add(msg{id: 2, subject: "skewed clock", date: noon.Add(30 * 24 * time.Hour)})
	s := f.open()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := markers.Set("mail", marker.Position{Time: noon.Add(-1 * time.Hour), ID: 1}); err != nil {
		t.Fatal(err)
	}
	p, err := s.NewSince(context.Background(), markers, 5)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Fatalf("got %v %v", ids(p.Items), err)
	}
	if pos, _, _ := markers.Get("mail"); pos.Time.After(noon) {
		t.Errorf("marker time %v is past now", pos.Time)
	}
}

func TestNewSinceMarkerStoredInTheFutureStillReportsRecentReadMail(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "before the marker", read: true, date: noon.Add(-5 * time.Hour)})
	f.add(msg{id: 2, subject: "recent", read: true, date: noon.Add(-3 * time.Hour)})
	s := f.open()
	markers, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := markers.Set("mail", marker.Position{Time: noon.Add(48 * time.Hour), ID: 1}); err != nil {
		t.Fatal(err)
	}
	p, err := s.NewSince(context.Background(), markers, 5)
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Fatalf("got %v %v", ids(p.Items), err)
	}
	if pos, _, _ := markers.Get("mail"); pos.Time.After(noon) {
		t.Errorf("marker time %v is past now", pos.Time)
	}
}

func TestOpeningAnAttachmentThatDoesNotDecodeToItsEndSaysSo(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, raw: mixedHead + "Content-Type: text/plain\r\nContent-Disposition: attachment; filename=a.txt\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n\r\nfirst\r\nbad =\rbyte\r\nlast\r\n--b\r\n" +
		"Content-Type: text/plain\r\nContent-Disposition: attachment; filename=b.txt\r\n\r\nwhole\r\n--b--\r\n"})
	s := f.open()
	for index, cut := range []bool{true, false} {
		res, err := s.Attachment(context.Background(), 1, index)
		if err != nil || strings.Contains(res.Note, "cut short") != cut {
			t.Errorf("attachment %d: note %q, %v", index, res.Note, err)
		}
	}
}
