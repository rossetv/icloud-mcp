package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/chrome"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

// event gives the capture one DevTools event, written as Chrome writes them.
func event(c *capture, method, params string) {
	c.event("Network."+method, json.RawMessage(params))
}

func sent(c *capture, id, method, url, body string) {
	b, _ := json.Marshal(map[string]any{"requestId": id, "request": map[string]any{
		"url": url, "method": method, "postData": body, "hasPostData": true}})
	event(c, "requestWillBeSent", string(b))
}

func answered(c *capture, id string, status int) {
	b, _ := json.Marshal(map[string]any{"requestId": id, "response": map[string]any{"status": status}})
	event(c, "responseReceived", string(b))
}

const token = `{"dsWebAuthToken":"` + canary + `","trustToken":"trust","extended_login":true}`

func TestCaptureTakesOnlyWhatAppleAcceptedOfTheTwoCalls(t *testing.T) {
	c := newCapture()
	sent(c, "1", "POST", "https://setup.icloud.com.example.com/setup/ws/1/accountLogin", token)
	sent(c, "2", "GET", loginURL, token)
	sent(c, "3", "POST", "https://setup.icloud.com/setup/ws/1/validate", token)
	sent(c, "4", "POST", loginURL, token)
	sent(c, "5", "POST", findURL, "{}")
	for _, id := range []string{"1", "2", "3"} {
		answered(c, id, 200)
	}
	answered(c, "4", 421)
	answered(c, "5", 450)
	if c.ready() || c.token.Token != "" || c.findURL != "" {
		t.Fatal("took what was refused or is not on the list")
	}
	sent(c, "6", "POST", loginURL, token)
	answered(c, "6", 200)
	if c.ready() {
		t.Fatal("ready before Find My answered")
	}
	sent(c, "7", "POST", findURL, "{}")
	answered(c, "7", 200)
	want := login.Token{Token: canary, Trust: "trust", Extended: true}
	if !c.ready() || c.token != want || c.loginURL != loginURL || c.findURL != findURL {
		t.Fatal("not taken")
	}
}

func TestCaptureAsksChromeForABodyThatTheEventLeftOut(t *testing.T) {
	c := newCapture()
	asked := make(chan string, 1)
	c.needBody = func(id string) { asked <- id }
	sent(c, "1", "POST", loginURL, "")
	answered(c, "1", 200)
	select {
	case id := <-asked:
		c.lateBody(id, token)
	case <-time.After(10 * time.Second):
		t.Fatal("not asked")
	}
	if c.token.Token != canary || c.loginURL != loginURL {
		t.Fatal("the late body was not taken")
	}
}

// ---- with the real Chrome, without a window, on a page of this machine ----

// appleless answers Apple's addresses inside Chrome: the only name it can look
// up is this machine's.
func appleless(t *testing.T, onEvent func(string, json.RawMessage)) (*chrome.Chrome, error) {
	var c *chrome.Chrome
	var page string
	c, err := chrome.Start("MAP * ~NOTFOUND , EXCLUDE 127.0.0.1", []string{"--headless=new"}, func(m string, p json.RawMessage) {
		var e struct{ RequestID string }
		if m == "Fetch.requestPaused" && json.Unmarshal(p, &e) == nil {
			go func() {
				_ = c.Call(page, "Fetch.fulfillRequest", map[string]any{"requestId": e.RequestID, "responseCode": 200,
					"responseHeaders": []map[string]string{{"name": "Access-Control-Allow-Origin", "value": "*"}}}, nil)
			}()
			return
		}
		onEvent(m, p)
	})
	if err != nil {
		return nil, err
	}
	if page, err = c.Attach(); err != nil {
		return c, err
	}
	if err := c.Call(page, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"urlPattern": "https://*.icloud.com*"}}}, nil); err != nil {
		t.Error(err)
	}
	cookie := func(name, domain string) map[string]any {
		return map[string]any{"name": name, "value": `"v=` + canary + `"`, "domain": domain, "path": "/", "secure": true, "httpOnly": true}
	}
	return c, c.Call("", "Storage.setCookies", map[string]any{"cookies": []map[string]any{
		cookie("X-APPLE-WEBAUTH-TOKEN", ".icloud.com"), cookie("OTHERSITE", ".example.com")}}, nil)
}

