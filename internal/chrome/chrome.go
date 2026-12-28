// Package chrome drives a temporary Google Chrome for one sign-in at Apple: a
// fresh profile that is deleted afterwards, no port, and no name but Apple's.
package chrome

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Binary is where Chrome has to be.
const Binary = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"

const callLimit = 60 * time.Second

// The only names the temporary Chrome can look up. Everything else, Google's
// own services included, fails as "not found".
var appleDomains = []string{
	"apple.com", "icloud.com", "icloud-content.com", "cdn-apple.com",
	"apple-mapkit.com", "apple-cloudkit.com", "mzstatic.com",
}

// AppleOnly is the host resolver rules that leave Apple's names and no other.
func AppleOnly() string {
	rules := []string{"MAP * ~NOTFOUND"}
	for _, d := range appleDomains {
		rules = append(rules, "EXCLUDE "+d, "EXCLUDE *."+d)
	}
	return strings.Join(rules, " , ")
}

var errGone = errors.New("the Chrome window is gone")

// Chrome is one temporary Chrome, driven over a pair of pipes. No port is
// opened, so no other program can reach its DevTools.
type Chrome struct {
	cmd     *exec.Cmd
	dir     string
	lock    *os.File
	toCh    *os.File
	fromCh  *os.File
	eof     chan struct{} // the pipe ended
	closed  chan struct{} // the pipe ended, or the joined page was closed
	onEvent func(method string, params json.RawMessage)

	mu       sync.Mutex
	nextID   int
	pending  map[int]chan reply
	page     string // the session of the joined page
	shut     sync.Once
	once     sync.Once
	closeErr error
}

type reply struct {
	result json.RawMessage
	err    string
}

// Start opens Chrome on an empty page with the given host resolver rules.
// onEvent is called for every DevTools event, one at a time; it must not wait for
// a Call.
func Start(rules string, extra []string, onEvent func(method string, params json.RawMessage)) (*Chrome, error) {
	dir, lock, err := newDir(os.TempDir()) // the user's own temporary folder
	if err != nil {
		return nil, errors.New("cannot make a temporary folder")
	}
	drop := func() {
		_ = os.RemoveAll(dir)
		_ = lock.Close()
	}
	inR, inW, err := os.Pipe()
	if err != nil {
		drop()
		return nil, errors.New("cannot open a pipe to Chrome")
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		_ = inR.Close()
		_ = inW.Close()
		drop()
		return nil, errors.New("cannot open a pipe to Chrome")
	}
	args := append([]string{
		"--remote-debugging-pipe",
		"--user-data-dir=" + filepath.Join(dir, "profile"),
		"--no-first-run", "--no-default-browser-check",
		"--disable-sync", "--disable-extensions", "--disable-component-update",
		"--disable-background-networking", "--disable-domain-reliability",
		"--disable-breakpad", "--disable-crash-reporter",
		// Never opens the owner's keychain for a cookie key.
		"--use-mock-keychain", "--password-store=basic",
		"--disable-save-password-bubble",
		"--disable-features=MacAppCodeSignClone,OptimizationHints,MediaRouter",
		"--host-resolver-rules=" + rules,
		"--window-size=1100,850",
	}, extra...)
	args = append(args, "about:blank")
	cmd := exec.Command(Binary, args...)
	// 3: Chrome reads, 4: Chrome writes. 5 is the lock, so that a Chrome that
	// outlives this program keeps its folder until it has gone.
	cmd.ExtraFiles = []*os.File{inR, outW, lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(), "TMPDIR="+dir+"/")
	err = cmd.Start()
	_ = inR.Close()
	_ = outW.Close()
	if err != nil {
		_ = inW.Close()
		_ = outR.Close()
		drop()
		return nil, errors.New("cannot start Google Chrome")
	}
	c := &Chrome{cmd: cmd, dir: dir, lock: lock, toCh: inW, fromCh: outR, onEvent: onEvent,
		eof: make(chan struct{}), closed: make(chan struct{}), pending: map[int]chan reply{}}
	go func() { _ = cmd.Wait() }()
	go c.read()
	return c, nil
}

// Dir is the temporary folder that Close deletes.
func (c *Chrome) Dir() string { return c.dir }

// Closed ends when Chrome has gone or the page that Attach joined was closed: on
// a Mac, closing the last window leaves Chrome running.
func (c *Chrome) Closed() <-chan struct{} { return c.closed }

func (c *Chrome) setClosed() { c.shut.Do(func() { close(c.closed) }) }

