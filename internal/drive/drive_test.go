package drive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/rossetv/icloud-mcp/internal/native/files"
	"github.com/rossetv/icloud-mcp/internal/paging"
)

type env struct {
	home, base string
	d          *Drive
	trashed    []string
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

// newEnv builds a fake home; sync links Desktop and Documents like iCloud does.
func newEnv(t *testing.T, sync bool) *env {
	t.Helper()
	home := t.TempDir()
	base := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	for _, p := range []string{base, filepath.Join(home, "Desktop"), filepath.Join(home, "Documents")} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if sync {
		for _, n := range []string{"Desktop", "Documents"} {
			if err := os.Symlink(filepath.Join(home, n), filepath.Join(base, n)); err != nil {
				t.Fatal(err)
			}
		}
	}
	d, err := New(home)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{home: home, base: base, d: d}
	d.trash = func(p string) (string, error) {
		e.trashed = append(e.trashed, p)
		return "/trash/" + filepath.Base(p), os.Rename(p, filepath.Join(t.TempDir(), "x"))
	}
	return e
}

var ctx = context.Background()

func TestFenceRefusesEscapes(t *testing.T) {
	e := newEnv(t, true)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret"), "s")
	write(t, filepath.Join(e.base, "real.txt"), "r")
	_ = os.Symlink(outside, filepath.Join(e.base, "out"))
	_ = os.Symlink(filepath.Join(e.base, "real.txt"), filepath.Join(e.base, "alias.txt"))
	cases := []string{
		"../x", "/etc/passwd", "a/../../x", "Desktop/../../.ssh/id_ed25519",
		"out/secret", "out", "alias.txt", "bad\x00name", strings.Repeat("a/", 3000), "",
	}
	for _, p := range cases {
		if _, err := e.d.Read(ctx, p); err == nil {
			t.Errorf("Read(%.20q) allowed", p)
		}
		if _, err := e.d.Write(ctx, p, []byte("x"), true); err == nil {
			t.Errorf("Write(%.20q) allowed", p)
		}
		if _, err := e.d.Delete(ctx, p); err == nil {
			t.Errorf("Delete(%.20q) allowed", p)
		}
	}
	if _, err := e.d.Read(ctx, "alias.txt"); err == nil || !strings.Contains(err.Error(), "links aren't followed") {
		t.Fatalf("got %v", err)
	}
	if _, err := e.d.List(ctx, "out", 0, ""); err == nil {
		t.Fatal("listed through a link")
	}
	if len(e.trashed) != 0 {
		t.Fatal("trash called")
	}
}

func TestRoutingOnlyWhenLinksPointAtHome(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.home, "Desktop", "n.txt"), "hi")
	r, err := e.d.Read(ctx, "Desktop/n.txt")
	if err != nil || r.Text != "hi" {
		t.Fatalf("%v %+v", err, r)
	}
	if _, err := e.d.Write(ctx, "Documents/d.txt", []byte("d"), false); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(e.home, "Documents", "d.txt")); err != nil {
		t.Fatal("not written to the real Documents")
	}

	// Not synced: Desktop is an ordinary folder inside Drive.
	n := newEnv(t, false)
	write(t, filepath.Join(n.base, "Desktop", "p.txt"), "plain")
	if r, err := n.d.Read(ctx, "Desktop/p.txt"); err != nil || r.Text != "plain" {
		t.Fatalf("%v %+v", err, r)
	}
	// A link pointing elsewhere is not routed and is refused as a link.
	w := newEnv(t, false)
	_ = os.Symlink(t.TempDir(), filepath.Join(w.base, "Desktop"))
	w.d, _ = New(w.home)
	if _, err := w.d.List(ctx, "Desktop", 0, ""); err == nil {
		t.Fatal("followed a foreign Desktop link")
	}
}

func TestListPagesAndMarksCloudOnly(t *testing.T) {
	e := newEnv(t, true)
	for _, n := range []string{"a", "b", "c"} {
		write(t, filepath.Join(e.base, n+".txt"), n)
	}
	_ = os.Mkdir(filepath.Join(e.base, "dir"), 0o755)
	_ = os.Symlink("/etc", filepath.Join(e.base, "link"))
	p, err := e.d.List(ctx, "", 2, "")
	if err != nil || len(p.Entries) != 2 || p.Next == "" {
		t.Fatalf("%v %+v", err, p)
	}
	rest, err := e.d.List(ctx, "", 50, p.Next)
	if err != nil || rest.Next != "" {
		t.Fatalf("%v %+v", err, rest)
	}
	var names []string
	for _, x := range append(p.Entries, rest.Entries...) {
		names = append(names, x.Name)
		if x.CloudOnly {
			t.Error("normal file marked cloud-only")
		}
	}
	got := strings.Join(names, ",")
	if got != "Desktop,Documents,a.txt,b.txt,c.txt,dir" {
		t.Fatalf("got %s", got)
	}
	if _, err := e.d.List(ctx, "", 1, "x"); err == nil {
		t.Fatal("bad cursor accepted")
	}
	if _, err := e.d.List(ctx, "a.txt", 1, ""); err == nil {
		t.Fatal("listed a file")
	}
}

func TestSearch(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.base, "Projects", "Plan.pdf"), "x")
	write(t, filepath.Join(e.home, "Desktop", "plan-b.txt"), "x")
	write(t, filepath.Join(e.base, "other.txt"), "x")
	outside := t.TempDir()
	write(t, filepath.Join(outside, "plan-secret"), "x")
	_ = os.Symlink(outside, filepath.Join(e.base, "out"))
	f, err := e.d.Search(ctx, "PLAN", "", 10, "")
	if err != nil || f.Next != "" || len(f.Entries) != 2 {
		t.Fatalf("%v %+v", err, f)
	}
	paths := f.Entries[0].Path + " " + f.Entries[1].Path
	if !strings.Contains(paths, "Projects/Plan.pdf") || !strings.Contains(paths, "Desktop/plan-b.txt") {
		t.Fatal(paths)
	}
	f, _ = e.d.Search(ctx, "plan", "Desktop", 10, "")
	if len(f.Entries) != 1 {
		t.Fatalf("%+v", f)
	}
	f, _ = e.d.Search(ctx, "plan", "", 1, "")
	if len(f.Entries) != 1 || f.Next == "" {
		t.Fatalf("limit gives no cursor: %+v", f)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if f, err := e.d.Search(cctx, "plan", "", 10, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled search: %+v, %v", f, err)
	}
}

