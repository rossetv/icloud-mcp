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
	// ErrNotSent means the app was not reached or not ready, so none of the file left this Mac.
	ErrNotSent = errors.New("the app was not reached or not ready")
)

var errGoneOut = errors.New("the file is not sent twice")

// Taken is an app's answer that it has the file.
type Taken struct {
	Status int
	Answer string // the app's own JSON object
}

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

// tokenHeader carries the token of a link that ends in # and the token.
const tokenHeader = "X-Upload-Token"

// Client posts files to links that start with one of its prefixes.
type Client struct {
	prefixes  []string
	local     map[string]string // a prefix and the address on this Mac that stands in for it
	transport *http.Transport   // used without an http.Client, which would add redirects
}

// New returns a client for the apps at prefixes, which the configuration has
// checked. With none it accepts no link. A file for a prefix in local goes to the
// address given there, and never to the link's own.
func New(prefixes []string, local map[string]string) *Client { return NewWith(prefixes, local, nil) }

// NewWith is New with other root certificates than the Mac's own, for tests.
func NewWith(prefixes []string, local map[string]string, roots *x509.CertPool) *Client {
	return &Client{prefixes: prefixes, local: local, transport: &http.Transport{
		Proxy:                  nil, // the file goes nowhere else
		DisableKeepAlives:      true,
		DisableCompression:     true,
		ForceAttemptHTTP2:      true,
		ExpectContinueTimeout:  time.Second,
		MaxResponseHeaderBytes: maxHeaders,
		TLSClientConfig:        &tls.Config{RootCAs: roots},
	}}
}

// Prefixes returns the addresses a link may start with.
func (c *Client) Prefixes() []string { return c.prefixes }

var tokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{20,128}$`)

// split finds the listed prefix that link starts with and the token after it. It
// compares the link as it was given: a parsed one could name another place than
// its text shows.
func (c *Client) split(link string) (prefix, token string, ok bool) {
	for _, p := range c.prefixes {
		if t, ok := strings.CutPrefix(link, p); ok && tokenRe.MatchString(t) {
			return p, t, true
		}
	}
	return "", "", false
}

// Post sends file to link and returns the app's answer once it has taken it. Any
// error is ErrLink, ErrNotSent, a *Refused or an *Unknown, and none of them holds
// the link, which is a secret.
func (c *Client) Post(ctx context.Context, link string, file []byte) (Taken, error) {
	prefix, token, ok := c.split(link)
	if !ok {
		return Taken{}, ErrLink
	}
	// An app on this Mac is asked as its public address would be.
	public, _, _ := strings.Cut(strings.TrimPrefix(prefix, "https://"), "/")
	address, inHeader := strings.CutSuffix(prefix, "#")
	if stand, ok := c.local[prefix]; ok {
		address, inHeader = stand, true
	} else if !inHeader {
		address += token
	}
	var sent atomic.Bool
	if len(file) == 0 {
		// The headers are all there is to send.
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, nil)
	if err != nil {
		return Taken{}, ErrNotSent
	}
	req.Host = public
	req.Header.Set("Content-Type", "application/octet-stream")
	if inHeader {
		req.Header.Set(tokenHeader, token)
	}
	if len(file) > 0 {
		// The transport asks for the body again to retry on another connection. Once
		// any of it went out the app may have it, so there is no second one.
		req.GetBody = func() (io.ReadCloser, error) {
			if sent.Load() {
				return nil, errGoneOut
			}
			return io.NopCloser(&content{file: bytes.NewReader(file), sent: &sent}), nil
		}
		req.Body, _ = req.GetBody()
		req.ContentLength = int64(len(file))
		// The app can refuse the link before the file goes out; a refusal in the
		// middle of the file could be lost with the connection.
		req.Header.Set("Expect", "100-continue")
	}
	res, err := c.transport.RoundTrip(req)
	if err != nil {
		if strings.Contains(err.Error(), token) {
			err = nil // such as an answer that is not HTTP and repeats the link
		}
		if sent.Load() {
			return Taken{}, &Unknown{cause: err}
		}
		return Taken{}, errors.Join(ErrNotSent, err)
	}
	defer func() { _ = res.Body.Close() }()

	data, err := readlimit.ReadUpTo(res.Body, maxAnswer, res.ContentLength)
	var fields map[string]json.RawMessage
	if err != nil || len(data) > maxAnswer || json.Unmarshal(data, &fields) != nil {
		fields = nil
	}
	if (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated) && fields != nil && sent.Load() {
		var answer bytes.Buffer
		_ = json.Compact(&answer, data) // it has just been parsed
		return Taken{Status: res.StatusCode, Answer: hide(answer.String(), token)}, nil
	}
	var reason string
	_ = json.Unmarshal(fields["error"], &reason) // no reason is one of the answers
	wait, err := strconv.Atoi(res.Header.Get("Retry-After"))
	if err != nil || wait < 0 {
		wait = 0
	}
	// A bare 5xx may come from a proxy that gave up on an app still at work.
	if res.StatusCode/100 == 2 || res.StatusCode >= 500 && reason == "" {
		if !sent.Load() {
			return Taken{}, ErrNotSent
		}
		return Taken{}, &Unknown{Wait: wait}
	}
	return Taken{}, &Refused{Status: res.StatusCode, Reason: hide(reason, token), Wait: wait}
}

// content is a file on its way out. It notes when the first of it is asked for,
// since from then on the app may have it.
type content struct {
	file *bytes.Reader // not embedded: its WriteTo would go past Read
	sent *atomic.Bool
}

func (c *content) Read(p []byte) (int, error) {
	c.sent.Store(true)
	return c.file.Read(p)
}

func hide(s, token string) string { return strings.ReplaceAll(s, token, "[token]") }
