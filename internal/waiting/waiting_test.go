package waiting

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

var whatsapp = Source{App: "whatsapp"}

const pdf = "%PDF-1.7 made up"

func TestAFileStillThereAfter17MinutesIsListedAsTooOld(t *testing.T) {
	s := newStore(t)
	code, _, _, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); err != nil {
		t.Fatal(err)
	}
	arrived := time.Now()
	if old := s.Old(arrived.Add(TooOld - time.Minute)); len(old) != 0 {
		t.Errorf("too soon: %v", old)
	}
	if old := s.Old(arrived.Add(TooOld + time.Second)); len(old) != 1 {
		t.Errorf("listed %v", old)
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func create(t *testing.T, s *Store) (code, id string) {
	t.Helper()
	code, id, _, err := s.Create()
	if err != nil {
		t.Fatal(err)
	}
	return code, id
}

func handOver(t *testing.T, s *Store, name, content string) File {
	t.Helper()
	code, _ := create(t, s)
	f, err := s.Take(code, name, whatsapp, strings.NewReader(content))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// onDisk lists the files under the store's folder.
func onDisk(t *testing.T, s *Store) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(s.folder, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			found = append(found, p)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

func status(s *Store, id string) Status {
	_, st := s.Lookup(id)
	return st
}

func TestAHandedOverFileIsKeptAsItArrivedAndForTheOwnerOnly(t *testing.T) {
	s := newStore(t)
	code, id := create(t, s)
	if len(code) != 43 || id == code || status(s, id) != Waiting {
		t.Fatalf("code of %d characters, status %v", len(code), status(s, id))
	}
	if _, err := s.Take(id, "a.pdf", whatsapp, strings.NewReader(pdf)); !errors.Is(err, ErrNoLink) {
		t.Fatalf("the file id worked as a code: %v", err)
	}
	since := time.Date(2025, 3, 3, 12, 0, 0, 0, time.UTC)
	from := Source{App: "icloud", Place: "mail", Since: since}
	if _, err := s.Take(code, "a.txt", from, strings.NewReader(pdf)); err != nil {
		t.Fatal(err)
	}
	f, st := s.Lookup(id)
	if st != Here || f.Name != "a.txt" || f.From != from || f.Size != int64(len(pdf)) || f.Type != "application/pdf" || f.Path != "" {
		t.Fatalf("looked up %+v, status %v", f, st)
	}
	files, err := s.Claim(id)
	if err != nil {
		t.Fatal(err)
	}
	path := files[0].Path
	if got, err := os.ReadFile(path); err != nil || string(got) != pdf || filepath.Base(path) != "a.txt" {
		t.Fatalf("read %q, %v", got, err)
	}
	for p, want := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700, s.folder: 0o700} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != want {
			t.Errorf("mode %v, %v; want %v", info.Mode().Perm(), err, want)
		}
	}
}

func TestATryThatStoredNothingGivesTheLinkBackUpToFiveTimes(t *testing.T) {
	broken := func() io.Reader {
		return io.MultiReader(strings.NewReader(pdf), iotest.ErrReader(errors.New("connection lost")))
	}
	s := newStore(t)
	code, id := create(t, s)
	for i, try := range []io.Reader{broken(), strings.NewReader(""), iotest.ErrReader(os.ErrDeadlineExceeded), broken()} {
		want := ErrBroken
		if i == 2 {
			want = ErrSlow
		}
		if _, err := s.Take(code, "a.pdf", whatsapp, try); !errors.Is(err, want) || errors.Is(err, ErrSpent) {
			t.Fatalf("try %d: %v", i+1, err)
		}
		if status(s, id) != Waiting || len(onDisk(t, s)) != 0 || s.kept != 0 {
			t.Fatalf("after try %d: status %v, on disk %d, kept %d", i+1, status(s, id), len(onDisk(t, s)), s.kept)
		}
	}
	if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); err != nil {
		t.Fatalf("the fifth try: %v", err)
	}
	if _, err := s.Take(code, "b.pdf", whatsapp, strings.NewReader(pdf)); !errors.Is(err, ErrNoLink) {
		t.Fatalf("after a file was stored: %v", err)
	}

	code, id = create(t, s)
	for i := range maxTries {
		_, err := s.Take(code, "a.pdf", whatsapp, broken())
		if !errors.Is(err, ErrBroken) || errors.Is(err, ErrSpent) != (i == maxTries-1) {
			t.Fatalf("try %d: %v", i+1, err)
		}
	}
	if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); !errors.Is(err, ErrSpent) || status(s, id) != NotThere {
		t.Fatalf("a sixth try: %v, status %v", err, status(s, id))
	}
}