func TestSearchPagesGiveEachMatchOnceWhereverTheTimeRunsOut(t *testing.T) {
	e := newEnv(t, true)
	for _, p := range []string{"a/plan-1", "a/x/deep/plan-2", "a/x-plan/y", "a!/plan", "b", "c/d/e/f", "plans/plan/plan", "z"} {
		write(t, filepath.Join(e.base, filepath.FromSlash(p)), "x")
	}
	write(t, filepath.Join(e.home, "Desktop", "q", "plan-b"), "x")
	write(t, filepath.Join(e.home, "Documents", "other"), "x")
	want := []string{"a/plan-1", "a/x/deep/plan-2", "a/x-plan", "a!/plan", "plans", "plans/plan", "plans/plan/plan", "Desktop/q/plan-b"}
	emptyPages := 0
	const enough = 12 // looks that always get from the top past the last page's end
	for _, limit := range []int{1, 3, 100} {
		for looks := range 25 {
			t.Run(fmt.Sprintf("limit %d looks %d", limit, looks), func(t *testing.T) {
				e.d.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
					left := looks
					return askedCtx{ctx, func() error {
						if left--; left < 0 {
							return context.DeadlineExceeded
						}
						return nil
					}}, func() {}
				}
				var got []string
				cursor := ""
				for range 60 {
					f, err := e.d.Search(ctx, "plan", "", limit, cursor)
					if errors.Is(err, context.DeadlineExceeded) && looks < enough {
						return // it got past nothing new, and the call says so
					}
					if err != nil {
						t.Fatal(err)
					}
					if len(f.Entries) > limit {
						t.Fatalf("%d entries on a page of %d", len(f.Entries), limit)
					}
					if len(f.Entries) == 0 && f.Next != "" {
						emptyPages++
					}
					for _, x := range f.Entries {
						got = append(got, x.Path)
					}
					if cursor = f.Next; cursor == "" {
						break
					}
				}
				if cursor != "" || !slices.Equal(got, want) {
					t.Fatalf("got %q, want %q", got, want)
				}
			})
		}
	}
	if emptyPages == 0 {
		t.Error("the time never ran out before a match")
	}
}

// askedCtx answers Err itself, so that a test can end it at any point of a search.
type askedCtx struct {
	context.Context
	err func() error
}

func (c askedCtx) Err() error { return c.err() }

func TestSearchSaysHowFarItGotAsAPathOfTheDrive(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.base, "Work", "a", "plan"), "x")
	write(t, filepath.Join(e.base, "Work", "b", "plan"), "x")
	for _, folder := range []string{"Desktop", "Documents"} {
		write(t, filepath.Join(e.home, folder, "a", "plan"), "x")
		write(t, filepath.Join(e.home, folder, "b", "plan"), "x")
	}
	for under, want := range map[string]string{"Desktop": "Desktop/b", "Documents/a": "", "Documents": "Documents/b", "Work": "Work/b"} {
		f, err := e.d.Search(ctx, "plan", under, 1, "")
		if err != nil || f.SearchedTo != want {
			t.Errorf("under %s: searched to %q, want %q, %v", under, f.SearchedTo, want, err)
		}
	}
}

func TestSearchDoesNotGoIntoFoldersThatAreNotOnThisMac(t *testing.T) {
	e := newEnv(t, false)
	for _, p := range []string{"a/plan", "plans/plan", "plans/x/plan", "z/plan"} {
		write(t, filepath.Join(e.base, filepath.FromSlash(p)), "x")
	}
	e.d.dataless = func(fi fs.FileInfo) bool { return fi.Name() == "plans" }
	opened := filepath.Join(e.base, "plans")
	if err := os.Chmod(opened, 0); err != nil { // opening it would show as unreadable
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(opened, 0o755) })
	for limit := 1; limit < 5; limit++ {
		var got, inCloud []string
		cursor := ""
		for range 10 {
			f, err := e.d.Search(ctx, "plan", "", limit, cursor)
			if err != nil || len(f.Unreadable) != 0 {
				t.Fatalf("limit %d: unreadable %q, %v", limit, f.Unreadable, err)
			}
			for _, x := range f.Entries {
				got = append(got, x.Path)
			}
			inCloud = append(inCloud, f.InCloud...)
			if cursor = f.Next; cursor == "" {
				break
			}
		}
		if !slices.Equal(got, []string{"a/plan", "plans", "z/plan"}) || !slices.Equal(inCloud, []string{"plans"}) {
			t.Errorf("limit %d: got %q, not on this Mac %q", limit, got, inCloud)
		}
	}
	if f, err := e.d.Search(ctx, "x", "plans", 0, ""); err != nil || !slices.Equal(f.InCloud, []string{"plans"}) {
		t.Errorf("under it: %+v, %v", f, err)
	}
}

func TestSearchRefusesACursorItDidNotGive(t *testing.T) {
	e := newEnv(t, false)
	for _, cursor := range []string{"?", paging.Position{At: 9, ID: "a"}.Cursor(), paging.Position{ID: "../a"}.Cursor()} {
		if _, err := e.d.Search(ctx, "x", "", 0, cursor); !errors.Is(err, paging.ErrCursor) {
			t.Errorf("%q: %v", cursor, err)
		}
	}
}

