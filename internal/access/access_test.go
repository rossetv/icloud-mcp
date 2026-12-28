package access

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const team = "example.cloudflareaccess.com"

var (
	noon      = time.Date(2026, 3, 4, 12, 0, 0, 0, time.UTC)
	firstKey  = newKey(2048)
	secondKey = newKey(2048)
	smallKey  = newKey(1024)
)

func newKey(bits int) *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, bits)
	if err != nil {
		panic(err)
	}
	return key
}

// cloudflare stands in for the team's key server.
type cloudflare struct {
	handler atomic.Pointer[http.HandlerFunc]
	asked   atomic.Int32
}

func (c *cloudflare) answer(h http.HandlerFunc) { c.handler.Store(&h) }

func (c *cloudflare) publish(list map[string]*rsa.PrivateKey) {
	body := keyListJSON(list)
	c.answer(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
}

func keyListJSON(list map[string]*rsa.PrivateKey) []byte {
	entries := []map[string]string{}
	for id, key := range list {
		entries = append(entries, map[string]string{
			"kid": id, "kty": "RSA", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		})
	}
	body, err := json.Marshal(map[string]any{"keys": entries})
	if err != nil {
		panic(err)
	}
	return body
}

// start gives a checker at noon that allows alex and whose team publishes firstKey as "first".
func start(t *testing.T) (*Checker, *cloudflare, func(time.Time)) {
	t.Helper()
	cf := &cloudflare{}
	cf.publish(map[string]*rsa.PrivateKey{"first": firstKey})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cf.asked.Add(1)
		if r.Host != team || r.URL.Path != "/cdn-cgi/access/certs" {
			http.NotFound(w, r)
			return
		}
		(*cf.handler.Load())(w, r)
	}))
	t.Cleanup(server.Close)

	transport := server.Client().Transport.(*http.Transport).Clone()
	transport.TLSClientConfig.ServerName = "example.com" // the name in the test server's certificate
	transport.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", server.Listener.Addr().String())
	}
	t.Cleanup(transport.CloseIdleConnections)

	var clock atomic.Pointer[time.Time]
	set := func(now time.Time) { clock.Store(&now) }
	set(noon)
	c, err := New(team, "tag-app", []string{"Alex@Example.com"},
		WithTransport(transport), WithClock(func() time.Time { return *clock.Load() }))
	if err != nil {
		t.Fatal(err)
	}
	return c, cf, set
}

func goodClaims() jwt.MapClaims {
	return jwt.MapClaims{
		"iss": "https://" + team, "aud": []string{"tag-app"}, "email": "alex@example.com",
		"iat": noon.Unix(), "nbf": noon.Unix(), "exp": noon.Add(24 * time.Hour).Unix(),
	}
}

func with(name string, value any) jwt.MapClaims {
	c := goodClaims()
	c[name] = value
	return c
}

func without(name string) jwt.MapClaims {
	c := goodClaims()
	delete(c, name)
	return c
}

func sign(method jwt.SigningMethod, keyID any, key any, c jwt.MapClaims) string {
	token := jwt.NewWithClaims(method, c)
	if keyID != nil {
		token.Header["kid"] = keyID
	}
	s, err := token.SignedString(key)
	if err != nil {
		panic(err)
	}
	return s
}

func rs256(c jwt.MapClaims) string { return sign(jwt.SigningMethodRS256, "first", firstKey, c) }

func mustPass(t *testing.T, c *Checker, assertion string) {
	t.Helper()
	if email, err := c.Check(context.Background(), assertion); err != nil || email != "alex@example.com" {
		t.Errorf("a good token gave %q, %v", email, err)
	}
}

func mustRefuse(t *testing.T, c *Checker, assertion string) {
	t.Helper()
	if email, err := c.Check(context.Background(), assertion); err == nil || email != "" {
		t.Errorf("gave %q, %v, want a refusal", email, err)
	}
}

func TestAGoodTokenPasses(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	mustPass(t, c, rs256(goodClaims()))
}

func TestATokenThatIsNotRightIsRefused(t *testing.T) {
	t.Parallel()
	for name, token := range map[string]string{
		"empty":               "",
		"not a token":         "alex@example.com",
		"wrong alg none":      sign(jwt.SigningMethodNone, "first", jwt.UnsafeAllowNoneSignatureType, goodClaims()),
		"HS256 public key":    sign(jwt.SigningMethodHS256, "first", firstKey.N.Bytes(), goodClaims()),
		"RS512":               sign(jwt.SigningMethodRS512, "first", firstKey, goodClaims()),
		"PS256":               sign(jwt.SigningMethodPS256, "first", firstKey, goodClaims()),
		"wrong issuer":        rs256(with("iss", "https://other.cloudflareaccess.com")),
		"no issuer":           rs256(without("iss")),
		"wrong audience":      rs256(with("aud", []string{"tag-other"})),
		"extra audience":      rs256(with("aud", []string{"tag-app-2"})),
		"no audience":         rs256(without("aud")),
		"expired":             rs256(with("exp", noon.Add(-time.Minute).Unix())),
		"no expiry":           rs256(without("exp")),
		"not before future":   rs256(with("nbf", noon.Add(time.Minute).Unix())),
		"issued in future":    rs256(with("iat", noon.Add(time.Minute).Unix())),
		"no email":            rs256(without("email")),
		"blank email":         rs256(with("email", " \t")),
		"email not allowed":   rs256(with("email", "sam@example.com")),
		"email only a prefix": rs256(with("email", "alex@example.com.evil.test")),
		"wrong key":           sign(jwt.SigningMethodRS256, "first", secondKey, goodClaims()),
		"unknown key id":      sign(jwt.SigningMethodRS256, "second", firstKey, goodClaims()),
		"no key id":           sign(jwt.SigningMethodRS256, nil, firstKey, goodClaims()),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, _, _ := start(t)
			mustRefuse(t, c, token)
		})
	}
}

