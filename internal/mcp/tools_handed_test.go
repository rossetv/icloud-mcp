package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/added"
	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/messages"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/waiting"
)

const (
	testOwnLink   = "https://mcp.example.com/drop#"
	testUploadURL = "https://mcp.example.com/upload"
)

func testWaiting(t *testing.T) *waiting.Store {
	t.Helper()
	s, err := waiting.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func noName(context.Context) (NameOf, error) {
	return func(string) (string, []string, error) { return "", nil, nil }, nil
}

type fakeChats struct {
	*fakeMessages
	chats map[string]messages.ChatInfo
}

func (f *fakeChats) ChatByGUID(_ context.Context, guid string) (messages.ChatInfo, error) {
	c, ok := f.chats[guid]
	if !ok {
		return messages.ChatInfo{}, messages.ErrNoChat
	}
	return c, nil
}

// handedSender records what left, in order, and can fail either part.
type handedSender struct {
	sent             []string
	fileErr, textErr error
}

func (s *handedSender) SendFile(_ context.Context, to messages.Target, path string) (messages.Sent, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return messages.Sent{}, err
	}
	s.sent = append(s.sent, "file "+filepath.Base(path)+" "+string(b)+" to "+to.Handle+to.Chat)
	return messages.Sent{To: to.Handle + to.Chat, Chat: to.Chat != ""}, s.fileErr
}

func (s *handedSender) SendText(_ context.Context, to messages.Target, text string) (messages.Sent, error) {
	s.sent = append(s.sent, "text "+text+" to "+to.Handle+to.Chat)
	return messages.Sent{To: to.Handle + to.Chat, Chat: to.Chat != "", Chars: len(text)}, s.textErr
}

type handedRig struct {
	store  *waiting.Store
	mail   *fakeMailApp
	chats  *fakeChats
	sender *handedSender
	audit  *fakeAudit
	names  map[string]string
	people *fakeContacts
	path   string // of the note of what Claude put into the contacts
	nameEr error
	reads  int             // of the contacts
	twice  map[string]bool // held by several contacts
	later  time.Duration   // how far the server's clock is ahead
	h      http.Handler
	logs   bytes.Buffer
}

// linkLines are the lines logged about links.
func (r *handedRig) linkLines() []string {
	var out []string
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, `msg="upload link"`) {
			out = append(out, line)
		}
	}
	return out
}

func newHandedRig(t *testing.T) *handedRig {
	t.Helper()
	r := &handedRig{store: testWaiting(t), sender: &handedSender{}, people: &fakeContacts{},
		path: filepath.Join(t.TempDir(), "contacts.json"), audit: &fakeAudit{}, names: map[string]string{},
		mail:  &fakeMailApp{accounts: []mailapp.Account{{Name: "iCloud", Addresses: []string{"me@example.com", "other@example.com"}}}},
		chats: &fakeChats{fakeMessages: &fakeMessages{}, chats: map[string]messages.ChatInfo{}}}
	r.start(t)
	return r
}

// start makes the server anew over the same files, as a restart does.
func (r *handedRig) start(t *testing.T) {
	t.Helper()
	book := added.Open(r.path)
	d := testDeps(r.audit, ContactTools(r.people, book), HandedTools(r.store, testOwnLink, testUploadURL, r.mail, r.chats, r.sender,
		func(context.Context) (NameOf, error) {
			r.reads++
			return func(h string) (string, []string, error) {
				if r.twice[h] {
					return "", []string{h}, contacts.ErrSeveral
				}
				return r.names[h], []string{h}, nil
			}, r.nameEr
		}, book))
	d.Now = func() time.Time { return time.Now().Add(r.later) }
	d.Logger = slog.New(slog.NewTextHandler(&r.logs, nil))
	r.h = newHandler(t, d)
}

