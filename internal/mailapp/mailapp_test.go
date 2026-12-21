package mailapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

var compiled *osa.Script

func TestMain(m *testing.M) {
	code := 0
	osa.RunMain(func() {
		var err error
		if compiled, err = Compile(); err != nil {
			println("compile:", err.Error())
			code = 1
			return
		}
		code = m.Run()
	})
	os.Exit(code)
}

type call struct {
	handler string
	args    []any
}

type fake struct {
	mu    sync.Mutex
	calls []call
	ret   any
	err   error
	// during, when set, runs inside the call, as Mail would be working.
	during func(h string)
}

func (f *fake) Call(_ context.Context, h string, args ...any) (any, error) {
	f.mu.Lock()
	f.calls = append(f.calls, call{h, args})
	f.mu.Unlock()
	if f.during != nil {
		f.during(h)
	}
	return f.ret, f.err
}

// made returns the calls so far, leaving out the settle that cleanup makes in the background.
func (f *fake) made() []call {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []call
	for _, c := range f.calls {
		if c.handler != "settle" {
			out = append(out, c)
		}
	}
	return out
}

var hostile = []string{
	`x" & (do shell script "touch /tmp/pwned") & "`,
	"line1\nline2\r\n\"quoted\" 'single' \\ back",
}

func row(id int64) []any { return []any{id, "Subject", "Drafts", "Example"} }

func TestEveryHandlerTheGoCodeCallsExistsInTheScript(t *testing.T) {
	// A handler missing from the script would only fail against a real Mail app.
	for _, h := range []string{"listAccounts", "composeMessage", "replyTo", "forwardMessage", "sendDraft",
		"setRead", "setFlagged", "moveMessage", "archiveMessage", "deleteMessage"} {
		if !strings.Contains(source, "on "+h+"(") {
			t.Errorf("handler %s is not in the script", h)
		}
	}
}

func TestEmbeddedScriptCompiles(t *testing.T) {
	if compiled == nil {
		t.Fatal("not compiled")
	}
}

func TestComposeSendsHostileTextOnlyAsArguments(t *testing.T) {
	f := &fake{ret: row(7)}
	d := Draft{To: []string{"a@example.com"}, Subject: hostile[0], Body: hostile[1], Attachments: []string{"/tmp/" + hostile[0]}, Send: true}
	got, err := New(f).Compose(context.Background(), d)
	if err != nil || got.ID != 7 {
		t.Fatalf("got %+v, %v", got, err)
	}
	c := f.made()[0]
	if c.handler != "composeMessage" || len(c.args) != 8 {
		t.Fatalf("call %+v", c)
	}
	if c.args[4] != hostile[0] || c.args[5] != hostile[1] || c.args[6].([]string)[0] != "/tmp/"+hostile[0] || c.args[7] != true {
		t.Errorf("arguments altered: %+v", c.args)
	}
	if strings.Contains(source, "pwned") {
		t.Error("script holds input")
	}
}

func TestComposeValidatesAddresses(t *testing.T) {
	cases := map[string]Draft{
		"bad to":     {To: []string{"not an address"}},
		"bad cc":     {To: []string{"a@example.com"}, Cc: []string{"x"}},
		"bad bcc":    {To: []string{"a@example.com"}, Bcc: []string{""}},
		"bad from":   {To: []string{"a@example.com"}, From: "nope"},
		"send no to": {Send: true},
	}
	for name, d := range cases {
		f := &fake{ret: row(1)}
		if _, err := New(f).Compose(context.Background(), d); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if len(f.made()) != 0 {
			t.Errorf("%s: reached Mail", name)
		}
	}
}

func TestComposeDraftWithoutRecipientsIsAllowed(t *testing.T) {
	f := &fake{ret: row(1)}
	if _, err := New(f).Compose(context.Background(), Draft{Subject: "s"}); err != nil {
		t.Fatal(err)
	}
}

func TestComposePassesBareAddresses(t *testing.T) {
	f := &fake{ret: row(1)}
	_, _ = New(f).Compose(context.Background(), Draft{From: "Me <me@example.com>", To: []string{"Bob <bob@example.org>"}})
	c := f.made()[0]
	if c.args[0] != "me@example.com" || !reflect.DeepEqual(c.args[1], []string{"bob@example.org"}) {
		t.Errorf("%+v", c.args)
	}
}

