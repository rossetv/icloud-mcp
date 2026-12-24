package drive

import (
	"bytes"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestFileSinceGivesWhenTheFileWasAddedNotWhenItWasWritten(t *testing.T) {
	e := newEnv(t, false)
	p := filepath.Join(e.base, "old.txt")
	start := time.Now().Add(-time.Minute)
	write(t, p, "old")
	long := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := os.Chtimes(p, long, long); err != nil { // macOS moves the creation date back with it
		t.Fatal(err)
	}
	data, name, since, err := e.d.FileSince(ctx, "old.txt")
	if err != nil || string(data) != "old" || name != "old.txt" || since.Before(start) || since.After(time.Now().Add(time.Minute)) {
		t.Fatalf("%q %q %v %v", data, name, since, err)
	}
}

// addedLongAgo writes a file that macOS says was added to its folder years ago.
func addedLongAgo(t *testing.T, p string) {
	t.Helper()
	write(t, p, "old")
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	long := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	if err := setAddedTime(f, long); err != nil {
		t.Fatal(err)
	}
	if got, ok := addedTime(f); !ok || !got.Equal(long) {
		t.Fatalf("added time %v %v", got, ok)
	}
}

func assertCameInSince(t *testing.T, e *env, p string, start time.Time) {
	t.Helper()
	_, _, since, err := e.d.FileSince(ctx, p)
	if err != nil || since.Before(start) {
		t.Fatalf("%s came in %v, %v", p, since, err)
	}
}

func TestARenamedFileCountsAsAddedNow(t *testing.T) {
	for _, to := range []string{"warranty.txt", "Passport.txt"} {
		t.Run(to, func(t *testing.T) {
			e := newEnv(t, false)
			addedLongAgo(t, filepath.Join(e.base, "passport.txt"))
			start := time.Now().Add(-time.Minute)
			if _, err := e.d.Move(ctx, "passport.txt", to); err != nil {
				t.Fatal(err)
			}
			assertCameInSince(t, e, to, start)
		})
	}
}

func TestOverwrittenContentCountsAsAddedNow(t *testing.T) {
	e := newEnv(t, false)
	addedLongAgo(t, filepath.Join(e.base, "a.txt"))
	start := time.Now().Add(-time.Minute)
	if _, err := e.d.Write(ctx, "a.txt", []byte("new"), true); err != nil {
		t.Fatal(err)
	}
	assertCameInSince(t, e, "a.txt", start)
}

func TestMoveSucceedsWhenTheDateCannotBeSet(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "a.txt"), "a")
	e.d.stampAdded = func(_ *os.Root, rel string) error {
		return &fs.PathError{Op: "openat", Path: rel, Err: syscall.EPERM}
	}
	var logs bytes.Buffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(was) })
	if w, err := e.d.Move(ctx, "a.txt", "b.txt"); err != nil || w.Path != "b.txt" {
		t.Fatalf("%+v %v", w, err)
	}
	if out := logs.String(); !strings.Contains(out, "operation not permitted") || strings.Contains(out, "b.txt") {
		t.Errorf("log %q", out)
	}
}