func TestReadRefusals(t *testing.T) {
	e := newEnv(t, true)
	_ = os.Mkdir(filepath.Join(e.base, "dir"), 0o755)
	if _, err := e.d.Read(ctx, "dir"); err == nil {
		t.Fatal("read a folder")
	}
	if _, err := e.d.Read(ctx, "Desktop"); err == nil {
		t.Fatal("read a root")
	}
	if _, err := e.d.Read(ctx, "missing"); err == nil || err.Error() != "not found" {
		t.Fatalf("got %v", err)
	}
	if err := syscall.Mkfifo(filepath.Join(e.base, "pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Read(ctx, "pipe"); err == nil || err.Error() != "not a regular file" {
		t.Fatalf("read a pipe: %v", err)
	}
	big := filepath.Join(e.base, "big")
	f, _ := os.Create(big)
	_ = f.Truncate(maxFileBytes + 1)
	_ = f.Close()
	if _, err := e.d.Read(ctx, "big"); err == nil {
		t.Fatal("read a huge file")
	}
}

func TestAContentNotOfTheSaidLengthIsNotSaved(t *testing.T) {
	e := newEnv(t, false)
	for _, content := range []string{"four!", "tw"} {
		if _, err := e.d.WriteFrom(ctx, "a.txt", strings.NewReader(content), 4, false); err == nil {
			t.Errorf("%q was saved as 4 bytes", content)
		}
	}
	if ents, _ := os.ReadDir(e.base); len(ents) != 0 {
		t.Errorf("left %v", ents)
	}
	w, err := e.d.WriteFrom(ctx, "a.txt", strings.NewReader("four"), 4, false)
	if b, _ := os.ReadFile(filepath.Join(e.base, "a.txt")); err != nil || w.Size != 4 || string(b) != "four" {
		t.Errorf("%+v %q %v", w, b, err)
	}
}

func TestACopyOfAFileIsPrivateAndCanBeRemoved(t *testing.T) {
	e := newEnv(t, false)
	src := filepath.Join(e.base, "locked.txt")
	if err := os.WriteFile(src, []byte("made up"), 0o644); err != nil {
		t.Fatal(err)
	}
	// As "Locked" in the Finder.
	if err := unix.Chflags(src, unix.UF_IMMUTABLE); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Chflags(src, 0) })
	dst := filepath.Join(t.TempDir(), "copy.txt")
	n, err := e.d.CopyTo(ctx, "locked.txt", dst)
	if err != nil || n != 7 {
		t.Fatalf("%d, %v", n, err)
	}
	fi, err := os.Stat(dst)
	if b, _ := os.ReadFile(dst); err != nil || string(b) != "made up" || fi.Mode().Perm() != 0o600 {
		t.Errorf("%q %v %v", b, fi.Mode(), err)
	}
	if err := os.Remove(dst); err != nil {
		t.Errorf("the copy cannot be removed: %v", err)
	}
	if _, err := e.d.CopyTo(ctx, "../up.txt", dst); !errors.Is(err, ErrBadPath) {
		t.Errorf("err = %v", err)
	}
}

func TestACopyOfACompressedFileHoldsAllOfIt(t *testing.T) {
	e := newEnv(t, false)
	want := strings.Repeat("made up ", 20_000)
	plain := filepath.Join(t.TempDir(), "plain")
	write(t, plain, want)
	src := filepath.Join(e.base, "small.txt")
	if out, err := exec.Command("ditto", "--noclone", "--hfsCompression", plain, src).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var st unix.Stat_t
	if err := unix.Stat(src, &st); err != nil {
		t.Fatal(err)
	}
	if st.Flags&unix.UF_COMPRESSED == 0 {
		t.Skip("this disk does not compress files")
	}
	dst := filepath.Join(t.TempDir(), "copy.txt")
	n, err := e.d.CopyTo(ctx, "small.txt", dst)
	if b, _ := os.ReadFile(dst); err != nil || n != int64(len(want)) || string(b) != want {
		t.Errorf("%d bytes said, %d there, %v", n, len(b), err)
	}
}

func TestACopyThatIsShortOrTooLargeIsNotKept(t *testing.T) {
	short := filepath.Join(t.TempDir(), "short")
	write(t, short, "made up")
	big := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(big, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, maxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		src  string
		read int64 // taken before the copy, so that fewer bytes are left than the size says
		want error
	}{{short, 2, ErrChanged}, {big, 0, ErrTooBig}} {
		f, err := os.Open(c.src)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		if _, err := f.Seek(c.read, io.SeekStart); err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(t.TempDir(), "copy")
		if _, err := CloneFile(f, to); !errors.Is(err, c.want) {
			t.Errorf("err = %v, want %v", err, c.want)
		}
		if _, err := os.Stat(to); !os.IsNotExist(err) {
			t.Errorf("a refused copy stays: %v", err)
		}
	}
}

func TestWriteRules(t *testing.T) {
	e := newEnv(t, true)
	w, err := e.d.Write(ctx, "a.txt", []byte("one"), false)
	if err != nil || w.Replaced {
		t.Fatalf("%v %+v", err, w)
	}
	if _, err := e.d.Write(ctx, "a.txt", []byte("two"), false); err == nil {
		t.Fatal("overwrote without permission")
	}
	w, err = e.d.Write(ctx, "a.txt", []byte("two"), true)
	if err != nil || !w.Replaced {
		t.Fatalf("%v %+v", err, w)
	}
	if b, _ := os.ReadFile(filepath.Join(e.base, "a.txt")); string(b) != "two" {
		t.Fatalf("got %q", b)
	}
	if _, err := e.d.Write(ctx, "nope/b.txt", []byte("x"), false); err == nil {
		t.Fatal("created parents")
	}
	_ = os.Mkdir(filepath.Join(e.base, "dir"), 0o755)
	if _, err := e.d.Write(ctx, "dir", []byte("x"), true); err == nil {
		t.Fatal("replaced a folder")
	}
	ents, _ := os.ReadDir(e.base)
	for _, x := range ents {
		if strings.HasSuffix(x.Name(), ".tmp") {
			t.Fatalf("temp file left: %s", x.Name())
		}
	}
}

// noTemp fails the test if a temporary file of Write is left in the drive.
func noTemp(t *testing.T, e *env) {
	t.Helper()
	ents, _ := os.ReadDir(e.base)
	for _, x := range ents {
		if strings.HasSuffix(x.Name(), ".tmp") {
			t.Fatalf("temp file left: %s", x.Name())
		}
	}
}

func TestReplaceTrashesTheOldVersionAfterTheNewOneIsWritten(t *testing.T) {
	e := newEnv(t, false)
	p := filepath.Join(e.base, "a.txt")
	write(t, p, "old")
	trash := e.d.trash
	e.d.trash = func(path string) (string, error) {
		// The new content must already sit beside the old file, so the owner is never left with neither.
		ents, _ := os.ReadDir(e.base)
		found := false
		for _, x := range ents {
			if b, _ := os.ReadFile(filepath.Join(e.base, x.Name())); strings.HasSuffix(x.Name(), ".tmp") && string(b) == "new" {
				found = true
			}
		}
		if !found {
			t.Error("the old file was trashed before the new content was written")
		}
		return trash(path)
	}
	w, err := e.d.Write(ctx, "a.txt", []byte("new"), true)
	if err != nil || !w.Replaced || w.TrashedTo != "/trash/a.txt" || len(e.trashed) != 1 {
		t.Fatalf("%v %+v trashed %v", err, w, e.trashed)
	}
	if b, _ := os.ReadFile(p); string(b) != "new" {
		t.Fatalf("got %q", b)
	}
	noTemp(t, e)
}

func TestCreateDoesNotTrashAnything(t *testing.T) {
	e := newEnv(t, false)
	if w, err := e.d.Write(ctx, "a.txt", []byte("x"), false); err != nil || w.TrashedTo != "" || len(e.trashed) != 0 {
		t.Fatalf("%v %+v trashed %v", err, w, e.trashed)
	}
}

