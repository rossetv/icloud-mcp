package messages

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/marker"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

var sender *Sender

func TestMain(m *testing.M) {
	code := 0
	osa.RunMain(func() {
		var err error
		sender, err = NewSender() // compiled only, never called
		if err != nil {
			println("compile:", err.Error())
			code = 1
			return
		}
		code = m.Run()
	})
	os.Exit(code)
}

var base = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

func ticks(t time.Time, unit int64) int64 {
	return (t.Unix()-appleBase)*unit + int64(t.Nanosecond())*unit/1_000_000_000
}

func blob(text string) []byte {
	b := []byte("\x04\x0bstreamtyped\x81\xe8\x03\x84\x01@\x84\x84\x84\x12NSAttributedString\x00\x84\x84\x08NSObject\x00\x85\x92\x84\x84\x84\x08NSString\x01\x94\x84\x01+")
	switch n := len(text); {
	case n < 0x80:
		b = append(b, byte(n))
	case n < 0x10000:
		b = append(b, 0x81, byte(n), byte(n>>8))
	default:
		b = append(b, 0x82, byte(n), byte(n>>8), byte(n>>16), byte(n>>24))
	}
	return append(append(b, text...), "\x86\x84\x02iI\x01"...)
}

const schema = `
create table handle(ROWID integer primary key, id text);
create table chat(ROWID integer primary key, guid text, display_name text, service_name text, chat_identifier text);
create table message(ROWID integer primary key, text text, attributedBody blob, handle_id integer, date integer,
  is_from_me integer, is_read integer default 1, cache_has_attachments integer default 0,
  is_sent integer default 0, is_delivered integer default 0, error integer default 0, is_audio_message integer default 0, associated_message_type integer default 0, item_type integer default 0);
create table chat_message_join(chat_id integer, message_id integer);
create table chat_handle_join(chat_id integer, handle_id integer);
create table attachment(ROWID integer primary key, filename text, transfer_name text, mime_type text, total_bytes integer);
create table message_attachment_join(message_id integer, attachment_id integer);
insert into handle values (1,'+15555550101'),(2,'ann@example.com');
insert into chat values (1,'iMessage;+;chat1','Family','iMessage','chat1'),(2,'iMessage;-;+15555550101','','iMessage','+15555550101');
insert into chat_handle_join values (2,1),(2,2);
`

type msg struct {
	id, chat, handle int
	text             string
	body             []byte
	at               time.Time
	fromMe, unread   bool
	att              bool
	sent, delivered  bool
	code             int
	blankText        bool // text is '' rather than NULL
}

// newHome builds a home folder with a fixture chat.db whose dates use unit ticks per second.
func newHome(t *testing.T, unit int64, extra string, msgs ...msg) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, "Library", "Messages")
	if err := os.MkdirAll(filepath.Join(dir, "Attachments", "ab"), 0o755); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	sb.WriteString(schema + extra)
	for _, m := range msgs {
		text := "NULL"
		if m.blankText {
			text = "''"
		} else if m.text != "" {
			text = "'" + strings.ReplaceAll(m.text, "'", "''") + "'"
		}
		body := "NULL"
		if m.body != nil {
			body = "x'" + hex.EncodeToString(m.body) + "'"
		}
		b := func(v bool) int {
			if v {
				return 1
			}
			return 0
		}
		fmt.Fprintf(&sb, "insert into message(ROWID,text,attributedBody,handle_id,date,is_from_me,is_read,cache_has_attachments,is_sent,is_delivered,error) values (%d,%s,%s,%d,%d,%d,%d,%d,%d,%d,%d);\ninsert into chat_message_join values (%d,%d);\n",
			m.id, text, body, m.handle, ticks(m.at, unit), b(m.fromMe), b(!m.unread), b(m.att), b(m.sent), b(m.delivered), m.code, m.chat, m.id)
	}
	cmd := exec.Command("/usr/bin/sqlite3", filepath.Join(dir, "chat.db"))
	cmd.Stdin = strings.NewReader(sb.String())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	return home
}

func open(t *testing.T, home string) *Store {
	t.Helper()
	s, err := Open(home)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.now = func() time.Time { return base.Add(time.Hour) }
	return s
}