func TestAFailureHereIsNotCountedAsATry(t *testing.T) {
	s := newStore(t)
	code, _ := create(t, s)
	// The store's folder is a file, so nothing can be written in it.
	if os.Remove(s.folder) != nil || os.WriteFile(s.folder, nil, 0o600) != nil {
		t.Fatal("no file in the folder's place")
	}
	for range maxTries {
		if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); !errors.Is(err, errStore) {
			t.Fatal(err)
		}
	}
	if err := os.Remove(s.folder); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); err != nil {
		t.Fatalf("after them: %v", err)
	}
}

func TestRoomIsHeldBeforeTheLinkIsTaken(t *testing.T) {
	s := newStore(t)
	code, id := create(t, s)
	s.kept = maxKeptBytes - 10
	for range maxTries + 1 {
		unread := iotest.ErrReader(errors.New("read"))
		if _, err := s.TakeSized(code, "a.pdf", whatsapp, 11, unread); !errors.Is(err, ErrNoRoom) {
			t.Fatal(err)
		}
	}
	s.kept = 0
	// While one arrives, the room it has still to fill is not given to another.
	other, _ := create(t, s)
	_, err := s.TakeSized(code, "a.pdf", whatsapp, maxKeptBytes, readerFunc(func(p []byte) (int, error) {
		if _, err := s.TakeSized(other, "b.pdf", whatsapp, 1, strings.NewReader("b")); !errors.Is(err, ErrNoRoom) {
			t.Errorf("beside it: %v", err)
		}
		return copy(p, pdf), io.EOF
	}))
	if err != nil || s.kept != int64(len(pdf)) || status(s, id) != Here {
		t.Fatalf("%v, kept %d", err, s.kept)
	}
}

func TestOfManySendingAtOnceWithOneCodeOneIsTaken(t *testing.T) {
	s := newStore(t)
	code, _ := create(t, s)
	var taken atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); err == nil {
				taken.Add(1)
			}
		})
	}
	wg.Wait()
	if taken.Load() != 1 {
		t.Fatalf("taken %d times", taken.Load())
	}
}

func TestOfManyClaimingAtOnceOneGetsTheFile(t *testing.T) {
	s := newStore(t)
	f := handOver(t, s, "a.pdf", pdf)
	var got atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := s.Claim(f.ID); err == nil {
				got.Add(1)
			}
		})
	}
	wg.Wait()
	if got.Load() != 1 {
		t.Fatalf("claimed %d times", got.Load())
	}
}

func TestSeveralFilesAreClaimedAllOrNone(t *testing.T) {
	s := newStore(t)
	a, b := handOver(t, s, "a.pdf", pdf), handOver(t, s, "b.pdf", pdf)
	_, missing := create(t, s)
	for _, ids := range [][]string{{a.ID, missing}, {a.ID, a.ID}, {}} {
		if _, err := s.Claim(ids...); !errors.Is(err, ErrNotHere) {
			t.Fatalf("claim of %d: %v", len(ids), err)
		}
	}
	if files, err := s.Claim(a.ID, b.ID); err != nil || len(files) != 2 {
		t.Fatalf("claimed %d, %v", len(files), err)
	}
}