func TestReplaceRefusesAndChangesNothingWhenTheOldFileCannotBeTrashed(t *testing.T) {
	e := newEnv(t, false)
	p := filepath.Join(e.base, "a.txt")
	write(t, p, "old")
	e.d.trash = func(string) (string, error) { return "", errors.New("trash failed") }
	_, err := e.d.Write(ctx, "a.txt", []byte("new"), true)
	if !errors.Is(err, ErrNoTrash) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Fatalf("the old file changed: %q", b)
	}
	noTemp(t, e)
}

// refuseTrash makes macOS refuse every move to the Trash, and returns iCloud Drive's Trash folder.
func refuseTrash(t *testing.T, e *env) string {
	t.Helper()
	e.d.trash = func(string) (string, error) { return "", files.ErrRefused }
	trash := filepath.Join(e.home, "Library", "Mobile Documents", ".Trash")
	if err := os.Mkdir(trash, 0o700); err != nil {
		t.Fatal(err)
	}
	return trash
}

func holds(t *testing.T, p, want string) {
	t.Helper()
	if b, err := os.ReadFile(p); err != nil || string(b) != want {
		t.Errorf("%s holds %q (%v), want %q", filepath.Base(p), b, err, want)
	}
}

func TestWhatMacOSRefusesToTrashStillGoesToICloudDrivesTrash(t *testing.T) {
	e := newEnv(t, true)
	trash := refuseTrash(t, e)
	write(t, filepath.Join(e.base, "in", "a.txt"), "file")
	write(t, filepath.Join(e.base, "dir", "b.txt"), "in a folder")
	write(t, filepath.Join(e.home, "Documents", "c.txt"), "document")
	for p, kept := range map[string]string{"in/a.txt": "a.txt", "dir": "dir", "Documents/c.txt": "c.txt"} {
		got, err := e.d.Delete(ctx, p)
		if err != nil || got.TrashedTo != filepath.Join(trash, kept) {
			t.Errorf("%s: %+v, %v", p, got, err)
		}
		if _, err := e.d.Delete(ctx, p); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s is still in iCloud Drive: %v", p, err)
		}
	}
	holds(t, filepath.Join(trash, "a.txt"), "file")
	holds(t, filepath.Join(trash, "dir", "b.txt"), "in a folder")
	holds(t, filepath.Join(trash, "c.txt"), "document")
}

func TestReplacingAFileMacOSRefusesToTrashKeepsEveryOldVersion(t *testing.T) {
	e := newEnv(t, false)
	trash := refuseTrash(t, e)
	write(t, filepath.Join(e.base, "a.txt"), "first")
	write(t, filepath.Join(e.base, ".conf"), "one")
	for _, v := range []string{"second", "third"} {
		if _, err := e.d.Write(ctx, "a.txt", []byte(v), true); err != nil {
			t.Fatal(err)
		}
		if _, err := e.d.Write(ctx, ".conf", []byte("two"), true); err != nil {
			t.Fatal(err)
		}
	}
	holds(t, filepath.Join(e.base, "a.txt"), "third")
	holds(t, filepath.Join(trash, "a.txt"), "first")
	holds(t, filepath.Join(trash, "a 2.txt"), "second")
	holds(t, filepath.Join(trash, ".conf"), "one")
	holds(t, filepath.Join(trash, ".conf 2"), "two")
}

func TestAFileNothingCanTrashStaysAndNoPermissionIsBlamed(t *testing.T) {
	e := newEnv(t, false)
	trash := refuseTrash(t, e)
	if err := os.Chmod(trash, 0o500); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(e.base, "a.txt")
	write(t, p, "old")
	_, replace := e.d.Write(ctx, "a.txt", []byte("new"), true)
	_, del := e.d.Delete(ctx, "a.txt")
	if !errors.Is(replace, ErrNoTrash) || !errors.Is(del, ErrTrashRefused) {
		t.Errorf("replace %v, delete %v", replace, del)
	}
	for _, err := range []error{replace, del} {
		var perm interface{ MissingPermission() string }
		if errors.As(err, &perm) {
			t.Errorf("%v sends the owner to grant %s", err, perm.MissingPermission())
		}
	}
	holds(t, p, "old")
	noTemp(t, e)
}

func TestAFileSwappedWhileMacOSRefusesItIsNotTrashed(t *testing.T) {
	for name, call := range map[string]func(*Drive) error{
		"trash":   func(d *Drive) error { _, err := d.Delete(ctx, "a.txt"); return err },
		"replace": func(d *Drive) error { _, err := d.Write(ctx, "a.txt", []byte("mine"), true); return err },
	} {
		e := newEnv(t, false)
		trash := refuseTrash(t, e)
		p := filepath.Join(e.base, "a.txt")
		write(t, p, "checked")
		e.d.trash = func(string) (string, error) {
			write(t, p+".new", "newer")
			return "", errors.Join(files.ErrRefused, os.Rename(p+".new", p))
		}
		if err := call(e.d); !errors.Is(err, ErrChanged) {
			t.Errorf("%s: got %v", name, err)
		}
		holds(t, p, "newer")
		if left, _ := os.ReadDir(trash); len(left) != 0 {
			t.Errorf("%s: %v went to the Trash", name, left)
		}
	}
}

func TestAFileGoneWhileMacOSRefusesItIsNotFound(t *testing.T) {
	e := newEnv(t, false)
	refuseTrash(t, e)
	p := filepath.Join(e.base, "a.txt")
	write(t, p, "x")
	e.d.trash = func(string) (string, error) { return "", errors.Join(files.ErrRefused, os.Remove(p)) }
	if _, err := e.d.Delete(ctx, "a.txt"); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
}

func TestAMissingTrashFolderIsSaid(t *testing.T) {
	e := newEnv(t, false)
	if err := os.Remove(refuseTrash(t, e)); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(e.base, "a.txt"), "x")
	if _, err := e.d.Delete(ctx, "a.txt"); !errors.Is(err, ErrNoTrashFolder) {
		t.Errorf("got %v", err)
	}
	holds(t, filepath.Join(e.base, "a.txt"), "x")
}

func TestTheLongestNameStillGetsANumberInTheTrash(t *testing.T) {
	e := newEnv(t, false)
	trash := refuseTrash(t, e)
	name := strings.Repeat("a", 248) + "éb.txt" // 255 bytes; making room for the number cuts into é
	for _, v := range []string{"first", "second"} {
		write(t, filepath.Join(e.base, name), v)
		if _, err := e.d.Delete(ctx, name); err != nil {
			t.Fatal(err)
		}
	}
	holds(t, filepath.Join(trash, name), "first")
	holds(t, filepath.Join(trash, strings.Repeat("a", 248)+" 2.txt"), "second")
}

