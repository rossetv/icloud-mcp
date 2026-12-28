package chrome

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// These run the real Chrome without a window, on an empty page: nothing is
// looked up, so nothing leaves the machine.
func start(t *testing.T, onEvent func(string, json.RawMessage)) (*Chrome, string) {
	t.Helper()
	if _, err := os.Stat(Binary); err != nil {
		t.Skip("Google Chrome is not installed")
	}
	c, err := Start(AppleOnly(), []string{"--headless=new"}, onEvent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	page, err := c.Attach()
	if err != nil {
		t.Fatal(err)
	}
	return c, page
}

func closed(t *testing.T, c *Chrome) {
	t.Helper()
	select {
	case <-c.Closed():
	case <-time.After(30 * time.Second):
		t.Fatal("not noticed as closed")
	}
}

func nothingLeft(t *testing.T, c *Chrome) {
	t.Helper()
	if err := c.Close(); err != nil {
		t.Error(err)
	}
	if _, err := os.Lstat(c.Dir()); !os.IsNotExist(err) {
		t.Error("the profile stayed")
	}
	if alive(c.cmd.Process.Pid) {
		t.Error("a process stayed")
	}
}

func TestChromeLooksUpOnlyApplesNamesListensOnNoPortAndLeavesNothing(t *testing.T) {
	t.Parallel()
	failed := make(chan string, 50)
	c, page := start(t, func(method string, params json.RawMessage) {
		var e struct{ ErrorText string }
		if method == "Network.loadingFailed" && json.Unmarshal(params, &e) == nil {
			failed <- e.ErrorText
		}
	})
	for _, call := range []struct {
		method string
		params map[string]any
	}{
		{"Network.enable", nil},
		{"Runtime.evaluate", map[string]any{"expression": `fetch("https://example.com/").catch(()=>{}); 0`}},
	} {
		if err := c.Call(page, call.method, call.params, nil); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case e := <-failed:
		if e != "net::ERR_NAME_NOT_RESOLVED" {
			t.Error("another host:", e)
		}
	case <-time.After(30 * time.Second):
		t.Error("another host was not refused")
	}
	ports, _ := exec.Command("/usr/sbin/lsof", "-nP", "-a", "-g", strconv.Itoa(c.cmd.Process.Pid), "-iTCP", "-sTCP:LISTEN").Output()
	if len(bytes.TrimSpace(ports)) > 0 {
		t.Errorf("Chrome listens on a port:\n%s", ports)
	}
	// On a Mac, Chrome goes on running after its last window.
	var targets struct {
		TargetInfos []struct{ TargetID, Type string } `json:"targetInfos"`
	}
	if err := c.Call("", "Target.getTargets", nil, &targets); err != nil {
		t.Fatal(err)
	}
	for _, ti := range targets.TargetInfos {
		if ti.Type == "page" {
			go func() { _ = c.Call("", "Target.closeTarget", map[string]any{"targetId": ti.TargetID}, nil) }()
		}
	}
	closed(t, c)
	nothingLeft(t, c)
}

func TestAChromeThatCrashedIsNoticedAndCleanedUp(t *testing.T) {
	t.Parallel()
	c, _ := start(t, nil)
	if err := syscall.Kill(c.cmd.Process.Pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	closed(t, c)
	nothingLeft(t, c)
}

func TestOnlyTheProfilesThatNobodyUsesAreRemoved(t *testing.T) {
	t.Parallel()
	parent, elsewhere := t.TempDir(), t.TempDir()
	fill := func(dir string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, "profile"), 0o700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	left := fill(filepath.Join(parent, dirPrefix+"left"))
	other := fill(filepath.Join(parent, "other"))
	empty := filepath.Join(parent, dirPrefix+"empty")
	if err := os.Mkdir(empty, 0o700); err != nil {
		t.Fatal(err)
	}
	target := fill(filepath.Join(elsewhere, "target"))
	link := filepath.Join(parent, dirPrefix+"link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	used, lock, err := newDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Close() }()
	fill(used)
	// A second sign-in leaves the first one's alone.
	_, second, err := newDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	_ = second.Close()

	if _, err := os.Lstat(left); !os.IsNotExist(err) {
		t.Error("a profile that nobody uses stayed")
	}
	for _, kept := range []string{
		filepath.Join(used, "profile"), filepath.Join(other, "profile"), empty, link, filepath.Join(target, "profile"),
	} {
		if _, err := os.Lstat(kept); err != nil {
			t.Error("removed:", err)
		}
	}
}

func TestAnotherUsersFolderIsNotTakenForALeftover(t *testing.T) {
	t.Parallel()
	// The system's own folder, which is root's.
	if lock, err := lockDir("/usr/share", syscall.LOCK_SH|syscall.LOCK_NB); err == nil {
		_ = lock.Close()
		t.Error("a folder of another user's was locked")
	}
}

// The program is killed outright: its Chrome keeps the folder while it is up,
// ends by itself, and the next sign-in removes what stayed.
func TestAProgramKilledOutrightLeavesNoChromeAndAFolderForTheNextOneToRemove(t *testing.T) {
	if os.Getenv("CHROME_HELPER") != "" {
		c, _ := start(t, nil)
		_, _ = fmt.Printf("CHROME %d %s\n", c.cmd.Process.Pid, c.Dir())
		time.Sleep(time.Minute)
		return
	}
	if _, err := os.Stat(Binary); err != nil {
		t.Skip("Google Chrome is not installed")
	}
	t.Parallel()
	// A temporary folder of its own, where no other test's sign-in clears up. Not
	// t.TempDir, whose path is too long for Chrome's sockets.
	tmp, err := os.MkdirTemp("", "chrome-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmp) })
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), "CHROME_HELPER=1", "TMPDIR="+tmp)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	var pgid int
	var dir string
	if _, err := fmt.Fscanf(out, "CHROME %d %s\n", &pgid, &dir); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		_ = os.RemoveAll(dir)
	}()
	// Held still, so that it is surely up when the program has gone.
	if err := syscall.Kill(-pgid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if lock, err := lockDir(dir, syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		_ = lock.Close()
		t.Error("the folder counts as unused while its Chrome is up")
	}
	_ = syscall.Kill(-pgid, syscall.SIGCONT)
	if !waitGone(pgid, 30*time.Second) {
		t.Fatal("Chrome stayed up without its program")
	}
	// A process leaves its group a moment before its files are closed, and holds
	// the lock until they are.
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		lock, err := lockDir(dir, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			_ = lock.Close()
			break
		}
		if time.Now().After(end) {
			t.Fatal("the folder stayed in use after its Chrome had gone:", err)
		}
	}
	removeLeftovers(tmp)
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Error("the profile stayed")
	}
}
