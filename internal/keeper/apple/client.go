// Package apple reads the devices from Apple's Find My web service with a kept
// login. Its errors are fixed sentences: nothing Apple or a decoder said, and
// nothing of the login, is ever passed on.
package apple

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy/login"
)

var (
	// ErrLapsed is Find My asking for the login to be renewed.
	ErrLapsed = errors.New("the Find My login has lapsed")
	// ErrRefused is Apple refusing to renew the login.
	ErrRefused = errors.New("the login was refused by Apple")
	// ErrBusy is trouble at Apple: never a reason to renew.
	ErrBusy = errors.New("no usable answer from Apple just now")
	// ErrDenied is Apple refusing to ask one device, which says nothing about
	// the next.
	ErrDenied = errors.New("the request to wake the device was refused")

	errAddress = errors.New("not one of Apple's addresses, not called")
	errDevice  = errors.New("no single device to ask")
)

// NetworkError is a request that got no whole answer. Sent is false only when
// it surely never left.
type NetworkError struct{ Sent bool }

func (NetworkError) Error() string { return "no answer from Apple" }

const (
	callTimeout  = 20 * time.Second
	renewTimeout = 40 * time.Second
	maxAnswer    = 4 << 20
)

// Client talks to Apple with one login. It is not safe for concurrent use.
type Client struct {
	login  login.Login // its cookies are in jar
	jar    jar
	family bool
	rt     http.RoundTripper
}

// New takes the login, cut to what is kept. A nil rt is Transport().
func New(l login.Login, family bool, rt http.RoundTripper) *Client {
	if rt == nil {
		rt = Transport()
	}
	l = l.Trim()
	c := &Client{login: l, jar: jar(l.Cookies), family: family, rt: rt}
	c.login.Cookies = nil
	return c
}

// A Client holds a login in fields that fmt would otherwise walk into.
func (*Client) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "[redacted]") }
func (*Client) LogValue() slog.Value       { return slog.StringValue("[redacted]") }

// Login is the login as it is to be kept, with the cookies as Apple last set
// them.
func (c *Client) Login() login.Login {
	l := c.login
	l.Cookies = slices.Clone([]login.Cookie(c.jar))
	return l.Trim()
}

// post sends one request, once, and returns the status and the answer.
func (c *Client) post(ctx context.Context, timeout time.Duration, u *url.URL, body []byte) (int, []byte, error) {
	if !login.Allowed(u) {
		return 0, nil, errAddress
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:      func(httptrace.GotConnInfo) { sent.Store(true) },
		WroteRequest: func(httptrace.WroteRequestInfo) { sent.Store(true) },
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return 0, nil, errAddress
	}
	req.GetBody = nil // so that nothing below can send it a second time
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	req.Header.Set("Origin", "https://www.icloud.com")
	req.Header.Set("Referer", "https://www.icloud.com/")
	req.Header.Set("User-Agent", c.login.Agent)
	if h := c.jar.header(u, time.Now()); h != "" {
		req.Header["Cookie"] = []string{h}
	}
	// RoundTrip, not a http.Client: redirects are never followed.
	resp, err := c.rt.RoundTrip(req)
	if err != nil {
		return 0, nil, NetworkError{Sent: sent.Load()}
	}
	defer func() { _ = resp.Body.Close() }()
	// Before the body: an answer that breaks off has still set them.
	c.jar.merge(resp.Header.Values("Set-Cookie"), u.Hostname(), time.Now())
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return 0, nil, NetworkError{Sent: true}
	}
	if len(b) > maxAnswer {
		return 0, nil, ErrBusy
	}
	return resp.StatusCode, b, nil
}

type clientContext struct {
	AppName      string `json:"appName"`
	AppVersion   string `json:"appVersion"`
	APIVersion   string `json:"apiVersion"`
	ListVersion  int    `json:"deviceListVersion"`
	Family       bool   `json:"fmly"`
	ShouldLocate bool   `json:"shouldLocate,omitempty"`
	Device       string `json:"selectedDevice,omitempty"`
	Timezone     string `json:"timezone"`
	InactiveTime int    `json:"inactiveTime"`
}

// find calls Find My at path; an empty device asks for what Apple already has.
func (c *Client) find(ctx context.Context, path, device string) (int, []byte, error) {
	u, err := url.Parse(c.login.FindURL)
	if err != nil {
		return 0, nil, errAddress
	}
	u.Path, u.RawPath = path, ""
	body, err := json.Marshal(map[string]clientContext{"clientContext": {
		AppName: "iCloud Find (Web)", AppVersion: "2.0", APIVersion: "3.0", ListVersion: 1,
		Family: c.family, ShouldLocate: device != "", Device: device, Timezone: "UTC",
	}})
	if err != nil {
		return 0, nil, errDevice
	}
	return c.post(ctx, callTimeout, u, body)
}

// Ask has one device report where it is; the answer comes with a later list.
// Its failure is never ErrLapsed: a list has just worked, and the next one
// notices a real lapse.
func (c *Client) Ask(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" || strings.EqualFold(strings.TrimSpace(id), "all") {
		return errDevice
	}
	status, _, err := c.find(ctx, login.RefreshPath, id)
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusOK:
		return nil
	// A timeout or a call to slow down would meet the next device too.
	case status == http.StatusRequestTimeout || status == http.StatusTooManyRequests:
		return ErrBusy
	case status >= 400 && status < 500:
		return ErrDenied
	}
	return ErrBusy
}

// Renew sends the login's token to Apple, in exactly one request.
func (c *Client) Renew(ctx context.Context) error {
	if c.login.Token.Token == "" {
		return ErrRefused
	}
	u, err := url.Parse(c.login.LoginURL)
	if err != nil || u.Path != login.LoginPath {
		return errAddress
	}
	type body login.Token // without the methods that hide it
	b, err := json.Marshal(body(c.login.Token))
	if err != nil {
		return errAddress
	}
	status, answer, err := c.post(ctx, renewTimeout, u, b)
	switch {
	case err != nil:
		return err
	case status == http.StatusOK:
		c.moveTo(answer)
		return nil
	// A 404 or a 408 says nothing about the login.
	case status == http.StatusNotFound || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests:
		return ErrBusy
	case status >= 400 && status < 500:
		return ErrRefused
	}
	return ErrBusy
}

// moveTo takes the Find My host a renewal names, if it is on the list.
func (c *Client) moveTo(answer []byte) {
	var r struct {
		Services struct {
			Find struct {
				URL string `json:"url"`
			} `json:"findme"`
		} `json:"webservices"`
	}
	if json.Unmarshal(answer, &r) != nil {
		return
	}
	to, err := url.Parse(r.Services.Find.URL)
	if err != nil || to.User != nil {
		return
	}
	u, err := url.Parse(c.login.FindURL)
	if err != nil {
		return
	}
	u.Scheme, u.Host = to.Scheme, to.Host
	if login.Allowed(u) {
		c.login.FindURL = u.String()
	}
}
