package mailapp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	for _, h := range []string{"listAccounts", "syncAccounts", "composeMessage", "replyTo", "forwardMessage", "sendDraft",
		"setRead", "setFlagged", "moveMessage", "archiveMessage", "deleteMessage", "draftsLike", "trashCopy"} {
		if !strings.Contains(source, "on "+h+"(") {
			t.Errorf("handler %s is not in the script", h)
		}
	}
}

// arguments counts those of a list opened just before s, or -1 if it never closes.
func arguments(s string) int {
	n, depth, quoted := 1, 0, false
	for i, r := range s {
		switch {
		case r == '"':
			quoted = !quoted
		case quoted:
		case r == '(' || r == '{':
			depth++
		case (r == ')' || r == '}') && depth > 0:
			depth--
		case r == ')':
			if i == 0 {
				return 0
			}
			return n
		case r == ',' && depth == 0:
			n++
		}
	}
	return -1
}

func TestTheScriptCallsItsHandlersWithTheArgumentsTheyTake(t *testing.T) {
	// AppleScript compiles a call with the wrong number of arguments, and fails only when it runs.
	takes := map[string]int{}
	for _, m := range regexp.MustCompile(`(?m)^on (\w+)\(`).FindAllStringSubmatchIndex(source, -1) {
		takes[source[m[2]:m[3]]] = arguments(source[m[1]:])
	}
	for _, m := range regexp.MustCompile(`\bmy (\w+)\(`).FindAllStringSubmatchIndex(source, -1) {
		name := source[m[2]:m[3]]
		if got, want := arguments(source[m[1]:]), takes[name]; got != want {
			t.Errorf("%s takes %d arguments and is given %d", name, want, got)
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
	if _, err := m.Forward(context.Background(), ref, ForwardOpts{To: []string{"a@example.com"}, Body: hostile[0], IncludeAttachments: true, Attachments: []string{"/staged/a.txt"}, Mails: 2}); err != nil {
		t.Fatal(err)
	}
	r, fw := f.made()[0], f.made()[1]
	if r.handler != "replyTo" || r.args[0] != int64(42) || r.args[1] != hostile[0] || r.args[2] != hostile[1] || r.args[3] != true {
		t.Errorf("reply %+v", r)
	}
	if fw.handler != "forwardMessage" || fw.args[7] != true {
		t.Errorf("forward %+v", fw)
	}
	if got, _ := fw.args[9].([]string); len(got) != 1 || got[0] != "/staged/a.txt" {
		t.Errorf("forward attachments %+v", fw.args[9])
	}
	if len(fw.args) != 11 || fw.args[10] != 2 {
		t.Errorf("forward was not told of the attached mails: %+v", fw.args)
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
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}, nil, 0); !errors.Is(err, ErrDraftKept) {
		t.Errorf("err=%v", err)
	}
	f.ret = []any{int64(0), "S", "", "", true}
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}, nil, 0); err != nil {
		t.Error(err)
	}
}

func TestScriptNeverDeletesInPlace(t *testing.T) {
	// Setting a message's deleted status makes Mail abort, and mail must never be erased; only moves will do.
	// The one thing the script may delete is a signature.
	rest := strings.ReplaceAll(source, "delete signature ", "")
	if m := regexp.MustCompile(`(?i)deleted\s+status|\bdelete\b`).FindString(rest); m != "" {
		t.Errorf("the script uses %q", m)
	}
}

func TestOnlyTheSignaturesMadeForABodyAreRemoved(t *testing.T) {
	for name, want := range map[string]bool{
		"icloud-mcp body 00000000-0000-0000-0000-000000000000": true,
		"iCloud-MCP body 00000000-0000-0000-0000-000000000000": false,
		"icloud-mcp bodywork": false,
		"icloud-mcp":          false,
		"Work":                false,
		"":                    false,
	} {
		got, err := compiled.Call(context.Background(), "isOurs", name)
		if err != nil || got != want {
			t.Errorf("%q: got %v %v, want %v", name, got, err, want)
		}
	}
	inOrder(t, "removeLeftSignatures", "if my isOurs(contents of n) then my removeSignature(contents of n)")
}

