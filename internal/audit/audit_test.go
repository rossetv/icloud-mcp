package audit

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func openFlagged(p string) (*Log, error) {
	return OpenWith(p, func(os.FileInfo) uint32 { return sfAppend })
}

func TestALogWithoutTheAppendOnlyFlagIsRefused(t *testing.T) {
	p := newFile(t, "")
	_, err := Open(p) // a fresh temporary file has no system flags
	if err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("err %v", err)
	}
}

func newFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "audit.log")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func lines(t *testing.T, p string) []string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func TestExistingContentIsKeptAndLinesAreAppended(t *testing.T) {
	p := newFile(t, "old line\n")
	l, err := openFlagged(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := l.Record(Entry{Tool: "mail_send", Outcome: OutcomeOK, Recipients: 2}); err != nil {
			t.Fatal(err)
		}
	}
	_ = l.Close()
	got := lines(t, p)
	if len(got) != 3 || got[0] != "old line" {
		t.Fatalf("got %q", got)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(got[1]), &m); err != nil {
		t.Fatal(err)
	}
	if m["tool"] != "mail_send" || m["recipients"] != float64(2) || !strings.HasSuffix(m["time"].(string), "Z") {
		t.Fatalf("entry %v", m)
	}
}

func TestMissingFileIsNotCreated(t *testing.T) {
	p := filepath.Join(t.TempDir(), "none.log")
	_, err := openFlagged(p)
	if err == nil || !strings.Contains(err.Error(), "audit_log") {
		t.Fatalf("err %v", err)
	}
	if _, serr := os.Stat(p); serr == nil {
		t.Fatal("file was created")
	}
}

func TestSymlinkAndNonRegularAreRefused(t *testing.T) {
	p := newFile(t, "")
	link := filepath.Join(t.TempDir(), "link.log")
	if err := os.Symlink(p, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openFlagged(link); err == nil {
		t.Fatal("symlink accepted")
	}
	if _, err := openFlagged(t.TempDir()); err == nil {
		t.Fatal("directory accepted")
	}
}

func TestConcurrentRecordsAreWholeLines(t *testing.T) {
	p := newFile(t, "")
	l, _ := openFlagged(p)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if err := l.Record(Entry{Tool: "t" + strconv.Itoa(i), Outcome: OutcomeOK, ItemIDs: []string{"a", "b"}}); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	_ = l.Close()
	f, _ := os.Open(p)
	defer func() { _ = f.Close() }()
	n := 0
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad line %q", sc.Text())
		}
		n++
	}
	if n != 1000 {
		t.Fatalf("lines %d", n)
	}
}

func TestIDsAreCappedAndSanitised(t *testing.T) {
	p := newFile(t, "")
	l, _ := openFlagged(p)
	ids := make([]string, 80)
	for i := range ids {
		ids[i] = "id\n\x00" + strings.Repeat("x", 300)
	}
	if err := l.Record(Entry{Tool: "t", Outcome: OutcomeOK, ItemIDs: ids}); err != nil {
		t.Fatal(err)
	}
	_ = l.Close()
	got := lines(t, p)
	if len(got) != 1 {
		t.Fatalf("log injection: %q", got)
	}
	var m struct {
		ItemIDs []string `json:"item_ids"`
	}
	if err := json.Unmarshal([]byte(got[0]), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.ItemIDs) != 50 || len([]rune(m.ItemIDs[0])) != 200 || strings.ContainsAny(m.ItemIDs[0], "\n\x00") {
		t.Fatalf("count %d, id %q", len(m.ItemIDs), m.ItemIDs[0])
	}
}

func TestWriteFailureIsReturned(t *testing.T) {
	p := newFile(t, "")
	l, _ := openFlagged(p)
	_ = l.Close()
	if err := l.Record(Entry{Tool: "t", Outcome: OutcomeOK}); err == nil {
		t.Fatal("expected error")
	}
}

func TestWritableByOthersIsRefused(t *testing.T) {
	for _, mode := range []os.FileMode{0o620, 0o602} {
		p := newFile(t, "")
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := openFlagged(p); err == nil {
			t.Fatalf("mode %o accepted", mode)
		}
	}
}

func TestFileOfAnotherUserIsRefused(t *testing.T) {
	p := newFile(t, "")
	old := getuid
	getuid = func() int { return os.Getuid() + 1 }
	defer func() { getuid = old }()
	if _, err := openFlagged(p); err == nil {
		t.Fatal("foreign owner accepted")
	}
}

func TestTheSpanOfACallIsRecordedAndAbsentWhenNotGiven(t *testing.T) {
	p := newFile(t, "")
	l, err := openFlagged(p)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Record(Entry{Tool: "calendar_delete_event", Outcome: OutcomeOK, Span: "all"})
	_ = l.Record(Entry{Tool: "calendar_update_event", Outcome: OutcomeOK})
	_ = l.Close()
	got := lines(t, p)
	if !strings.Contains(got[0], `"span":"all"`) || strings.Contains(got[1], "span") {
		t.Fatalf("lines %q", got)
	}
}
