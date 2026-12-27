// Package login is the part of an Apple web login that Find My needs. It prints
// as [redacted] everywhere; only JSON gives its values out.
package login

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"slices"
	"strings"
)

// Cookie is one of the login's cookies.
type Cookie struct {
	Name     string  `json:"name"`
	Value    string  `json:"value"`
	Domain   string  `json:"domain"`
	Path     string  `json:"path"`
	Expires  float64 `json:"expires"` // Unix seconds; -1 for one that ends with the browser
	HTTPOnly bool    `json:"httpOnly"`
}

// Token is what renews the login: the body of accountLogin.
type Token struct {
	Token    string `json:"dsWebAuthToken"`
	Trust    string `json:"trustToken,omitempty"`
	Country  string `json:"accountCountryCode,omitempty"`
	AppName  string `json:"appName,omitempty"`
	Extended bool   `json:"extended_login"`
}

// Login is what is sealed, handed to the keeper and kept.
type Login struct {
	Cookies  []Cookie `json:"cookies"`
	Token    Token    `json:"login"`
	LoginURL string   `json:"loginURL"`
	FindURL  string   `json:"findURL"`
	Agent    string   `json:"agent"`
}

const redacted = "[redacted]"

func (Cookie) String() string               { return redacted }
func (Cookie) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, redacted) }
func (Cookie) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Cookie) MarshalText() ([]byte, error) { return []byte(redacted), nil }

func (Token) String() string               { return redacted }
func (Token) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, redacted) }
func (Token) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Token) MarshalText() ([]byte, error) { return []byte(redacted), nil }

func (Login) String() string               { return redacted }
func (Login) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, redacted) }
func (Login) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (Login) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// The same types without the methods that hide them.
type (
	plainCookie Cookie
	plainToken  Token
)

type wire struct {
	Cookies  []plainCookie `json:"cookies"`
	Token    plainToken    `json:"login"`
	LoginURL string        `json:"loginURL"`
	FindURL  string        `json:"findURL"`
	Agent    string        `json:"agent"`
}

// JSON is the login with its values, for sealing and the keeper's sealed state.
func (l Login) JSON() ([]byte, error) {
	w := wire{Token: plainToken(l.Token), LoginURL: l.LoginURL, FindURL: l.FindURL, Agent: l.Agent}
	for _, c := range l.Cookies {
		w.Cookies = append(w.Cookies, plainCookie(c))
	}
	return json.Marshal(w)
}

const maxSize = 64 << 10

var errLogin = errors.New("this is not a login that Find My can use")

// Parse reads what JSON wrote, and nothing that points anywhere but at Apple.
// Its error says nothing about what it read.
func Parse(b []byte) (Login, error) {
	var l Login
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if len(b) > maxSize || d.Decode(&l) != nil {
		return Login{}, errLogin
	}
	if _, err := d.Token(); err != io.EOF {
		return Login{}, errLogin
	}
	if !l.valid() {
		return Login{}, errLogin
	}
	return l, nil
}

func (l Login) valid() bool {
	if l.Agent == "" || !printable(l.Agent) || !address(l.FindURL, InitPath) {
		return false
	}
	// A login without the renewal token has no address to renew at either.
	if (l.Token.Token == "") != (l.LoginURL == "") || (l.LoginURL != "" && !address(l.LoginURL, LoginPath)) {
		return false
	}
	for _, c := range l.Cookies {
		if !c.Valid() {
			return false
		}
	}
	return true
}

func address(s, path string) bool {
	u, err := url.Parse(s)
	return err == nil && Allowed(u) && u.Path == path
}

func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r > '~' })
}

// Valid reports whether the cookie is one of iCloud's that can stand in a
// request header as it is.
func (c Cookie) Valid() bool {
	d := strings.TrimPrefix(c.Domain, ".")
	return (d == "icloud.com" || strings.HasSuffix(d, ".icloud.com")) &&
		c.Name != "" && printable(c.Name) && !strings.ContainsAny(c.Name, "=; ") &&
		printable(c.Value) && !strings.Contains(c.Value, ";")
}

// Kept reports whether the cookie is on the list of those that are kept.
func (c Cookie) Kept() bool { return c.Valid() && listed(c.Name, keptCookies) }

func listed(name string, list []string) bool {
	return slices.ContainsFunc(list, func(entry string) bool {
		if prefix, ok := strings.CutSuffix(entry, "*"); ok {
			return strings.HasPrefix(name, prefix)
		}
		return name == entry
	})
}

// Trim is the login cut down to what is kept.
func (l Login) Trim() Login { return l.trim(keepRenewal) }

func (l Login) trim(renewal bool) Login {
	var kept []Cookie
	for _, c := range l.Cookies {
		if c.Kept() {
			kept = append(kept, c)
		}
	}
	l.Cookies = kept
	if !renewal {
		l.Token, l.LoginURL = Token{}, ""
	}
	return l
}
