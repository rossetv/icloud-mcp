package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"time"

	"github.com/rossetv/icloud-mcp/internal/chrome"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

// capture is what is read from the page's own traffic: the page's accountLogin,
// which holds the token that renews the login, and its initClient, which shows
// that Find My answers this login.
type capture struct {
	mu       sync.Mutex
	reqs     map[string]*request
	token    login.Token
	loginURL string
	findURL  string
	needBody func(requestID string)
}

type request struct {
	url  *url.URL
	body string
	ok   bool // Apple answered 200
}

func newCapture() *capture { return &capture{reqs: map[string]*request{}} }

// event looks at the address of each request first and keeps nothing but
// accountLogin and initClient.
func (c *capture) event(method string, params json.RawMessage) {
	switch method {
	case "Network.requestWillBeSent":
		var p struct {
			RequestID string `json:"requestId"`
			Request   struct {
				URL         string `json:"url"`
				Method      string `json:"method"`
				PostData    string `json:"postData"`
				HasPostData bool   `json:"hasPostData"`
			} `json:"request"`
		}
		if json.Unmarshal(params, &p) != nil || p.Request.Method != "POST" {
			return
		}
		u, err := url.Parse(p.Request.URL)
		if err != nil || !login.Allowed(u) || (u.Path != login.LoginPath && u.Path != login.InitPath) {
			return
		}
		r := &request{url: u}
		if u.Path == login.LoginPath {
			r.body = p.Request.PostData
		}
		c.mu.Lock()
		c.reqs[p.RequestID] = r
		c.mu.Unlock()
		// The handler must not wait for Chrome, which it reads for.
		if u.Path == login.LoginPath && r.body == "" && p.Request.HasPostData && c.needBody != nil {
			go c.needBody(p.RequestID)
		}
	case "Network.responseReceived":
		var p struct {
			RequestID string `json:"requestId"`
			Response  struct {
				Status int `json:"status"`
			} `json:"response"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		r := c.reqs[p.RequestID]
		if r == nil || p.Response.Status != 200 {
			return
		}
		r.ok = true
		if r.url.Path == login.InitPath {
			c.findURL = r.url.String()
		} else {
			c.take(r)
		}
	}
}

// take keeps the token of an accountLogin that Apple accepted. Its caller holds mu.
func (c *capture) take(r *request) {
	var t login.Token
	if json.Unmarshal([]byte(r.body), &t) == nil && t.Token != "" {
		c.token, c.loginURL = t, r.url.String()
	}
}

// lateBody is for a request whose body Chrome did not put in the event.
func (c *capture) lateBody(id, body string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.reqs[id]
	if r == nil {
		return
	}
	r.body = body
	if r.ok {
		c.take(r)
	}
}

// ready says whether both calls were seen to succeed.
func (c *capture) ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.findURL != "" && c.loginURL != ""
}

var (
	errNoChrome = errors.New("sign-in needs Google Chrome: install it in /Applications")
	errStopped  = errors.New("stopped")
	errClosed   = errors.New("the Chrome window was closed before the sign-in was complete")
	errTimeout  = errors.New("no complete sign-in in time: run the command again")
	errChrome   = errors.New("the Chrome window did not open as it should: run the command again")
)

// signIn opens the window, waits for the person to sign in and takes the login.
// It always closes Chrome and deletes the profile.
func (a *app) signIn(ctx context.Context) (l login.Login, err error) {
	got := newCapture()
	c, err := a.open(got.event)
	if err != nil {
		return l, err
	}
	defer func() {
		if cerr := c.Close(); cerr != nil {
			err = cerr
		} else {
			a.say("Chrome is closed and the temporary profile is deleted.")
		}
	}()
	page, err := watch(c, got)
	if err == nil {
		err = c.Call(page, "Page.navigate", map[string]any{"url": a.startPage}, nil)
	}
	if err != nil {
		if ctx.Err() != nil {
			return l, errStopped
		}
		return l, errChrome
	}
	a.say("Sign in in the Chrome window, on Apple's page, with your password and your security key or code.")
	a.say("Tick \"Keep me signed in\" if the page shows it, since the login may then last longer. Choose Trust if asked.")
	a.say("The window closes by itself once Find Devices has opened. Closing it or Ctrl-C stops. Limit: %.0f minutes.", a.limit.Minutes())
	return waitForLogin(ctx, c, got, a.limit)
}

// watch joins the page and asks Chrome to report its requests.
func watch(c *chrome.Chrome, got *capture) (string, error) {
	page, err := c.Attach()
	if err != nil {
		return "", err
	}
	got.needBody = func(id string) {
		var r struct{ PostData string }
		if c.Call(page, "Network.getRequestPostData", map[string]any{"requestId": id}, &r) == nil {
			got.lateBody(id, r.PostData)
		}
	}
	return page, c.Call(page, "Network.enable", map[string]any{"maxPostDataSize": 65536}, nil)
}

func waitForLogin(ctx context.Context, c *chrome.Chrome, got *capture, limit time.Duration) (login.Login, error) {
	end := time.After(limit)
	for !got.ready() {
		select {
		case <-ctx.Done():
			return login.Login{}, errStopped
		case <-c.Closed():
			return login.Login{}, errClosed
		case <-end:
			return login.Login{}, errTimeout
		case <-time.After(200 * time.Millisecond):
		}
	}
	select {
	case <-ctx.Done():
		return login.Login{}, errStopped
	case <-time.After(time.Second): // let the last cookies land
	}
	var ck struct {
		Cookies []login.Cookie `json:"cookies"`
	}
	var v struct {
		UserAgent string `json:"userAgent"`
	}
	if c.Call("", "Storage.getCookies", nil, &ck) != nil || c.Call("", "Browser.getVersion", nil, &v) != nil {
		return login.Login{}, errClosed
	}
	got.mu.Lock()
	defer got.mu.Unlock()
	l := login.Login{Token: got.token, LoginURL: got.loginURL, FindURL: got.findURL, Agent: v.UserAgent}
	for _, k := range ck.Cookies {
		if k.Valid() {
			l.Cookies = append(l.Cookies, k)
		}
	}
	return l, nil
}
