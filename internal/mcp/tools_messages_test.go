package mcp

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/marker"
	"github.com/rossetv/icloud-mcp/internal/messages"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

// fakeMessages holds a queue of incoming messages and moves the marker the way
// the real store does: past what it returned, never past what a cap left out.
type fakeMessages struct {
	incoming []messages.Message
	att      attach.Result
	file     messages.File
	err      error
	// outgoing is what each check of a send finds in turn, the last one
	// repeating; when empty, a check finds the message delivered.
	outgoing   []messages.Message
	noOutgoing bool
	outTo      messages.Target
	outSince   time.Time
	outChecks  int

	calls   []string
	chatID  int64
	before  *time.Time
	query   messages.Query
	page    messages.SearchPage
	limit   int
	cursor  string
	markers *marker.Store
}

func (f *fakeMessages) Chats(_ context.Context, limit int, cursor string) (messages.ChatPage, error) {
	f.calls = append(f.calls, "chats")
	f.limit, f.cursor = limit, cursor
	return messages.ChatPage{Chats: []messages.Chat{{ID: 7, GUID: "iMessage;-;+15555550123", Name: "+15555550123", Unread: 2}}, Next: "50"}, f.err
}

func (f *fakeMessages) Messages(_ context.Context, chatID int64, before *time.Time, limit int, cursor string) (messages.MessagePage, error) {
	f.calls = append(f.calls, "messages")
	f.chatID, f.before, f.limit, f.cursor = chatID, before, limit, cursor
	return messages.MessagePage{Next: "older", Messages: []messages.Message{{
		ID: 1, ChatID: chatID, From: "me", Text: "hi", Status: messages.StatusFailed,
		Attachments: []messages.Attachment{{ID: 9, Name: "a.png", MIME: "image/png", Size: 4, Available: true}},
	}, {ID: 2, ChatID: chatID, Voice: true, Transcript: "see you at eight"}}}, f.err
}

func (f *fakeMessages) Search(_ context.Context, q messages.Query) (messages.SearchPage, error) {
	f.calls = append(f.calls, "search")
	f.query = q
	return f.page, f.err
}

func (f *fakeMessages) NewSince(_ context.Context, markers *marker.Store, limit int) ([]messages.Message, bool, error) {
	f.calls = append(f.calls, "new")
	f.markers = markers
	if f.err != nil {
		return nil, false, f.err
	}
	pos, _, err := markers.Get("messages")
	if err != nil {
		return nil, false, err
	}
	var out []messages.Message
	for _, m := range f.incoming {
		if m.ID > pos.ID {
			out = append(out, m)
		}
	}
	more := len(out) > limit
	if more {
		out = out[:limit]
	}
	if len(out) > 0 {
		err = markers.Set("messages", marker.Position{ID: out[len(out)-1].ID})
	}
	return out, more, err
}

func (f *fakeMessages) Outgoing(_ context.Context, to messages.Target, since time.Time) (messages.Message, bool, error) {
	f.outTo, f.outSince = to, since
	f.outChecks++
	switch {
	case f.noOutgoing:
		return messages.Message{}, false, nil
	case len(f.outgoing) == 0:
		return messages.Message{ID: 99, From: "me", Status: messages.StatusDelivered}, true, nil
	}
	m := f.outgoing[0]
	if len(f.outgoing) > 1 {
		f.outgoing = f.outgoing[1:]
	}
	return m, true, nil
}

func (f *fakeMessages) File(context.Context, int64) (messages.File, error) {
	f.calls = append(f.calls, "wholeFile")
	return f.file, f.err
}

func (f *fakeMessages) Attachment(context.Context, int64) (attach.Result, error) {
	f.calls = append(f.calls, "attachment")
	return f.att, f.err
}

type fakeSender struct {
	err error

	calls []string
	to    messages.Target
	text  string
	path  string
	file  []byte
}

func (f *fakeSender) SendText(_ context.Context, to messages.Target, text string) (messages.Sent, error) {
	f.calls = append(f.calls, "text")
	f.to, f.text = to, text
	return messages.Sent{To: to.Handle + to.Chat, Chat: to.Chat != "", Chars: len([]rune(text)), Bytes: len(text)}, f.err
}

