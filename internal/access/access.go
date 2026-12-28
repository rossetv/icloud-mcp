// Package access checks the token Cloudflare Access sends with every request.
package access

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// clockSkew is allowed because a token is sent the moment it is made, when this machine's clock may still be behind.
const clockSkew = 30 * time.Second

// Checker is safe for concurrent use.
type Checker struct {
	issuer   string
	audience string
	allowed  map[string]bool
	keys     *keys
	now      func() time.Time
}

// Option changes how a Checker reaches the outside; tests use it.
type Option func(*Checker)

// WithTransport sets the transport used to fetch the team's keys.
func WithTransport(t http.RoundTripper) Option {
	return func(c *Checker) { c.keys.client = newClient(t) }
}

// WithClock sets the clock.
func WithClock(now func() time.Time) Option { return func(c *Checker) { c.now = now } }

// New takes the team's host, such as example.cloudflareaccess.com, the application's audience tag and the
// addresses that may get in.
func New(teamDomain, audience string, allowedEmails []string, opts ...Option) (*Checker, error) {
	if teamDomain == "" || audience == "" || len(allowedEmails) == 0 {
		return nil, errors.New("access needs a team domain, an audience and at least one allowed email")
	}
	issuer := "https://" + teamDomain
	c := &Checker{
		issuer:   issuer,
		audience: audience,
		allowed:  make(map[string]bool, len(allowedEmails)),
		keys:     newKeys(issuer + "/cdn-cgi/access/certs"),
		now:      time.Now,
	}
	for _, e := range allowedEmails {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			return nil, errors.New("an allowed email is empty")
		}
		c.allowed[e] = true
	}
	for _, o := range opts {
		o(c)
	}
	return c, nil
}

// For gives a checker for another application of the same team and people, sharing the fetched keys. Asked for no
// application, or for c's own, it lets nobody in: one sign-in must never open both.
func (c *Checker) For(audience string) *Checker {
	other := *c
	if audience == c.audience {
		audience = ""
	}
	other.audience = audience
	return &other
}

type claims struct {
	jwt.RegisteredClaims
	Email string `json:"email"`
}

// Check gives the lower-case address the token was made for, if it may get in. Any error is a refusal; its text
// holds no address, token or key.
func (c *Checker) Check(_ context.Context, assertion string) (string, error) {
	if assertion == "" {
		return "", errors.New("no token")
	}
	var got claims
	_, err := jwt.ParseWithClaims(assertion, &got, c.key,
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}),
		jwt.WithIssuer(c.issuer),
		jwt.WithAudience(c.audience),
		jwt.WithExpirationRequired(),
		jwt.WithIssuedAt(),
		jwt.WithLeeway(clockSkew),
		jwt.WithTimeFunc(c.now),
	)
	// A token made for several applications is refused: it was not made for this one alone.
	if err != nil || len(got.Audience) != 1 || got.Audience[0] != c.audience {
		return "", errors.New("token refused")
	}
	email := strings.ToLower(strings.TrimSpace(got.Email))
	if email == "" || !c.allowed[email] {
		return "", errors.New("token refused")
	}
	return email, nil
}

func (c *Checker) key(t *jwt.Token) (any, error) {
	id, _ := t.Header["kid"].(string)
	if id == "" {
		return nil, errors.New("it names no key")
	}
	return c.keys.get(id, c.now())
}