func TestAFileThatChangedWhileWaitingIsDeletedAndNotHandedOut(t *testing.T) {
	s := newStore(t)
	a, b := handOver(t, s, "a.pdf", pdf), handOver(t, s, "b.pdf", pdf)
	if err := os.WriteFile(filepath.Join(s.dir(b.ID), "b.pdf"), []byte("%PDF-1.7 other!!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if files, err := s.Claim(a.ID, b.ID); !errors.Is(err, ErrChanged) || files != nil {
		t.Fatalf("claim: %v, %v", files, err)
	}
	if status(s, b.ID) != NotThere || len(onDisk(t, s)) != 1 || status(s, a.ID) != Here {
		t.Fatalf("changed %v, other %v, on disk %d", status(s, b.ID), status(s, a.ID), len(onDisk(t, s)))
	}
}

// run starts the sweep inside a synctest bubble, whose clock only the test's sleeps move.
func run(t *testing.T, s *Store) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func wait(d time.Duration) {
	time.Sleep(d)
	synctest.Wait()
}

func TestAFileNotSentWithinFifteenMinutesIsDeleted(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStore(t)
		run(t, s)
		f := handOver(t, s, "a.pdf", pdf)
		code, unsent := create(t, s)

		wait(TTL - time.Second)
		if status(s, f.ID) != Here {
			t.Fatal("gone early")
		}
		wait(sweepInterval + time.Second)
		if status(s, f.ID) != Expired || status(s, unsent) != Expired || len(onDisk(t, s)) != 0 {
			t.Fatalf("status %v and %v, on disk %d", status(s, f.ID), status(s, unsent), len(onDisk(t, s)))
		}
		if _, err := s.Take(code, "a.pdf", whatsapp, strings.NewReader(pdf)); !errors.Is(err, ErrNoLink) {
			t.Fatalf("late file: %v", err)
		}
		if _, err := s.Claim(f.ID); !errors.Is(err, ErrNotHere) {
			t.Fatalf("late claim: %v", err)
		}
		wait(rememberFor + sweepInterval)
		if status(s, f.ID) != NotThere {
			t.Fatal("remembered for ever")
		}
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestAFileBeingSentOutlivesItsTimeUntilFinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStore(t)
		run(t, s)
		f := handOver(t, s, "a.pdf", pdf)
		if _, err := s.Claim(f.ID); err != nil {
			t.Fatal(err)
		}
		s.Drop(f.ID)
		wait(TTL + time.Minute)
		if len(onDisk(t, s)) != 1 {
			t.Fatal("deleted while being sent")
		}
		s.Finish(f.ID, time.Minute) // out of time already, so at once
		if len(onDisk(t, s)) != 0 {
			t.Fatal("kept past its time")
		}
	})
}

func TestAReleasedFileWaitsAgainButNoLongerThanItsTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStore(t)
		run(t, s)
		f := handOver(t, s, "a.pdf", pdf)
		claim := func() {
			t.Helper()
			if _, err := s.Claim(f.ID); err != nil {
				t.Fatal(err)
			}
		}
		claim()
		s.Release(f.ID)
		if status(s, f.ID) != Here {
			t.Fatalf("status %v", status(s, f.ID))
		}
		claim()
		wait(TTL + time.Minute)
		s.Release(f.ID)
		wait(sweepInterval)
		if status(s, f.ID) != Expired || len(onDisk(t, s)) != 0 {
			t.Fatalf("status %v, on disk %d", status(s, f.ID), len(onDisk(t, s)))
		}
	})
}

func TestReleaseDoesNotBringBackASentFile(t *testing.T) {
	s := newStore(t)
	f := handOver(t, s, "a.pdf", pdf)
	if _, err := s.Claim(f.ID); err != nil {
		t.Fatal(err)
	}
	s.Finish(f.ID, time.Minute)
	s.Release(f.ID)
	if status(s, f.ID) != NotThere {
		t.Fatalf("status %v", status(s, f.ID))
	}
}

func TestASentFileIsDeletedAtOnceOrAfterTheTimeAskedFor(t *testing.T) {
	for name, c := range map[string]struct{ age, keep, gone time.Duration }{
		"at once":                 {0, 0, 0},
		"after a while":           {0, time.Minute, time.Minute},
		"never past its own time": {TTL - time.Minute, time.Hour, time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newStore(t)
				run(t, s)
				f := handOver(t, s, "a.pdf", pdf)
				wait(c.age)
				if _, err := s.Claim(f.ID); err != nil {
					t.Fatal(err)
				}
				s.Finish(f.ID, c.keep)
				if status(s, f.ID) != NotThere {
					t.Fatalf("status %v", status(s, f.ID))
				}
				if c.gone > 0 {
					wait(c.gone - time.Second)
					if len(onDisk(t, s)) != 1 {
						t.Fatal("deleted too soon")
					}
					wait(sweepInterval + time.Second)
				}
				if len(onDisk(t, s)) != 0 {
					t.Fatal("not deleted")
				}
			})
		})
	}
}