func (r *handedRig) call(t *testing.T, name string, args any, state, answer string) askResult {
	t.Helper()
	params := map[string]any{"name": name, "arguments": args, "_meta": map[string]any{
		sdk.MetaKeyProtocolVersion:    asker.version,
		sdk.MetaKeyClientInfo:         map[string]any{"name": "c", "version": "1"},
		sdk.MetaKeyClientCapabilities: asker.caps,
	}}
	if state != "" {
		params["requestState"] = state
		params["inputResponses"] = map[string]any{questionID: map[string]any{"action": answer}}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	for k, v := range map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"Mcp-Protocol-Version": asker.version, "Mcp-Method": "tools/call", "Mcp-Name": name} {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.h.ServeHTTP(rec, req)
	var resp struct{ Result *askResult }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Result == nil {
		t.Fatalf("status %d, answer %s", rec.Code, rec.Body)
	}
	return *resp.Result
}

// ask returns the question's words and state.
func (r *handedRig) ask(t *testing.T, name string, args any) (words, state string) {
	t.Helper()
	res := r.call(t, name, args, "", "")
	if res.IsError || res.RequestState == "" {
		t.Fatalf("no question: %s", res.text())
	}
	return res.InputRequests[questionID].Params.Message, res.RequestState
}

// hand puts a file into the store as another app would and returns its id.
func (r *handedRig) hand(t *testing.T, name, content string, since time.Time) string {
	t.Helper()
	return hand(t, r.store, name, content, since)
}

func hand(t *testing.T, store *waiting.Store, name, content string, since time.Time) string {
	t.Helper()
	code, id, _, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Take(code, name, waiting.Source{App: "archive", Since: since}, strings.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	return id
}

const pdf = "%PDF-1.4 warranty"

var longAgo = time.Date(2025, 3, 3, 12, 0, 0, 0, time.UTC)

type m = map[string]any

func has(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, p := range parts {
		if !strings.Contains(text, p) {
			t.Errorf("%q lacks %q", text, p)
		}
	}
}

func (r *handedRig) nothingSent(t *testing.T) {
	t.Helper()
	if len(r.mail.calls) != 0 || len(r.sender.sent) != 0 {
		t.Errorf("sent: mail %v, messages %v", r.mail.calls, r.sender.sent)
	}
}

func TestHandedMailShowsEveryRecipientAndSendsExactlyThatOnAYes(t *testing.T) {
	r := newHandedRig(t)
	r.names["elena@example.com"] = "Elena Marsh"
	a := r.hand(t, "Boiler warranty 2024.pdf", pdf, longAgo)
	b := r.hand(t, "photo.pdf", "\xff\xd8\xff photo", time.Time{})
	args := m{"file_ids": []string{a, b}, "to": []string{"Somebody Else <elena@example.com>"}, "cc": []string{"sam@example.net"},
		"bcc": []string{"hidden@example.org"}, "subject": "The warranty", "body": "Here\nit is."}

	words, state := r.ask(t, handedMailTool, args)
	has(t, words, "from me@example.com to ‘Elena Marsh’, elena@example.com,", "copy to sam@example.net (not in your contacts)",
		"hidden copy to hidden@example.org (not in your contacts)",
		"‘Boiler warranty 2024.pdf’ (PDF, 17 bytes, in Archive since 3 March 2025)",
		"‘photo.pdf’ (JPEG picture by its content, although the name ends in .pdf,", "from Archive, date not known",
		"Subject: ‘The warranty’.")
	if !strings.HasSuffix(words, " Message: ‘Here it is.’") || strings.Contains(words, "Somebody") {
		t.Errorf("words %q", words)
	}
	r.nothingSent(t)

	res := r.call(t, handedMailTool, args, state, "accept")
	if res.IsError {
		t.Fatal(res.text())
	}
	d := r.mail.draft
	if d.From != "me@example.com" || !slices.Equal(d.To, []string{"elena@example.com"}) || !slices.Equal(d.Cc, []string{"sam@example.net"}) ||
		!slices.Equal(d.Bcc, []string{"hidden@example.org"}) || d.Subject != "The warranty" || d.Body != "Here\nit is." || !d.Send {
		t.Errorf("draft %+v", d)
	}
	if len(d.Attachments) != 2 || r.mail.staged["Boiler warranty 2024.pdf"] != pdf || r.mail.staged["photo.pdf"] == "" {
		t.Errorf("attached %v", r.mail.staged)
	}
	e := r.audit.all()[1]
	if !slices.Equal(e.ItemIDs, []string{a, b}) || e.Recipients != 3 {
		t.Errorf("audit %+v", e)
	}
	if _, status := r.store.Lookup(a); status != waiting.NotThere {
		t.Errorf("status after the send %v", status)
	}
}

func TestHandedSendsNothingWhenWhatWasAskedAboutChanged(t *testing.T) {
	cases := map[string]func(r *handedRig, args m){
		"recipient":   func(_ *handedRig, a m) { a["to"] = []string{"mallory@example.com"} },
		"hidden copy": func(_ *handedRig, a m) { a["bcc"] = []string{"mallory@example.com"} },
		"list":        func(_ *handedRig, a m) { a["cc"], a["to"] = a["to"], []string{"sam@example.net"} },
		"message":     func(_ *handedRig, a m) { a["body"] = "other" },
		"subject":     func(_ *handedRig, a m) { a["subject"] = "other" },
		"from":        func(_ *handedRig, a m) { a["from"] = "other@example.com" },
		"default from": func(r *handedRig, _ m) {
			r.mail.accounts[0].Addresses = []string{"other@example.com", "me@example.com"}
		},
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			r := newHandedRig(t)
			args := m{"file_ids": []string{r.hand(t, "a.pdf", pdf, longAgo)}, "to": []string{"elena@example.com"}, "body": "hello"}
			_, state := r.ask(t, handedMailTool, args)
			change(r, args)
			if res := r.call(t, handedMailTool, args, state, "accept"); res.text() != string(changed) {
				t.Errorf("result %q", res.text())
			}
			r.nothingSent(t)
		})
	}
	t.Run("file, with the same name and content", func(t *testing.T) {
		r := newHandedRig(t)
		args := m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "to": "+15555550123"}
		_, state := r.ask(t, handedMessagesTool, args)
		args["file_id"] = r.hand(t, "a.pdf", pdf, longAgo)
		if res := r.call(t, handedMessagesTool, args, state, "accept"); res.text() != string(changed) {
			t.Errorf("result %q", res.text())
		}
		r.nothingSent(t)
	})
}