func (f *fakeSender) SendFile(_ context.Context, to messages.Target, path string) (messages.Sent, error) {
	f.calls = append(f.calls, "file")
	f.to, f.path = to, path
	return messages.Sent{To: to.Handle + to.Chat, Chat: to.Chat != "", Bytes: len(f.file)}, f.err
}

type fakeStage struct {
	err      error
	name     string
	data     []byte
	cleaned  int
	sentFrom *fakeSender
}

func (s *fakeStage) stage(name string, data []byte) (string, func(), error) {
	if s.err != nil {
		return "", nil, s.err
	}
	s.name, s.data = name, data
	if s.sentFrom != nil {
		s.sentFrom.file = data
	}
	return "/stage/" + name, func() { s.cleaned++ }, nil
}

type messagesRig struct {
	store   *fakeMessages
	sender  *fakeSender
	stage   *fakeStage
	markers *marker.Store
	audit   *fakeAudit
	call    func(string, any) toolResult
}

func newMessagesRig(t *testing.T) *messagesRig {
	t.Helper()
	m, err := marker.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &messagesRig{store: &fakeMessages{}, sender: &fakeSender{}, stage: &fakeStage{}, markers: m, audit: &fakeAudit{}}
	r.stage.sentFrom = r.sender
	h := newHandler(t, testDeps(r.audit, MessageTools(r.store, r.sender, m, r.stage.stage, nil)))
	r.call = func(name string, args any) toolResult { return callTool(t, h, name, args) }
	return r
}

func TestMessageToolsCarryTheRightHints(t *testing.T) {
	rig := newMessagesRig(t)
	regs := MessageTools(rig.store, rig.sender, rig.markers, rig.stage.stage, nil)
	checkTools(t, regs)
	got := annotationsByName(t, regs)
	for _, name := range []string{"messages_list_chats", "messages_read", "messages_search", "messages_new", "messages_read_attachment"} {
		if !got[name].ReadOnlyHint {
			t.Errorf("%s is not read-only", name)
		}
	}
	for _, name := range []string{"messages_send_text", "messages_send_file"} {
		if d := got[name].DestructiveHint; d == nil || !*d {
			t.Errorf("%s is not marked destructive", name)
		}
	}
}

func TestSendToolsAskForConfirmationExactlyOnce(t *testing.T) {
	n := 0
	for _, tool := range listTools(t, allTools(t)...) {
		// The two that send a handed-over file ask by themselves.
		if !strings.Contains(tool.Name, "_send_") || tool.Name == handedMailTool || tool.Name == handedMessagesTool {
			continue
		}
		n++
		if c := strings.Count(strings.ToLower(tool.Description), "confirm"); c != 1 {
			t.Errorf("%s: %d sentences ask to confirm, want 1: %q", tool.Name, c, tool.Description)
		}
	}
	if n != 6 {
		t.Errorf("found %d send tools, want 6", n)
	}
}

func TestMessagesReadMapsArgumentsAndShowsAttachments(t *testing.T) {
	rig := newMessagesRig(t)
	r := rig.call("messages_read", paged[messagesReadIn](t, "messages_read", map[string]any{"chat_id": 7, "before": "2026-01-02T03:04:05Z", "limit": 3, "cursor": "c"}))
	if r.IsError {
		t.Fatal(r.text())
	}
	if rig.store.chatID != 7 || rig.store.limit != 3 || rig.store.cursor != "c" || rig.store.before == nil || rig.store.before.Year() != 2026 {
		t.Errorf("store got %d %d %v", rig.store.chatID, rig.store.limit, rig.store.before)
	}
	for _, want := range []string{`"next":"`, `"name":"a.png"`, `"available":true`, `"voice_message":true`, `"transcript":"see you at eight"`} {
		if !strings.Contains(string(r.StructuredContent), want) {
			t.Errorf("result lacks %s: %s", want, r.StructuredContent)
		}
	}
}