func TestTheSignatureOutlivesTheAttachingAndIsRemovedOnEveryWayOut(t *testing.T) {
	// Attaching a file rebuilds the message, and Mail then loses a body whose signature is gone.
	inOrder(t, "deliver", "my prepareBody(m, pBody, pSigned)", "my addRecipients(", "my attachFiles(", "my finish(",
		"on error msg number n", "my removeSignature(sigName)", "error msg number n")
	if n := strings.Count(source, "my attachFiles("); n != 1 {
		t.Errorf("files are attached in %d places", n)
	}
	inOrder(t, "finish", "my applySignature(m, pSig)", "send m", "my removeSignature(pSig)")
	inOrder(t, "finish", "my applySignature(m, pSig)", "save m", "my removeSignature(pSig)", "my savedDraft(")
	inOrder(t, "applySignature", "set message signature of m to signature pName", "name of message signature of m", "is not pName then error")
}

func TestASignatureHoldsTheBodyWhenOnlyWhiteSpaceDiffers(t *testing.T) {
	for _, c := range []struct {
		got, want string
		same      bool
	}{
		{"one two\nthree ", "one two\r\n\r\nthree", true},
		{"a\u00a0b\ufffc\u2028c", "a b\tc", true},
		{"Jos\u00e9 \u5c71\u7530 \U0001F600 <b>&amp;</b>", "Jos\u00e9 \u5c71\u7530 \U0001F600 <b>&amp;</b>", true},
		{"one two", "one Two", false},
		{"one", "one two", false},
		{"bold", "<b>bold</b>", false},
		{"", "text", false},
	} {
		got, err := compiled.Call(context.Background(), "sameText", c.got, c.want)
		if err != nil || got != c.same {
			t.Errorf("%q and %q: got %v %v, want %v", c.got, c.want, got, err, c.same)
		}
	}
}

func TestADraftsTextLosesOnlyTheBlankLinesAtItsEnds(t *testing.T) {
	for in, want := range map[string]string{
		"\n\nHello\n\n\nbye\n\n":            "Hello\n\n\nbye",
		"\r\n \u00a0\r\n  indented\r\n\t\n": "  indented",
		"\u2028\ufffc\n\nHello\n\ufffc\n":   "Hello",
		"Hello":                             "Hello",
		"\n \n":                             "",
		"":                                  "",
	} {
		got, err := compiled.Call(context.Background(), "trimBlankLines", in)
		if err != nil || got != want {
			t.Errorf("%q: got %q %v, want %q", in, got, err, want)
		}
	}
}