func TestHandedSendsNothingWhenAMemberOfTheGroupChanged(t *testing.T) {
	// The words read the same before and after: only who is in the group differs.
	for name, group := range map[string]messages.ChatInfo{
		"named":   {Group: true, Name: "Family", Participants: []string{"+15555550121", "+15555550122"}},
		"unnamed": {Group: true, Participants: []string{"+15555550121", "+15555550122", "+15555550123", "+15555550124"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newHandedRig(t)
			const guid = "iMessage;+;chat1"
			r.chats.chats[guid] = group
			args := m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "chat": guid}
			_, state := r.ask(t, handedMessagesTool, args)
			group.Participants = slices.Clone(group.Participants)
			group.Participants[len(group.Participants)-1] = "+15555550199"
			r.chats.chats[guid] = group
			if res := r.call(t, handedMessagesTool, args, state, "accept"); res.text() != string(changed) {
				t.Errorf("result %q", res.text())
			}
			r.nothingSent(t)
		})
	}
}

func TestHandedFileIsSentOnceWhenTwoQuestionsAreBothAnsweredYes(t *testing.T) {
	r := newHandedRig(t)
	args := m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "to": "+15555550123"}
	_, first := r.ask(t, handedMessagesTool, args)
	_, second := r.ask(t, handedMessagesTool, args)
	r.call(t, handedMessagesTool, args, first, "accept")
	res := r.call(t, handedMessagesTool, args, second, "accept")
	if !res.IsError || len(r.sender.sent) != 1 {
		t.Errorf("result %q, sent %v", res.text(), r.sender.sent)
	}
}

func TestHandedFileIsDroppedOnANo(t *testing.T) {
	for _, tool := range []string{handedMailTool, handedMessagesTool} {
		r := newHandedRig(t)
		id := r.hand(t, "a.pdf", pdf, longAgo)
		args := m{"file_id": id, "to": "+15555550123"}
		if tool == handedMailTool {
			args = m{"file_ids": []string{id}, "to": []string{"elena@example.com"}}
		}
		_, state := r.ask(t, tool, args)
		r.call(t, tool, args, state, "decline")
		if _, status := r.store.Lookup(id); status != waiting.NotThere {
			t.Errorf("%s: status after a no %v", tool, status)
		}
		r.nothingSent(t)
	}
}

func TestHandedMessageSendsTheFileThenTheTextAndStillAcceptsTheYesMinutesLater(t *testing.T) {
	r := newHandedRig(t)
	// Its age is in the words; they must read the same when the answer comes.
	args := m{"file_id": r.hand(t, "a.pdf", pdf, time.Now().Add(-90*time.Second)), "to": "+15555550123", "text": "Here."}
	words, state := r.ask(t, handedMessagesTool, args)
	has(t, words, "Send by iMessage to +15555550123 (not in your contacts), the file ‘a.pdf’", "since 1 minute ago", "Message: ‘Here.’")
	r.later = 4 * time.Minute
	if res := r.call(t, handedMessagesTool, args, state, "accept"); res.IsError {
		t.Fatal(res.text())
	}
	want := []string{"file a.pdf " + pdf + " to +15555550123", "text Here. to +15555550123"}
	if !slices.Equal(r.sender.sent, want) {
		t.Errorf("sent %v", r.sender.sent)
	}
}

func TestHandedQuestionShowsEmojiAsTheyAreSent(t *testing.T) {
	r := newHandedRig(t)
	text := "\U0001F3F3\ufe0f\u200d\U0001F308 \u2764\ufe0f\u200d\U0001F525\nhome \U0001F468\u200d\U0001F469"
	words, _ := r.ask(t, handedMessagesTool, m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "to": "+15555550123", "text": text})
	has(t, words, "Message: ‘"+strings.ReplaceAll(text, "\n", " ")+"’")
}

func TestHandedSendsAnApostropheAsItWasWritten(t *testing.T) {
	r := newHandedRig(t)
	args := m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "to": "+15555550123", "text": "\u043f\u02bc\u044f\u0442\u044c"}
	words, state := r.ask(t, handedMessagesTool, args)
	has(t, words, "Message: ‘\u043f'\u044f\u0442\u044c’")
	// The words would read the same, but it is not the text that was asked about.
	other := m{"file_id": args["file_id"], "to": args["to"], "text": "\u043f\u2019\u044f\u0442\u044c"}
	if res := r.call(t, handedMessagesTool, other, state, "accept"); res.text() != string(changed) {
		t.Errorf("result %q", res.text())
	}
	_, state = r.ask(t, handedMessagesTool, args)
	r.call(t, handedMessagesTool, args, state, "accept")
	if want := "text \u043f\u02bc\u044f\u0442\u044c to +15555550123"; !slices.Contains(r.sender.sent, want) {
		t.Errorf("sent %q", r.sender.sent)
	}
}

