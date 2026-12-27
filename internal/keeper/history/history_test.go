package history

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
	"github.com/rossetv/icloud-mcp/internal/native/sqlitewrite"
)

var (
	ctx  = context.Background()
	key  = [32]byte{1}
	noon = time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC)
)

// at is a time on the day of noon.
func at(hour, minute int) time.Time {
	return time.Date(2030, 1, 10, hour, minute, 0, 0, time.UTC)
}

func fix(t time.Time, lat, lon float64) *Point {
	return &Point{At: t, Latitude: lat, Longitude: lon, Accuracy: 20}
}

func sam(p *Point) Sighting {
	return Sighting{AppleID: "apple-sam", Name: "Sam's iPhone", Model: "iPhone", Kind: "iPhone", Point: p}
}

func alex(p *Point) Sighting {
	return Sighting{AppleID: "apple-alex", Name: "Alex's iPhone", Model: "iPhone", Kind: "iPhone", Owner: "Alex", Family: true, Point: p}
}

func newAt(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "history.db"), key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func record(t *testing.T, s *Store, now time.Time, seen ...Sighting) int {
	t.Helper()
	n, err := s.Record(ctx, now, seen)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// track records Sam's iPhone from two days before noon, then each point as it comes.
func track(t *testing.T, points ...*Point) *Store {
	t.Helper()
	s := newAt(t)
	record(t, s, noon.AddDate(0, 0, -2), sam(nil))
	for _, p := range points {
		if record(t, s, p.At, sam(p)) != 1 {
			t.Fatalf("point at %v not stored", p.At)
		}
	}
	return s
}

var samRef = Ref(key, "apple-sam")

func timeline(t *testing.T, s *Store, from, to time.Time) Timeline {
	t.Helper()
	tl, err := s.Timeline(ctx, samRef, from, to, to)
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

func shape(tl Timeline) string {
	var out []string
	for _, p := range tl.Parts {
		out = append(out, p.Kind+" "+p.From.Format("15:04")+"-"+p.To.Format("15:04"))
	}
	return strings.Join(out, ", ")
}

func wantShape(t *testing.T, tl Timeline, want string) {
	t.Helper()
	if got := shape(tl); got != want {
		t.Fatalf("parts:\n got %s\nwant %s", got, want)
	}
}

func raw(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func change(t *testing.T, path, sql string, args ...any) {
	t.Helper()
	w, err := sqlitewrite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Close() }()
	if err := w.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func number(t *testing.T, path, sql string) (n int64) {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := one(ctx, db, []any{&n}, sql); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAnUnchangedLocationIsWrittenOnce(t *testing.T) {
	s := track(t, fix(at(10, 0), 10, 20))
	before := raw(t, s.path)
	if n := record(t, s, at(10, 5), sam(fix(at(10, 0), 10, 20))); n != 0 {
		t.Fatal("added", n)
	}
	if !bytes.Equal(before, raw(t, s.path)) {
		t.Fatal("the file was written although nothing was new")
	}
}

func TestOnlyLocationsFromAfterTheFirstSightingAndNotAheadAreKept(t *testing.T) {
	s := newAt(t)
	record(t, s, noon, sam(fix(at(11, 0), 10, 20)))
	for p, want := range map[*Point]int{
		fix(at(11, 30), 10, 20):                       0, // before recording began
		fix(at(13, 0), 10, 20):                        0, // far ahead of the clock
		{At: at(12, 3), Latitude: 100, Longitude: 20}: 0,
		fix(at(12, 4), 10, 20):                        1,
	} {
		if n := record(t, s, noon, sam(p)); n != want {
			t.Errorf("%v: added %d, want %d", p.At, n, want)
		}
	}
	if n := record(t, s, noon, Sighting{Name: "no id", Point: fix(at(12, 5), 10, 20)}); n != 0 {
		t.Fatal("a device without an id was recorded")
	}
	if d, err := s.Devices(ctx); err != nil || len(d) != 1 {
		t.Fatal(d, err)
	}
}

func TestANewNameIsKeptAndSinceStays(t *testing.T) {
	s := track(t)
	renamed := sam(nil)
	renamed.Name = "Sam's other iPhone"
	record(t, s, noon, renamed)
	d, err := s.Devices(ctx)
	if err != nil || len(d) != 1 || d[0].Name != renamed.Name || d[0].Ref != samRef || !d[0].Since.Equal(noon.AddDate(0, 0, -2)) {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestDeletingOneDeviceLeavesTheOtherAndItsOldLocationDoesNotComeBack(t *testing.T) {
	s := newAt(t)
	record(t, s, at(8, 0), sam(nil), alex(nil))
	record(t, s, at(10, 0), sam(fix(at(10, 0), 10, 20)), alex(fix(at(10, 0), 11, 21)))
	if err := s.Delete(ctx, samRef); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Timeline(ctx, samRef, at(9, 0), at(11, 0), at(11, 0)); !errors.Is(err, ErrNoDevice) {
		t.Fatal(err)
	}
	for table, want := range map[string]int64{"device": 1, "alias": 1, "point": 1} {
		if got := number(t, s.path, "SELECT count(*) FROM "+table); got != want {
			t.Errorf("%s holds %d rows, want %d", table, got, want)
		}
	}
	tl, err := s.Timeline(ctx, Ref(key, "apple-alex"), at(9, 55), at(10, 30), at(10, 30))
	if err != nil || shape(tl) != "noRecord 09:55-10:00, seen 10:00-10:00" {
		t.Fatal(shape(tl), err)
	}
	if n := record(t, s, at(10, 5), sam(fix(at(10, 0), 10, 20))); n != 0 {
		t.Fatal("the old location came back")
	}
	if got := number(t, s.path, "SELECT max(id) FROM device"); got != 3 {
		t.Fatal("a deleted device's row id was used again:", got)
	}
	if err := s.Delete(ctx, "000000000000"); !errors.Is(err, ErrNoDevice) {
		t.Fatal(err)
	}
}

func TestDeleteAllLeavesNothingAndReusesNoID(t *testing.T) {
	s := track(t, fix(at(10, 0), 10, 20))
	if err := s.DeleteAll(ctx); err != nil {
		t.Fatal(err)
	}
	if d, err := s.Devices(ctx); err != nil || len(d) != 0 {
		t.Fatal(d, err)
	}
	if n := number(t, s.path, "SELECT count(*) FROM point"); n != 0 {
		t.Fatal(n)
	}
	record(t, s, noon, sam(nil))
	if got := number(t, s.path, "SELECT max(id) FROM device"); got != 2 {
		t.Fatal("row id used again:", got)
	}
}

func TestDeleteFileRemovesHistoryOfAnotherKey(t *testing.T) {
	s := track(t, fix(at(10, 0), 10, 20))
	if err := DeleteFile(s.path); err != nil {
		t.Fatal(err)
	}
	if err := Inspect(s.path, key); !errors.Is(err, ErrNone) {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Inspect made a file", err)
	}
	record(t, s, noon, sam(nil))
	if err := Inspect(s.path, key); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(s.path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal(info.Mode(), err)
	}
}

func TestAFileThatMayNotBeUsedIsRefusedAndLeftAsItIs(t *testing.T) {
	for name, c := range map[string]struct {
		spoil func(t *testing.T, path string)
		key   [32]byte
		want  error
	}{
		"another key":   {func(*testing.T, string) {}, [32]byte{2}, ErrOtherKey},
		"newer version": {func(t *testing.T, p string) { change(t, p, "PRAGMA user_version=2") }, key, ErrNewer},
		"newer sealing": {func(t *testing.T, p string) {
			change(t, p, "UPDATE meta SET value = ? WHERE name = 'check'", []byte{2, 0, 0})
		}, key, ErrNewer},
		"no database": {func(t *testing.T, p string) {
			if err := os.WriteFile(p, bytes.Repeat([]byte("not a database "), 100), 0o600); err != nil {
				t.Fatal(err)
			}
		}, key, ErrDamaged},
		"another database": {func(t *testing.T, p string) { change(t, p, "PRAGMA user_version=0") }, key, ErrDamaged},
	} {
		t.Run(name, func(t *testing.T) {
			s := track(t, fix(at(10, 0), 10, 20))
			c.spoil(t, s.path)
			before := raw(t, s.path)
			_, openErr := Open(s.path, c.key)
			held, err := newStore(s.path, c.key)
			if err != nil {
				t.Fatal(err)
			}
			_, recordErr := held.Record(ctx, noon, []Sighting{sam(fix(at(11, 0), 10, 20))})
			for i, got := range []error{openErr, Inspect(s.path, c.key), recordErr, held.Delete(ctx, samRef), held.DeleteAll(ctx)} {
				if !errors.Is(got, c.want) {
					t.Errorf("call %d: %v, want %v", i, got, c.want)
				}
			}
			if !bytes.Equal(before, raw(t, s.path)) {
				t.Fatal("the file was changed")
			}
		})
	}
}

func TestAChangedOrMovedRowIsRefused(t *testing.T) {
	for name, sql := range map[string]string{
		"to another device": "UPDATE point SET device = 2 WHERE device = 1",
		"to another day":    "UPDATE point SET day = day + 1 WHERE device = 1",
		"changed":           "UPDATE point SET sealed = substr(sealed, 1, length(sealed) - 1) || x'00' WHERE device = 1",
		"about swapped":     "UPDATE device SET about = (SELECT about FROM device WHERE id = 2) WHERE id = 1",
	} {
		t.Run(name, func(t *testing.T) {
			s := newAt(t)
			record(t, s, at(8, 0), sam(nil), alex(nil))
			record(t, s, at(10, 0), sam(fix(at(10, 0), 10, 20)))
			change(t, s.path, sql)
			ref := samRef
			if name == "to another device" {
				ref = Ref(key, "apple-alex")
			}
			if _, err := s.Timeline(ctx, ref, at(9, 0), at(11, 0).AddDate(0, 0, 1), at(11, 0).AddDate(0, 0, 1)); !errors.Is(err, ErrDamaged) {
				t.Fatal(err)
			}
		})
	}
}

func TestTwoAliasesOfADeviceGiveOneHistory(t *testing.T) {
	s := track(t, fix(at(10, 0), 10, 20))
	tag := s.box.tag("apple-sam-again")
	change(t, s.path, "INSERT INTO alias(tag, device, sealed) VALUES (?, 1, ?)", tag, s.box.seal(tag, "alias", 1, 0))
	again := sam(fix(at(10, 15), 10, 20))
	again.AppleID = "apple-sam-again"
	record(t, s, at(10, 15), again)
	for _, ref := range []string{samRef, Ref(key, "apple-sam-again")} {
		tl, err := s.Timeline(ctx, ref, at(10, 0), at(10, 30), at(10, 30))
		if err != nil || shape(tl) != "stay 10:00-10:15" {
			t.Fatal(shape(tl), err)
		}
	}
	if d, err := s.Devices(ctx); err != nil || len(d) != 1 || d[0].Ref != Ref(key, "apple-sam-again") {
		t.Fatal(d, err)
	}
}

func TestNothingPersonalIsInTheClear(t *testing.T) {
	s := newAt(t)
	record(t, s, at(8, 0), alex(nil))
	p := fix(at(10, 0), 10, 20)
	record(t, s, at(10, 0), alex(p))
	b := raw(t, s.path)
	for _, secret := range [][]byte{[]byte("Alex"), []byte("iPhone"), []byte("apple-alex"), encodePoint(*p)[8:16]} {
		if bytes.Contains(b, secret) {
			t.Errorf("%q is in the file", secret)
		}
	}
}

// The child of the test below: it dies inside a transaction that has already
// written into the file.
func TestKilledWriterChild(t *testing.T) {
	path := os.Getenv("HISTORY_KILL")
	if path == "" {
		t.Skip("only as a child process")
	}
	w, err := sqlitewrite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Tx(ctx, func(exec sqlitewrite.Exec) error {
		_ = exec(ctx, "DELETE FROM point")
		_ = exec(ctx, "INSERT INTO meta(name, value) VALUES ('big', randomblob(2000000))")
		return syscall.Kill(os.Getpid(), syscall.SIGKILL)
	})
}

func TestAJournalLeftByAKilledWriterIsTakenBackByTheNextRead(t *testing.T) {
	s := track(t, fix(at(10, 0), 10, 20))
	child := exec.Command(os.Args[0], "-test.run=^TestKilledWriterChild$")
	child.Env = append(os.Environ(), "HISTORY_KILL="+s.path)
	if err := child.Run(); err == nil {
		t.Fatal("the child was not killed")
	}
	if _, err := os.Stat(s.path + "-journal"); err != nil {
		t.Fatal("no journal was left", err)
	}
	// Without the writer the file cannot be read, or this test shows nothing.
	db, err := sqlite.Open(s.path)
	if err == nil {
		var n int64
		err = one(ctx, db, []any{&n}, "SELECT count(*) FROM point")
	}
	if err == nil {
		t.Fatal("the journal was not one a reader must take back")
	}
	wantShape(t, timeline(t, s, at(10, 0), at(10, 30)), "seen 10:00-10:00")
	if _, err := os.Stat(s.path + "-journal"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the journal is still there", err)
	}
}

func TestARecordWaitsForAnotherProcessToLetTheFileGo(t *testing.T) {
	s := track(t)
	other := exec.Command("/usr/bin/sqlite3", s.path)
	in, err := other.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := other.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = other.Wait() })
	_, _ = io.WriteString(in, "begin exclusive;\nselect 'held';\n")
	if _, err := io.ReadFull(out, make([]byte, len("held\n"))); err != nil {
		t.Fatal(err)
	}
	release := time.AfterFunc(200*time.Millisecond, func() { _, _ = io.WriteString(in, "commit;\n") })
	defer release.Stop()
	if n := record(t, s, noon, sam(fix(at(11, 0), 10, 20))); n != 1 {
		t.Fatal(n)
	}
}

func TestAYearOfPointsIsAnswered(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a year of points")
	}
	s := newAt(t)
	start := noon.AddDate(-1, 0, 0)
	record(t, s, start, sam(nil))
	err := s.write(ctx, func(exec sqlitewrite.Exec) error {
		for p := start.Add(5 * time.Minute); p.Before(noon); p = p.Add(5 * time.Minute) {
			day := dayOf(p)
			blob := s.box.seal(encodePoint(*fix(p, 10, 20)), "point", 1, day)
			if err := exec(ctx, "INSERT INTO point(device, day, sealed) VALUES (1, ?, ?)", day, blob); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	v, err := s.LastVisit(ctx, samRef, 50, 60, 100)
	if err != nil || v.Found {
		t.Fatal(v, err)
	}
	tl := timeline(t, s, start, noon)
	if len(tl.Parts) == 0 {
		t.Fatal("no parts")
	}
	// Two answers, each over the whole year; the clock only counts on a quiet machine.
	if took := time.Since(began); os.Getenv("ICLOUD_MCP_MEASURE") == "1" && took > 2*time.Second {
		t.Fatal("took", took)
	}
}

func TestSwappedAliasesAreRefused(t *testing.T) {
	s := newAt(t)
	record(t, s, at(8, 0), sam(nil), alex(nil))
	change(t, s.path, "UPDATE alias SET device = 3 - device")
	_, devicesErr := s.Devices(ctx)
	_, timelineErr := s.Timeline(ctx, samRef, at(9, 0), at(11, 0), at(11, 0))
	_, recordErr := s.Record(ctx, at(10, 0), []Sighting{sam(fix(at(10, 0), 10, 20))})
	for i, got := range []error{devicesErr, timelineErr, recordErr} {
		if !errors.Is(got, ErrDamaged) {
			t.Errorf("call %d: %v", i, got)
		}
	}
}

func TestRecordingAndDeletingDoNotFailWhileThePastIsAskedFor(t *testing.T) {
	s := track(t, fix(at(10, 0), 10, 20))
	stop := make(chan struct{})
	var asking sync.WaitGroup
	for _, ask := range []func() error{
		func() error { _, err := s.LastVisit(ctx, samRef, 10, 20, 100); return err },
		func() error { _, err := s.Timeline(ctx, samRef, at(9, 0), at(11, 0), at(11, 0)); return err },
		func() error { _, err := s.Devices(ctx); return err },
		func() error { return Inspect(s.path, key) },
	} {
		asking.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := ask(); err != nil {
					t.Error("asking:", err)
					return
				}
			}
		})
	}
	defer asking.Wait()
	defer close(stop)
	for i := range 40 {
		p := fix(at(10, 1+i), 10, 20)
		if n := record(t, s, p.At, sam(p), alex(nil)); n != 1 {
			t.Fatal("added", n)
		}
		if i%10 == 9 {
			if err := s.Delete(ctx, Ref(key, "apple-alex")); err != nil {
				t.Fatal(err)
			}
		}
	}
}