func TestADroppedFileIsGoneEvenWhileItArrives(t *testing.T) {
	s := newStore(t)
	f := handOver(t, s, "a.pdf", pdf)
	s.Drop(f.ID)
	if status(s, f.ID) != NotThere || len(onDisk(t, s)) != 0 {
		t.Fatal("still there")
	}
	code, id := create(t, s)
	dropping := readerFunc(func(p []byte) (int, error) {
		s.Drop(id)
		return copy(p, pdf), io.EOF
	})
	if _, err := s.Take(code, "a.pdf", whatsapp, dropping); !errors.Is(err, ErrNoLink) {
		t.Fatalf("take: %v", err)
	}
	if status(s, id) != NotThere || len(onDisk(t, s)) != 0 || s.kept != 0 {
		t.Fatalf("status %v, kept %d", status(s, id), s.kept)
	}
}

func TestOnlyTwentyFilesWaitAtOnce(t *testing.T) {
	s := newStore(t)
	var last string
	for range 20 {
		_, last = create(t, s)
	}
	if _, _, _, err := s.Create(); !errors.Is(err, ErrTooMany) {
		t.Fatalf("21st: %v", err)
	}
	s.Drop(last)
	create(t, s)
}

func announce(t *testing.T, s *Store, u Upload) (code, id string) {
	t.Helper()
	code, id, _, err := s.CreateUpload(u)
	if err != nil {
		t.Fatal(err)
	}
	return code, id
}

var announced = Upload{Name: "a.pdf", Size: int64(len(pdf)), SHA256: sha256.Sum256([]byte(pdf))}

func TestOnlyTheFileThatWasAnnouncedIsKept(t *testing.T) {
	for name, content := range map[string]string{"other bytes": strings.ToUpper(pdf), "a byte more": pdf + "x", "a byte less": pdf[1:]} {
		s := newStore(t)
		u := announced
		if name != "other bytes" { // so that the size alone is wrong
			u.SHA256 = sha256.Sum256([]byte(content))
		}
		code, id := announce(t, s, u)
		if _, err := s.TakeUpload(code, strings.NewReader(content)); !errors.Is(err, ErrNotSaid) || status(s, id) != Waiting || len(onDisk(t, s)) != 0 || s.kept != 0 {
			t.Errorf("%s: %v, status %v, on disk %d", name, err, status(s, id), len(onDisk(t, s)))
		}
	}
	s := newStore(t)
	code, id := announce(t, s, announced)
	if f, err := s.TakeUpload(code, strings.NewReader(pdf)); err != nil || f.ID != id || f.From != (Source{App: Claude}) || status(s, id) != Here {
		t.Errorf("the announced file: %+v, %v", f, err)
	}
}

func TestACodeOpensOnlyItsOwnDoorAndStaysGoodAtTheOther(t *testing.T) {
	s := newStore(t)
	handed, _ := create(t, s)
	upload, _ := announce(t, s, announced)
	if _, err := s.TakeUpload(handed, strings.NewReader(pdf)); !errors.Is(err, ErrNoLink) {
		t.Errorf("a handed code as an upload: %v", err)
	}
	if _, err := s.Take(upload, "a.pdf", whatsapp, strings.NewReader(pdf)); !errors.Is(err, ErrNoLink) {
		t.Errorf("an upload code as a handed file: %v", err)
	}
	if _, err := s.UploadSize(handed); !errors.Is(err, ErrNoLink) {
		t.Error("a handed code has the size of an upload")
	}
	if _, err := s.Take(handed, "a.pdf", whatsapp, strings.NewReader(pdf)); err != nil {
		t.Errorf("the handed code afterwards: %v", err)
	}
	if _, err := s.TakeUpload(upload, strings.NewReader(pdf)); err != nil {
		t.Errorf("the upload code afterwards: %v", err)
	}
}

