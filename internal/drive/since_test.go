package drive

import (
	"os"
	"path/filepath"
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