func TestSignInWithChrome(t *testing.T) {
	if _, err := os.Stat(chrome.Binary); err != nil {
		t.Skip("Google Chrome is not installed")
	}
	script := `<script>fetch(` + quoted(loginURL) + `,{method:"POST",body:` + quoted(token) + `})
		.then(()=>fetch(` + quoted(findURL) + `,{method:"POST",body:"{}"}))</script>`
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/signs-in" {
			_, _ = io.WriteString(w, script)
		}
	}))
	t.Cleanup(pages.Close)

	for _, tc := range []struct {
		name, page string
		limit      time.Duration
		then       func(*chrome.Chrome, context.CancelFunc) // once the page is open
		want       error
	}{
		{"signed in", "/signs-in", time.Minute, nil, nil},
		{"no sign-in in time", "/stays", time.Second, nil, errTimeout},
		{"Ctrl-C", "/stays", time.Minute, func(_ *chrome.Chrome, stop context.CancelFunc) { stop() }, errStopped},
		{"window closed", "/stays", time.Minute, func(c *chrome.Chrome, _ context.CancelFunc) {
			var targets struct {
				TargetInfos []struct{ TargetID, Type string } `json:"targetInfos"`
			}
			_ = c.Call("", "Target.getTargets", nil, &targets)
			for _, ti := range targets.TargetInfos {
				if ti.Type == "page" {
					go func() { _ = c.Call("", "Target.closeTarget", map[string]any{"targetId": ti.TargetID}, nil) }()
				}
			}
		}, errClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			var c *chrome.Chrome
			out := &said{when: "Sign in in the Chrome window"}
			a := &app{stdout: out, startPage: pages.URL + tc.page, limit: tc.limit}
			a.open = func(on func(string, json.RawMessage)) (_ *chrome.Chrome, err error) {
				c, err = appleless(t, on)
				return c, err
			}
			if tc.then != nil {
				out.then = func() { tc.then(c, stop) }
			}
			l, err := a.signIn(ctx)
			if !errors.Is(err, tc.want) {
				t.Fatal("got", err)
			}
			if _, err := os.Lstat(c.Dir()); !os.IsNotExist(err) {
				t.Error("the profile stayed")
			}
			if tc.want != nil {
				return
			}
			b, err := l.JSON()
			if err == nil {
				_, err = login.Parse(b)
			}
			if err != nil || len(l.Cookies) != 1 || l.Cookies[0].Value != `"v=`+canary+`"` || l.Token.Token != canary ||
				l.LoginURL != loginURL || l.FindURL != findURL || !strings.Contains(l.Agent, "Chrome/") {
				t.Errorf("taken wrongly: %d cookies, %v", len(l.Cookies), err)
			}
			if strings.Contains(out.String(), canary) {
				t.Error("a value was printed:", out.String())
			}
		})
	}
}

func quoted(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// said keeps what the program says and calls then at the line that starts when.
type said struct {
	strings.Builder
	when string
	then func()
}

func (s *said) Write(p []byte) (int, error) {
	n, err := s.Builder.Write(p)
	if s.then != nil && strings.HasPrefix(string(p), s.when) {
		s.then()
	}
	return n, err
}

// The program in a process of its own, ended as Ctrl-C ends it: the signal goes
// to the whole process group.
func TestCtrlCEndsChromeAndDeletesTheProfile(t *testing.T) {
	if os.Getenv("SIGN_IN_HELPER") != "" {
		signInUntilStopped(t)
		return
	}
	if _, err := os.Stat(chrome.Binary); err != nil {
		t.Skip("Google Chrome is not installed")
	}
	t.Parallel()
	cmd := exec.Command(os.Args[0], "-test.run=^TestCtrlCEndsChromeAndDeletesTheProfile$", "-test.v")
	cmd.Env = append(os.Environ(), "SIGN_IN_HELPER=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill() }()
	var all strings.Builder
	dir := ""
	for lines := bufio.NewScanner(out); lines.Scan(); {
		line := lines.Text()
		all.WriteString(line + "\n")
		if d, ok := strings.CutPrefix(line, "PROFILE "); ok {
			dir = d
		}
		if strings.HasPrefix(line, "The window closes") {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		}
	}
	err = cmd.Wait()
	if _, statErr := os.Lstat(dir); err != nil || dir == "" || !os.IsNotExist(statErr) || !strings.Contains(all.String(), "ENDED stopped") {
		t.Errorf("%v\n%s", err, all.String())
	}
}

func signInUntilStopped(t *testing.T) {
	r := newRig(t, "")
	r.takeLogin = r.signIn
	r.app.stdout = os.Stdout
	r.startPage, r.limit = "about:blank", 2*time.Minute
	r.open = func(on func(string, json.RawMessage)) (*chrome.Chrome, error) {
		c, err := chrome.Start("MAP * ~NOTFOUND", []string{"--headless=new"}, on)
		if err == nil {
			_, _ = os.Stdout.WriteString("PROFILE " + c.Dir() + "\n")
		}
		return c, err
	}
	err := r.run(command{key: r.public})
	_, _ = os.Stdout.WriteString("ENDED " + err.Error() + "\n")
}