func TestAnotherAppCannotSayAFileIsFromClaude(t *testing.T) {
	s := newStore(t)
	code, _ := create(t, s)
	if _, err := s.Take(code, "a.pdf", Source{App: Claude}, strings.NewReader(pdf)); !errors.Is(err, ErrBadSource) {
		t.Errorf("got %v", err)
	}
}

func TestAnUploadNotStartedInFiveMinutesFreesItsPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStore(t)
		var code, id string
		for range maxWaiting {
			code, id = announce(t, s, announced)
		}
		wait(UploadBy - time.Second)
		if _, err := s.UploadSize(code); err != nil || status(s, id) != Waiting {
			t.Fatal("gone early")
		}
		wait(time.Second)
		if _, err := s.TakeUpload(code, strings.NewReader(pdf)); !errors.Is(err, ErrNoLink) {
			t.Errorf("late: %v", err)
		}
		s.sweep()
		if status(s, id) != Expired || len(s.codes) != 0 {
			t.Errorf("status %v, %d codes left", status(s, id), len(s.codes))
		}
		create(t, s)
	})
}

func TestAnUploadedFileWaitsAsLongAsAnyOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := newStore(t)
		run(t, s)
		code, id := announce(t, s, announced)
		wait(UploadBy - time.Second)
		slow := readerFunc(func(p []byte) (int, error) {
			time.Sleep(time.Minute)
			return copy(p, pdf), io.EOF
		})
		if _, err := s.TakeUpload(code, slow); err != nil {
			t.Fatalf("started in time: %v", err)
		}
		wait(TTL - UploadBy - time.Minute)
		if status(s, id) != Here {
			t.Fatalf("status %v before its time", status(s, id))
		}
		wait(sweepInterval + time.Second)
		if status(s, id) != Expired || len(onDisk(t, s)) != 0 {
			t.Fatalf("status %v after its time", status(s, id))
		}

		code, id = create(t, s)
		wait(TTL - time.Second)
		slow = readerFunc(func(p []byte) (int, error) {
			time.Sleep(time.Minute)
			return copy(p, pdf), io.EOF
		})
		f, err := s.Take(code, "a.pdf", whatsapp, slow)
		if err != nil || status(s, id) != Here || !f.Expires.Equal(time.Now().Add(TTL)) {
			t.Fatalf("begun in time, ended after it: %v, status %v, until %v", err, status(s, id), f.Expires)
		}
	})
}

func TestTooLargeAFileAndTooMuchKeptAreRefused(t *testing.T) {
	s := newStore(t)
	take := func(n int) error {
		code, _ := create(t, s)
		_, err := s.Take(code, "big", whatsapp, bytes.NewReader(make([]byte, n)))
		return err
	}
	if err := take(MaxFileBytes + 1); !errors.Is(err, ErrTooLarge) || s.kept != 0 {
		t.Fatalf("over: %v, kept %d", err, s.kept)
	}
	for range maxKeptBytes / MaxFileBytes {
		if err := take(MaxFileBytes); err != nil {
			t.Fatal(err)
		}
	}
	if err := take(MaxFileBytes); !errors.Is(err, ErrNoRoom) {
		t.Fatalf("no room: %v", err)
	}
}

func TestAnUnknownSourceIsRefused(t *testing.T) {
	s := newStore(t)
	for _, from := range []Source{{}, {App: "mail"}, {App: "icloud"}, {App: "budget", Place: "drive"}} {
		code, _ := create(t, s)
		if _, err := s.Take(code, "a.pdf", from, strings.NewReader(pdf)); !errors.Is(err, ErrBadSource) {
			t.Errorf("%+v: %v", from, err)
		}
	}
}

