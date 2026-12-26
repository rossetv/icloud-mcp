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
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/readlimit"
)

const (
	maxAnswer  = 8 << 10
	maxHeaders = 64 << 10
	maxName    = 255 // bytes, before percent-encoding
	maxEnding  = 32  // a longer one is no file ending worth keeping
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

// Refused is an app's answer that it did not take the file. With a 5xx none of the
// file had gone out.
type Refused struct {
	Status int
	Reason string // the app's own words, empty when it gave none
	Wait   int    // seconds until the link can be tried again, 0 when it did not say
}

func (*Refused) Error() string { return "the app did not take the file" }

// Unknown means the file went out and it is not known whether the app took it.
type Unknown struct {
	Reason string // the words that came back, empty when there were none
	Wait   int    // seconds the app asked to wait, 0 when it did not say
	Whole  bool   // all of the file was read for sending, not only a part
	cause  error
}

func (*Unknown) Error() string { return "the app may have taken the file" }

func (u *Unknown) Unwrap() error { return u.cause }

// About is what goes along with a file. A field left empty is not sent.
type About struct {
	Name  string    // the file's name
	Since time.Time // when the file came into this app
	Place string    // where it was here: mail, drive or messages
}

// Client posts files to links that start with one of its prefixes, each an address
// and a #. The token after it goes in a header and never in an address.
type Client struct {
	prefixes  []string
	local     map[string]string // a prefix and the address on this Mac that stands in for it
	secret    config.Secret     // proves to an app on this Mac that the file comes from this one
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

// WithDropSecret makes c send secret with every file that goes to an address in
// local, and with no other. It returns c.
func (c *Client) WithDropSecret(secret config.Secret) *Client {
	c.secret = secret
	return c
}

// Prefix returns the listed address that link starts with, when link is one PostFile
// would take.
func (c *Client) Prefix(link string) (string, bool) {
	prefix, _, ok := c.split(link)
	return prefix, ok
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

// PostFile sends file to link and returns the app's answer once it has taken it. Any
// error is ErrLink, ErrNotSent, a *Refused or an *Unknown, and none of them holds
// the link, which is a secret, or the drop secret.
func (c *Client) PostFile(ctx context.Context, link string, file []byte, about About) (Taken, error) {
	prefix, token, ok := c.split(link)
	if !ok {
		return Taken{}, ErrLink
	}
	// An app on this Mac is asked as its public address would be.
	public, _, _ := strings.Cut(strings.TrimPrefix(prefix, "https://"), "/")
	address, local := c.local[prefix]
	if !local {
		address = strings.TrimSuffix(prefix, "#")
	}
	var sent, whole atomic.Bool
	if len(file) == 0 {
		whole.Store(true)
		// The headers are all there is to send.
		ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{WroteHeaders: func() { sent.Store(true) }})
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, nil)
	if err != nil {
		return Taken{}, ErrNotSent
	}
	req.Host = public
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("X-Upload-Token", token)
	if about.Name != "" {
		req.Header.Set("X-Drop-Name", url.PathEscape(cutName(about.Name)))
	}
	if !about.Since.IsZero() {
		req.Header.Set("X-Drop-Since", about.Since.UTC().Format(time.RFC3339))
	}
	if about.Place != "" {
		req.Header.Set("X-Drop-Place", about.Place)
	}
	// Only an address on this Mac is told the secret.
	if local && c.secret.IsSet() {
		req.Header.Set("X-Drop-Secret", c.secret.Reveal())
	}
	if len(file) > 0 {
		// The transport asks for the body again to retry on another connection. Once
		// any of it went out the app may have it, so there is no second one.
		req.GetBody = func() (io.ReadCloser, error) {
			if sent.Load() {
				return nil, errGoneOut
			}
			return io.NopCloser(&content{file: bytes.NewReader(file), sent: &sent, whole: &whole}), nil
		}
		req.Body, _ = req.GetBody()
		req.ContentLength = int64(len(file))
		// The app can refuse the link before the file goes out; a refusal in the
		// middle of the file could be lost with the connection.
		req.Header.Set("Expect", "100-continue")
	}
	res, err := c.transport.RoundTrip(req)
	if err != nil {
		if c.hide(err.Error(), token) != err.Error() {
			err = nil // such as an answer that is not HTTP and repeats the link
		}
		if sent.Load() {
			return Taken{}, &Unknown{Whole: whole.Load(), cause: err}
		}
		return Taken{}, errors.Join(ErrNotSent, err)
	}
	defer func() { _ = res.Body.Close() }()

	data, err := readlimit.ReadUpTo(res.Body, maxAnswer, res.ContentLength)
	var fields map[string]json.RawMessage
	if err != nil || len(data) > maxAnswer || json.Unmarshal(data, &fields) != nil {
		fields = nil
	}
	_, failed := fields["error"]
	if (res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated) && len(fields) > 0 && !failed && sent.Load() {
		var answer bytes.Buffer
		_ = json.Compact(&answer, data) // it has just been parsed
		return Taken{Status: res.StatusCode, Answer: c.hide(answer.String(), token)}, nil
	}
	var reason string
	_ = json.Unmarshal(fields["error"], &reason) // no reason is one of the answers
	wait, err := strconv.Atoi(res.Header.Get("Retry-After"))
	if err != nil || wait < 0 {
		wait = 0
	}
	reason = c.hide(reason, token)
	// A 5xx, whatever its words, may come from a proxy in front of an app that has the file.
	if sent.Load() && (res.StatusCode/100 == 2 || res.StatusCode >= 500) {
		return Taken{}, &Unknown{Reason: reason, Wait: wait, Whole: whole.Load()}
	}
	if res.StatusCode/100 == 2 || res.StatusCode >= 500 && reason == "" {
		return Taken{}, ErrNotSent
	}
	return Taken{}, &Refused{Status: res.StatusCode, Reason: reason, Wait: wait}
}

// content is a file on its way out. It notes when the first of it is asked for,
// since from then on the app may have it.
type content struct {
	file  *bytes.Reader // not embedded: its WriteTo would go past Read
	sent  *atomic.Bool
	whole *atomic.Bool // set once the last of it was asked for
}

func (c *content) Read(p []byte) (int, error) {
	c.sent.Store(true)
	n, err := c.file.Read(p)
	if c.file.Len() == 0 {
		c.whole.Store(true)
	}
	return n, err
}

// hide takes the link's token and the drop secret out of what an app said.
func (c *Client) hide(s, token string) string {
	s = strings.ReplaceAll(s, token, "[token]")
	if c.secret.IsSet() {
		s = strings.ReplaceAll(s, c.secret.Reveal(), "[secret]")
	}
	return s
}

// cutName shortens name to maxName bytes between two characters, keeping its
// ending.
func cutName(name string) string {
	name = strings.ToValidUTF8(name, "_")
	if len(name) <= maxName {
		return name
	}
	ending := path.Ext(name)
	if len(ending) > maxEnding {
		ending = ""
	}
	n := maxName - len(ending)
	for !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n] + ending
}