func TestAnUppercaseAddressPassesAfterLowercasing(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	mustPass(t, c, rs256(with("email", " ALEX@Example.COM ")))
}

func TestAnAudienceListHoldingOursAndAnotherIsRefused(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	mustRefuse(t, c, rs256(with("aud", []string{"tag-other", "tag-app"})))
	mustRefuse(t, c, rs256(with("aud", []string{"tag-app", "tag-app"})))
	mustPass(t, c, rs256(with("aud", []string{"tag-app"})))
}

func TestATokenMadeThisMomentPassesWhenTheClockIsBehind(t *testing.T) {
	t.Parallel()
	c, _, setClock := start(t)
	setClock(noon.Add(-5 * time.Second))
	mustPass(t, c, rs256(goodClaims()))
}

func TestARefusalNeverRepeatsTheTokenOrTheAddress(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	for _, token := range []string{
		rs256(with("exp", noon.Add(-time.Hour).Unix())),
		rs256(with("email", "sam@example.com")),
		sign(jwt.SigningMethodRS256, "made-up-key", firstKey, goodClaims()),
	} {
		_, err := c.Check(context.Background(), token)
		if err == nil {
			t.Fatal("not refused")
		}
		for _, secret := range append(strings.Split(token, "."), "sam@", "made-up-key") {
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the refusal holds %q: %v", secret, err)
			}
		}
	}
}

func TestAnUnusableAnswerFromTheKeyServerIsARefusal(t *testing.T) {
	t.Parallel()
	good := keyListJSON(map[string]*rsa.PrivateKey{"first": firstKey})
	for name, answer := range map[string]http.HandlerFunc{
		"error status": func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write(good)
		},
		"redirect": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RawQuery != "" {
				_, _ = w.Write(good)
				return
			}
			http.Redirect(w, r, r.URL.Path+"?again", http.StatusFound)
		},
		"too large": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(good)
			_, _ = w.Write([]byte(strings.Repeat(" ", maxListBytes)))
		},
		"not a list": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("<html>")) },
		"key too small": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(keyListJSON(map[string]*rsa.PrivateKey{"first": smallKey}))
		},
		"line cut": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, cf, _ := start(t)
			cf.answer(answer)
			token := rs256(goodClaims())
			if name == "key too small" {
				token = sign(jwt.SigningMethodRS256, "first", smallKey, goodClaims())
			}
			mustRefuse(t, c, token)
		})
	}
}

func TestKeysAreCachedAndRefetchedOnAnUnknownIDAtMostEveryTenSeconds(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	for i := range 20 {
		mustRefuse(t, c, sign(jwt.SigningMethodRS256, fmt.Sprint("made-up-", i), secondKey, goodClaims()))
	}
	mustPass(t, c, rs256(goodClaims()))
	if n := cf.asked.Load(); n != 1 {
		t.Errorf("%d requests, want 1", n)
	}

	cf.publish(map[string]*rsa.PrivateKey{"first": firstKey, "second": secondKey})
	setClock(noon.Add(fetchEvery))
	mustPass(t, c, sign(jwt.SigningMethodRS256, "second", secondKey, goodClaims()))
	if n := cf.asked.Load(); n != 2 {
		t.Errorf("%d requests, want 2", n)
	}
}

func TestWithoutFreshKeysNobodyGetsIn(t *testing.T) {
	t.Parallel()
	c, cf, setClock := start(t)
	mustPass(t, c, rs256(goodClaims()))

	cf.answer(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	setClock(noon.Add(keysLast))
	mustRefuse(t, c, rs256(goodClaims()))
}

func TestNewNeedsATeamAnAudienceAndAnAllowedEmail(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"", "a", "x@example.com"}, {team, "", "x@example.com"}, {team, "a"}, {team, "a", " "}} {
		if _, err := New(args[0], args[1], args[2:]); err == nil {
			t.Errorf("New(%q) did not fail", args)
		}
	}
}

func TestASignInForOneApplicationNeverOpensTheOther(t *testing.T) {
	t.Parallel()
	c, cf, _ := start(t)
	page := c.For("tag-page")
	app := rs256(goodClaims())
	forPage := rs256(with("aud", []string{"tag-page"}))

	mustPass(t, c, app)
	mustPass(t, page, forPage)
	mustRefuse(t, page, app)
	mustRefuse(t, c, forPage)
	both := rs256(with("aud", []string{"tag-app", "tag-page"}))
	mustRefuse(t, c, both)
	mustRefuse(t, page, both)
	stranger := with("email", "sam@example.com")
	mustRefuse(t, c, rs256(stranger))
	stranger["aud"] = []string{"tag-page"}
	mustRefuse(t, page, rs256(stranger))
	if n := cf.asked.Load(); n != 1 {
		t.Errorf("%d requests for the two, want 1", n)
	}
}

func TestACheckerForNoOtherApplicationLetsNobodyIn(t *testing.T) {
	t.Parallel()
	c, _, _ := start(t)
	for _, audience := range []string{"", "tag-app"} {
		other := c.For(audience)
		mustRefuse(t, other, rs256(goodClaims()))
		mustRefuse(t, other, rs256(with("aud", []string{audience})))
	}
}