func TestARefusedTrashIsLoggedInMacOSsWordsWithoutThePath(t *testing.T) {
	var logs bytes.Buffer
	was := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(was) })
	e := newEnv(t, false)
	trash := refuseTrash(t, e)
	t.Cleanup(func() { _ = os.Chmod(trash, 0o700) })
	e.d.trash = func(string) (string, error) { return "", fmt.Errorf("%w: Example 513", files.ErrRefused) }
	for _, mode := range []fs.FileMode{0o700, 0o500} { // the move works, then fails
		if err := os.Chmod(trash, mode); err != nil {
			t.Fatal(err)
		}
		logs.Reset()
		write(t, filepath.Join(e.base, "private.txt"), "x")
		_, err := e.d.Delete(ctx, "private.txt")
		if (err == nil) != (mode == 0o700) || !strings.Contains(logs.String(), "Example 513") || strings.Contains(logs.String(), "private") {
			t.Errorf("mode %o: %v, logged %q", mode, err, logs.String())
		}
	}
}

// trashRule is what the app's entitlements add to its sandbox about the Trash.
func trashRule(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("/usr/bin/plutil", "-convert", "json", "-o", "-", "../../packaging/icloud-mcp.entitlements").Output()
	if err != nil {
		t.Fatal(err)
	}
	var ents struct {
		Rules []string `json:"com.apple.security.temporary-exception.sbpl"`
	}
	if err := json.Unmarshal(out, &ents); err != nil {
		t.Fatal(err)
	}
	var rules []string
	for _, r := range ents.Rules {
		if strings.Contains(r, ".Trash") {
			rules = append(rules, r)
		}
	}
	return strings.Join(rules, "\n")
}

// The move is tried under a sandbox that allows iCloud Drive and, of the Trash, what the app's entitlements add.
func TestTheAppsSandboxLetsAFileIntoTheTrashAndNothingElse(t *testing.T) {
	if home := os.Getenv("TRASH_IN_SANDBOX"); home != "" {
		d, err := New(home)
		if err != nil {
			t.Fatal(err)
		}
		d.trash = func(string) (string, error) { return "", files.ErrRefused }
		if _, err := d.Delete(ctx, "a.txt"); err != nil {
			t.Errorf("trash: %v", err)
		}
		if _, err := d.Delete(ctx, "dir"); err != nil {
			t.Errorf("trash a folder: %v", err)
		}
		if got, err := d.Delete(ctx, "old.txt"); err != nil || filepath.Base(got.TrashedTo) != "old 2.txt" {
			t.Errorf("trash a name that is taken: %+v, %v", got, err)
		}
		old := filepath.Join(home, "Library", "Mobile Documents", ".Trash", "old.txt")
		if _, err := os.ReadFile(old); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("could read what was in the Trash: %v", err)
		}
		if err := os.WriteFile(old, []byte("x"), 0o600); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("could change what was in the Trash: %v", err)
		}
		if err := os.Remove(old); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("could delete what was in the Trash: %v", err)
		}
		return
	}
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	docs := filepath.Join(home, "Library", "Mobile Documents")
	write(t, filepath.Join(docs, ".Trash", "old.txt"), "old")
	write(t, filepath.Join(docs, "com~apple~CloudDocs", "a.txt"), "a")
	write(t, filepath.Join(docs, "com~apple~CloudDocs", "dir", "b.txt"), "b")
	write(t, filepath.Join(docs, "com~apple~CloudDocs", "old.txt"), "newer")
	profile := fmt.Sprintf(`(version 1)
(allow default)
(define (home-subpath p) (subpath (string-append %q p)))
(deny file-read* file-write* (home-subpath "/Library"))
(allow file-read-metadata (home-subpath "/Library"))
(allow file-read* file-write* (home-subpath "/Library/Mobile Documents/com~apple~CloudDocs"))
%s`, home, trashRule(t))
	cmd := exec.Command("/usr/bin/sandbox-exec", "-p", profile, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "TRASH_IN_SANDBOX="+home)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	holds(t, filepath.Join(docs, ".Trash", "a.txt"), "a")
	holds(t, filepath.Join(docs, ".Trash", "dir", "b.txt"), "b")
	holds(t, filepath.Join(docs, ".Trash", "old.txt"), "old")
	holds(t, filepath.Join(docs, ".Trash", "old 2.txt"), "newer")
}

func TestReplaceNeverOverwritesWhatAppearedMeanwhile(t *testing.T) {
	e := newEnv(t, false)
	p := filepath.Join(e.base, "a.txt")
	write(t, p, "old")
	trash := e.d.trash
	e.d.trash = func(path string) (string, error) {
		dest, err := trash(path)
		write(t, p, "someone else")
		return dest, err
	}
	_, err := e.d.Write(ctx, "a.txt", []byte("new"), true)
	if !errors.Is(err, ErrTaken) {
		t.Fatalf("got %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "someone else" {
		t.Fatalf("got %q", b)
	}
	noTemp(t, e)
}

func TestParallelCreatesOfOnePathKeepTheFirstFile(t *testing.T) {
	e := newEnv(t, false)
	// The other create lands after this one has found the path free.
	rename := e.d.rename
	e.d.rename = func(r *os.Root, from, to string) error {
		e.d.rename = rename
		if _, err := e.d.Write(ctx, "a.txt", []byte("first"), false); err != nil {
			t.Error(err)
		}
		return rename(r, from, to)
	}
	if _, err := e.d.Write(ctx, "a.txt", []byte("second"), false); !errors.Is(err, ErrExists) {
		t.Errorf("got %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.base, "a.txt")); string(b) != "first" {
		t.Errorf("got %q", b)
	}
	noTemp(t, e)
}

func TestMoveNeverOverwritesWhatAppearedMeanwhile(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "a.txt"), "a")
	rename := e.d.rename
	e.d.rename = func(r *os.Root, from, to string) error {
		write(t, filepath.Join(e.base, "b.txt"), "someone else")
		return rename(r, from, to)
	}
	if _, err := e.d.Move(ctx, "a.txt", "b.txt"); !errors.Is(err, ErrExists) {
		t.Errorf("got %v", err)
	}
	for name, want := range map[string]string{"a.txt": "a", "b.txt": "someone else"} {
		if b, _ := os.ReadFile(filepath.Join(e.base, name)); string(b) != want {
			t.Errorf("%s: got %q", name, b)
		}
	}
}

