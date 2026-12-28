package state

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

var noon = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

const canary = "canary-value"

func newDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "find-my")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func open(t *testing.T, dir string, key byte) *Store {
	t.Helper()
	s, err := Open(dir, [32]byte{key})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func save(t *testing.T, s *Store, change func(*State)) {
	t.Helper()
	if err := s.Update(func(st *State) error { change(st); return nil }); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, dir string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestStateSurvivesReopenAndShowsNothingOnDisk(t *testing.T) {
	dir := newDir(t)
	s := open(t, dir, 1)
	if st, err := s.Load(); err != nil || st.Login != nil {
		t.Fatalf("no state yet: %v", err)
	}
	save(t, s, func(st *State) {
		st.ID, st.Login, st.Sealed, st.Tried = "one", json.RawMessage(`{"token":"`+canary+`"}`), noon.Add(time.Nanosecond), true
		st.Renewals = []time.Time{noon}
		st.Used = map[string][]Use{"history": {{At: noon, N: 3, Of: canary}}}
	})
	if bytes.Contains(readFile(t, dir), []byte("canary")) {
		t.Fatal("the login is readable in the file")
	}
	st, err := open(t, dir, 1).Load()
	if err != nil || st.ID != "one" || !st.Tried || !st.Sealed.Equal(noon.Add(time.Nanosecond)) ||
		len(st.Renewals) != 1 || st.Used["history"][0].N != 3 || !strings.Contains(string(st.Login), canary) {
		t.Fatalf("not read back: %v", err)
	}
	info, _ := os.Stat(filepath.Join(dir, stateFile))
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %v", info.Mode())
	}
	save(t, s, func(st *State) { st.Login = nil })
	if st, _ := s.Load(); len(st.Login) != 0 {
		t.Fatalf("a removed login reads back as %q", string(st.Login))
	}
}

func TestStateThatCannotBeReadIsLeftAsItIs(t *testing.T) {
	dir := newDir(t)
	s := open(t, dir, 1)
	save(t, s, func(st *State) { st.ID = "one" })
	good := readFile(t, dir)
	changed := slices.Clone(good)
	changed[len(changed)-1] ^= 1
	for name, c := range map[string]struct {
		file []byte
		key  byte
		want error
	}{
		"another key":    {good, 2, ErrUnreadable},
		"a changed byte": {changed, 1, ErrUnreadable},
		"a cut end":      {good[:len(good)-1], 1, ErrUnreadable},
		"empty":          {nil, 1, ErrUnreadable},
		"newer":          {append([]byte{version + 1}, good[1:]...), 1, ErrNewer},
	} {
		if err := os.WriteFile(filepath.Join(dir, stateFile), c.file, 0o600); err != nil {
			t.Fatal(err)
		}
		s := open(t, dir, c.key)
		if _, err := s.Load(); !errors.Is(err, c.want) {
			t.Errorf("%s: Load gave %v", name, err)
		}
		err := s.Update(func(*State) error { t.Errorf("%s: change was called", name); return nil })
		if !errors.Is(err, c.want) {
			t.Errorf("%s: Update gave %v", name, err)
		}
		if !bytes.Equal(readFile(t, dir), c.file) {
			t.Errorf("%s: the file was changed", name)
		}
	}
	// The cases come in any order, and the last may have left a good file.
	if err := os.WriteFile(filepath.Join(dir, stateFile), changed, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset(); err != nil {
		t.Fatal(err)
	}
	if st, err := s.Load(); err != nil || st.ID != "" {
		t.Fatalf("after Reset: %v", err)
	}
}

func TestFailedChangeWritesNothing(t *testing.T) {
	dir := newDir(t)
	s := open(t, dir, 1)
	save(t, s, func(st *State) { st.ID = "one" })
	before := readFile(t, dir)
	refusal := errors.New("no")
	err := s.Update(func(st *State) error { st.ID = "two"; return refusal })
	if !errors.Is(err, refusal) || !bytes.Equal(readFile(t, dir), before) {
		t.Fatalf("got %v, or the file changed", err)
	}
}

func TestOfManyThatTestAndSetOneWins(t *testing.T) {
	dir := newDir(t)
	var wins sync.Map
	var wg sync.WaitGroup
	for i := range 8 {
		s := open(t, dir, 1)
		wg.Go(func() {
			err := s.Update(func(st *State) error {
				if st.Tried {
					return errors.New("tried")
				}
				time.Sleep(5 * time.Millisecond) // lets an unlocked rival in
				st.Tried = true
				return nil
			})
			if err == nil {
				wins.Store(i, true)
			}
		})
	}
	wg.Wait()
	n := 0
	wins.Range(func(any, any) bool { n++; return true })
	if n != 1 {
		t.Fatalf("%d winners", n)
	}
}

// Every write sets ID and Misses together and carries a login large enough that
// a write can be caught in the middle.
func writeState(s *Store, n int) error {
	return s.Update(func(st *State) error {
		st.ID, st.Misses = strconv.Itoa(n), n
		st.Login = json.RawMessage(`"` + strings.Repeat("x", 2<<20) + `"`)
		return nil
	})
}

// TestWriterChild is the process the next test kills.
func TestWriterChild(t *testing.T) {
	dir := os.Getenv("STATE_TEST_DIR")
	if dir == "" {
		t.Skip("run by TestKilledWriterLeavesOneStateOrTheOther")
	}
	s := open(t, dir, 1)
	for n := 1; ; n++ {
		if err := writeState(s, n); err != nil {
			t.Fatal(err)
		}
		fmt.Println("written")
	}
}

func TestKilledWriterLeavesOneStateOrTheOther(t *testing.T) {
	dir := newDir(t)
	s := open(t, dir, 1)
	for i := range 6 {
		child := exec.Command(os.Args[0], "-test.run=^TestWriterChild$")
		child.Env = append(os.Environ(), "STATE_TEST_DIR="+dir)
		out, err := child.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		if _, err := bufio.NewReader(out).ReadString('\n'); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i*3) * time.Millisecond) // a different place in a write each time
		_ = child.Process.Kill()
		_ = child.Wait()
		st, err := s.Load()
		if err != nil || st.ID != strconv.Itoa(st.Misses) || st.Misses == 0 || len(st.Login) != 2<<20+2 {
			t.Fatalf("round %d: %v, ID %q with %d misses", i, err, st.ID, st.Misses)
		}
	}
	// The killed lock is free, and what a killed writer left goes with the next write.
	if err := os.WriteFile(filepath.Join(dir, ".tmp-left"), []byte("sealed login"), 0o600); err != nil {
		t.Fatal(err)
	}
	save(t, s, func(*State) {})
	if left, _ := filepath.Glob(filepath.Join(dir, ".tmp-*")); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestKeysAreMadeOnceByStartsAtTheSameTime(t *testing.T) {
	for range 5 {
		dir := newDir(t)
		var wg sync.WaitGroup
		got := make([]Keys, 8)
		for i := range got {
			wg.Go(func() {
				var err error
				if got[i], err = OpenKeys(dir); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if t.Failed() {
			return
		}
		later, err := OpenKeys(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range got {
			if k.State != later.State || k.History != later.History || !k.Handover.Equal(later.Handover) {
				t.Fatal("two starts have different keys")
			}
		}
		if later.State == later.History || later.State == [32]byte{} {
			t.Fatal("state and history share a key")
		}
		info, _ := os.Stat(filepath.Join(dir, keyFile))
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("key file mode %v", info.Mode())
		}
	}
}

func TestDamagedKeyFileIsNeverReplaced(t *testing.T) {
	for _, damaged := range [][]byte{{}, []byte("short"), make([]byte, secretLen+handoverLen+1)} {
		dir := newDir(t)
		path := filepath.Join(dir, keyFile)
		if err := os.WriteFile(path, damaged, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := OpenKeys(dir); err == nil {
			t.Fatalf("%d bytes taken as keys", len(damaged))
		}
		if got, _ := os.ReadFile(path); !bytes.Equal(got, damaged) {
			t.Fatal("key file replaced")
		}
	}
	// A link that leads nowhere is there too.
	dir := newDir(t)
	if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, keyFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenKeys(dir); err == nil {
		t.Fatal("a dangling link was replaced by new keys")
	}
}

func TestFolderThatOthersCouldUseIsRefused(t *testing.T) {
	refused := func(name, dir string) {
		t.Helper()
		if _, err := Open(dir, [32]byte{}); err == nil {
			t.Errorf("%s: Open accepted it", name)
		}
		if _, err := OpenKeys(dir); err == nil {
			t.Errorf("%s: OpenKeys accepted it", name)
		}
		if _, err := Lock(dir); err == nil {
			t.Errorf("%s: Lock accepted it", name)
		}
	}
	wide := newDir(t)
	if err := os.Chmod(wide, 0o750); err != nil {
		t.Fatal(err)
	}
	refused("readable by the group", wide)
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(newDir(t), link); err != nil {
		t.Fatal(err)
	}
	refused("a link", link)
	dir := newDir(t)
	old := getuid
	getuid = func() int { return os.Getuid() + 1 }
	defer func() { getuid = old }()
	refused("another user's", dir)
}

func TestOneKeeperAtATime(t *testing.T) {
	dir := newDir(t)
	release, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(dir); !errors.Is(err, ErrTaken) {
		t.Fatalf("second keeper got %v", err)
	}
	// The keeper's own lock must not stand in the way of its writes.
	save(t, open(t, dir, 1), func(*State) {})
	release()
	again, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestStateAndKeysPrintAsRedacted(t *testing.T) {
	keys, err := OpenKeys(newDir(t))
	if err != nil {
		t.Fatal(err)
	}
	keys.State = [32]byte{211, 212, 213}
	st := State{ID: canary, Login: json.RawMessage(`"` + canary + `"`)}
	type holder struct {
		S State
		K *Keys
	}
	var logged bytes.Buffer
	for _, log := range []*slog.Logger{
		slog.New(slog.NewJSONHandler(&logged, nil)),
		slog.New(slog.NewTextHandler(&logged, nil)),
	} {
		log.Info("x", "state", st, "pointer", &st, "keys", keys, "held", holder{st, &keys})
	}
	out := logged.String()
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x"} {
		out += fmt.Sprintf(format, st) + fmt.Sprintf(format, &st) + fmt.Sprintf(format, keys) + fmt.Sprintf(format, holder{st, nil})
	}
	for _, secret := range []string{"canary", "211", "d3d4d5", "0xd3", fmt.Sprintf("%x", canary)} {
		if strings.Contains(out, secret) {
			t.Fatalf("%q shown in output", secret)
		}
	}
}

func TestResetRemovesOnlyAStateThatCannotBeRead(t *testing.T) {
	dir := newDir(t)
	s := open(t, dir, 1)
	path := filepath.Join(dir, stateFile)
	save(t, s, func(st *State) { st.ID = "one" })
	good := readFile(t, dir)
	if err := s.Reset(); err == nil || !bytes.Equal(readFile(t, dir), good) {
		t.Errorf("good: removed, or no error: %v", err)
	}
	if err := os.WriteFile(path, append([]byte{version + 1}, good[1:]...), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Reset(); err != nil {
		t.Errorf("newer: %v", err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("newer: not removed")
	}
	// A folder in the file's place cannot be read, but could be removed.
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	err := s.Reset()
	if info, gone := os.Stat(path); err == nil || gone != nil || !info.IsDir() {
		t.Errorf("an I/O error: removed, or no error: %v", err)
	}
}