func TestHandedSendsNoSpaceTheQuestionWouldFoldAway(t *testing.T) {
	r := newHandedRig(t)
	padded := " \tSee\u3000\t  this " + strings.Repeat("\n \t", 60) + "\r\nand\u2028that" + strings.Repeat("\t", 80) + "\n"
	const plainly = "See this\n\nand\nthat"

	args := m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "to": "+15555550123", "text": padded}
	words, state := r.ask(t, handedMessagesTool, args)
	has(t, words, "Message: ‘See this and that’")
	if res := r.call(t, handedMessagesTool, args, state, "accept"); res.IsError {
		t.Fatal(res.text())
	}
	if want := "text " + plainly + " to +15555550123"; !slices.Contains(r.sender.sent, want) {
		t.Errorf("sent %q", r.sender.sent)
	}

	args = m{"file_ids": []string{r.hand(t, "a.pdf", pdf, longAgo)}, "to": []string{"elena@example.com"},
		"subject": " The \t\t warranty\n", "body": padded}
	words, state = r.ask(t, handedMailTool, args)
	has(t, words, "Subject: ‘The warranty’.", "Message: ‘See this and that’")
	if res := r.call(t, handedMailTool, args, state, "accept"); res.IsError {
		t.Fatal(res.text())
	}
	if d := r.mail.draft; d.Subject != "The warranty" || d.Body != plainly {
		t.Errorf("draft %q %q", d.Subject, d.Body)
	}
}

func TestHandedQuestionNamesWhoAConversationReaches(t *testing.T) {
	r := newHandedRig(t)
	r.names["+15555550123"] = "Elena Marsh"
	r.chats.chats = map[string]messages.ChatInfo{
		"iMessage;+;chat1": {Group: true, Name: "Family", Participants: []string{"+15555550123", "+15555550124"}},
		"iMessage;+;chat2": {Group: true, Participants: []string{"+15555550121", "+15555550122", "+15555550123", "+15555550124"}},
		"iMessage;+;chat3": {Group: true, Name: "Family", Participants: []string{"+15555550123"}},
		"iMessage;+;chat4": {Group: true, Participants: []string{"+15555550123"}},
		"iMessage;-;one":   {Participants: []string{"+15555550123"}},
	}
	id := r.hand(t, "a.pdf", pdf, longAgo)
	for guid, want := range map[string]string{
		"iMessage;+;chat1": "to the group ‘Family’, 3 people, 1 of them not in your contacts,",
		"iMessage;+;chat3": "to the group ‘Family’, 2 people, all in your contacts,",
		"iMessage;+;chat2": "to a group with no name, 5 people, 3 of them not in your contacts: +15555550121, +15555550122, +15555550123 and 1 more and you,",
		"iMessage;+;chat4": "to a group with no name, 2 people, all in your contacts: +15555550123 and you,",
		"iMessage;-;one":   "to ‘Elena Marsh’, +15555550123,",
	} {
		words, _ := r.ask(t, handedMessagesTool, m{"file_id": id, "chat": guid})
		has(t, words, want)
	}
	r.nameEr = &contacts.PermissionError{}
	words, _ := r.ask(t, handedMessagesTool, m{"file_id": id, "to": "+15555550123"})
	has(t, words, "+15555550123 (your contacts could not be checked)")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": "iMessage;+;chat1"})
	has(t, words, "to the group ‘Family’, 3 people (your contacts could not be checked),")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": "iMessage;+;chat2"})
	has(t, words, "to a group with no name, 5 people (your contacts could not be checked): +15555550121,")
}

func TestHandedQuestionSaysWhoClaudeAddedToTheContactsItself(t *testing.T) {
	const stranger, friend = "+15555550101", "+15555550102"
	r := newHandedRig(t)
	id := r.hand(t, "a.pdf", pdf, longAgo)
	r.chats.chats = map[string]messages.ChatInfo{
		"iMessage;+;named":   {Group: true, Name: "Family", Participants: []string{stranger, friend}},
		"iMessage;+;unnamed": {Group: true, Participants: []string{stranger, friend}},
	}
	r.names[stranger], r.names[friend] = "Elena Marsh", "Sam Reed"
	r.people.returned = contacts.Contact{ID: "c1", Name: "Elena Marsh"}
	res := r.call(t, "contact_create", m{"givenName": "Elena", "familyName": "Marsh",
		"phones": []m{{"value": "+1 (555) 555-0101"}}, "emails": []m{{"value": "Elena@example.com"}}}, "", "")
	if res.IsError {
		t.Fatal(res.text())
	}
	day := time.Now().Format("2 January 2006")
	r.start(t)

	words, _ := r.ask(t, handedMessagesTool, m{"file_id": id, "to": stranger})
	has(t, words, "to ‘Elena Marsh’, "+stranger+" (added to your contacts by Claude on "+day+"), the file")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "to": friend})
	has(t, words, "to ‘Sam Reed’, "+friend+", the file")
	for _, chat := range []string{"iMessage;+;named", "iMessage;+;unnamed"} {
		words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": chat})
		has(t, words, "3 people, 1 of them not in your contacts")
	}
	r.names["elena@example.com"] = "Elena Marsh"
	words, _ = r.ask(t, handedMailTool, m{"file_ids": []string{id}, "to": []string{"elena@example.com"}})
	has(t, words, "elena@example.com (added to your contacts by Claude on "+day+")")

	// With the note unreadable no contact is taken for the person's own.
	if err := os.WriteFile(r.path, []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.start(t)
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "to": stranger})
	has(t, words, "to "+stranger+" (your contacts could not be checked), the file")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": "iMessage;+;named"})
	has(t, words, "3 people (your contacts could not be checked)")
}

