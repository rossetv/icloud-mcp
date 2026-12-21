package notes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

func TestMain(m *testing.M) {
	code := 0
	osa.RunMain(func() { code = m.Run() })
	os.Exit(code)
}

// The embedded script must compile; it is never run against Notes.
func TestScriptCompiles(t *testing.T) {
	if _, err := osa.Compile("Notes", Source()); err != nil {
		t.Fatal(err, errors.Unwrap(err))
	}
}

type call struct {
	handler string
	args    []any
}

type fake struct {
	calls []call
	reply map[string]func(args []any) (any, error)
}

func (f *fake) Call(_ context.Context, h string, args ...any) (any, error) {
	f.calls = append(f.calls, call{h, args})
	if fn, ok := f.reply[h]; ok {
		return fn(args)
	}
	return nil, errors.New("unexpected handler " + h)
}

func ret(v any) func([]any) (any, error) { return func([]any) (any, error) { return v, nil } }

const hostile = `"; do shell script "x" --` + "\n" + `end tell`

func TestFindPassesHostileTextAsArgument(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){"findByName": ret([]any{}), "findByBody": body(true)}}
	if _, err := New(f).Find(context.Background(), hostile, "id1", 5); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || f.calls[0].handler != "findByName" || f.calls[1].handler != "findByBody" {
		t.Fatalf("calls %+v", f.calls)
	}
	for _, c := range f.calls {
		if c.args[0] != hostile || c.args[1] != "id1" || c.args[2] != 5 {
			t.Fatalf("args %+v", c.args)
		}
	}
}

func row(id string, locked bool, snip string) map[string]any {
	return map[string]any{"nid": id, "nname": "n" + id, "fname": "Notes", "mtime": time.Unix(1_700_000_000, 0), "islocked": locked, "snippet": snip}
}

func body(complete bool, rows ...map[string]any) func([]any) (any, error) {
	hits := make([]any, len(rows))
	for i, r := range rows {
		hits[i] = r
	}
	return ret(map[string]any{"complete": complete, "hits": hits})
}

func TestFindMergesDedupesAndCapsSnippets(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){
		"findByName": ret([]any{row("1", false, strings.Repeat("é", 300)), row("2", true, "secret")}),
		"findByBody": body(true, row("2", true, "secret"), row("3", false, "x")),
	}}
	got, err := New(f).Find(context.Background(), "q", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Notes) != 3 || got.Partial {
		t.Fatalf("got %+v", got)
	}
	if n := len([]rune(got.Notes[0].Snippet)); n != 200 {
		t.Fatalf("snippet %d", n)
	}
	if got.Notes[1].Snippet != "" || !got.Notes[1].Locked {
		t.Fatalf("locked note %+v", got.Notes[1])
	}
}