func TestMessagesListAndSearch(t *testing.T) {
	rig := newMessagesRig(t)
	r := rig.call("messages_list_chats", paged[chatsIn](t, "messages_list_chats", map[string]any{"limit": 4, "cursor": "2"}))
	if r.IsError || rig.store.limit != 4 || rig.store.cursor != "2" || !strings.Contains(string(r.StructuredContent), `"next":"`) {
		t.Fatalf("list %+v", r)
	}
	if r = rig.call("messages_search", map[string]any{"text": " "}); !r.IsError {
		t.Error("blank search accepted")
	}
	r = rig.call("messages_search", paged[messagesSearchIn](t, "messages_search", map[string]any{"text": "lunch", "chat_id": 7, "since": "2026-01-01T00:00:00Z", "limit": 9, "cursor": "c"}))
	if q := rig.store.query; r.IsError || q.Text != "lunch" || *q.ChatID != 7 || q.Since == nil || q.Limit != 9 || q.Cursor != "c" {
		t.Fatalf("search %+v for %+v", r, q)
	}
}

func TestMessagesSearchSaysWhatWasNotSearched(t *testing.T) {
	rig := newMessagesRig(t)
	note := func(cursor string, p messages.SearchPage) string {
		rig.store.page = p
		var out struct{ Next, Note string }
		decode(t, rig.call("messages_search", paged[messagesSearchIn](t, "messages_search", map[string]any{"text": "lunch", "cursor": cursor})), &out)
		if (out.Next == "") != (p.Next == "") {
			t.Errorf("next %q, want %q", out.Next, p.Next)
		}
		return out.Note
	}
	some := []messages.Message{{ID: 1}}
	for _, c := range []struct {
		name, cursor string
		page         messages.SearchPage
		want         []string
	}{
		{"finished", "", messages.SearchPage{}, nil},
		{"finished with a match", "c", messages.SearchPage{Messages: some}, nil},
		{"out of time", "", messages.SearchPage{Next: "n", SearchedTo: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}, []string{"not finished", "nothing was found yet", "2026-01-02", "pass next"}},
		{"page full", "", messages.SearchPage{Next: "n", Messages: some}, []string{"not finished", "pass next"}},
		{"empty last page", "c", messages.SearchPage{}, []string{"nothing more", "earlier pages"}},
		{"words it cannot read", "", messages.SearchPage{Unsearched: 3}, []string{"3 messages", "may still be in them"}},
		{"both", "c", messages.SearchPage{Unsearched: 3}, []string{"earlier pages. Also, 3 messages"}},
	} {
		got := note(c.cursor, c.page)
		if len(c.want) == 0 && got != "" {
			t.Errorf("%s: the note is %q", c.name, got)
		}
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: the note %q lacks %q", c.name, got, w)
			}
		}
	}
}

func TestMessagesNewMovesOnlyPastWhatItReturned(t *testing.T) {
	rig := newMessagesRig(t)
	for i := int64(1); i <= 3; i++ {
		rig.store.incoming = append(rig.store.incoming, messages.Message{ID: i, ChatID: 7, From: "+15555550123", Text: fmt.Sprint("m", i)})
	}
	ids := func(r toolResult) string {
		var b strings.Builder
		for i := int64(1); i <= 3; i++ {
			if strings.Contains(string(r.StructuredContent), fmt.Sprintf(`"text":"m%d"`, i)) {
				fmt.Fprint(&b, i)
			}
		}
		return b.String()
	}

	r := rig.call("messages_new", map[string]any{"limit": 2})
	if r.IsError || ids(r) != "12" || !strings.Contains(string(r.StructuredContent), `"more":true`) {
		t.Fatalf("first call %+v", r)
	}
	if rig.store.markers != rig.markers {
		t.Fatal("messages_new did not use the marker store it was given")
	}

	// Other tools never move the marker.
	rig.call("messages_read", map[string]any{"chat_id": 7})
	rig.call("messages_search", map[string]any{"text": "m"})
	rig.call("messages_list_chats", map[string]any{})
	if pos, _, _ := rig.markers.Get("messages"); pos.ID != 2 {
		t.Fatalf("marker at %d after other tools, want 2", pos.ID)
	}

	r = rig.call("messages_new", map[string]any{"limit": 2})
	if ids(r) != "3" || strings.Contains(string(r.StructuredContent), `"more":true`) {
		t.Fatalf("second call %+v", r)
	}
}

