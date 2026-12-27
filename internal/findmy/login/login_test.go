package login

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// All values here are invented.
const canary = "CANARYVALUE"

func invented() Login {
	return Login{
		Cookies: []Cookie{
			{Name: "X-APPLE-WEBAUTH-TOKEN", Value: `"v=2:t=` + canary + `"`, Domain: ".icloud.com", Path: "/", Expires: -1, HTTPOnly: true},
			{Name: "X-APPLE-WEBAUTH-USER", Value: canary, Domain: ".icloud.com", Path: "/", Expires: -1},
		},
		Token:    Token{Token: canary, Trust: canary, Country: "GBR", Extended: true},
		LoginURL: "https://setup.icloud.com/setup/ws/1/accountLogin?clientId=" + canary,
		FindURL:  "https://p42-fmipweb.icloud.com:443/fmipservice/client/web/initClient?dsid=" + canary,
		Agent:    "Browser/1.0",
	}
}

func TestOnlyTheListedAddressesAreAllowed(t *testing.T) {
	for _, s := range []string{
		"https://setup.icloud.com/setup/ws/1/accountLogin?a=b",
		"https://p1-fmipweb.icloud.com/fmipservice/client/web/initClient",
		"https://p42-fmipweb.icloud.com:443/fmipservice/client/web/refreshClient",
	} {
		if u, err := url.Parse(s); err != nil || !Allowed(u) {
			t.Error("refused", s)
		}
	}
	for _, s := range []string{
		"http://setup.icloud.com/setup/ws/1/accountLogin",
		"https://setup.icloud.com/setup/ws/1/validate",
		"https://setup.icloud.com.example.com/setup/ws/1/accountLogin",
		"https://setup.icloud.com./setup/ws/1/accountLogin",
		"https://setup.icloud.com:8443/setup/ws/1/accountLogin",
		"https://a:@setup.icloud.com/setup/ws/1/accountLogin",
		"https://setup.icloud.com/setup/ws/1%2FaccountLogin",
		"https://setup.icloud.com/fmipservice/client/web/initClient",
		"https://p1-fmipweb.icloud.com/fmipservice/client/web/playSound",
		"https://p1-fmipweb.icloud.com/setup/ws/1/accountLogin",
		"https://p1-fmipweb.icloud.com.example.com/fmipservice/client/web/initClient",
		"https://xp1-fmipweb.icloud.com/fmipservice/client/web/initClient",
		"https://p-fmipweb.icloud.com/fmipservice/client/web/initClient",
		"https://p1-fmipweb.icloud.com/fmipservice/client/web/initClient/x",
	} {
		if u, err := url.Parse(s); err != nil || Allowed(u) {
			t.Error("allowed", s)
		}
	}
}

func TestParseReadsWhatJSONWrites(t *testing.T) {
	b, err := invented().JSON()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse(b)
	if err != nil || !reflect.DeepEqual(got, invented()) {
		t.Fatal("not the same login back", err)
	}
}

func TestParseRefusesWhatIsNotApplesAndSaysNothingOfIt(t *testing.T) {
	bad := map[string]func(*Login){
		"login address elsewhere": func(l *Login) { l.LoginURL = "https://example.com/setup/ws/1/accountLogin?" + canary },
		"find address elsewhere":  func(l *Login) { l.FindURL = "https://example.com/" + canary },
		"find address of renewal": func(l *Login) { l.FindURL = l.LoginURL },
		"token without address":   func(l *Login) { l.LoginURL = "" },
		"cookie of another site":  func(l *Login) { l.Cookies[0].Domain = ".example.com" },
		"cookie with a line end":  func(l *Login) { l.Cookies[0].Value = canary + "\r\nX: y" },
		"cookie with a second":    func(l *Login) { l.Cookies[0].Value = canary + "; other=1" },
		"agent with a line end":   func(l *Login) { l.Agent = "a\nb" },
		"no agent":                func(l *Login) { l.Agent = "" },
	}
	var texts [][]byte
	var names []string
	for name, spoil := range bad {
		l := invented()
		spoil(&l)
		b, _ := l.JSON()
		texts, names = append(texts, b), append(names, name)
	}
	good, _ := invented().JSON()
	for name, b := range map[string]string{
		"unknown field": `{"` + canary + `":1,` + string(good[1:]),
		"trailing data": string(good) + `{}`,
		"not JSON":      canary,
		"too large":     string(good) + strings.Repeat(" ", maxSize),
	} {
		texts, names = append(texts, []byte(b)), append(names, name)
	}
	for i, b := range texts {
		if _, err := Parse(b); err == nil {
			t.Error("taken:", names[i])
		} else if strings.Contains(err.Error(), canary) {
			t.Error("the error holds a value:", names[i])
		}
	}
}

func TestNothingOfALoginIsEverPrinted(t *testing.T) {
	l := invented()
	held := struct {
		L Login
		C []Cookie
		T *Token
	}{l, l.Cookies, &l.Token}
	for _, v := range []any{l, &l, l.Cookies[0], l.Cookies, l.Token, &l.Token, held} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%d", "%x"} {
			if got := fmt.Sprintf(verb, v); strings.Contains(got, canary) || strings.Contains(got, fmt.Sprintf("%x", canary)) {
				t.Errorf("%s of %T gives a value away", verb, v)
			}
		}
		var out bytes.Buffer
		slog.New(slog.NewTextHandler(&out, nil)).Info("m", "v", v)
		slog.New(slog.NewJSONHandler(&out, nil)).Info("m", "v", v)
		b, _ := json.Marshal(v)
		if s := out.String() + string(b); strings.Contains(s, canary) {
			t.Errorf("a log or encoding of %T gives a value away", v)
		}
	}
	if got := fmt.Sprint(l); got != redacted {
		t.Error(got)
	}
}

func TestTrimKeepsTheListedCookiesAndTheRenewalOnlyIfAsked(t *testing.T) {
	l := invented()
	l.Cookies = append(l.Cookies,
		Cookie{Name: "NOT-LISTED", Value: canary, Domain: ".icloud.com", Path: "/"},
		Cookie{Name: "X-APPLE-WEBAUTH-HSA-LOGIN", Value: canary, Domain: ".icloud.com", Path: "/"},
		Cookie{Name: "X-APPLE-DS-WEB-SESSION-TOKEN", Value: canary, Domain: ".icloud.com", Path: "/"},
		Cookie{Name: "X-APPLE-WEBAUTH-TOKEN-AND-MORE", Value: canary, Domain: ".icloud.com", Path: "/"},
		Cookie{Name: "X-APPLE-WEBAUTH-USER", Value: canary, Domain: ".example.com", Path: "/"})
	want := invented()
	if got := l.Trim(); !reflect.DeepEqual(got.Cookies, want.Cookies) {
		t.Error("kept other cookies than the listed ones")
	}
	if got := l.trim(true); got.Token != want.Token || got.LoginURL != want.LoginURL {
		t.Error("the renewal was dropped")
	}
	got := l.trim(false)
	if got.Token != (Token{}) || got.LoginURL != "" || got.FindURL != want.FindURL {
		t.Error("the renewal stayed, or more went")
	}
	b, _ := got.JSON()
	if _, err := Parse(b); err != nil {
		t.Error("a login without renewal is refused")
	}
}
