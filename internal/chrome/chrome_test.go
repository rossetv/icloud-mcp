package chrome

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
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