func TestADiskWithoutExclusiveRenameIsRefusedAndNothingChanges(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "a.txt"), "old")
	e.d.rename = func(*os.Root, string, string) error { return syscall.ENOTSUP }
	_, create := e.d.Write(ctx, "new.txt", []byte("x"), false)
	_, replace := e.d.Write(ctx, "a.txt", []byte("x"), true)
	_, move := e.d.Move(ctx, "a.txt", "b.txt")
	for name, err := range map[string]error{"create": create, "replace": replace, "move": move} {
		if !errors.Is(err, ErrNoExclusive) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	if ents, _ := os.ReadDir(e.base); len(ents) != 1 || len(e.trashed) != 0 {
		t.Errorf("left %v, trashed %v", ents, e.trashed)
	}
	if b, _ := os.ReadFile(filepath.Join(e.base, "a.txt")); string(b) != "old" {
		t.Errorf("got %q", b)
	}
}

func TestReplaceSaysWhenTheNewContentCouldNotBePlaced(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "a.txt"), "old")
	rename := e.d.rename
	e.d.rename = func(r *os.Root, from, to string) error {
		if to == "a.txt" {
			return syscall.EIO
		}
		return rename(r, from, to)
	}
	_, err := e.d.Write(ctx, "a.txt", []byte("new"), true)
	if !errors.Is(err, ErrNotPlaced) || errors.Is(err, ErrTaken) || len(e.trashed) != 1 {
		t.Errorf("got %v, trashed %v", err, e.trashed)
	}
	noTemp(t, e)
}

func TestWriteKeepsPermissions(t *testing.T) {
	e := newEnv(t, false)
	if _, err := e.d.Write(ctx, "new.txt", []byte("x"), false); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(e.base, "old.sh")
	write(t, old, "a")
	_ = os.Chmod(old, 0o750)
	if _, err := e.d.Write(ctx, "old.sh", []byte("b"), true); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"new.txt": 0o644, "old.sh": 0o750} {
		if fi, err := os.Stat(filepath.Join(e.base, name)); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v, want %v", name, err, fi.Mode().Perm(), want)
		}
	}
}

func TestWriteRefusesToReplaceALink(t *testing.T) {
	e := newEnv(t, false)
	target := filepath.Join(e.base, "real.txt")
	write(t, target, "keep")
	link := filepath.Join(e.base, "link.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Write(ctx, "link.txt", []byte("new"), true); err == nil {
		t.Fatal("replaced a link")
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("link was replaced")
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("target changed: %q", b)
	}
}

func TestMakeFolderAndMove(t *testing.T) {
	e := newEnv(t, true)
	if _, err := e.d.MakeFolder(ctx, "Projects"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.MakeFolder(ctx, "Projects"); err == nil {
		t.Fatal("recreated folder")
	}
	if _, err := e.d.MakeFolder(ctx, "x/y"); err == nil {
		t.Fatal("created parents")
	}
	write(t, filepath.Join(e.base, "a.txt"), "a")
	write(t, filepath.Join(e.base, "b.txt"), "b")
	if _, err := e.d.Move(ctx, "a.txt", "Projects/a.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Move(ctx, "b.txt", "Projects/a.txt"); err == nil {
		t.Fatal("moved over a file")
	}
	if b, _ := os.ReadFile(filepath.Join(e.base, "Projects", "a.txt")); string(b) != "a" {
		t.Fatalf("got %q", b)
	}
	write(t, filepath.Join(e.base, "c.txt"), "c")
	if _, err := e.d.Move(ctx, "c.txt", "Desktop/c.txt"); err == nil || !strings.Contains(err.Error(), "isn't supported") {
		t.Fatalf("cross-root move: %v", err)
	}
	if _, err := e.d.Move(ctx, "Desktop", "Other"); err == nil {
		t.Fatal("moved a root")
	}
	if _, err := e.d.Move(ctx, "../c.txt", "d.txt"); err == nil {
		t.Fatal("escaped")
	}
}

func TestDelete(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.home, "Desktop", "old.txt"), "x")
	got, err := e.d.Delete(ctx, "Desktop/old.txt")
	if err != nil || got.TrashedTo == "" || got.Folder {
		t.Fatalf("%v %+v", err, got)
	}
	want, _ := filepath.EvalSymlinks(filepath.Join(e.home, "Desktop"))
	if len(e.trashed) != 1 || e.trashed[0] != filepath.Join(want, "old.txt") {
		t.Fatalf("trashed %v", e.trashed)
	}
	if _, err := e.d.Delete(ctx, "Desktop"); err == nil {
		t.Fatal("deleted a root")
	}
	if _, err := e.d.Delete(ctx, "missing"); err == nil {
		t.Fatal("deleted nothing")
	}
}

func TestTrashRefusesAFolderSwappedForALink(t *testing.T) {
	e := newEnv(t, false)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "f.txt"), "secret")
	write(t, filepath.Join(e.base, "b", "f.txt"), "other")
	_ = os.Symlink(outside, filepath.Join(e.base, "out"))
	// Built by hand: the swap happens after resolve has checked the path.
	want, _ := os.Lstat(filepath.Join(outside, "f.txt"))
	if _, err := e.d.trashFenced(target{root: e.d.main, rel: "out/f.txt"}, want); err == nil {
		t.Error("trashed a file outside the root")
	}
	if len(e.trashed) != 0 {
		t.Fatalf("trash called with %v", e.trashed)
	}
}

func TestTrashFollowsALinkThatStaysInsideTheRoot(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "b", "f.txt"), "x")
	_ = os.Symlink("b", filepath.Join(e.base, "in"))
	want, _ := os.Lstat(filepath.Join(e.base, "b", "f.txt"))
	if _, err := e.d.trashFenced(target{root: e.d.main, rel: "in/f.txt"}, want); err != nil {
		t.Fatal(err)
	}
	if len(e.trashed) != 1 || filepath.Base(e.trashed[0]) != "f.txt" {
		t.Fatalf("trashed %v", e.trashed)
	}
}

func TestDeleteFindsANameStoredInAnotherUnicodeForm(t *testing.T) {
	e := newEnv(t, false)
	nfd, nfc := "cafe\u0301.txt", "caf\u00e9.txt"
	write(t, filepath.Join(e.base, nfd), "x")
	if _, err := e.d.Delete(ctx, nfc); err != nil {
		t.Fatal(err)
	}
	if len(e.trashed) != 1 {
		t.Fatalf("trashed %v", e.trashed)
	}
}