func std(t *testing.T) *Store {
	return open(t, newHome(t, 1_000_000_000, "",
		msg{id: 1, chat: 1, handle: 1, text: "first", at: base},
		msg{id: 2, chat: 1, text: "mine", at: base.Add(time.Minute), fromMe: true},
		msg{id: 3, chat: 1, handle: 2, text: "100%_done \\ ok", at: base.Add(2 * time.Minute)},
		msg{id: 4, chat: 2, handle: 1, body: blob("Hello Needle"), at: base.Add(3 * time.Minute), unread: true},
		msg{id: 5, chat: 2, handle: 1, text: "100 done", at: base.Add(4 * time.Minute), unread: true},
	))
}

func TestChatsNewestFirstWithNamesAndUnread(t *testing.T) {
	s := std(t)
	p, err := s.Chats(context.Background(), 1, "")
	if err != nil || len(p.Chats) != 1 || p.Next == "" {
		t.Fatalf("%v %+v", err, p)
	}
	c := p.Chats[0]
	if c.ID != 2 || c.Name != "+15555550101, ann@example.com" || c.Unread != 2 || !c.LastActivity.Equal(base.Add(4*time.Minute)) {
		t.Fatalf("%+v", c)
	}
	p2, err := s.Chats(context.Background(), 1, p.Next)
	if err != nil || len(p2.Chats) != 1 || p2.Chats[0].Name != "Family" || p2.Next != "" {
		t.Fatalf("%v %+v", err, p2)
	}
	if _, err := s.Chats(context.Background(), 1, "x"); err == nil {
		t.Fatal("bad cursor accepted")
	}
}

func TestMessagesPageNewestFirstAndFrom(t *testing.T) {
	s := std(t)
	p, err := s.Messages(context.Background(), 1, nil, 2, "")
	if err != nil || p.Next == "" || len(p.Messages) != 2 || p.Messages[0].ID != 3 || p.Messages[1].From != "me" {
		t.Fatalf("%v %+v", err, p)
	}
	before := p.Messages[1].Date
	p, err = s.Messages(context.Background(), 1, &before, 2, "")
	if err != nil || p.Next != "" || len(p.Messages) != 1 || p.Messages[0].Text != "first" || p.Messages[0].From != "+15555550101" {
		t.Fatalf("%v %+v", err, p)
	}
	p, _ = s.Messages(context.Background(), 2, nil, 5, "")
	if p.Messages[1].Text != "Hello Needle" {
		t.Fatalf("attributedBody not used: %+v", p.Messages)
	}
}

func ids(ms []Message) []int64 {
	out := []int64{}
	for _, m := range ms {
		out = append(out, m.ID)
	}
	return out
}

func TestMessagesOfOneSecondAreAllPaged(t *testing.T) {
	ms := func(n int) time.Time { return base.Add(time.Duration(n) * time.Millisecond) }
	s := open(t, newHome(t, 1_000_000_000, "",
		msg{id: 1, chat: 1, handle: 1, text: "a", at: ms(200)},
		msg{id: 2, chat: 1, handle: 1, text: "b", at: ms(500)},
		msg{id: 3, chat: 1, handle: 1, text: "c", at: ms(500)},
		msg{id: 4, chat: 1, handle: 1, text: "d", at: ms(700)},
	))
	ctx := context.Background()
	var got []int64
	cursor := ""
	for range 10 {
		p, err := s.Messages(ctx, 1, nil, 1, cursor)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, ids(p.Messages)...)
		if cursor = p.Next; cursor == "" {
			break
		}
	}
	if !slices.Equal(got, []int64{4, 3, 2, 1}) {
		t.Errorf("paged %v", got)
	}
	last := ms(700)
	if p, err := s.Messages(ctx, 1, &last, 10, ""); err != nil || !slices.Equal(ids(p.Messages), []int64{3, 2, 1}) {
		t.Errorf("before the last: %v %v", err, ids(p.Messages))
	}
	if r, err := s.Search(ctx, Query{Text: "c", Since: &last}); err != nil || len(r.Messages) != 0 {
		t.Errorf("since the last: %v %v", err, ids(r.Messages))
	}
}

func TestDatesInSecondsAndNanoseconds(t *testing.T) {
	for _, unit := range []int64{1, 1_000_000_000} {
		s := open(t, newHome(t, unit, "", msg{id: 1, chat: 1, handle: 1, text: "x", at: base}))
		p, err := s.Messages(context.Background(), 1, nil, 5, "")
		if err != nil || len(p.Messages) != 1 || !p.Messages[0].Date.Equal(base) {
			t.Fatalf("unit %d: %v %+v", unit, err, p)
		}
		after := base.Add(time.Second)
		p, _ = s.Messages(context.Background(), 1, &after, 5, "")
		if len(p.Messages) != 1 {
			t.Fatalf("unit %d: before filter lost the message", unit)
		}
		p, _ = s.Messages(context.Background(), 1, &base, 5, "")
		if len(p.Messages) != 0 {
			t.Fatalf("unit %d: before filter kept a later message", unit)
		}
	}
}

