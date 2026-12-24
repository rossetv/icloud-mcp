package added

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

var noon = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func TestWhatClaudeAddedIsKnownAfterARestartInAnyWayOfWritingIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "book.json")
	if err := Open(path).Note(noon, "+1 (555) 555-0101", "Elena@Example.com"); err != nil {
		t.Fatal(err)
	}
	b := Open(path)
	for _, v := range []string{"+15555550101", "elena@example.com"} {
		if at, err := b.Since(v); err != nil || !at.Equal(noon) {
			t.Errorf("%s: %v, %v", v, at, err)
		}
	}
	// The person had the second form themselves.
	if at, err := b.Since("+15555550101", "555 555 0101"); err != nil || !at.IsZero() {
		t.Errorf("a number the person has too: %v, %v", at, err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file %v, %v", fi, err)
	}
	raw, _ := os.ReadFile(path)
	if s := string(raw); strings.Contains(s, "5555550101") || strings.Contains(strings.ToLower(s), "elena") {
		t.Errorf("the file shows what it holds: %s", s)
	}
}

func TestAFileThatCannotBeReadIsAnErrorAndIsNotReplaced(t *testing.T) {
	for _, bad := range []string{"", "{oops", "null"} {
		path := filepath.Join(t.TempDir(), "book.json")
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		b := Open(path)
		if _, err := b.Since("+15555550101"); err == nil {
			t.Errorf("%q read as a book without the number", bad)
		}
		if err := b.Note(noon, "+15555550101"); err == nil {
			t.Errorf("%q written over", bad)
		}
	}
}

func TestAFullBookRefusesAndForgetsNothing(t *testing.T) {
	b := Open(filepath.Join(t.TempDir(), "book.json"))
	values := make([]string, maxNoted)
	for i := range values {
		values[i] = "+1555" + strconv.Itoa(1_000_000+i)
	}
	if err := b.Note(noon, values...); err != nil {
		t.Fatal(err)
	}
	if err := b.Note(noon, "+15555550101"); err == nil {
		t.Error("one more was taken")
	}
	if at, err := b.Since(values...); err != nil || !at.Equal(noon) {
		t.Errorf("forgotten: %v, %v", at, err)
	}
}