func TestMessagesNewLeavesTheMarkerWhenTheStoreFails(t *testing.T) {
	rig := newMessagesRig(t)
	rig.store.err = errors.New("messages database is busy: Dear Alex")
	r := rig.call("messages_new", map[string]any{})
	if !r.IsError || r.text() != "failed; try again" {
		t.Fatalf("result %+v", r)
	}
	if _, ok, _ := rig.markers.Get("messages"); ok {
		t.Error("marker set after a failure")
	}
}

func TestMessagesAttachmentImageComesAsImage(t *testing.T) {
	rig := newMessagesRig(t)
	png := []byte{0x89, 'P', 'N', 'G'}
	rig.store.att = attach.Result{Kind: attach.Image, Name: "a.png", MIME: "image/png", Size: 4, Bytes: png}
	r := rig.call("messages_read_attachment", map[string]any{"id": 9})
	var img bool
	for _, c := range r.Content {
		img = img || c.Type == "image" && string(c.Data) == string(png) && c.MIMEType == "image/png"
	}
	if r.IsError || !img {
		t.Fatalf("image %+v", r)
	}

	rig.store.att = attach.Result{Kind: attach.Other, Name: "v.mov", MIME: "video/quicktime", Size: 77, Note: "not on this Mac"}
	r = rig.call("messages_read_attachment", map[string]any{"id": 10})
	if r.IsError || !strings.Contains(r.text(), "v.mov") || !strings.Contains(r.text(), "not on this Mac") {
		t.Fatalf("other %+v", r)
	}
}

func TestMessagesSendTextMapsTheTargetAndIsAudited(t *testing.T) {
	rig := newMessagesRig(t)
	r := rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "on my way"})
	if r.IsError || rig.sender.to.Handle != "+15555550123" || rig.sender.to.Chat != "" || rig.sender.text != "on my way" {
		t.Fatalf("result %+v, sender got %+v %q", r, rig.sender.to, rig.sender.text)
	}
	if !strings.Contains(string(r.StructuredContent), "+15555550123") || !strings.Contains(string(r.StructuredContent), `"chars":9`) {
		t.Errorf("result does not say what was sent: %s", r.StructuredContent)
	}
	rig.call("messages_send_text", map[string]any{"chat": "iMessage;+;chat1", "text": "hello all"})
	if rig.sender.to.Chat != "iMessage;+;chat1" || rig.sender.to.Handle != "" {
		t.Errorf("chat target %+v", rig.sender.to)
	}
	got := rig.audit.all()
	if e := got[len(got)-1]; e.Tool != "messages_send_text" || e.Recipients != 0 || !slices.Equal(e.ItemIDs, []string{"iMessage;+;chat1"}) || e.Deleted {
		t.Errorf("audit %+v", e)
	}
	if s := fmt.Sprint(got); strings.Contains(s, "hello all") || strings.Contains(s, "5555550123") {
		t.Errorf("content in audit: %s", s)
	}
}

func TestMessagesSendRefusalsAreShownAndNothingIsRecordedAsSent(t *testing.T) {
	rig := newMessagesRig(t)
	rig.sender.err = messages.ErrNoTarget
	r := rig.call("messages_send_text", map[string]any{"text": "x"})
	if !r.IsError || !strings.Contains(r.text(), "chat or a handle") {
		t.Fatalf("result %+v", r)
	}
	if e := rig.audit.all()[0]; e.Recipients != 0 || e.Outcome == audit.OutcomeOK {
		t.Errorf("audit %+v", e)
	}

	rig.sender.err = fmt.Errorf("%w: gone", osa.ErrNotStarted)
	r = rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "x"})
	if !r.IsError || !strings.Contains(r.text(), "nothing was done") {
		t.Fatalf("not started %+v", r)
	}

	rig.sender.err = permErr{}
	if r = rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "x"}); !strings.Contains(r.text(), "Automation for Mail") {
		t.Errorf("permission %+v", r)
	}
	if r = rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": strings.Repeat("x", maxMessageChars+1)}); !r.IsError {
		t.Error("overlong text accepted")
	}
}

