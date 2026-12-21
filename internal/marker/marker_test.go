package marker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPositionSurvivesReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "markers")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Get("mail"); ok || err != nil {
		t.Fatalf("unset: %v %v", ok, err)
	}
	want := Position{Time: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), ID: 42}
	if err := s.Set("mail", want); err != nil {
		t.Fatal(err)
	}
	if err := s.Set("mail", Position{Time: want.Time, ID: 43}); err != nil {
		t.Fatal(err)
	}
	s2, _ := Open(dir)
	got, ok, err := s2.Get("mail")
	if err != nil || !ok || got.ID != 43 || !got.Time.Equal(want.Time) {
		t.Fatalf("got %v %v %v", got, ok, err)
	}
	fi, _ := os.Stat(dir)
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode())
	}
	es, _ := os.ReadDir(dir)
	if len(es) != 1 {
		t.Fatalf("leftover files: %v", es)
	}
	info, _ := es[0].Info()
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", info.Mode())
	}
}

func TestInvalidNamesAreRefused(t *testing.T) {
	s, _ := Open(t.TempDir())
	for _, n := range []string{"", "../x", "a/b", "Mail", "a.b", "a_b"} {
		if err := s.Set(n, Position{}); err == nil {
			t.Errorf("Set(%q) accepted", n)
		}
		if _, _, err := s.Get(n); err == nil {
			t.Errorf("Get(%q) accepted", n)
		}
	}
}

func TestCorruptFileIsAnErrorNotAReset(t *testing.T) {
	dir := t.TempDir()
	s, _ := Open(dir)
	if err := os.WriteFile(filepath.Join(dir, "mail.json"), []byte("{oops"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Get("mail"); err == nil {
		t.Fatal("corrupt file read as ok")
	}
}

func TestWideDirectoryIsTightenedAndLeftoversRemoved(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "markers")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{".tmp-123", "mail.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Open(dir); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(dir)
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %o", fi.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, ".tmp-123")); err == nil {
		t.Fatal("leftover kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "mail.json")); err != nil {
		t.Fatal("marker removed")
	}
}

func TestDirectoryOfAnotherUserIsRefused(t *testing.T) {
	old := getuid
	getuid = func() int { return os.Getuid() + 1 }
	defer func() { getuid = old }()
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("foreign owner accepted")
	}
}

func TestLockWaitEndsWithTheContext(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "markers"))
	if err != nil {
		t.Fatal(err)
	}
	unlock, err := s.Lock(context.Background(), "mail")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Lock(ctx, "mail"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a held lock gave %v, want the context's error", err)
	}
	unlock()
	again, err := s.Lock(context.Background(), "mail")
	if err != nil {
		t.Fatalf("the lock was not released: %v", err)
	}
	again()
}