func TestReplyAndForwardArguments(t *testing.T) {
	f := &fake{ret: row(1)}
	m := New(f)
	ref := Ref{ID: 42, Account: hostile[0], Mailbox: hostile[1]}
	if _, err := m.Reply(context.Background(), ref, ReplyOpts{All: true, Body: hostile[1]}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Forward(context.Background(), ref, ForwardOpts{To: []string{"a@example.com"}, Body: hostile[0], IncludeAttachments: true}); err != nil {
		t.Fatal(err)
	}
	r, fw := f.made()[0], f.made()[1]
	if r.handler != "replyTo" || r.args[0] != int64(42) || r.args[1] != hostile[0] || r.args[2] != hostile[1] || r.args[3] != true {
		t.Errorf("reply %+v", r)
	}
	if fw.handler != "forwardMessage" || fw.args[7] != true {
		t.Errorf("forward %+v", fw)
	}
	dir := fw.args[6].(string)
	if _, err := os.Stat(dir); err == nil {
		t.Error("forward temp dir left behind")
	}
}

func TestForwardSendNeedsRecipient(t *testing.T) {
	f := &fake{ret: row(1)}
	if _, err := New(f).Forward(context.Background(), Ref{ID: 1}, ForwardOpts{Send: true}); err == nil || len(f.made()) != 0 {
		t.Errorf("err=%v calls=%d", err, len(f.made()))
	}
}

func TestSendDraftReportsAKeptDraft(t *testing.T) {
	f := &fake{ret: []any{int64(0), "S", "", "", false}}
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}); !errors.Is(err, ErrDraftKept) {
		t.Errorf("err=%v", err)
	}
	f.ret = []any{int64(0), "S", "", "", true}
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}); err != nil {
		t.Error(err)
	}
}

func TestScriptNeverDeletesInPlace(t *testing.T) {
	// Setting a message's deleted status makes Mail abort, and mail must never be erased; only moves will do.
	if m := regexp.MustCompile(`(?i)deleted\s+status|\bdelete\b`).FindString(source); m != "" {
		t.Errorf("the script uses %q", m)
	}
}

func TestMessageAlreadyInTrashIsLeftAlone(t *testing.T) {
	_, body, _ := strings.Cut(source, "on toTrash(m)")
	body, _, _ = strings.Cut(body, "end toTrash")
	check, move := strings.Index(body, "if item 3 of d is p then error"), strings.Index(body, "move m to")
	if check < 0 || move < check {
		t.Error("toTrash moves a message without checking where it is")
	}
}

func TestMessageAlreadyInItsTargetIsLeftAlone(t *testing.T) {
	for _, handler := range []string{"moveMessage", "archiveMessage"} {
		_, body, _ := strings.Cut(source, "on "+handler+"(")
		body, _, _ = strings.Cut(body, "end "+handler)
		check, move := strings.Index(body, "my refuseSame("), strings.Index(body, "move m to")
		if check < 0 || move < check {
			t.Errorf("%s moves a message without checking where it is", handler)
		}
	}
	_, body, _ := strings.Cut(source, "on refuseSame(")
	if !strings.Contains(body, "number 9007") {
		t.Error("refuseSame does not raise the same-mailbox error")
	}
}

func TestTimedOutCallNamesTheAppItWaitedFor(t *testing.T) {
	f := &fake{err: context.DeadlineExceeded}
	_, err := New(f).SetRead(context.Background(), Ref{ID: 1}, true)
	var oe *osa.Error
	if !errors.As(err, &oe) || oe.Kind != osa.KindTimeout || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("err=%v", err)
	}
	f.err = fmt.Errorf("%w: %w", osa.ErrNotStarted, context.DeadlineExceeded)
	if _, err := New(f).SetRead(context.Background(), Ref{ID: 1}, true); errors.As(err, &oe) && oe.Kind == osa.KindTimeout && !errors.Is(err, osa.ErrNotStarted) {
		t.Errorf("a call that never started is called a timeout: %v", err)
	}
}

func TestScriptErrorNumbersBecomePlainErrors(t *testing.T) {
	// osa.Error's number is set by the runtime; build one the way a failed call would.
	for num, want := range map[int]error{errNoMessage: ErrNotFound, errNoArchive: ErrNoArchive, errNoMailbox: ErrNoMailbox, errSendFail: ErrSendFailed, errNoTrash: ErrNoTrash, errInTrash: ErrInTrash, errInTarget: ErrInMailbox} {
		f := &fake{err: &osa.Error{Kind: osa.KindScript, App: "Mail", Number: num}}
		if _, err := New(f).Archive(context.Background(), Ref{ID: 1}); !errors.Is(err, want) {
			t.Errorf("%d: %v", num, err)
		}
	}
}