func TestANameIsMadeSafeBeforeItIsKept(t *testing.T) {
	s := newStore(t)
	for given, want := range map[string]string{
		"../../x/y.pdf":     "_.._x_y.pdf",
		"a\nb\u202efdp.exe": "a_b_fdp.exe",
		"":                  "file.pdf",
		" .. ":              "file.pdf",
		". .":               "file.pdf",
		". draft.pdf":       "draft.pdf",
		strings.Repeat("n", 254) + " " + strings.Repeat("m", 9): strings.Repeat("n", 254), // the cut falls after the space
		// Nothing unseen is kept: tag letters, a zero-width space, a soft hyphen, fillers, a blank.
		"a\U000E0053\U000E0045\u200b\u00ad.pdf":               "a____.pdf",
		"a\u3164\u115f\u1160\uffa0\u2800\U000E0100\ufe00.pdf": "a_______.pdf",
		"a\u200d\u200d\ufe0f.pdf":                             "a___.pdf",
		".\u200da.pdf":                                        "_a.pdf",
		"a    b\u00a0\u202fc.pdf":                             "a b c.pdf",
		// Emoji stay whole.
		"\U0001F468\u200d\U0001F469 \u2764\ufe0f\u200d\U0001F525.pdf": "\U0001F468\u200d\U0001F469 \u2764\ufe0f\u200d\U0001F525.pdf",
		"\U0001F3F3\ufe0f\u200d\U0001F308.pdf":                        "\U0001F3F3\ufe0f\u200d\U0001F308.pdf",
		// A joiner that joins nothing is unseen.
		"a\u200d":                         "a_",
		"a\u200d b":                       "a_ b",
		strings.Repeat("é", 200) + ".pdf": strings.Repeat("é", 125) + ".pdf",
	} {
		if f := handOver(t, s, given, pdf); f.Name != want {
			t.Errorf("%q kept as %q, want %q", given, f.Name, want)
		}
	}
}

func TestOnlyWhatEmojiAndScriptsNeedStaysOfTheUnseen(t *testing.T) {
	const england = "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F"
	for name, whole := range map[string]string{
		"family with skin tones": "\U0001F469\U0001F3FD\u200d\U0001F469\U0001F3FB\u200d\U0001F467",
		"rainbow flag":           "\U0001F3F3\ufe0f\u200d\U0001F308",
		"man shrugging":          "\U0001F937\U0001F3FD\u200d\u2642\ufe0f",
		"keycaps":                "1\ufe0f\u20e3 #\ufe0f\u20e3 *\ufe0f\u20e3",
		"country flag":           "\U0001F1EE\U0001F1EA",
		"England":                "Go " + england + "!",
		"text style":             "\u2713\ufe0e \u2764\ufe0e",
		"Persian":                "\u0645\u06cc\u200c\u062e\u0648\u0627\u0647\u0645",
		"Hindi":                  "\u0915\u094d\u200d\u0937 \u0915\u094d\u200c\u0937",
		"Sinhala":                "\u0dc1\u0dca\u200d\u0dbb\u0dd3",
	} {
		if got := Visible(whole, -1); got != whole {
			t.Errorf("%s: %+q became %+q", name, whole, got)
		}
	}
	for given, want := range map[string]string{
		"w\ufe0fa\u200dr\u200cm":           "w_a_r_m",
		"\u0437\u200d\u0430\ufe0f":         "\u0437_\u0430_",
		"2024\ufe0f 1\ufe0f2":              "2024_ 1_2",
		"\u2764\ufe0f\ufe0f":               "\u2764\ufe0f_",
		"\U0001F468\u200d\u200d\U0001F469": "\U0001F468__\U0001F469",
		"\U0001F468\u200dx":                "\U0001F468_x",
		"\u0645\u200cx":                    "\u0645_x",
		"\u0645\u06cc\u200c\u200c\u062e":   "\u0645\u06cc__\u062e",
		"\u0915\u094d\u200d x":             "\u0915\u094d_ x",
		"\u0645\u200d\u0645":               "\u0645_\u0645",
		// Tag letters that spell anything but a flag.
		"\U0001F3F4\U000E0068\U000E0069\U000E007F": "\U0001F3F4___",
		england + "\U000E0067":                     england + "_",
	} {
		if got := Visible(given, '_'); got != want {
			t.Errorf("%+q became %+q, want %+q", given, got, want)
		}
	}
}