func TestFindPartial(t *testing.T) {
	t.Run("body search runs out of time", func(t *testing.T) {
		f := &fake{reply: map[string]func([]any) (any, error){
			"findByName": ret([]any{row("1", false, "a")}),
			"findByBody": func([]any) (any, error) { return nil, context.DeadlineExceeded },
		}}
		got, err := New(f).Find(context.Background(), "q", "", 10)
		if err != nil || !got.Partial || len(got.Notes) != 1 {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("body search hits its cap", func(t *testing.T) {
		f := &fake{reply: map[string]func([]any) (any, error){
			"findByName": ret([]any{}),
			"findByBody": body(true, row("1", false, ""), row("2", false, "")),
		}}
		got, _ := New(f).Find(context.Background(), "q", "", 2)
		if !got.Partial {
			t.Fatal("want partial")
		}
	})
	t.Run("script stopped scanning", func(t *testing.T) {
		f := &fake{reply: map[string]func([]any) (any, error){
			"findByName": ret([]any{}),
			"findByBody": body(false, row("1", false, "")),
		}}
		got, _ := New(f).Find(context.Background(), "q", "", 10)
		if !got.Partial || len(got.Notes) != 1 {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("unreadable notes are skipped and reported", func(t *testing.T) {
		f := &fake{reply: map[string]func([]any) (any, error){
			"findByName": ret([]any{}),
			"findByBody": ret(map[string]any{"complete": true, "hits": []any{row("1", false, "")}, "skipped": int64(2)}),
		}}
		got, _ := New(f).Find(context.Background(), "q", "", 10)
		if !got.Partial || len(got.Notes) != 1 || !strings.Contains(got.Note, "2 notes") {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("body search failure keeps name matches", func(t *testing.T) {
		f := &fake{reply: map[string]func([]any) (any, error){
			"findByName": ret([]any{row("1", false, "a")}),
			"findByBody": func([]any) (any, error) { return nil, errors.New("boom") },
		}}
		got, err := New(f).Find(context.Background(), "q", "", 10)
		if err != nil || !got.Partial || len(got.Notes) != 1 || got.Note == "" {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("other errors fail", func(t *testing.T) {
		want := &osa.Error{Kind: osa.KindPermission, App: "Notes"}
		f := &fake{reply: map[string]func([]any) (any, error){
			"findByName": func([]any) (any, error) { return nil, want },
		}}
		_, err := New(f).Find(context.Background(), "q", "", 2)
		if !errors.Is(err, want) || !strings.Contains(err.Error(), "Automation for Notes") {
			t.Fatalf("got %v", err)
		}
	})
}

func TestFolders(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){"listFolders": ret([]any{
		map[string]any{"fid": "f1", "fname": "Notes", "acct": "iCloud", "total": int64(4)},
	})}}
	got, err := New(f).Folders(context.Background())
	if err != nil || len(got) != 1 || got[0] != (Folder{"f1", "Notes", "iCloud", 4}) {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestCreateEscapesAndPassesArguments(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){"createNote": ret(row("9", false, ""))}}
	if _, err := New(f).Create(context.Background(), "fid", "T <i>&\nx", "A <b>&</b>\nline2\r\n\r\n<script>x</script>"); err != nil {
		t.Fatal(err)
	}
	c := f.calls[0]
	want := "<div><h1>T &lt;i&gt;&amp; x</h1></div><div>A &lt;b&gt;&amp;&lt;/b&gt;<br>line2</div><div>&lt;script&gt;x&lt;/script&gt;</div>"
	if c.handler != "createNote" || c.args[0] != "fid" || c.args[1] != want {
		t.Fatalf("got %+v", c)
	}
}

func TestIsRich(t *testing.T) {
	cases := []struct {
		name  string
		html  string
		files int
		want  bool
	}{
		{"plain", "<div>hello</div>", 0, false},
		{"attachment count", "<div>x</div>", 1, true},
		{"object", "<div><OBJECT data=x></object></div>", 0, true},
		{"image", `<div><img src="x"></div>`, 0, true},
		{"table", "<table><tr><td>a</td></tr></table>", 0, true},
		{"checklist class", `<ul class="checklist"><li>a</li></ul>`, 0, true},
		{"checked marker", `<li data-checked="true">a</li>`, 0, true},
	}
	for _, c := range cases {
		if got := isRich(c.html, c.files); got != c.want {
			t.Errorf("%s: got %v", c.name, got)
		}
	}
}

func noteReply(html string, locked bool, files ...any) map[string]func([]any) (any, error) {
	return map[string]func([]any) (any, error){
		"readNote":   ret(map[string]any{"nid": "1", "nname": "T", "fname": "Notes", "islocked": locked, "body": html, "files": files}),
		"changeNote": ret(map[string]any{"nid": "1", "nname": "T2", "fname": "Notes", "copyleft": false}),
	}
}

func TestReadRefusesLockedAndListsAttachments(t *testing.T) {
	_, err := New(&fake{reply: noteReply("", true)}).Read(context.Background(), "1")
	if !errors.Is(err, ErrLocked) || err.Error() != "This note is locked; it can't be read." {
		t.Fatalf("got %v", err)
	}
	got, err := New(&fake{reply: noteReply("<div>Hi &amp; bye</div>", false, "a.pdf")}).Read(context.Background(), "1")
	if err != nil || !strings.Contains(got.Text, "Hi & bye") || len(got.Attachments) != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestUpdate(t *testing.T) {
	str := func(s string) *string { return &s }
	t.Run("locked", func(t *testing.T) {
		f := &fake{reply: noteReply("", true)}
		if _, err := New(f).Update(context.Background(), "1", str("x"), nil); !errors.Is(err, ErrLocked) {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("rich", func(t *testing.T) {
		f := &fake{reply: noteReply("<div>T</div><table></table>", false)}
		if _, err := New(f).Update(context.Background(), "1", nil, str("x")); !errors.Is(err, ErrRich) {
			t.Fatalf("got %v", err)
		}
		if len(f.calls) != 1 {
			t.Fatal("must not write a rich note")
		}
	})
	t.Run("keeps the part not given", func(t *testing.T) {
		f := &fake{reply: noteReply("<div><h1>Old</h1></div><div>old body</div>", false)}
		if _, err := New(f).Update(context.Background(), "1", str("New"), nil); err != nil {
			t.Fatal(err)
		}
		got := f.calls[len(f.calls)-1]
		if got.handler != "changeNote" || got.args[0] != "1" || got.args[3] != "<div><h1>New</h1></div><div>old body</div>" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("hands over the body it read, a copy of it and the new one", func(t *testing.T) {
		f := &fake{reply: noteReply("<div><h1>Old</h1></div><div>old body</div>", false)}
		got, err := New(f).Update(context.Background(), hostile, str("New"), nil)
		if err != nil || got.CopyLeft || got.CopyName != "Previous version of T" || got.Name != "T2" {
			t.Fatalf("got %+v, %v", got, err)
		}
		want := []any{hostile, "<div><h1>Old</h1></div><div>old body</div>",
			"<div><h1>Previous version of T</h1></div><div><h1>Old</h1></div><div>old body</div>", "<div><h1>New</h1></div><div>old body</div>"}
		if len(f.calls) != 2 || !slices.Equal(f.calls[1].args, want) {
			t.Errorf("calls %+v", f.calls)
		}
	})
	t.Run("says when the copy stayed in the folder", func(t *testing.T) {
		r := noteReply("<div>Old</div>", false)
		r["changeNote"] = ret(map[string]any{"nid": "1", "nname": "T2", "copyleft": true})
		got, err := New(&fake{reply: r}).Update(context.Background(), "1", str("New"), nil)
		if err != nil || !got.CopyLeft {
			t.Fatalf("got %+v, %v", got, err)
		}
	})
	t.Run("a new title does not cut a long text", func(t *testing.T) {
		long := strings.Repeat("x", maxTextLen) + "END"
		f := &fake{reply: noteReply("<div><h1>Old</h1></div><div>"+long+"</div>", false)}
		if _, err := New(f).Update(context.Background(), "1", str("New"), nil); err != nil {
			t.Fatal(err)
		}
		if got, _ := f.calls[1].args[3].(string); got != "<div><h1>New</h1></div><div>"+long+"</div>" {
			t.Errorf("wrote %d characters", len(got))
		}
	})
}

func TestAChangeWithoutAnAnswerSaysACopyMayExist(t *testing.T) {
	str := "New"
	unknown := map[string]error{
		"deadline":   context.DeadlineExceeded,
		"cancelled":  context.Canceled,
		"unreadable": errors.New("unreadable result"),
	}
	for name, cause := range unknown {
		r := noteReply("<div>Old</div>", false)
		r["changeNote"] = func([]any) (any, error) { return nil, cause }
		if _, err := New(&fake{reply: r}).Update(context.Background(), "1", &str, nil); !errors.Is(err, ErrUnfinished) || !errors.Is(err, cause) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	for name, cause := range map[string]error{
		"never started": fmt.Errorf("%w: %w", osa.ErrNotStarted, context.DeadlineExceeded),
		"no such note":  &osa.Error{Kind: osa.KindScript, App: "Notes", Number: -1719},
	} {
		r := noteReply("<div>Old</div>", false)
		r["changeNote"] = func([]any) (any, error) { return nil, cause }
		if _, err := New(&fake{reply: r}).Update(context.Background(), "1", &str, nil); !errors.Is(err, cause) || errors.Is(err, ErrUnfinished) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestScriptErrorNumbersBecomePlainErrors(t *testing.T) {
	for num, want := range map[int]error{9011: ErrInTrash, 9012: ErrTrashFolder, 9013: ErrNoTrash, 9014: ErrChanged, 9015: ErrCopyMade, 9016: ErrUnfinished} {
		if !strings.Contains(source, strconv.Itoa(num)) {
			t.Errorf("the script never raises %d", num)
		}
		f := &fake{reply: map[string]func([]any) (any, error){"deleteNote": func([]any) (any, error) {
			return nil, &osa.Error{Kind: osa.KindScript, App: "Notes", Number: num}
		}}}
		if _, err := New(f).Delete(context.Background(), "1"); !errors.Is(err, want) {
			t.Errorf("%d: %v", num, err)
		}
	}
}

func TestChangesWaitForEachOther(t *testing.T) {
	f := &fake{reply: noteReply("<div>Old</div>", false)}
	c := New(f)
	c.changing <- struct{}{} // another change is under way
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	title := "New"
	if _, err := c.Update(ctx, "1", &title, nil); !errors.Is(err, osa.ErrNotStarted) || len(f.calls) != 0 {
		t.Fatalf("got %v after %d calls", err, len(f.calls))
	}
	<-c.changing
	for range 2 {
		if _, err := c.Update(context.Background(), "1", &title, nil); err != nil {
			t.Fatal(err)
		}
	}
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

func TestNotesInRecentlyDeletedAreNeverDeletedOrChanged(t *testing.T) {
	// Notes erases a note for good when it is deleted there.
	inOrder(t, "deleteNote", "my refuseUnrecoverable(id of n)", "delete n")
	inOrder(t, "changeNote", "my refuseUnrecoverable(id of n)", "make new note", "set body of n")
	inOrder(t, "refuseUnrecoverable", `if nid does not contain "/ICNote/" then error`, "if my trashedIds() contains nid then error")
	for _, h := range []string{"findByName", "findByBody", "createNote", "listNotes"} {
		inOrder(t, h, "my folderWithId(folderID)")
	}
	inOrder(t, "listFolders", "if not my isTrash(f) then")
}

func TestAChangeKeepsTheOldVersionBesideTheNoteBeforeItWrites(t *testing.T) {
	inOrder(t, "changeNote",
		"if not my sameText(cur, oldBody) then error",
		"set c to container of n",
		"make new note at c with properties {body:copyBody}",
		"delete k",
		"my trashedIds() does not contain kid",
		"if not my sameText(cur, oldBody) then error",
		"set failNum to 9016",
		"set body of n to newBody")
}

func TestRecentlyDeletedIsKnownInEveryLanguageOfNotes(t *testing.T) {
	const table = "/System/Library/PrivateFrameworks/NotesShared.framework/Resources/Localizable.loctable"
	out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", table).Output()
	if err != nil {
		t.Skip("Notes' own names are not here")
	}
	var languages map[string]map[string]any
	if err := json.Unmarshal(out, &languages); err != nil {
		t.Fatal(err)
	}
	s, err := osa.Compile("Notes", Source())
	if err != nil {
		t.Fatal(err)
	}
	known := 0
	for lang, words := range languages {
		name, ok := words["Recently Deleted"].(string)
		if !ok {
			continue
		}
		known++
		if v, err := s.Call(context.Background(), "isTrashName", name); err != nil || v != true {
			t.Errorf("%s: %q is not recognised: %v", lang, name, err)
		}
	}
	if known == 0 {
		t.Error("Notes no longer names the folder under this key")
	}
	if v, err := s.Call(context.Background(), "isTrashName", "Notes"); err != nil || v != false {
		t.Errorf("an ordinary folder is taken for it: %v %v", v, err)
	}
}

func TestBodiesAreComparedExactly(t *testing.T) {
	s, err := osa.Compile("Notes", Source())
	if err != nil {
		t.Fatal(err)
	}
	const body = "<div>Call Zoë - at 5.</div>\n"
	for _, other := range []string{body, "<div>call Zoë - at 5.</div>\n", "<div>Call Zoe - at 5.</div>\n", "<div>Call Zoë at 5.</div>\n",
		"<div>Call Zoë - at 5</div>\n", "<div>Call Zoë  - at 5.</div>\n", "<div>Call Zoë - at 5.</div>"} {
		if v, err := s.Call(context.Background(), "sameText", body, other); err != nil || v != (body == other) {
			t.Errorf("%q: got %v %v", other, v, err)
		}
	}
}

func TestDelete(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){"deleteNote": ret(map[string]any{"nname": "T", "fname": ""})}}
	got, err := New(f).Delete(context.Background(), hostile)
	if err != nil || got != (Deleted{Name: "T"}) || f.calls[0].args[0] != hostile {
		t.Fatalf("got %+v, %v, %+v", got, err, f.calls)
	}
}

func TestFindClampsLimitAndPassesBudget(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){"findByName": ret([]any{}), "findByBody": body(true)}}
	if _, err := New(f).Find(context.Background(), "q", "", 100000); err != nil {
		t.Fatal(err)
	}
	if f.calls[0].args[2] != maxLimit || f.calls[1].args[2] != maxLimit || f.calls[1].args[3] != int(bodyBudget/time.Second) {
		t.Fatalf("args %v %v", f.calls[0].args, f.calls[1].args)
	}
}

func TestScriptReadsAContainerBeforeItsName(t *testing.T) {
	// Notes answers "name of container of note …" in one event with -1728; the
	// container must be fetched first.
	if strings.Contains(source, "of (container of") {
		t.Error("script reads a property of a container in one step")
	}
}

func TestScriptVariablesAreNotAppleScriptTerms(t *testing.T) {
	// A name such as "locked" is a scripting-addition term: setting it fails at run time with -10006.
	names := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?:set|repeat with) (\w+) (?:to|in)\b`).FindAllStringSubmatch(source, -1) {
		names[m[1]] = true
	}
	for _, m := range regexp.MustCompile(`(?m)^on \w+\(([^)]*)\)`).FindAllStringSubmatch(source, -1) {
		for _, a := range strings.Split(m[1], ",") {
			if a = strings.TrimSpace(a); a != "" {
				names[a] = true
			}
		}
	}
	for n := range names {
		s, err := osa.Compile("Notes", "on t()\nset "+n+" to 5\nreturn "+n+"\nend t")
		if err != nil {
			t.Errorf("%q: %v", n, err)
			continue
		}
		if v, err := s.Call(context.Background(), "t"); err != nil || v != int64(5) {
			t.Errorf("%q is not a plain variable: %v", n, err)
		}
	}
}

func TestFindWithoutTextListsTheNewestNotesOnly(t *testing.T) {
	at := func(h int) time.Time { return time.Date(2026, 3, 1, h, 0, 0, 0, time.UTC) }
	f := &fake{reply: map[string]func([]any) (any, error){
		"listNotes":     ret(map[string]any{"ids": []any{"old", "newest", "middle"}, "mtimes": []any{at(1), at(3), at(2)}, "trashed": []any{}}),
		"describeNotes": ret([]any{row("newest", false, ""), row("middle", false, "")}),
	}}
	got, err := New(f).Find(context.Background(), "", "fid", 2)
	if err != nil || len(got.Notes) != 2 || got.Partial {
		t.Fatalf("got %+v, %v", got, err)
	}
	if len(f.calls) != 2 || f.calls[0].args[0] != "fid" {
		t.Fatalf("calls %+v", f.calls)
	}
	if ids, _ := f.calls[1].args[0].([]string); !slices.Equal(ids, []string{"newest", "middle"}) {
		t.Fatalf("described %v", f.calls[1].args)
	}
}

func TestFindWithoutTextLeavesOutRecentlyDeleted(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){
		"listNotes":     ret(map[string]any{"ids": []any{"gone", "kept"}, "mtimes": []any{time.Unix(2, 0), time.Unix(1, 0)}, "trashed": []any{"gone"}}),
		"describeNotes": ret([]any{row("kept", false, "")}),
	}}
	if _, err := New(f).Find(context.Background(), "", "", 5); err != nil {
		t.Fatal(err)
	}
	if ids, _ := f.calls[1].args[0].([]string); !slices.Equal(ids, []string{"kept"}) {
		t.Fatalf("described %v", f.calls[1].args)
	}
}

func TestFindWithoutTextRefusesMismatchedLists(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){
		"listNotes": ret(map[string]any{"ids": []any{"a", "b"}, "mtimes": []any{time.Unix(1, 0)}}),
	}}
	if _, err := New(f).Find(context.Background(), "", "", 5); !errors.Is(err, errShape) {
		t.Fatalf("err %v", err)
	}
}

func TestTimedOutCallNamesTheAppItWaitedFor(t *testing.T) {
	late := func([]any) (any, error) { return nil, context.DeadlineExceeded }
	c := New(&fake{reply: map[string]func([]any) (any, error){"listFolders": late, "readNote": late}})
	_, list := c.Folders(context.Background())
	_, get := c.Read(context.Background(), "n1")
	for name, err := range map[string]error{"list": list, "get": get} {
		var oe *osa.Error
		if !errors.As(err, &oe) || oe.Kind != osa.KindTimeout || oe.App != "Notes" {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSameTextIsExact(t *testing.T) {
	s, err := osa.Compile("Notes", Source())
	if err != nil {
		t.Fatal(err)
	}
	const base = "<div>か x² A b c</div>"
	for _, other := range []string{"<div>カ x² A b c</div>", "<div>か x2 A b c</div>", "<div>か x² Ａ b c</div>",
		"<div>か x² A b\u00a0c</div>", "<div>か x² A b c\u200b</div>", "<div>か x² A b\u200bc</div>"} {
		if v, err := s.Call(context.Background(), "sameText", base, other); err != nil || v != false {
			t.Errorf("%q is taken for the same: %v %v", other, v, err)
		}
	}
	// The difference sits past the first slice.
	long := strings.Repeat("a", 45_000)
	for _, other := range []string{long, long[:44_999] + "ａ", long + "\u200b"} {
		if v, err := s.Call(context.Background(), "sameText", long, other); err != nil || v != (other == long) {
			t.Errorf("long text: got %v %v", v, err)
		}
	}
}

func TestChangeRefusesANoteWithAttachmentsAtBothComparisons(t *testing.T) {
	inOrder(t, "changeNote",
		"if not my sameText(cur, oldBody) then error \"the note changed\" number 9014",
		"if (count of attachments of n) is not 0 then error \"the note has attachments\" number 9017",
		"make new note at c",
		"if not my sameText(cur, oldBody) then error \"the note changed\"\n",
		"if (count of attachments of n) is not 0 then error",
		"set body of n to newBody")
	if !errors.Is(scriptErrors[9017], ErrRich) || !errors.Is(scriptErrors[9018], ErrShared) {
		t.Error("error numbers not mapped")
	}
}

func TestDeleteRefusesASharedNoteBeforeDeleting(t *testing.T) {
	inOrder(t, "deleteNote", "my refuseUnrecoverable(id of n)", "if shared of n or shared of (container of n) then error", "delete n")
}

func TestChangeRefusesASharedNoteOrFolderBeforeMakingACopy(t *testing.T) {
	inOrder(t, "changeNote", "my refuseUnrecoverable(id of n)", "shared of n or shared of (container of n)", "9018", "make new note")
}

func TestDeleteRefusesANoteInASharedFolder(t *testing.T) {
	inOrder(t, "deleteNote", "shared of n or shared of (container of n)", "delete n")
}

func TestCreateRefusesASharedFolderBeforeMakingTheNote(t *testing.T) {
	inOrder(t, "createNote", "my folderWithId(folderID)", "shared of f", "9018", "make new note")
}

func TestReadSaysWhenTheTextWasCut(t *testing.T) {
	long := "<div>" + strings.Repeat("a", maxTextLen+10) + "</div>"
	got, err := New(&fake{reply: noteReply(long, false)}).Read(context.Background(), "1")
	if err != nil || !got.Truncated || len([]rune(got.Text)) != maxTextLen {
		t.Fatalf("got truncated=%v len=%d, %v", got.Truncated, len([]rune(got.Text)), err)
	}
	short := strings.Repeat("a", maxTextLen)
	got, err = New(&fake{reply: noteReply("<div>"+short+"</div>", false)}).Read(context.Background(), "1")
	if err != nil || got.Truncated || got.Text != short {
		t.Fatalf("a text of the limit is cut: %v %v", got.Truncated, err)
	}
}

func TestTheBodySearchLooksAtTheLockBeforeReadingTheText(t *testing.T) {
	inOrder(t, "findByBody", "password protected of n", "plaintext of n")
}