func TestHandedSayWhatToDoAfterAFailedSend(t *testing.T) {
	refused := &osa.Error{Kind: osa.KindPermission, App: "Messages"}
	unsure := &osa.Error{Kind: osa.KindTimeout, App: "Messages"}
	cases := map[string]struct {
		file, text error
		sends      int
		ok         bool // the file went, and the answer and the audit say so
		want       []string
	}{
		"file not sent": {file: refused, sends: 1, want: []string{"not sent: neither"}},
		"file unsure":   {file: unsure, sends: 1, want: []string{"may have been sent", "look in the conversation first", "do not send it again"}},
		"text not sent": {text: refused, sends: 2, ok: true, want: []string{"the file was sent, but the message was not", "Do not send the file again"}},
		"text unsure":   {text: unsure, sends: 2, want: []string{"the file was sent, and the message may have been", "send neither again"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			r := newHandedRig(t)
			r.sender.fileErr, r.sender.textErr = c.file, c.text
			args := m{"file_id": r.hand(t, "a.pdf", pdf, longAgo), "to": "+15555550123", "text": "Here."}
			_, state := r.ask(t, handedMessagesTool, args)
			res := r.call(t, handedMessagesTool, args, state, "accept")
			has(t, res.text(), c.want...)
			if res.IsError == c.ok || len(r.sender.sent) != c.sends {
				t.Errorf("error %v, sent %v", res.IsError, r.sender.sent)
			}
			if e := r.audit.all()[1]; c.ok && (e.Outcome != audit.OutcomeOK || e.Recipients != 1 || len(e.ItemIDs) == 0) {
				t.Errorf("audit %+v", e)
			}
		})
	}
	for err, want := range map[error]string{mailapp.ErrSendUnknown: "look in Sent first", mailapp.ErrSendFailed: "look in Sent first", mailapp.ErrNotSent: "not sent: Mail did not take it"} {
		r := newHandedRig(t)
		r.mail.err = err
		args := m{"file_ids": []string{r.hand(t, "a.pdf", pdf, longAgo)}, "to": []string{"elena@example.com"}}
		_, state := r.ask(t, handedMailTool, args)
		res := r.call(t, handedMailTool, args, state, "accept")
		has(t, res.text(), want)
		if len(r.mail.calls) != 1 {
			t.Errorf("%v: tried %d times", err, len(r.mail.calls))
		}
	}
}