func TestALongNameKeepsItsEndingAndNothingUnseenWhereItIsCut(t *testing.T) {
	s := newStore(t)
	for given, want := range map[string]string{
		strings.Repeat("\u0436", 125) + ".docx": strings.Repeat("\u0436", 125) + ".docx", // 255 bytes, whole
		strings.Repeat("\u0436", 200) + ".docx": strings.Repeat("\u0436", 125) + ".docx",
		// The cut falls right after the joiner.
		strings.Repeat("n", 244) + "\U0001F468\u200d\U0001F469.pdf": strings.Repeat("n", 244) + "\U0001F468_.pdf",
	} {
		if f := handOver(t, s, given, pdf); f.Name != want {
			t.Errorf("%+q kept as %+q", given, f.Name)
		}
	}
}

func TestClearLeavesNoWaitingFile(t *testing.T) {
	s := newStore(t)
	handOver(t, s, "a.pdf", pdf)
	dir := filepath.Dir(s.folder)
	for range 2 { // the second finds nothing, and says nothing is wrong
		if err := Clear(dir); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(s.folder); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the folder is still there: %v", err)
	}
}

func TestNothingSurvivesARestartAndNeighboursAreLeftAlone(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(dir, "other")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	handOver(t, s, "a.pdf", pdf)
	s, err = New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(onDisk(t, s)) != 0 {
		t.Fatal("a file survived")
	}
	if _, err := os.Stat(other); err != nil {
		t.Fatal(err)
	}
	// The sweep of staged files takes what starts with "icloud-mcp-".
	if strings.HasPrefix(filepath.Base(s.folder), "icloud-mcp-") {
		t.Fatal("the sweep of staged files would remove the folder")
	}
}

func TestOrdinaryTextIsSeenWhole(t *testing.T) {
	for name, whole := range map[string]string{
		"a family":                    "\U0001F468\u200d\U0001F469\u200d\U0001F467\u200d\U0001F466",
		"people holding hands":        "\U0001F9D1\U0001F3FD\u200d\U0001F91D\u200d\U0001F9D1\U0001F3FB",
		"the flags of Britain":        "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F \U0001F3F4\U000E0067\U000E0062\U000E0073\U000E0063\U000E0074\U000E007F \U0001F3F4\U000E0067\U000E0062\U000E0077\U000E006C\U000E0073\U000E007F",
		"a skin tone":                 "\U0001F44D\U0001F3FF",
		"Persian":                     "\u0645\u06cc\u200c\u0631\u0648\u0645",
		"Persian after a hamza above": "\u062e\u0627\u0646\u0647\u0654\u200c\u0645\u0627",
		"Persian after a vowel mark":  "\u06a9\u062a\u0627\u0628\u0650\u200c\u0645\u0627",
		"Hindi":                       "\u0915\u094d\u200d\u0937 \u0915\u094d\u200c\u0937",
		"Bengali ra before ya":        "\u09b0\u200d\u09cd\u09af\u09be",
		"Bengali kept apart":          "\u09b0\u200c\u09cd\u09af",
		"Kannada ra before ya":        "\u0cb0\u200d\u0ccd\u0caf",
	} {
		if got := Visible(whole, -1); got != whole {
			t.Errorf("%s: %U became %U", name, []rune(whole), []rune(got))
		}
	}
}

func TestEveryEmojiIsSeen(t *testing.T) {
	var all []rune
	for _, r := range emojis.R16 {
		for c := r.Lo; c <= r.Hi; c += r.Stride {
			all = append(all, rune(c))
		}
	}
	for _, r := range emojis.R32 {
		for c := r.Lo; c <= r.Hi; c += r.Stride {
			all = append(all, rune(c))
		}
	}
	// One newer than Go's own tables is seen on its own, with a selector and joined.
	var unseenNow []rune
	for _, r := range all {
		s := string(r) + "\ufe0f\u200d" + string(r)
		if Visible(s, -1) != s {
			unseenNow = append(unseenNow, r)
		}
	}
	if len(unseenNow) > 0 {
		t.Errorf("left out: %U", unseenNow)
	}
}