func TestSearchEscapesLikeAndDecodesBodies(t *testing.T) {
	s := std(t)
	ctx := context.Background()
	r, err := s.Search(ctx, Query{Text: "100%_", Limit: 10})
	if err != nil || len(r.Messages) != 1 || r.Messages[0].ID != 3 {
		t.Fatalf("%v %+v", err, r)
	}
	if r, _ = s.Search(ctx, Query{Text: `\`, Limit: 10}); len(r.Messages) != 1 {
		t.Fatalf("backslash: %+v", r)
	}
	r, _ = s.Search(ctx, Query{Text: "needle", Limit: 10})
	if len(r.Messages) != 1 || r.Messages[0].ID != 4 || r.Next != "" {
		t.Fatalf("%+v", r)
	}
	one := int64(1)
	if r, _ = s.Search(ctx, Query{Text: "needle", ChatID: &one, Limit: 10}); len(r.Messages) != 0 {
		t.Fatalf("chat filter ignored: %+v", r)
	}
	since := base.Add(4 * time.Minute)
	if r, _ = s.Search(ctx, Query{Text: "done", Since: &since, Limit: 10}); len(r.Messages) != 1 || r.Messages[0].ID != 5 {
		t.Fatalf("since: %+v", r)
	}
	if _, err := s.Search(ctx, Query{Text: " ", Limit: 10}); err == nil {
		t.Fatal("empty search accepted")
	}
}

func TestDecodeAttributedBody(t *testing.T) {
	long := strings.Repeat("é", 200)
	huge := strings.Repeat("a", 70000)
	for _, want := range []string{"hi", long, huge} {
		if got, ok := decodeAttributedBody(blob(want)); !ok || got != want {
			t.Fatalf("len %d: ok=%v", len(want), ok)
		}
	}
	for _, bad := range [][]byte{nil, []byte("NSString"), []byte("NSString\x01+"), []byte("NSString\x01+\x05ab"), []byte("NSString+\x81\x01"), []byte("NSString+\x82\xff\xff\xff\xff"), []byte("NSString+\x02\xff\xfe")} {
		if got, ok := decodeAttributedBody(bad); ok || got != "" {
			t.Fatalf("%q decoded to %q", bad, got)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(blob("hello"))
	f.Add(voiceBlob("hello"))
	f.Add([]byte("NSString+\x82\xff\xff\xff\xff"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if s, ok := decodeAttributedBody(b); !ok && s != "" {
			t.Fatal("text without ok")
		}
		if !utf8.ValidString(voiceTranscript(b)) {
			t.Fatal("transcript is not UTF-8")
		}
	})
}

func attachHome(t *testing.T) (*Store, string) {
	extra := `
insert into attachment values (1,'~/Library/Messages/Attachments/ab/note.txt','note.txt','text/plain',5),
 (2,'~/Library/Messages/Attachments/ab/gone.png','gone.png','image/png',99),
 (3,'~/Library/Messages/Attachments/../../.ssh/id_ed25519','key','text/plain',1),
 (4,'~/Library/Messages/Attachments/ab/link.txt','link.txt','text/plain',1),
 (5,'/etc/hosts','hosts','text/plain',1),
 (6,'~/Library/Messages/Attachments/ab/pipe','pipe','text/plain',1),
 (7,'~/Library/Messages/Attachments/ab/big.bin','big.bin','application/octet-stream',12582912);
insert into message_attachment_join values (1,1),(1,2);`
	home := newHome(t, 1_000_000_000, extra, msg{id: 1, chat: 1, handle: 1, text: "pic", at: base, att: true})
	root := filepath.Join(home, "Library", "Messages", "Attachments")
	if err := os.WriteFile(filepath.Join(root, "ab", "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "ab", "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(root, "ab", "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	return open(t, home), home
}

func TestAttachmentOpensInsideFenceAndReportsMissing(t *testing.T) {
	s, _ := attachHome(t)
	ctx := context.Background()
	r, err := s.Attachment(ctx, 1)
	if err != nil || r.Text != "hello" || r.Name != "note.txt" {
		t.Fatalf("%v %+v", err, r)
	}
	r, err = s.Attachment(ctx, 2)
	if err != nil || r.Note != "not on this Mac" || r.Name != "gone.png" || r.MIME != "image/png" || r.Size != 99 {
		t.Fatalf("%v %+v", err, r)
	}
	p, _ := s.Messages(ctx, 1, nil, 5, "")
	a := p.Messages[0].Attachments
	if len(a) != 2 || !a[0].Available || a[1].Available {
		t.Fatalf("%+v", a)
	}
}

func TestAttachmentRefusesAFileThatIsNotRegular(t *testing.T) {
	s, _ := attachHome(t)
	done := make(chan error, 1)
	go func() {
		_, err := s.Attachment(context.Background(), 6)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotFile) {
			t.Fatalf("got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("opening a pipe blocked")
	}
}

func TestAttachmentRefusesPathsOutsideTheFence(t *testing.T) {
	s, _ := attachHome(t)
	for _, id := range []int64{3, 4, 5} {
		r, err := s.Attachment(context.Background(), id)
		if err == nil || r.Text != "" || strings.Contains(r.Text, "secret") {
			t.Fatalf("id %d: %v %+v", id, err, r)
		}
	}
	if _, err := s.Attachment(context.Background(), 99); err == nil {
		t.Fatal("unknown id accepted")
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
	s := open(t, newHome(t, 1_000_000_000, "", msg{id: 2, chat: 1, handle: 1, text: "a", at: base}))
	mk, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.NewSince(dbOnlyCtx{context.Background()}, mk, 5); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if pos, ok, _ := mk.Get("messages"); ok {
		t.Errorf("the marker moved to %+v past messages that were not returned", pos)
	}
}

func TestNewSinceMovesMarkerOnlyPastWhatItReturned(t *testing.T) {
	old := base.Add(-48 * time.Hour)
	s := open(t, newHome(t, 1_000_000_000, "",
		msg{id: 1, chat: 1, handle: 1, text: "ancient", at: old},
		msg{id: 2, chat: 1, handle: 1, text: "a", at: base},
		msg{id: 3, chat: 1, text: "mine", at: base.Add(time.Minute), fromMe: true},
		msg{id: 4, chat: 2, handle: 2, text: "b", at: base.Add(2 * time.Minute)},
		msg{id: 5, chat: 1, handle: 1, text: "c", at: base.Add(3 * time.Minute)},
	))
	mk, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ms, more, err := s.NewSince(ctx, mk, 2)
	if err != nil || !more || len(ms) != 2 || ms[0].Text != "a" || ms[1].Text != "b" {
		t.Fatalf("%v %v %+v", err, more, ms)
	}
	if pos, _, _ := mk.Get("messages"); pos.ID != 4 {
		t.Fatalf("marker %+v", pos)
	}
	ms, more, _ = s.NewSince(ctx, mk, 2)
	if more || len(ms) != 1 || ms[0].Text != "c" {
		t.Fatalf("%v %+v", more, ms)
	}
	if ms, _, _ = s.NewSince(ctx, mk, 2); len(ms) != 0 {
		t.Fatalf("repeat returned %+v", ms)
	}
	if pos, _, _ := mk.Get("messages"); pos.ID != 5 {
		t.Fatalf("marker moved without messages: %+v", pos)
	}
}

func TestNewSinceRemembersAFirstCallThatFoundNothing(t *testing.T) {
	home := newHome(t, 1_000_000_000, "", msg{id: 1, chat: 1, handle: 1, text: "ancient", at: base.Add(-48 * time.Hour)})
	s := open(t, home)
	mk, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if ms, _, err := s.NewSince(ctx, mk, 5); err != nil || len(ms) != 0 {
		t.Fatalf("%v %+v", err, ms)
	}
	add := exec.Command("/usr/bin/sqlite3", filepath.Join(home, "Library", "Messages", "chat.db"),
		fmt.Sprintf("insert into message(ROWID,text,handle_id,date,is_from_me) values (2,'soon after',1,%d,0)", ticks(base.Add(2*time.Hour), 1_000_000_000)))
	if out, err := add.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	s.now = func() time.Time { return base.Add(7 * 24 * time.Hour) }
	if ms, _, err := s.NewSince(ctx, mk, 5); err != nil || !slices.Equal(ids(ms), []int64{2}) {
		t.Errorf("a week later: %v %v", err, ids(ms))
	}
}

func TestSendValidatesBeforeTouchingMessages(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "f.txt")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	bad := []Target{{}, {Chat: "a", Handle: "+15555550101"}, {Handle: "5555550101"}, {Handle: "+1555; do shell"}, {Handle: "a@b"}, {Chat: "x\" & quit"}}
	for _, to := range bad {
		if _, err := sender.SendText(ctx, to, "hi"); err == nil {
			t.Fatalf("accepted %+v", to)
		}
	}
	ok := Target{Handle: "+15555550101"}
	if _, err := sender.SendText(ctx, ok, "  "); err == nil {
		t.Fatal("empty text accepted")
	}
	for _, p := range []string{"relative.txt", "/nonexistent/x", filepath.Dir(file), file + "/../f.txt"} {
		if _, err := sender.SendFile(ctx, ok, p); err == nil {
			t.Fatalf("accepted file %q", p)
		}
	}
}

func TestOverlappingNewSinceCallsNeverRepeatAMessage(t *testing.T) {
	var all []msg
	for i := 1; i <= 30; i++ {
		all = append(all, msg{id: i, chat: 1, handle: 1, text: "m", at: base.Add(time.Duration(i) * time.Minute)})
	}
	s := open(t, newHome(t, 1_000_000_000, "", all...))
	mk, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	seen := map[int64]int{}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			for {
				ms, _, err := s.NewSince(context.Background(), mk, 1)
				if err != nil || len(ms) == 0 {
					return
				}
				mu.Lock()
				seen[ms[0].ID]++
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

func TestMessagesFromMeCarryTheirStatus(t *testing.T) {
	s := open(t, newHome(t, 1_000_000_000, "",
		msg{id: 1, chat: 2, handle: 1, text: "theirs", at: base},
		msg{id: 2, chat: 2, text: "queued", at: base.Add(1 * time.Minute), fromMe: true},
		msg{id: 3, chat: 2, text: "out", at: base.Add(2 * time.Minute), fromMe: true, sent: true},
		msg{id: 4, chat: 2, text: "arrived", at: base.Add(3 * time.Minute), fromMe: true, sent: true, delivered: true},
		msg{id: 5, chat: 2, text: "bounced", at: base.Add(4 * time.Minute), fromMe: true, sent: true, code: 22},
	))
	p, err := s.Messages(context.Background(), 2, nil, 10, "")
	if err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, m := range p.Messages {
		got[m.ID] = m.Status
	}
	want := map[int64]string{1: "", 2: StatusPending, 3: StatusSent, 4: StatusDelivered, 5: StatusFailed}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestOutgoingFindsTheFirstMessageSentToTheTargetSinceTheSend(t *testing.T) {
	extra := "insert into chat values (3,'iMessage;-;ann@example.com','','iMessage','ann@example.com');\n"
	s := open(t, newHome(t, 1_000_000_000, extra,
		msg{id: 1, chat: 2, text: "before the send", at: base.Add(-time.Minute), fromMe: true, sent: true},
		msg{id: 2, chat: 2, handle: 1, text: "a reply", at: base},
		msg{id: 3, chat: 1, text: "to the group", at: base, fromMe: true},
		msg{id: 4, chat: 2, text: "this send", at: base, fromMe: true, sent: true},
		msg{id: 5, chat: 2, text: "a later send", at: base.Add(time.Second), fromMe: true},
		msg{id: 6, chat: 3, text: "to ann", at: base, fromMe: true, delivered: true},
	))
	ctx := context.Background()
	cases := []struct {
		name   string
		to     Target
		wantID int64
		status string
	}{
		{"by handle", Target{Handle: "+15555550101"}, 4, StatusSent},
		{"by chat guid", Target{Chat: "iMessage;+;chat1"}, 3, StatusPending},
		{"email handle in another case", Target{Handle: "ANN@example.com"}, 6, StatusDelivered},
		{"a wildcard in the handle matches only itself", Target{Handle: "a_n@example.com"}, 0, ""},
		{"a group is not a one-to-one chat", Target{Handle: "chat1"}, 0, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, ok, err := s.Outgoing(ctx, c.to, base)
			if err != nil {
				t.Fatal(err)
			}
			if ok != (c.wantID != 0) || m.ID != c.wantID || m.Status != c.status {
				t.Errorf("got %v id %d %q, want id %d %q", ok, m.ID, m.Status, c.wantID, c.status)
			}
		})
	}
}

// allocated returns the bytes allocated while f runs.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func TestOpeningAnAttachmentAllocatesAboutItsSizeOnce(t *testing.T) {
	const size = 12 << 20
	s, home := attachHome(t)
	big := filepath.Join(home, "Library", "Messages", "Attachments", "ab", "big.bin")
	if err := os.WriteFile(big, bytes.Repeat([]byte{0}, size), 0o600); err != nil {
		t.Fatal(err)
	}
	var r attach.Result
	var err error
	got := allocated(func() { r, err = s.Attachment(context.Background(), 7) })
	if err != nil || r.Size != size {
		t.Fatalf("%v %+v", err, r)
	}
	if got > size+size/5 {
		t.Errorf("allocated %d bytes for a %d byte file", got, size)
	}
}

func TestAnAttachmentOverTheLimitIsRefusedWithoutReadingIt(t *testing.T) {
	s, home := attachHome(t)
	big := filepath.Join(home, "Library", "Messages", "Attachments", "ab", "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxAttachmentBytes + 1); err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	var r attach.Result
	got := allocated(func() { r, err = s.Attachment(context.Background(), 7) })
	if err != nil || r.Note != "too large to open" {
		t.Fatalf("%v %+v", err, r)
	}
	if got > 1<<20 {
		t.Errorf("allocated %d bytes for a file it refuses", got)
	}
}

func TestFarDatesFilterInsteadOfOverflowing(t *testing.T) {
	year1 := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC)
	year9999 := time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)
	for _, unit := range []int64{1, 1_000_000_000} {
		s := open(t, newHome(t, unit, "", msg{id: 1, chat: 1, handle: 1, text: "needle", at: base}))
		ctx := context.Background()
		if p, err := s.Messages(ctx, 1, &year9999, 5, ""); err != nil || len(p.Messages) != 1 {
			t.Errorf("unit %d: before year 9999: %v %+v", unit, err, p)
		}
		if p, _ := s.Messages(ctx, 1, &year1, 5, ""); len(p.Messages) != 0 {
			t.Errorf("unit %d: before year 1 kept a message", unit)
		}
		if r, err := s.Search(ctx, Query{Text: "needle", Since: &year1, Limit: 5}); err != nil || len(r.Messages) != 1 {
			t.Errorf("unit %d: since year 1: %v %+v", unit, err, r)
		}
		if r, _ := s.Search(ctx, Query{Text: "needle", Since: &year9999, Limit: 5}); len(r.Messages) != 0 {
			t.Errorf("unit %d: since year 9999 kept a message", unit)
		}
	}
}

func TestSearchFindsBodiesOfMessagesWithEmptyText(t *testing.T) {
	s := open(t, newHome(t, 1_000_000_000, "", msg{id: 1, chat: 1, handle: 1, blankText: true, body: blob("Hello Needle"), at: base}))
	r, err := s.Search(context.Background(), Query{Text: "needle", Limit: 10})
	if err != nil || len(r.Messages) != 1 || r.Messages[0].Text != "Hello Needle" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestAttachmentsOfAPageComeFromOneQuery(t *testing.T) {
	var ms []msg
	extra := ""
	for i := 1; i <= 200; i++ {
		ms = append(ms, msg{id: i, chat: 1, handle: 1, text: "pic", at: base.Add(time.Duration(i) * time.Second), att: true})
		extra += fmt.Sprintf("insert into attachment values (%d,'~/Library/Messages/Attachments/ab/f%d.txt','','text/plain',1);\n", i, i)
		extra += fmt.Sprintf("insert into message_attachment_join values (%d,%d);\n", i, i)
	}
	extra += "insert into attachment values (900,'x','second.txt','text/plain',1);insert into message_attachment_join values (7,900);"
	s := open(t, newHome(t, 1_000_000_000, extra, ms...))
	p, err := s.Messages(context.Background(), 1, nil, 200, "")
	if err != nil || len(p.Messages) != 200 {
		t.Fatalf("%v %d", err, len(p.Messages))
	}
	if n := s.queries.Load(); n != 1 {
		t.Errorf("%d attachment queries for one page, want 1", n)
	}
	for _, m := range p.Messages {
		want := 1
		if m.ID == 7 {
			want = 2
		}
		if len(m.Attachments) != want || m.Attachments[0].ID != m.ID || m.Attachments[0].Name != fmt.Sprintf("f%d.txt", m.ID) {
			t.Fatalf("message %d attachments %+v", m.ID, m.Attachments)
		}
	}
}
