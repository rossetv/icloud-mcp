// Package upload posts a file to a one-time upload link of another app, and only
// to an app the owner listed.
package upload

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

const (
	maxAnswer  = 8 << 10
	maxHeaders = 64 << 10
)

var (
	// ErrLink means the link is not a listed address followed by a token.
	ErrLink = errors.New("not an upload link of a listed app")
	// ErrNotSent means the app was not reached, so nothing left this Mac.
	ErrNotSent = errors.New("the app was not reached")
)

// Refused is an app's answer that it did not take the file.
type Refused struct {
	Status int
	Reason string // the app's own words, empty when it gave none
	Wait   int    // seconds until the link can be tried again, 0 when it did not say
}

func (*Refused) Error() string { return "the app did not take the file" }

// Unknown means the file went out and it is not known whether the app took it.
type Unknown struct {
	Wait  int // seconds the app asked to wait, 0 when it did not say
	cause error
}

func (*Unknown) Error() string { return "the app may have taken the file" }

func (u *Unknown) Unwrap() error { return u.cause }

// Client posts files to links that start with one of its prefixes.
type Client struct {
	prefixes []string
	http     *http.Client
}

// New returns a client for the apps at prefixes, which the configuration has
// checked. With none it accepts no link.
func New(prefixes []string) *Client { return NewWith(prefixes, nil) }

// NewWith is New with other root certificates than the Mac's own, for tests.
func NewWith(prefixes []string, roots *x509.CertPool) *Client {
	return &Client{prefixes: prefixes, http: &http.Client{
		// No proxy, no redirect and no cookies, so the file goes nowhere else.
		Transport: &http.Transport{
			Proxy:                  nil,
			DisableKeepAlives:      true,
			DisableCompression:     true,
			ForceAttemptHTTP2:      true,
			ExpectContinueTimeout:  time.Second,
			MaxResponseHeaderBytes: maxHeaders,
			TLSClientConfig:        &tls.Config{RootCAs: roots},
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Prefixes returns the addresses a link may start with.
func (c *Client) Prefixes() []string { return c.prefixes }

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,128}$`)

// token returns what follows a listed prefix in link. It compares the link as it
// was given: a parsed one could name another place than its text shows.
func (c *Client) token(link string) (string, bool) {
	for _, p := range c.prefixes {
		if t, ok := strings.CutPrefix(link, p); ok && tokenRe.MatchString(t) {
			return t, true
		}
	}
	return "", false
}

// Post sends file to link and returns the app's JSON answer once it has taken
// it. Any error is ErrLink, ErrNotSent, a *Refused or an *Unknown, and none
// of them holds the link: it is a secret, and the errors of net/http show it.
func (c *Client) Post(ctx context.Context, link string, file []byte) (string, error) {
	token, ok := c.token(link)
	if !ok {
		return "", ErrLink
	}
	body := &content{file: bytes.NewReader(file)}
	if len(file) == 0 {
		// The headers are all there is to send.
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { body.sent.Store(true) }})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, link, nil)
	if err != nil {
		return "", ErrNotSent
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if len(file) > 0 {
		req.Body, req.ContentLength = io.NopCloser(body), int64(len(file))
		// The app can refuse the link before the file goes out; a refusal in the
		// middle of the file could be lost with the connection.
		req.Header.Set("Expect", "100-continue")
	}
	res, err := c.http.Do(req)
	if err != nil {
		cause := causeOf(err, token)
		if body.sent.Load() {
			return "", &Unknown{cause: cause}
		}
		return "", errors.Join(ErrNotSent, cause)
	}
	defer func() { _ = res.Body.Close() }()

	data, err := readlimit.ReadUpTo(res.Body, maxAnswer, res.ContentLength)
	var fields map[string]json.RawMessage
	if err != nil || len(data) > maxAnswer || json.Unmarshal(data, &fields) != nil {
		fields = nil
	}
	if res.StatusCode == http.StatusOK && fields != nil {
		var answer bytes.Buffer
		_ = json.Compact(&answer, data) // it has just been parsed
		return hide(answer.String(), token), nil
	}
	var reason string
	_ = json.Unmarshal(fields["error"], &reason) // no reason is one of the answers
	wait, err := strconv.Atoi(res.Header.Get("Retry-After"))
	if err != nil || wait < 0 {
		wait = 0
	}
	// A bare 5xx may come from a proxy that gave up on an app still at work.
	if res.StatusCode/100 == 2 || res.StatusCode >= 500 && reason == "" {
		return "", &Unknown{Wait: wait}
	}
	return "", &Refused{Status: res.StatusCode, Reason: hide(reason, token), Wait: wait}
}

// causeOf is what went wrong below an error of net/http, whose own text holds the
// link. It is nil when that holds the token too, as an unreadable redirect can.
func causeOf(err error, token string) error {
	var ue *url.Error
	if !errors.As(err, &ue) || strings.Contains(ue.Err.Error(), token) {
		return nil
	}
	return ue.Err
}

// content is a file on its way out. It notes when the first of it is asked for,
// since from then on the app may have it.
type content struct {
	file *bytes.Reader // not embedded: its WriteTo would go past Read
	sent atomic.Bool
}

func (c *content) Read(p []byte) (int, error) {
	c.sent.Store(true)
	return c.file.Read(p)
}

func hide(s, token string) string { return strings.ReplaceAll(s, token, "[token]") }