func TestHandedRefusesInWordsBeforeAsking(t *testing.T) {
	r := newHandedRig(t)
	here := r.hand(t, "a.pdf", pdf, longAgo)
	link := r.call(t, handedLinkTool, m{}, "", "")
	var out handedLinkOut
	if err := json.Unmarshal(link.StructuredContent, &out); err != nil || !strings.HasPrefix(out.Link, testOwnLink) || strings.Contains(out.Link, out.FileID) {
		t.Fatalf("link %+v, %v", out, err)
	}
	mail := func(extra m) m {
		a := m{"file_ids": []string{here}, "to": []string{"elena@example.com"}}
		for k, v := range extra {
			a[k] = v
		}
		return a
	}
	cases := []struct {
		tool, want string
		args       m
		later      time.Duration
	}{
		{handedMailTool, "has not arrived yet", mail(m{"file_ids": []string{out.FileID}}), 0},
		{handedMailTool, "no file is waiting", mail(m{"file_ids": []string{"nothing"}}), 0},
		{handedMailTool, "named twice", mail(m{"file_ids": []string{here, here}}), 0},
		{handedMailTool, "1 to 10", mail(m{"file_ids": []string{}}), 0},
		{handedMailTool, "too little time left", mail(nil), waiting.TTL - time.Minute},
		{handedMailTool, "not a valid email address", mail(m{"bcc": []string{"a@example.com, b@example.com"}}), 0},
		{handedMailTool, "not a valid email address", mail(m{"to": []string{"elena@ex\u0430mple.com"}}), 0},
		{handedMailTool, "cannot be seen", mail(m{"body": "hi\U000E0041"}), 0},
		{handedMailTool, "cannot be seen", mail(m{"body": "hi\U000E0100"}), 0},
		{handedMailTool, "cannot be seen", mail(m{"subject": "hi\u3164"}), 0},
		{handedMessagesTool, "cannot be seen", m{"file_id": here, "to": "+15555550123", "text": "hi\u200d\u200d\u200d"}, 0},
		{handedMessagesTool, "cannot be seen", m{"file_id": here, "to": "+15555550123", "text": "hi\u200d"}, 0},
		{handedMailTool, "cannot be seen, U+FE0F", mail(m{"body": "He\ufe0fre is the war\u200dranty"}), 0},
		{handedMessagesTool, "cannot be seen, U+200C", m{"file_id": here, "to": "+15555550123", "text": "Here i\u200cs it"}, 0},
		{handedMailTool, "one line", mail(m{"subject": "a\nb"}), 0},
		{handedMailTool, "over 4,000 characters", mail(m{"body": strings.Repeat("x", maxWords)}), 0},
		{handedMailTool, "from is not an address", mail(m{"from": "mallory@example.com"}), 0},
		{handedMessagesTool, "no such conversation", m{"file_id": here, "chat": "iMessage;-;gone"}, 0},
		{handedMessagesTool, "either a chat or a handle", m{"file_id": here}, 0},
	}
	for _, c := range cases {
		r.later = c.later
		res := r.call(t, c.tool, c.args, "", "")
		if !res.IsError || res.RequestState != "" || !strings.Contains(res.text(), c.want) {
			t.Errorf("%s %v: %q, want %q", c.tool, c.args, res.text(), c.want)
		}
	}
	r.nothingSent(t)
}

func TestHandedLongFileNameIsCutKeepingItsEnding(t *testing.T) {
	r := newHandedRig(t)
	id := r.hand(t, strings.Repeat("n", 150)+".pdf", pdf, longAgo)
	words, _ := r.ask(t, handedMessagesTool, m{"file_id": id, "to": "+15555550123"})
	has(t, words, "nnn....pdf’ (PDF")
}

func TestNoOtherToolCanNameAWaitingFile(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	store, err := waiting.New(home)
	if err != nil {
		t.Fatal(err)
	}
	code, id, _, err := store.Create()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Take(code, "secret.txt", waiting.Source{App: "budget"}, strings.NewReader("waiting words")); err != nil {
		t.Fatal(err)
	}
	files, err := store.Claim(id)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(root, files[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(files[0].Path), filepath.Join(root, "way-in")); err != nil {
		t.Fatal(err)
	}
	d, err := drive.New(home)
	if err != nil {
		t.Fatal(err)
	}
	h := newHandler(t, testDeps(&fakeAudit{}, DriveTools(d, testCopies())))
	for _, p := range []string{rel, files[0].Path, "way-in/secret.txt"} {
		if res := callTool(t, h, "drive_read", m{"path": p}); !res.IsError || strings.Contains(res.text(), "waiting words") {
			t.Errorf("drive_read %q: %q", p, res.text())
		}
	}
}

func TestHandedQuestionSaysWhenSeveralContactsHoldANumber(t *testing.T) {
	const shared, stranger = "+15555550101", "+15555550102"
	r := newHandedRig(t)
	r.twice = map[string]bool{shared: true}
	id := r.hand(t, "a.pdf", pdf, longAgo)
	r.chats.chats["iMessage;+;one"] = messages.ChatInfo{Group: true, Name: "Family", Participants: []string{shared}}
	r.chats.chats["iMessage;+;both"] = messages.ChatInfo{Group: true, Name: "Family", Participants: []string{shared, stranger}}
	words, _ := r.ask(t, handedMessagesTool, m{"file_id": id, "to": shared})
	has(t, words, "to "+shared+" (in several of your contacts), the file")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": "iMessage;+;one"})
	has(t, words, "2 people, 1 of them in several of your contacts,")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": "iMessage;+;both"})
	has(t, words, "3 people, 1 of them not in your contacts, 1 in several of your contacts,")

	// One that Claude put there is not taken for the person's own.
	if res := r.call(t, "contact_create", m{"phones": []m{{"value": shared}}}, "", ""); res.IsError {
		t.Fatal(res.text())
	}
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "to": shared})
	has(t, words, shared+" (in several of your contacts) (added to your contacts by Claude on ")
	words, _ = r.ask(t, handedMessagesTool, m{"file_id": id, "chat": "iMessage;+;one"})
	has(t, words, "2 people, 1 of them not in your contacts,")
}

func TestHandedQuestionReadsTheContactsOnceForAllItNames(t *testing.T) {
	r := newHandedRig(t)
	id := r.hand(t, "a.pdf", pdf, longAgo)
	r.chats.chats["iMessage;+;chat1"] = messages.ChatInfo{Group: true, Participants: []string{"+15555550101", "+15555550102"}}
	for tool, args := range map[string]m{
		handedMailTool:     {"file_ids": []string{id}, "to": []string{"a@example.com", "b@example.com"}, "cc": []string{"c@example.com"}},
		handedMessagesTool: {"file_id": id, "chat": "iMessage;+;chat1"},
	} {
		r.reads = 0
		if r.ask(t, tool, args); r.reads != 1 {
			t.Errorf("%s: the contacts were read %d times", tool, r.reads)
		}
	}
}