func TestMessagesSendFileStagesSendsAndCleansUp(t *testing.T) {
	rig := newMessagesRig(t)
	data := []byte{1, 2, 3}
	r := rig.call("messages_send_file", map[string]any{"to": "a@example.com", "name": "pic.png", "base64": base64.StdEncoding.EncodeToString(data)})
	if r.IsError {
		t.Fatal(r.text())
	}
	if rig.stage.name != "pic.png" || string(rig.stage.data) != string(data) || rig.sender.path != "/stage/pic.png" || rig.sender.to.Handle != "a@example.com" {
		t.Errorf("stage %q %v, sender %+v %q", rig.stage.name, rig.stage.data, rig.sender.to, rig.sender.path)
	}
	if rig.stage.cleaned != 0 {
		t.Errorf("the staged file was removed as soon as send returned")
	}
	s := string(r.StructuredContent)
	if !strings.Contains(s, "pic.png") || !strings.Contains(s, "a@example.com") {
		t.Errorf("result does not say what was sent: %s", s)
	}
	if e := rig.audit.all()[0]; e.Tool != "messages_send_file" || e.Recipients != 1 {
		t.Errorf("audit %+v", e)
	}
}

func TestTheStagedCopyOfASentFileGoesTwoMinutesAfter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rig := newMessagesRig(t)
		if r := rig.call("messages_send_file", map[string]any{"to": "a@example.com", "name": "p.png", "base64": "AQID"}); r.IsError {
			t.Fatal(r.text())
		}
		time.Sleep(2*time.Minute - time.Second)
		synctest.Wait()
		if rig.stage.cleaned != 0 {
			t.Fatal("removed while Messages may still read it")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		if rig.stage.cleaned != 1 {
			t.Errorf("cleaned %d times", rig.stage.cleaned)
		}
	})
}

func TestMessagesSendFileLeavesTheStagedFileForTheSweepEvenAfterAFailedSend(t *testing.T) {
	rig := newMessagesRig(t)
	rig.sender.err = errors.New("file not found")
	r := rig.call("messages_send_file", map[string]any{"to": "a@example.com", "name": "p.png", "base64": "AQID"})
	if !r.IsError || rig.stage.cleaned != 0 {
		t.Fatalf("result %+v, cleaned %d", r, rig.stage.cleaned)
	}
}