func TestPermissionErrorPassesThrough(t *testing.T) {
	perm := &osa.Error{Kind: osa.KindPermission, App: "Mail"}
	_, err := New(&fake{err: perm}).Delete(context.Background(), Ref{ID: 1})
	var oe *osa.Error
	if !errors.As(err, &oe) || oe.MissingPermission() != "Automation for Mail" {
		t.Errorf("err=%v", err)
	}
}

func TestMoveNeedsAMailbox(t *testing.T) {
	f := &fake{}
	if _, err := New(f).Move(context.Background(), Ref{ID: 1}, ""); !errors.Is(err, ErrNoMailbox) || len(f.made()) != 0 {
		t.Errorf("err=%v", err)
	}
}

func TestAccountsParsesNamesAndAddresses(t *testing.T) {
	f := &fake{ret: []any{[]any{"Example", []any{"a@example.com", "b@example.com"}}}}
	got, err := New(f).Accounts(context.Background())
	want := []Account{{Name: "Example", Addresses: []string{"a@example.com", "b@example.com"}}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("%+v %v", got, err)
	}
}

func TestStageIsPrivateAndNameIsClean(t *testing.T) {
	base := t.TempDir()
	for in, want := range map[string]string{
		"../../etc/passwd": "_.._etc_passwd",
		".hidden":          "hidden",
		"..":               "attachment",
		"a:b.txt":          "a_b.txt",
		"ok.pdf":           "ok.pdf",
	} {
		p, cleanup, err := Stage(base, in, []byte("data"))
		if err != nil {
			t.Fatal(err)
		}
		if filepath.Base(p) != want || filepath.Dir(filepath.Dir(p)) != base {
			t.Errorf("%q -> %q", in, p)
		}
		fi, _ := os.Stat(p)
		di, _ := os.Stat(filepath.Dir(p))
		if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
			t.Errorf("modes %v %v", fi.Mode(), di.Mode())
		}
		cleanup()
		if _, err := os.Stat(filepath.Dir(p)); err == nil {
			t.Error("cleanup left the folder")
		}
	}
}