func uploadArgs(name, content string) m {
	return m{"filename": name, "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(content))), "size_bytes": len(content)}
}

func TestAnUploadLinkIsNotMadeWithoutTheFilesSizeAndSHA256(t *testing.T) {
	r := newHandedRig(t)
	for _, drop := range [][]string{{"sha256"}, {"size_bytes"}, {"sha256", "size_bytes"}} {
		args := uploadArgs("a.pdf", pdf)
		for _, k := range drop {
			delete(args, k)
		}
		res := r.call(t, uploadLinkTool, args, "", "")
		if !res.IsError {
			t.Errorf("without %v a link was made", drop)
		}
		has(t, res.text(), "no link was made", "sha256sum 'FILE' && wc -c <'FILE'")
	}
	if got := r.linkLines(); len(got) != 0 {
		t.Errorf("logged %v", got)
	}
}

func TestTheOldNameOfTheSizeOfAnUploadIsStillTaken(t *testing.T) {
	r := newHandedRig(t)
	args := uploadArgs("a.pdf", pdf)
	args["size"], args["size_bytes"] = args["size_bytes"], 0
	if res := r.call(t, uploadLinkTool, args, "", ""); res.IsError {
		t.Fatal(res.text())
	}
}

func TestEveryLinkMadeForAFileIsLogged(t *testing.T) {
	r := newHandedRig(t)
	r.call(t, uploadLinkTool, uploadArgs("secret-name.pdf", pdf), "", "")
	r.call(t, handedLinkTool, m{}, "", "")
	lines := r.linkLines()
	if len(lines) != 2 || strings.Contains(r.logs.String(), "secret-name") {
		t.Fatalf("logged %s", r.logs.String())
	}
	has(t, lines[0], "kind=public", "bytes=17", "outcome=made")
	has(t, lines[1], "kind=app", "bytes=0", "outcome=made")
}

func TestAnUploadedFileIsSentOnlyAfterAQuestionThatSaysClaudeUploadedIt(t *testing.T) {
	r := newHandedRig(t)
	res := r.call(t, uploadLinkTool, uploadArgs("plan'; rm x.pdf", pdf), "", "")
	var out uploadLinkOut
	if err := json.Unmarshal(res.StructuredContent, &out); err != nil || res.IsError {
		t.Fatalf("%v: %s", err, res.text())
	}
	if left := out.Expires.Sub(out.UploadBy); left != waiting.TTL-waiting.UploadBy {
		t.Errorf("the command stops working %v before the file does", left)
	}
	token := regexp.MustCompile(`^curl -sS --fail-with-body -w '\\n%\{http_code\}\\n' -X POST -H 'X-Upload-Token: ([A-Za-z0-9_-]{43})' --data-binary '@FILE' 'https://mcp\.example\.com/upload'$`).FindStringSubmatch(out.Command)
	if token == nil {
		t.Fatalf("command %q", out.Command)
	}
	if _, err := r.store.TakeUpload(token[1], strings.NewReader(pdf)); err != nil {
		t.Fatal(err)
	}
	args := m{"file_id": out.FileID, "to": "+15555550123"}
	words, state := r.ask(t, handedMessagesTool, args)
	has(t, words, "‘plan'; rm x.pdf’ (PDF, 17 bytes, uploaded by Claude, from none of your apps)")
	r.nothingSent(t)
	if res := r.call(t, handedMessagesTool, args, state, "accept"); res.IsError || len(r.sender.sent) != 1 {
		t.Fatalf("sent %v: %s", r.sender.sent, res.text())
	}
	var tools []string
	for _, e := range r.audit.all() {
		if slices.Contains(e.ItemIDs, out.FileID) {
			tools = append(tools, e.Tool)
		}
	}
	if !slices.Contains(tools, uploadLinkTool) || !slices.Contains(tools, handedMessagesTool) {
		t.Errorf("the file_id is in the audit lines of %v only", tools)
	}
}

func TestAnUploadLinkIsMadeOnlyForAFileThatCanBeTaken(t *testing.T) {
	r := newHandedRig(t)
	for want, change := range map[string]m{
		"filename": {"filename": " "}, "255": {"filename": strings.Repeat("n", 256)},
		"sha256": {"sha256": strings.Repeat("a", 62)}, "64 hex": {"sha256": strings.Repeat("g", 64)},
		"1 to 31457280": {"size_bytes": -1}, "larger": {"size_bytes": waiting.MaxFileBytes + 1},
	} {
		args := uploadArgs("a.pdf", pdf)
		for k, v := range change {
			args[k] = v
		}
		res := r.call(t, uploadLinkTool, args, "", "")
		if !res.IsError {
			t.Errorf("%v: a link was made", change)
		}
		has(t, res.text(), "no link was made", want)
	}
}

func TestEachDoorBringsOnlyItsOwnLinkTool(t *testing.T) {
	for _, c := range []struct {
		link, upload string
	}{{testOwnLink, ""}, {"", testUploadURL}, {testOwnLink, testUploadURL}} {
		var names []string
		for _, tool := range listTools(t, HandedTools(testWaiting(t), c.link, c.upload, &fakeMailApp{}, &fakeChats{}, &fakeSender{}, noName, testBook(t))) {
			names = append(names, tool.Name)
			for name, open := range map[string]bool{handedLinkTool: c.link != "", uploadLinkTool: c.upload != ""} {
				if !open && strings.Contains(tool.Description, name) {
					t.Errorf("%s names %s, which is not there", tool.Name, name)
				}
			}
		}
		if slices.Contains(names, handedLinkTool) != (c.link != "") || slices.Contains(names, uploadLinkTool) != (c.upload != "") || !slices.Contains(names, handedMailTool) {
			t.Errorf("link %q, upload %q: %v", c.link, c.upload, names)
		}
	}
}

// draftCopyStates is what each thing found in Drafts must say, and whether the audit names a moved copy.
var draftCopyStates = []struct {
	name        string
	copy        mailapp.LeftCopy
	says, lacks []string
	moved       bool
}{
	{"none", mailapp.LeftCopy{}, nil, []string{"draft_copy", "Drafts could not"}, false},
	{"trashed", mailapp.LeftCopy{State: mailapp.CopyTrashed, IDs: []int64{77}},
		[]string{`"draft_copy":"moved_to_trash"`, "it is now in Trash"}, []string{"draft_copy_ids"}, true},
	{"kept", mailapp.LeftCopy{State: mailapp.CopyKept, IDs: []int64{77}},
		[]string{`"draft_copy":"still_in_drafts"`, `"draft_copy_ids":[77]`, "do not send it"}, nil, false},
	{"unsure", mailapp.LeftCopy{State: mailapp.CopyUnsure, IDs: []int64{77, 78}},
		[]string{`"draft_copy":"not_moved"`, `"draft_copy_ids":[77,78]`, "nothing was moved"}, nil, false},
	{"unchecked", mailapp.LeftCopy{State: mailapp.CopyUnchecked},
		[]string{"Drafts could not be checked for a copy"}, []string{`"draft_copy`}, false},
}

func TestEverySendSaysWhatBecameOfMailsCopy(t *testing.T) {
	for _, c := range draftCopyStates {
		check := func(tool, text string, e audit.Entry) {
			t.Helper()
			for _, s := range c.says {
				if !strings.Contains(text, s) {
					t.Errorf("%s, %s: %s lacks %s", tool, c.name, text, s)
				}
			}
			for _, s := range c.lacks {
				if strings.Contains(text, s) {
					t.Errorf("%s, %s: %s says %s", tool, c.name, text, s)
				}
			}
			// mail_send_draft deletes its own draft whatever became of the copy.
			if slices.Contains(e.ItemIDs, "77") != c.moved || tool != "mail_send_draft" && e.Deleted != c.moved {
				t.Errorf("%s, %s: audit %+v", tool, c.name, e)
			}
		}
		for tool, args := range map[string]m{
			"mail_send_new":     {"to": []string{"a@example.org"}},
			"mail_send_reply":   {"id": 5, "body": "x"},
			"mail_send_forward": {"id": 5, "to": []string{"a@example.org"}},
			"mail_send_draft":   {"id": 5},
		} {
			r := newMailRig(t)
			r.store.raw = map[int64][]byte{5: rfc822(mailOriginal)}
			r.app.acted = mailapp.Acted{Copy: c.copy}
			res := r.call(t, tool, args)
			if res.IsError {
				t.Fatalf("%s: %s", tool, res.text())
			}
			check(tool, res.text(), r.lastAudit(t))
		}
		h := newHandedRig(t)
		h.mail.acted = mailapp.Acted{Copy: c.copy}
		args := m{"file_ids": []string{h.hand(t, "a.pdf", pdf, longAgo)}, "to": []string{"a@example.org"}}
		_, state := h.ask(t, handedMailTool, args)
		res := h.call(t, handedMailTool, args, state, "accept")
		if res.IsError {
			t.Fatal(res.text())
		}
		check(handedMailTool, res.text(), h.audit.all()[1])
	}
}

func TestEverySendingToolSaysItClearsMailsCopy(t *testing.T) {
	n := 0
	for _, tool := range listTools(t, allTools(t)...) {
		if strings.HasPrefix(tool.Name, "mail_send_") {
			n++
			if !strings.Contains(tool.Description, copyClears) {
				t.Errorf("%s does not say so", tool.Name)
			}
		}
	}
	if n != 5 {
		t.Errorf("%d sending tools", n)
	}
}