func TestMessagesSendFileRefusesBadFilesBeforeStaging(t *testing.T) {
	rig := newMessagesRig(t)
	for name, args := range map[string]map[string]any{
		"no name":    {"to": "a@example.com", "name": " ", "base64": "AQID"},
		"bad base64": {"to": "a@example.com", "name": "p.png", "base64": "!!"},
		"empty":      {"to": "a@example.com", "name": "p.png", "base64": ""},
	} {
		if r := rig.call("messages_send_file", args); !r.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if rig.stage.name != "" || len(rig.sender.calls) != 0 {
		t.Errorf("staged %q, sent %v", rig.stage.name, rig.sender.calls)
	}
	rig.stage.err = errors.New("disk full at /private/path")
	r := rig.call("messages_send_file", map[string]any{"to": "a@example.com", "name": "p.png", "base64": "AQID"})
	if !r.IsError || strings.Contains(r.text(), "/private") || len(rig.sender.calls) != 0 {
		t.Errorf("stage failure %+v", r)
	}
}

func TestATimedOutSendMentionsThePermissionPrompt(t *testing.T) {
	rig := newMessagesRig(t)
	rig.sender.err = context.DeadlineExceeded
	for tool, args := range map[string]map[string]any{
		"messages_send_text": {"to": "a@example.com", "text": "hi"},
		"messages_send_file": {"to": "a@example.com", "name": "a.txt", "base64": "YQ=="},
	} {
		if r := rig.call(tool, args); !r.IsError || !strings.Contains(r.text(), "waiting for permission on the Mac") {
			t.Errorf("%s: got %q", tool, r.text())
		}
	}
}

func TestMessagesNewTellsClaudeWhenTheAuditEntryCannotBeWritten(t *testing.T) {
	rig := newMessagesRig(t)
	rig.store.incoming = []messages.Message{{ID: 1, ChatID: 7, From: "+15555550123", Text: "hello"}}
	rig.audit.err = errors.New("disk full")
	r := rig.call("messages_new", map[string]any{"limit": 5})
	got := string(r.StructuredContent)
	if r.IsError || !strings.Contains(got, `"text":"hello"`) {
		t.Fatalf("the messages the marker moved past were dropped: %+v", r)
	}
	if !strings.Contains(got, "audit log") {
		t.Errorf("no note about the audit log: %s", got)
	}
}

func TestMessagesSendReportsWhatMessagesRecorded(t *testing.T) {
	rig := newMessagesRig(t)
	rig.store.outgoing = []messages.Message{{ID: 40, Status: messages.StatusPending}, {ID: 40, Status: messages.StatusSent}, {ID: 40, Status: messages.StatusDelivered}}
	before := time.Now()
	r := rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "on my way"})
	if r.IsError || !strings.Contains(string(r.StructuredContent), `"status":"delivered"`) || !strings.Contains(string(r.StructuredContent), `"id":40`) {
		t.Fatalf("result %+v %s", r, r.StructuredContent)
	}
	if rig.store.outChecks != 3 || rig.store.outTo.Handle != "+15555550123" || rig.store.outSince.Before(before.Add(-time.Second)) {
		t.Errorf("checked %d times for %+v since %v", rig.store.outChecks, rig.store.outTo, rig.store.outSince)
	}

	rig.store.outgoing = []messages.Message{{ID: 41, Status: messages.StatusSent}}
	r = rig.call("messages_send_file", map[string]any{"chat": "iMessage;+;chat1", "name": "a.txt", "base64": "aGk="})
	if r.IsError || !strings.Contains(string(r.StructuredContent), `"status":"sent"`) || rig.store.outTo.Chat != "iMessage;+;chat1" {
		t.Errorf("not yet delivered when the wait ends %+v %s", r, r.StructuredContent)
	}

	rig.store.noOutgoing = true
	r = rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "x"})
	if r.IsError || !strings.Contains(string(r.StructuredContent), `"status":"unknown"`) {
		t.Errorf("not in the history %+v %s", r, r.StructuredContent)
	}
}

func TestMessagesSendThatFailedIsAnError(t *testing.T) {
	rig := newMessagesRig(t)
	rig.store.outgoing = []messages.Message{{ID: 42, Status: messages.StatusSent}, {ID: 42, Status: messages.StatusFailed}}
	r := rig.call("messages_send_text", map[string]any{"to": "+15555550123", "text": "x"})
	if !r.IsError || !strings.Contains(r.text(), "not sent") {
		t.Fatalf("result %+v", r)
	}
	if e := rig.audit.all()[0]; e.Outcome == audit.OutcomeOK {
		t.Errorf("audit %+v", e)
	}
}

func TestMessagesReadShowsTheStatusOfMyMessages(t *testing.T) {
	rig := newMessagesRig(t)
	r := rig.call("messages_read", map[string]any{"chat_id": 7})
	if r.IsError || !strings.Contains(string(r.StructuredContent), `"status":"failed"`) {
		t.Errorf("%+v %s", r, r.StructuredContent)
	}
}

func TestMessagesSendFileChecksTheTargetBeforeStaging(t *testing.T) {
	rig := newMessagesRig(t)
	for name, args := range map[string]map[string]any{
		"no target":  {"name": "p.png", "base64": "AQID"},
		"bad handle": {"to": "not a handle", "name": "p.png", "base64": "AQID"},
		"both":       {"to": "a@example.com", "chat": "iMessage;+;chat1", "name": "p.png", "base64": "AQID"},
	} {
		if r := rig.call("messages_send_file", args); !r.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if rig.stage.name != "" || len(rig.sender.calls) != 0 {
		t.Errorf("staged %q, sent %v", rig.stage.name, rig.sender.calls)
	}
}