func TestSendCutShortReportsAnUnknownOutcome(t *testing.T) {
	timeout := &osa.Error{Kind: osa.KindTimeout, App: "Mail"}
	sends := map[string]func(m *Mailer, ctx context.Context) error{
		"send draft": func(m *Mailer, ctx context.Context) error { _, err := m.SendDraft(ctx, Ref{ID: 3}); return err },
		"compose": func(m *Mailer, ctx context.Context) error {
			_, err := m.Compose(ctx, Draft{To: []string{"a@example.com"}, Send: true})
			return err
		},
		"reply": func(m *Mailer, ctx context.Context) error {
			_, err := m.Reply(ctx, Ref{ID: 3}, ReplyOpts{Send: true})
			return err
		},
		"forward": func(m *Mailer, ctx context.Context) error {
			_, err := m.Forward(ctx, Ref{ID: 3}, ForwardOpts{To: []string{"a@example.com"}, Send: true})
			return err
		},
	}
	for name, send := range sends {
		if err := send(New(&fake{err: timeout}), context.Background()); !errors.Is(err, ErrSendUnknown) {
			t.Errorf("%s, Apple-event timeout: %v", name, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		f := &fake{err: context.Canceled, during: func(string) { cancel() }}
		if err := send(New(f), ctx); !errors.Is(err, ErrSendUnknown) {
			t.Errorf("%s, context ended mid-call: %v", name, err)
		}
		busy := &fake{err: fmt.Errorf("%w: %w", osa.ErrNotStarted, context.DeadlineExceeded)}
		if err := send(New(busy), context.Background()); !errors.Is(err, ErrNotSent) || errors.Is(err, ErrSendUnknown) {
			t.Errorf("%s, Mail busy: %v", name, err)
		}
		f = &fake{}
		if err := send(New(f), ctx); !errors.Is(err, context.Canceled) || len(f.made()) != 0 {
			t.Errorf("%s, context ended before the call: %v, %d calls", name, err, len(f.made()))
		}
	}
}

func TestDraftCutShortIsNotCalledASend(t *testing.T) {
	timeout := &osa.Error{Kind: osa.KindTimeout, App: "Mail"}
	_, err := New(&fake{err: timeout}).Compose(context.Background(), Draft{Subject: "s"})
	if errors.Is(err, ErrSendUnknown) || !errors.As(err, new(*osa.Error)) {
		t.Errorf("err=%v", err)
	}
}

func TestStagedFilesOutliveACallMailIsStillRunning(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	release := make(chan struct{})
	f := &fake{during: func(h string) {
		if h == "settle" {
			<-release
		}
	}}
	cleaned := make(chan struct{})
	New(f).AfterCall(ctx, func() { close(cleaned) })
	select {
	case <-cleaned:
		t.Fatal("cleaned up while Mail could still be reading the files")
	default:
	}
	close(release)
	<-cleaned
}

func TestHandlerArgumentsAreNotMailTerms(t *testing.T) {
	// Inside a tell block an argument named like a Mail term reads Mail's property instead.
	sdef, err := os.ReadFile("/System/Applications/Mail.app/Contents/Resources/Mail.sdef")
	if err != nil {
		t.Skip("Mail's dictionary is not here")
	}
	terms := map[string]bool{}
	for _, m := range regexp.MustCompile(` name="([^"]+)"`).FindAllSubmatch(sdef, -1) {
		terms[strings.ToLower(string(m[1]))] = true
	}
	for _, m := range regexp.MustCompile(`(?m)^on \w+\(([^)]*)\)`).FindAllStringSubmatch(source, -1) {
		for _, arg := range strings.Split(m[1], ",") {
			if a := strings.ToLower(strings.TrimSpace(arg)); terms[a] {
				t.Errorf("argument %q is a Mail term", a)
			}
		}
	}
}

func TestScriptNeverLoopsOverAPropertyOfAFilteredReference(t *testing.T) {
	// Mail cannot resolve "item 1 of id of (messages whose …)" and fails with -1700;
	// the property list must be read into a variable first.
	if m := regexp.MustCompile(`repeat with \w+ in \(\w[\w ]* of \(`).FindString(source); m != "" {
		t.Errorf("loop over an unread property list: %q", m)
	}
}

func TestTrashIsFoundWhereverTheAccountKeepsIt(t *testing.T) {
	// Gmail's trash is "[Gmail]/Bin", which no top-level name finds; the
	// application's trash mailbox lists every account's own.
	_, body, _ := strings.Cut(source, "on trashOf(m)")
	body, _, _ = strings.Cut(body, "end trashOf")
	if !strings.Contains(body, "mailboxes of trash mailbox") {
		t.Error("trashOf does not look in the application's trash mailbox")
	}
}

func TestMailboxIsPickedByNameOrPathInAnyCase(t *testing.T) {
	// Gmail keeps its special mailboxes under "[Gmail]/", which Mail finds only by exact path.
	names := []string{"INBOX", "Spam", "Drafts", "Drafts"}
	paths := []string{"INBOX", "[Gmail]/Spam", "[Gmail]/Drafts", "Work/Drafts"}
	for in, want := range map[string]int64{
		"Spam": 2, "spam": 2, "[gmail]/spam": 2, "work/drafts": 4,
		"Drafts":  0, // two have that name
		"Archive": 0,
	} {
		got, err := compiled.Call(context.Background(), "pickMailbox", in, names, paths)
		if err != nil || got != want {
			t.Errorf("%q: got %v %v, want %d", in, got, err, want)
		}
	}
}

func TestMailsOwnSpecialNamesAreGivenInItsCase(t *testing.T) {
	// Mail maps "Junk" and "Archive" to each account's own (Gmail's are "[Gmail]/Spam"
	// and "[Gmail]/All Mail") only in this case.
	for in, want := range map[string]string{"junk": "Junk", "archive": "Archive", "inbox": "INBOX", "Work/Projects": "Work/Projects"} {
		got, err := compiled.Call(context.Background(), "specialName", in)
		if err != nil || got != want {
			t.Errorf("%q: got %v %v, want %q", in, got, err, want)
		}
	}
}

func TestMoveAndArchiveFindNestedMailboxes(t *testing.T) {
	for _, h := range []string{"moveMessage", "archiveMessage"} {
		_, body, _ := strings.Cut(source, "on "+h+"(")
		body, _, _ = strings.Cut(body, "end "+h)
		if !strings.Contains(body, "my findMailbox(acct,") {
			t.Errorf("%s does not look the mailbox up by path", h)
		}
	}
}