// The script runs on the main thread, where no time-out stops it.
func TestManyBlankLinesAreTrimmedQuickly(t *testing.T) {
	blank := strings.Repeat("\n", 200_000)
	for name, c := range map[string]struct{ in, want string }{
		"in the middle": {"a\n" + blank + "b", "a\n" + blank + "b"},
		"at the start":  {blank + "b", "b"},
		"at the end":    {"a" + blank, "a"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		got, err := compiled.Call(ctx, "trimBlankLines", c.in)
		cancel()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s, _ := got.(string); s != c.want {
			t.Errorf("%s: got %d bytes, want %d", name, len(s), len(c.want))
		}
	}
}

func TestAForwardIsRefusedWhenAnAttachedMailIsNotAmongTheOriginalsFiles(t *testing.T) {
	// Checked before the caller's own files are added, and only when the original's go along.
	inOrder(t, "forwardMessage", "if pWithAtts then\n", "my saveAttachments(orig, pDir)", "my requireMails(paths, pMails)",
		"end if", "paths & pAtts", "to forward orig")
}

func TestASentDraftIsNotSignedTwice(t *testing.T) {
	// A draft's text already ends with the person's signature.
	inOrder(t, "sendDraft", "my deliver(m, theBody, toL, ccL, bccL, paths, true, earlier, true)")
	inOrder(t, "composeMessage", "pSend, earlier, false)")
	inOrder(t, "replyTo", "pSend, earlier, false)")
	inOrder(t, "forwardMessage", "pSend, earlier, false)")
	inOrder(t, "deliver", "my prepareBody(m, pBody, pSigned)")
	inOrder(t, "prepareBody", `if pBody is "" then`, "if pSigned then my dropSignature(m)", "if not pSigned then",
		"content of own", "my removeSignature(sigName)", "if pSigned then my dropSignature(m)", "set content of m to pBody")
	inOrder(t, "dropSignature", "try", "set message signature of m to missing value")
}

func TestTheAnswerSaysWhenTheTextWentInAsAQuotation(t *testing.T) {
	for _, c := range []struct {
		ret    []any
		quoted bool
	}{
		{row(1), false},
		{append(row(1), "quoted"), true},
		{[]any{int64(0), "S", "", "", true, nil, nil}, false},
		{[]any{int64(0), "S", "", "", true, nil, nil, "quoted"}, true},
	} {
		a, err := New(&fake{ret: c.ret}).Compose(context.Background(), Draft{Subject: "s"})
		if err != nil || a.Quoted != c.quoted {
			t.Errorf("%v: %+v %v", c.ret, a, err)
		}
	}
}

func TestADraftsTextIsTrimmedBeforeItIsMadeAnew(t *testing.T) {
	inOrder(t, "sendDraft", "my trimBlankLines(", "my buildMessage(")
}

// handlerOf returns the body of one handler of the script.
func handlerOf(t *testing.T, name string) string {
	t.Helper()
	_, rest, ok := strings.Cut(source, "\non "+name+"(")
	body, _, ended := strings.Cut(rest, "\nend "+name)
	if !ok || !ended {
		t.Fatalf("no handler %s", name)
	}
	return body
}

// inOrder checks that each step appears in the handler after the one before it.
func inOrder(t *testing.T, name string, steps ...string) {
	t.Helper()
	rest := handlerOf(t, name)
	for _, s := range steps {
		_, after, ok := strings.Cut(rest, s)
		if !ok {
			t.Errorf("%s: %q is missing or out of order", name, s)
			return
		}
		rest = after
	}
}

func TestMessageAlreadyWhereItGoesIsLeftAlone(t *testing.T) {
	for _, c := range []struct {
		at, target string
		refused    bool
	}{
		{"[Gmail]/Bin", "[Gmail]/Bin", true},
		{"INBOX", "[Gmail]/Bin", false},
		{"trash", "Trash", false}, // names differ by case on some servers
	} {
		_, err := compiled.Call(context.Background(), "refuseSame", c.at, c.target, errInTrash)
		var oe *osa.Error
		if got := errors.As(err, &oe) && oe.Number == errInTrash; got != c.refused || !c.refused && err != nil {
			t.Errorf("%s to %s: %v", c.at, c.target, err)
		}
	}
	inOrder(t, "toTrash", "my refuseSame(item 3 of d, p, 9006)", "move m to tgt")
	inOrder(t, "moveMessage", "my refuseTrash(m, my pathOf(tgt))", "move m to tgt")
	inOrder(t, "refuseTrash", "my pathOf(my trashOf(m))", "my refuseSame(pTargetPath, p, 9010)")
	for _, h := range []string{"moveMessage", "archiveMessage"} {
		inOrder(t, h, "my refuseSame(item 3 of d, my pathOf(tgt), 9007)", "move m to tgt")
	}
}

func TestOnlyADraftIsSentAsADraft(t *testing.T) {
	inOrder(t, "sendDraft", "my findDraft(pId, pAcct, pBox)", "my buildMessage(")
	inOrder(t, "findDraft", "messages of drafts mailbox whose id is pId", "then return item 1 of ms", "number 9008")
	if n := strings.Count(handlerOf(t, "findDraft"), "return"); n != 1 {
		t.Errorf("findDraft returns a message in %d places", n)
	}
}

func TestAnAttachmentNotDownloadedStopsTheCallBeforeAnythingIsMade(t *testing.T) {
	inOrder(t, "saveAttachments", `if not (downloaded of a) then error "attachment not downloaded" number 9009`, "save a in")
	inOrder(t, "sendDraft", "my saveAttachments(", "my buildMessage(")
	inOrder(t, "forwardMessage", "my saveAttachments(", "to forward orig")
	inOrder(t, "forwardMessage", "paths & pAtts", "my deliver(r, pBody, pTo, {}, {}, paths, pSend,")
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
	for num, want := range map[int]error{errNoMessage: ErrNotFound, errNoArchive: ErrNoArchive, errNoMailbox: ErrNoMailbox, errSendFail: ErrSendFailed, errNoTrash: ErrNoTrash, errInTrash: ErrInTrash, errInTarget: ErrInMailbox, errIsTrash: ErrIsTrash,
		errNotDraft: ErrNotDraft, errNoContent: ErrNotDownloaded, errMailLost: ErrMailNotCarried} {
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

func TestSyncReturnsHowManyAccountsWereAsked(t *testing.T) {
	f := &fake{ret: int64(3)}
	n, err := New(f).Sync(context.Background())
	if err != nil || n != 3 || f.made()[0].handler != "syncAccounts" {
		t.Errorf("got %d, %v, calls %v", n, err, f.made())
	}
}

func TestSyncReportsAMissingPermission(t *testing.T) {
	_, err := New(&fake{err: &osa.Error{Kind: osa.KindPermission, App: "Mail"}}).Sync(context.Background())
	var oe *osa.Error
	if !errors.As(err, &oe) || oe.MissingPermission() != "Automation for Mail" {
		t.Errorf("err=%v", err)
	}
}

func TestSyncAsksEveryEnabledAccountAndOnlyAPermissionErrorStopsIt(t *testing.T) {
	// The first request stands outside any try, so that a refused permission is reported;
	// one account that fails does not stop the others.
	inOrder(t, "syncAccounts", "check for new mail", "repeat with a in accounts", "try", "if enabled of a then", "synchronize with", "end try", "end repeat") //nolint:misspell // Mail's own command name
	before, _, _ := strings.Cut(handlerOf(t, "syncAccounts"), "check for new mail")
	if strings.Contains(before, "try") {
		t.Error("the first request is inside a try")
	}
}

func TestADraftIsRefusedWhenItsAttachedMailIsNotAmongTheSavedFiles(t *testing.T) {
	for _, c := range []struct {
		files   []string
		mails   int
		refused bool
	}{
		{[]string{}, 0, false},
		{[]string{"/d/a.pdf"}, 0, false},
		{[]string{"/d/original.eml", "/d/2-Original.EML"}, 2, false},
		{[]string{"/d/original.eml", "/d/a.pdf"}, 2, true},
		{[]string{"/d/original.eml.txt"}, 1, true},
		{[]string{}, 1, true},
	} {
		_, err := compiled.Call(context.Background(), "requireMails", c.files, c.mails)
		var oe *osa.Error
		if got := errors.As(err, &oe) && oe.Number == errMailLost; got != c.refused || !c.refused && err != nil {
			t.Errorf("%v with %d mails: %v", c.files, c.mails, err)
		}
	}
}

func TestTheAttachedMailsAreCountedBeforeAnythingIsMade(t *testing.T) {
	inOrder(t, "sendDraft", "my saveAttachments(dm, pDir)", "my requireMails(paths, pMails)", "my buildMessage(")

	f := &fake{ret: []any{int64(0), "S", "", "", true}}
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}, nil, 2); err != nil {
		t.Fatal(err)
	}
	if args := f.made()[0].args; len(args) != 6 || args[4] != 2 {
		t.Errorf("the script was given %v", args)
	}
}

func TestMoveNeedsAMailbox(t *testing.T) {
	f := &fake{}
	if _, err := New(f).Move(context.Background(), Ref{ID: 1}, ""); !errors.Is(err, ErrNoMailbox) || len(f.made()) != 0 {
		t.Errorf("err=%v", err)
	}
}

func TestAccountsParsesNamesAndAddresses(t *testing.T) {
	f := &fake{ret: []any{[]any{"Example", []any{"a@example.com", "b@example.com"}, "ID-1"}}}
	got, err := New(f).Accounts(context.Background())
	want := []Account{{Name: "Example", ID: "ID-1", Addresses: []string{"a@example.com", "b@example.com"}}}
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
		"send draft": func(m *Mailer, ctx context.Context) error { _, err := m.SendDraft(ctx, Ref{ID: 3}, nil, 0); return err },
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

func TestTrashIsTheOneOfTheMessagesOwnAccount(t *testing.T) {
	// Gmail's trash is "[Gmail]/Bin", which no top-level name finds; the
	// application's trash mailbox lists every account's own.
	inOrder(t, "trashOf", "id of acct", "mailboxes of trash mailbox", "my accountIdOf(contents of b)", "my pickOwned(acctId, owners)")
	for _, c := range []struct {
		acct   string
		owners []string
		want   int64
	}{
		{"id-b", []string{"id-a", "id-b"}, 2},
		{"id-b", []string{"", "id-b"}, 2}, // a local mailbox has no account
		{"id-c", []string{"id-a", ""}, 0},
		{"", []string{"", "id-a"}, 0},
	} {
		got, err := compiled.Call(context.Background(), "pickOwned", c.acct, c.owners)
		if err != nil || got != c.want {
			t.Errorf("%q in %q: got %v %v, want %d", c.acct, c.owners, got, err, c.want)
		}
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

func TestMoveFindsNestedMailboxesButArchiveTakesOnlyTheAccountsOwn(t *testing.T) {
	inOrder(t, "moveMessage", "my findMailbox(acct, pTarget)")
	inOrder(t, "archiveMessage", `my namedMailbox(acct, {"Archive"})`)
	if strings.Contains(handlerOf(t, "archiveMessage"), "findMailbox") {
		t.Error("archiving searches for a folder that happens to be called Archive")
	}
}

func TestRefuseTrashSkipsOnlyAMissingTrash(t *testing.T) {
	h := handlerOf(t, "refuseTrash")
	if strings.Contains(h, "on error\n") {
		t.Error("a bare on error lets a move proceed after any failure")
	}
	inOrder(t, "refuseTrash", "on error number n", "if n is not 9005 then error number n")
}

func TestSavedAttachmentsNeverShareAName(t *testing.T) {
	cases := []struct {
		name string
		used []any
		i    int64
		want string
	}{
		{"a.pdf", []any{}, 1, "a.pdf"},
		{"a.pdf", []any{"a.pdf"}, 2, "2-a.pdf"},
		{"a.pdf", []any{"a.pdf", "3-a.pdf"}, 3, "4-a.pdf"},
		{"A.PDF", []any{"a.pdf"}, 2, "2-A.PDF"},
		{"a.pdf", []any{"a.pdf", "2-A.pdf", "3-a.pdf"}, 2, "4-a.pdf"},
	}
	for _, c := range cases {
		got, err := compiled.Call(context.Background(), "freeName", c.name, c.used, c.i)
		if err != nil || got != c.want {
			t.Errorf("%q after %v: got %v %v, want %q", c.name, c.used, got, err, c.want)
		}
	}
}

func TestEachSavedAttachmentTakesItsNameFromFreeName(t *testing.T) {
	inOrder(t, "saveAttachments", "set n to my safeName(name of a)", "set n to my freeName(n, used, i)", "set end of used to n", "save a in")
}

func TestFoldersMacOSNamesAreTakenOnlyInTheAppsOwnContainer(t *testing.T) {
	container := t.TempDir()
	for name, c := range map[string]struct {
		home, dir string
		taken     bool
	}{
		"sandboxed, in its container":      {container, filepath.Join(container, "tmp"), true},
		"sandboxed, outside its container": {container, t.TempDir(), false},
		"not sandboxed":                    {os.Getenv("HOME"), t.TempDir(), false},
	} {
		t.Setenv("HOME", c.home)
		theirs := filepath.Join(c.dir, "TemporaryItems", "NSIRD_Other App_1")
		if err := os.MkdirAll(theirs, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := ClearStale(c.dir); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(theirs); os.IsNotExist(err) != c.taken {
			t.Errorf("%s: taken %t", name, !c.taken)
		}
	}
	// A developer's temporary folder may lie anywhere, the home folder included.
	if ownTemp("/Users/x", "/Users/x", "/Users/x/tmp") {
		t.Error("not sandboxed, yet the folder counts as the app's own")
	}
}

func TestClearOlderRemovesOnlyOldStagedFolders(t *testing.T) {
	base := t.TempDir()
	t.Setenv("HOME", base) // as the App Sandbox does
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	for name, age := range map[string]time.Duration{tempPrefix + "old": 2 * time.Hour, tempPrefix + "new": 10 * time.Minute, "other-old": 2 * time.Hour,
		// macOS names them after the app's display name, spaces and all.
		"TemporaryItems/NSIRD_iCloud MCP_old": 2 * time.Hour, "TemporaryItems/NSIRD_iCloud MCP_new": 10 * time.Minute, "TemporaryItems/other_old": 2 * time.Hour} {
		dir := filepath.Join(base, name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(dir, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if err := ClearOlder(base, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, pattern := range []string{"*", "TemporaryItems/*"} {
		found, _ := fs.Glob(os.DirFS(base), pattern)
		left = append(left, found...)
	}
	slices.Sort(left)
	if want := []string{"TemporaryItems", "TemporaryItems/NSIRD_iCloud MCP_new", "TemporaryItems/other_old", tempPrefix + "new", "other-old"}; !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
}

func TestAStagedFileOfACallUnderWayOutlastsTheSweep(t *testing.T) {
	base := t.TempDir()
	path, done, err := Stage(base, "a.txt", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	late := time.Now().Add(time.Hour)
	if err := ClearOlder(base, time.Minute, late); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("taken from under the call: %v", err)
	}
	if got := Older(base, time.Minute, late); len(got) != 1 {
		t.Errorf("older %v", got)
	}
	done()
	if got := Older(base, time.Minute, late); len(got) != 0 {
		t.Errorf("after the call: %v", got)
	}
}

func TestTheFolderOfAForwardOrDraftSendUnderWayOutlastsTheSweep(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	swept := 0
	f := &fake{ret: []any{int64(0), "S", "", "", true}}
	f.during = func(h string) {
		if h != "forwardMessage" && h != "sendDraft" {
			return
		}
		if err := ClearOlder(os.TempDir(), time.Minute, time.Now().Add(time.Hour)); err != nil {
			t.Error(err)
		}
		if found, _ := filepath.Glob(filepath.Join(os.TempDir(), tempPrefix+"*")); len(found) != 1 {
			t.Errorf("%s: folders %v", h, found)
		}
		swept++
	}
	m := New(f)
	if _, err := m.Forward(context.Background(), Ref{ID: 1}, ForwardOpts{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SendDraft(context.Background(), Ref{ID: 3}, nil, 0); err != nil {
		t.Fatal(err)
	}
	if found, _ := filepath.Glob(filepath.Join(os.TempDir(), tempPrefix+"*")); swept != 2 || len(found) != 0 {
		t.Errorf("swept %d times, left %v", swept, found)
	}
}

func TestOnlyACopyInItsOwnPlaceIsRemoved(t *testing.T) {
	base, outside := t.TempDir(), t.TempDir()
	copyOf := func(dir string) string {
		p := filepath.Join(dir, "a.pdf")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ours := copyOf(filepath.Join(base, "TemporaryItems", "NSIRD_iCloud MCP_1"))
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	others := []string{
		copyOf(filepath.Join(outside, "NSIRD_x")),
		copyOf(filepath.Join(base, "NSIRD_x")),
		copyOf(filepath.Join(base, "TemporaryItems", "other")),
		filepath.Join(base, "TemporaryItems", "NSIRD_x", "..", "..", "a.pdf"),
	}
	copyOf(base)
	for _, p := range append(others, "") {
		if err := RemoveCopy(base, p); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range others {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("removed %q", p)
		}
	}
	// The same folder by another name, as macOS may give it.
	if err := RemoveCopy(link, ours); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(ours)); !os.IsNotExist(err) {
		t.Errorf("the copy's folder is still there: %v", err)
	}
}

func TestADraftIsSentOnlyWithASenderThatIsMailsOwn(t *testing.T) {
	inOrder(t, "sendDraft", "my findDraft(pId, pAcct, pBox)", "my requireOwnSender(theSender, pOwn)", "my saveAttachments(", "my buildMessage(")
	inOrder(t, "sendDraft", "set ownSender to my requireOwnSender(theSender, pOwn)", "my buildMessage(ownSender,")
	if strings.Contains(handlerOf(t, "sendDraft"), "my buildMessage(theSender") {
		t.Error("sendDraft sends from the raw sender, not the address that was checked")
	}
	inOrder(t, "requireOwnSender", "extract address from pSender", "extract name from pSender", "is (contents of o)", "set listed to contents of o", "return my senderFor(n, listed)", "number 9012")
	if strings.Contains(handlerOf(t, "requireOwnSender"), "return a") {
		t.Error("requireOwnSender returns the draft's own spelling of the address, not the one Mail lists")
	}

	f := &fake{ret: []any{int64(0), "S", "", "", true}}
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}, []string{"me@example.com"}, 0); err != nil {
		t.Fatal(err)
	}
	args := f.made()[0].args
	if got, _ := args[len(args)-1].([]string); len(got) != 1 || got[0] != "me@example.com" {
		t.Errorf("the script was given %v", args)
	}

	f = &fake{err: &osa.Error{Kind: osa.KindScript, Number: errNotOwn}}
	if _, err := New(f).SendDraft(context.Background(), Ref{ID: 3}, nil, 0); !errors.Is(err, ErrNotOwnSender) {
		t.Errorf("err=%v", err)
	}
}

func TestADraftIsSentFromItsNameOnlyWhenTheNameIsPlain(t *testing.T) {
	const addr = "me@example.com"
	for _, c := range []struct{ name, want string }{
		{"Alex Doe", "Alex Doe <me@example.com>"},
		{"Jos\u00e9 O'Neil-Smith Jr.", "Jos\u00e9 O'Neil-Smith Jr. <me@example.com>"},
		{"\u5c71\u7530 \u592a\u90ce 2", "\u5c71\u7530 \u592a\u90ce 2 <me@example.com>"},
		{"", addr},
		{addr, addr},
		{"eve@evil.example, x", addr},
		{"Doe, Alex", addr},
		{`Alex "Al" Doe`, addr},
		{"Alex\nDoe", addr},
		{"Alex\tDoe", addr},
		{"Alex (work)", addr},
		{"Alex;Doe", addr},
		{"Alex:Doe", addr},
		{`Alex\Doe`, addr},
		{"Alex <x@evil.example>", addr},
		{"Alex\u202eDoe", addr},
	} {
		got, err := compiled.Call(context.Background(), "senderFor", c.name, addr)
		if err != nil || got != c.want {
			t.Errorf("name %q: got %v, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestMoveRefusesTheAccountsOwnDraftsMailbox(t *testing.T) {
	inOrder(t, "moveMessage", "my refuseDrafts(m, my pathOf(tgt))", "move m to tgt")
	inOrder(t, "refuseDrafts", "mailboxes of drafts mailbox", "my pickOwned(acctId, owners)",
		"my refuseSame(pTargetPath, my pathOf(item i of boxes), 9011)", `my namedMailbox(acct, {"Drafts"})`, "9011")

	f := &fake{err: &osa.Error{Kind: osa.KindScript, Number: errIsDrafts}}
	if _, err := New(f).Move(context.Background(), Ref{ID: 3}, "Entwuerfe"); !errors.Is(err, ErrIsDrafts) {
		t.Errorf("err=%v", err)
	}
}