func (c *Chrome) read() {
	defer func() {
		close(c.eof)
		c.setClosed()
	}()
	r := bufio.NewReaderSize(c.fromCh, 1<<16)
	for {
		raw, err := r.ReadBytes(0)
		if err != nil {
			return
		}
		var m struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil {
			continue
		}
		if m.ID == 0 {
			if m.Method == "Target.detachedFromTarget" {
				c.detached(m.Params)
			}
			if c.onEvent != nil {
				c.onEvent(m.Method, m.Params)
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			rep := reply{result: m.Result}
			if m.Error != nil {
				rep.err = fmt.Sprintf("DevTools error %d", m.Error.Code)
			}
			ch <- rep
		}
	}
}

func (c *Chrome) detached(params json.RawMessage) {
	var p struct {
		SessionID string `json:"sessionId"`
	}
	c.mu.Lock()
	page := c.page
	c.mu.Unlock()
	if json.Unmarshal(params, &p) == nil && page != "" && p.SessionID == page {
		c.setClosed()
	}
}

// Call sends one DevTools command, to the browser when session is empty, and
// reads the answer into out unless that is nil.
func (c *Chrome) Call(session, method string, params, out any) error {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan reply, 1)
	c.pending[id] = ch
	msg := map[string]any{"id": id, "method": method}
	if params != nil {
		msg["params"] = params
	}
	if session != "" {
		msg["sessionId"] = session
	}
	b, err := json.Marshal(msg)
	if err == nil {
		_, err = c.toCh.Write(append(b, 0))
	}
	c.mu.Unlock()
	if err != nil {
		return errGone
	}
	select {
	case r := <-ch:
		if r.err != "" {
			return fmt.Errorf("%s: %s", method, r.err)
		}
		if out != nil && json.Unmarshal(r.result, out) != nil {
			return fmt.Errorf("%s: unreadable answer", method)
		}
		return nil
	case <-c.eof:
		return errGone
	case <-time.After(callLimit):
		return fmt.Errorf("%s: no answer from Chrome", method)
	}
}

// Attach joins the first page only and gives its session. It deliberately does
// not join frames: Apple's sign-in form is a frame of another site, so the
// requests that carry the password sign-in are not reported here.
func (c *Chrome) Attach() (string, error) {
	for range 100 {
		var t struct {
			TargetInfos []struct{ TargetID, Type string } `json:"targetInfos"`
		}
		if err := c.Call("", "Target.getTargets", nil, &t); err != nil {
			return "", err
		}
		for _, ti := range t.TargetInfos {
			if ti.Type != "page" {
				continue
			}
			var a struct{ SessionID string }
			if err := c.Call("", "Target.attachToTarget", map[string]any{"targetId": ti.TargetID, "flatten": true}, &a); err != nil {
				return "", err
			}
			c.mu.Lock()
			c.page = a.SessionID
			c.mu.Unlock()
			return a.SessionID, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return "", errors.New("Chrome showed no page")
}

func alive(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }

func waitGone(pgid int, d time.Duration) bool {
	end := time.Now().Add(d)
	for alive(pgid) && time.Now().Before(end) {
		time.Sleep(50 * time.Millisecond)
	}
	return !alive(pgid)
}

// Close ends Chrome and deletes the profile. Safe to call more than once.
func (c *Chrome) Close() error {
	c.once.Do(func() {
		pgid := c.cmd.Process.Pid
		// Chrome keeps its lock socket in a folder of its own and leaves it
		// there when it crashes; the profile links to it.
		sock, _ := os.Readlink(filepath.Join(c.dir, "profile", "SingletonSocket"))
		go func() { _ = c.Call("", "Browser.close", nil, nil) }()
		if !waitGone(pgid, 6*time.Second) {
			_ = syscall.Kill(-pgid, syscall.SIGTERM)
			if !waitGone(pgid, 3*time.Second) {
				_ = syscall.Kill(-pgid, syscall.SIGKILL)
				waitGone(pgid, 3*time.Second)
			}
		}
		_ = c.toCh.Close()
		_ = c.fromCh.Close()
		if d := filepath.Dir(sock); !alive(pgid) && filepath.IsAbs(sock) && strings.HasPrefix(filepath.Base(d), "com.google.Chrome.") {
			_ = os.Remove(sock)
			_ = os.Remove(filepath.Join(d, "SingletonCookie"))
			_ = os.Remove(d) // only when empty
		}
		var removed error
		for range 50 {
			if removed = os.RemoveAll(c.dir); removed == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = c.lock.Close()
		switch _, err := os.Lstat(c.dir); {
		case alive(pgid):
			c.closeErr = errors.New("a Chrome process did not end; the temporary profile is in " + c.dir)
		case removed != nil || !os.IsNotExist(err):
			c.closeErr = errors.New("the temporary profile could not be deleted, delete it by hand: " + c.dir)
		}
	})
	return c.closeErr
}
