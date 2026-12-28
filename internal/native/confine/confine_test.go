package confine

import (
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const folder = "CONFINE_TEST"

const profile = `(version 1)
(allow default)
(deny file-read-data file-write* (subpath (param "OUTSIDE")))
(allow file-read-data file-write* (subpath (param "OWN")))
(deny process-exec* process-fork)
(deny network-bind network-inbound)`

func TestMain(m *testing.M) {
	if dir := os.Getenv(folder); dir != "" {
		attempts(dir)
		if err := Self(profile, map[string]string{"OUTSIDE": dir, "OWN": filepath.Join(dir, "own")}); err != nil {
			fmt.Println(err)
		}
		attempts(dir)
		fmt.Println("again:", Self(profile, map[string]string{"OUTSIDE": dir, "OWN": dir}) == nil)
		attempts(dir)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// attempts prints what this process can do.
func attempts(dir string) {
	_, read := os.ReadFile(filepath.Join(dir, "secret"))
	own := os.WriteFile(filepath.Join(dir, "own", "file"), nil, 0o600)
	write := os.WriteFile(filepath.Join(dir, "file"), nil, 0o600)
	start := exec.Command("/usr/bin/true").Run()
	l, listen := net.Listen("tcp", "127.0.0.1:0")
	if listen == nil {
		_ = l.Close()
	}
	fmt.Println("own", own == nil, "read", read == nil, "write", write == nil, "start", start == nil, "listen", listen == nil)
}

// It cannot be undone, so another process tries it.
func TestAConfinedProgramKeepsToItsProfile(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "own"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secret"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), folder+"="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	const free = "own true read true write true start true listen true\n"
	const confined = "own true read false write false start false listen false\n"
	if got := string(out); !strings.HasPrefix(got, free+confined) || !strings.HasSuffix(got, confined) {
		t.Errorf("%s", got)
	}
}

// Each of these fails before anything is given up, so this process can try them.
func TestWhatCannotBeDoneIsAnError(t *testing.T) {
	if err := Self("(version 1) (allow", nil); err == nil || errors.Is(err, ErrMissing) {
		t.Errorf("a broken profile: %v", err)
	}
	if err := Self("(version 1) (allow default)\x00(deny default)", nil); !errors.Is(err, errZero) {
		t.Errorf("a profile cut short: %v", err)
	}
	defer func(was string) { call = was }(call)
	call = "sandbox_no_such_call"
	if err := Self("(version 1) (allow default)", nil); !errors.Is(err, ErrMissing) {
		t.Errorf("a macOS without the call: %v", err)
	}
}