func TestCancelledContext(t *testing.T) {
	e := newEnv(t, false)
	c, cancel := context.WithTimeout(ctx, time.Nanosecond)
	defer cancel()
	<-c.Done()
	if _, err := e.d.Write(c, "a", nil, false); err == nil {
		t.Fatal("wrote after cancel")
	}
}

func isPermission(err error) bool {
	var p interface{ MissingPermission() string }
	return errors.As(err, &p) && p.MissingPermission() == "Full Disk Access"
}

func denied(t *testing.T, p string) {
	t.Helper()
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
}

func TestListingAFileSaysItIsNotAFolder(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "f.txt"), "x")
	if _, err := e.d.List(ctx, "f.txt", 0, ""); !errors.Is(err, ErrNotAFolder) {
		t.Fatalf("got %v", err)
	}
}

// promptly runs f and fails the test if it does not return: a blocked open would hold a tool call for ever.
func promptly(t *testing.T, fifo string, f func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- f() }()
	select {
	case err := <-done:
		return err
	case <-time.After(5 * time.Second):
		// A writer lets the blocked open finish, so the goroutine does not outlive the test.
		if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			_ = w.Close()
		}
		t.Fatal("the call blocked on a pipe")
		return nil
	}
}

func TestAPipeIsNotWaitedOnWhenListedOrTrashed(t *testing.T) {
	e := newEnv(t, false)
	pipe := filepath.Join(e.base, "pipe")
	if err := syscall.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	err := promptly(t, pipe, func() error { _, err := e.d.List(ctx, "pipe", 0, ""); return err })
	if !errors.Is(err, ErrNotAFolder) {
		t.Errorf("list: %v", err)
	}
	err = promptly(t, pipe, func() error { _, err := e.d.Delete(ctx, "pipe"); return err })
	if err == nil && len(e.trashed) == 0 {
		t.Error("delete did nothing and said nothing")
	}
}

func TestAFolderCannotMoveIntoItself(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "a", "b", "f.txt"), "x")
	for _, to := range []string{"a/b/a", "A/c"} {
		if _, err := e.d.Move(ctx, "a", to); !errors.Is(err, ErrIntoItself) {
			t.Errorf("%s: got %v", to, err)
		}
	}
}

func TestDeniedFoldersNameThePermission(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "locked", "f.txt"), "x")
	denied(t, filepath.Join(e.base, "locked"))
	if _, err := e.d.Read(ctx, "locked/f.txt"); !isPermission(err) {
		t.Errorf("read: %v", err)
	}
	if _, err := e.d.List(ctx, "locked", 0, ""); !isPermission(err) {
		t.Errorf("list: %v", err)
	}
	if _, err := e.d.Search(ctx, "f", "locked", 0, ""); !isPermission(err) {
		t.Errorf("search: %v", err)
	}
}

func TestSearchMarksPartialWhenASubfolderCannotBeRead(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "ok", "match.txt"), "x")
	write(t, filepath.Join(e.base, "locked", "match2.txt"), "x")
	denied(t, filepath.Join(e.base, "locked"))
	f, err := e.d.Search(ctx, "match", "", 0, "")
	if err != nil || !slices.Equal(f.Unreadable, []string{"locked"}) || f.Next != "" || len(f.Entries) != 1 {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestNewNamesTheMissingPermission(t *testing.T) {
	home := t.TempDir()
	lib := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	denied(t, filepath.Join(home, "Library", "Mobile Documents"))
	if _, err := New(home); !isPermission(err) {
		t.Fatalf("got %v", err)
	}
}

func TestDesktopSyncTurnedOnAfterStartIsNoticed(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.home, "Desktop", "n.txt"), "hi")
	if err := os.Symlink(filepath.Join(e.home, "Desktop"), filepath.Join(e.base, "Desktop")); err != nil {
		t.Fatal(err)
	}
	if r, err := e.d.Read(ctx, "Desktop/n.txt"); err != nil || r.Text != "hi" {
		t.Fatalf("%v %+v", err, r)
	}
}

func TestDeniedDesktopNamesThePermission(t *testing.T) {
	e := newEnv(t, true)
	denied(t, filepath.Join(e.home, "Desktop"))
	if _, err := e.d.Read(ctx, "Desktop/n.txt"); !isPermission(err) {
		t.Fatalf("got %v", err)
	}
	// The rest of the drive is still listed, and the denied folder is shown as unavailable.
	page, err := e.d.List(ctx, "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, en := range page.Entries {
		names = append(names, en.Name)
		switch en.Name {
		case "Desktop":
			if !strings.Contains(en.Unavailable, "Full Disk Access") {
				t.Errorf("Desktop is not marked unavailable: %+v", en)
			}
		case "Documents":
			if en.Unavailable != "" {
				t.Errorf("Documents is marked unavailable: %+v", en)
			}
		}
	}
	if !slices.Equal(names, []string{"Desktop", "Documents"}) {
		t.Errorf("listed %v", names)
	}
}

func TestSearchFindsANameInAnotherUnicodeForm(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "Cafe\u0301.txt"), "x") // decomposed
	f, err := e.d.Search(ctx, "caf\u00e9", "", 0, "")      // composed
	if err != nil || len(f.Entries) != 1 {
		t.Fatalf("%v %+v", err, f)
	}
}

func TestWriteRemovesOnlyOldLeftoverTempFiles(t *testing.T) {
	e := newEnv(t, false)
	old := time.Now().Add(-time.Hour)
	mk := func(name string, mod time.Time) string {
		p := filepath.Join(e.base, name)
		write(t, p, "x")
		_ = os.Chtimes(p, mod, mod)
		return p
	}
	stale := mk(".icloud-mcp-1-0.tmp", old)
	staleReady := mk(".icloud-mcp-1-0-ready.tmp", old)
	fresh := mk(".icloud-mcp-2-0.tmp", time.Now())
	other := mk(".icloud-mcp-x.tmp", old)
	target := filepath.Join(t.TempDir(), "keep")
	write(t, target, "x")
	link := filepath.Join(e.base, ".icloud-mcp-3-0.tmp")
	_ = os.Symlink(target, link)
	if _, err := e.d.Write(ctx, "new.txt", []byte("y"), false); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{stale: false, staleReady: false, fresh: true, other: true, target: true} {
		if _, err := os.Lstat(p); (err == nil) != want {
			t.Errorf("%s: exists=%v want %v", filepath.Base(p), err == nil, want)
		}
	}
	if _, err := os.Lstat(link); err != nil {
		t.Error("link removed")
	}
}

// Run with the race detector, which sees a fetch given up on and the caller touch the same memory.
func TestACopyGivenUpOnSharesNothingWithItsFetch(t *testing.T) {
	e := newEnv(t, false)
	write(t, filepath.Join(e.base, "a.txt"), "made up")
	e.d.dataless = func(fs.FileInfo) bool { return true }
	gone, cancel := context.WithCancel(ctx)
	cancel()
	to := t.TempDir()
	for i := range 40 {
		if n, err := e.d.CopyTo(gone, "a.txt", filepath.Join(to, strconv.Itoa(i))); err != nil && n != 0 {
			t.Fatalf("%d bytes with %v", n, err)
		}
		// Every slot taken and given back: the fetch has ended.
		for range cap(e.d.downloads) {
			e.d.downloads <- struct{}{}
		}
		for range cap(e.d.downloads) {
			<-e.d.downloads
		}
	}
}

func TestCloudReadsWaitForADownloadSlotOnlyAsLongAsTheCall(t *testing.T) {
	e := newEnv(t, false)
	for range cap(e.d.downloads) {
		e.d.downloads <- struct{}{}
	}
	c, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	_, err := e.d.readFile(c, target{root: e.d.main, rel: "x"}, true)
	if !errors.Is(err, ErrDownload) {
		t.Fatalf("got %v", err)
	}
}

func TestWhatMacOSDidNotFetchIsSaidToBeOnlyInICloud(t *testing.T) {
	refused := &fs.PathError{Op: "openat", Path: "x", Err: syscall.EDEADLK}
	offline := &fs.PathError{Op: "read", Path: "x", Err: syscall.ETIMEDOUT}
	for name, err := range map[string]error{"refused": mapErr(refused), "offline": fetchErr(offline)} {
		if !errors.Is(err, ErrNotFetched) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := fetchErr(ErrTooBig); !errors.Is(err, ErrTooBig) || errors.Is(err, ErrNotFetched) {
		t.Errorf("too big: %v", err)
	}
}

func TestPathThroughAFileIsNotAFolder(t *testing.T) {
	e := newEnv(t, true)
	if err := os.WriteFile(filepath.Join(e.base, "a.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Read(ctx, "a.txt/x"); !errors.Is(err, ErrNotFolder) {
		t.Fatalf("read: %v", err)
	}
	if _, err := e.d.Write(ctx, "a.txt/new", []byte("x"), false); !errors.Is(err, ErrNotFolder) {
		t.Fatalf("write: %v", err)
	}
}

func TestSearchKeepsLookingInOtherRootsAfterAnUnreadableFolder(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.base, "locked", "x.txt"), "x")
	write(t, filepath.Join(e.home, "Desktop", "match-desk.txt"), "x")
	write(t, filepath.Join(e.home, "Documents", "match-doc.txt"), "x")
	denied(t, filepath.Join(e.base, "locked"))
	f, err := e.d.Search(ctx, "match", "", 0, "")
	if err != nil || !slices.Equal(f.Unreadable, []string{"locked"}) || len(f.Entries) != 2 {
		t.Fatalf("err=%v unreadable=%v entries=%d", err, f.Unreadable, len(f.Entries))
	}
}

func TestSearchKeepsLookingInDocumentsWhenDesktopIsRefused(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.home, "Documents", "match-doc.txt"), "x")
	denied(t, filepath.Join(e.home, "Desktop"))
	f, err := e.d.Search(ctx, "match", "", 0, "")
	if err != nil || !slices.Equal(f.Unreadable, []string{"Desktop"}) || len(f.Entries) != 1 {
		t.Fatalf("err=%v unreadable=%v entries=%d", err, f.Unreadable, len(f.Entries))
	}
}

func TestDesktopIsNotReachedAfterTheSyncIsTurnedOff(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.home, "Desktop", "a.txt"), "x")
	if _, err := e.d.Read(ctx, "Desktop/a.txt"); err != nil {
		t.Fatalf("while synced: %v", err)
	}
	link := filepath.Join(e.base, "Desktop")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(link, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.Read(ctx, "Desktop/a.txt"); err == nil {
		t.Fatal("still reached the home Desktop")
	}
}

func BenchmarkListLargeFolder(b *testing.B) {
	home := b.TempDir()
	base := filepath.Join(home, "Library", "Mobile Documents", "com~apple~CloudDocs")
	if err := os.MkdirAll(base, 0o755); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 20000; i++ {
		f, err := os.Create(filepath.Join(base, fmt.Sprintf("file-%05d", i)))
		if err != nil {
			b.Fatal(err)
		}
		_ = f.Close()
	}
	d, err := New(home)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := d.List(ctx, "", 50, "100"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestListingAnUnreadableFileSaysItIsNotAFolder(t *testing.T) {
	e := newEnv(t, false)
	p := filepath.Join(e.base, "locked.txt")
	write(t, p, "x")
	if err := os.Chmod(p, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := e.d.List(ctx, "locked.txt", 0, ""); !errors.Is(err, ErrNotAFolder) {
		t.Fatalf("got %v", err)
	}
}

func TestARootInUseStaysOpenWhenTheLinkIsRemoved(t *testing.T) {
	e := newEnv(t, true)
	write(t, filepath.Join(e.home, "Desktop", "a.txt"), "x")
	held, err := e.d.syncedRoot("Desktop")
	if err != nil || held == nil {
		t.Fatalf("root %v, err %v", held, err)
	}
	if err := os.Remove(filepath.Join(e.base, "Desktop")); err != nil {
		t.Fatal(err)
	}
	if r, err := e.d.syncedRoot("Desktop"); r != nil || err != nil {
		t.Fatalf("unlinked folder still routed: %v %v", r, err)
	}
	if _, err := held.Stat("a.txt"); err != nil {
		t.Fatalf("a root held by a call in flight was closed: %v", err)
	}
}

// allocated returns the bytes allocated while f runs.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func TestReadingAFileAllocatesAboutItsSizeOnce(t *testing.T) {
	const size = 12 << 20
	e := newEnv(t, false)
	if err := os.WriteFile(filepath.Join(e.base, "big.bin"), bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatal(err)
	}
	var b []byte
	var err error
	got := allocated(func() { b, err = e.d.readFile(ctx, target{root: e.d.main, rel: "big.bin"}, false) })
	if err != nil || len(b) != size {
		t.Fatalf("read %d bytes, %v", len(b), err)
	}
	if got > size+size/10 {
		t.Errorf("allocated %d bytes for a %d byte file", got, size)
	}
}
