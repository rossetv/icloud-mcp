package main

// Everything here is invented: the team, its key and the people.

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/rossetv/icloud-mcp/internal/access"
	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/page"
)

const (
	teamDomain      = "example.cloudflareaccess.com"
	toolsAudience   = "tag-of-the-tools"
	pageAudience    = "tag-of-the-page"
	proxySecret     = "invented-proxy-secret-invented-proxy"
	assertionHeader = "Cf-Access-Jwt-Assertion"
)

// team stands in for Cloudflare: it signs the sign-ins and publishes its key, with no network.
type team struct{ key *rsa.PrivateKey }

func newTeam(t *testing.T) team {
	t.Helper()
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return team{k}
}

func (tm team) pem() string {
	return base64.StdEncoding.EncodeToString(x509.MarshalPKCS1PrivateKey(tm.key))
}

// teamFromEnv is the measuring parent's team, for the child to accept its sign-ins.
func teamFromEnv(t *testing.T) team {
	t.Helper()
	der, err := base64.StdEncoding.DecodeString(os.Getenv("ICLOUD_MCP_CHILD_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.ParsePKCS1PrivateKey(der)
	if err != nil {
		t.Fatal(err)
	}
	return team{k}
}

func (tm team) RoundTrip(*http.Request) (*http.Response, error) {
	body, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kid": "invented", "kty": "RSA",
		"n": base64.RawURLEncoding.EncodeToString(tm.key.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(tm.key.E)).Bytes()),
	}}})
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, err
}

// access is starter.access with the team's keys served from here.
func (tm team) access(domain, audience string, emails []string, opts ...access.Option) (*access.Checker, error) {
	return access.New(domain, audience, emails, append(opts, access.WithTransport(tm))...)
}

func (tm team) token(t *testing.T, audience, email string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "https://" + teamDomain, "aud": []string{audience}, "email": email,
		"iat": time.Now().Unix(), "exp": time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = "invented"
	s, err := tok.SignedString(tm.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// pageConfig is a config behind Cloudflare and a proxy with a secret.
func pageConfig(t *testing.T, listen, auditLog string, findMy, page bool) config.Config {
	t.Helper()
	cfg := findConfig(t, listen, auditLog, findMy, "invented requirement")
	cf := &config.Cloudflare{TeamDomain: teamDomain, Audience: toolsAudience, AllowedEmails: []string{"sam@example.com"}}
	if page {
		cf.PageAudience = pageAudience
	}
	cfg.Auth = config.Auth{Mode: config.ModeCloudflare, Cloudflare: cf}
	return cfg
}

// do sends a request as the proxy would, after change has had its say.
func do(t *testing.T, listen, method, path, assertion string, body string, change func(*http.Request)) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+listen+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "mcp.example.com"
	if assertion != "" {
		req.Header.Set(assertionHeader, assertion)
	}
	if change != nil {
		change(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(b)
}

func get(t *testing.T, listen, assertion string, change func(*http.Request)) (int, string) {
	t.Helper()
	return do(t, listen, http.MethodGet, "/", assertion, "", change)
}

// startPage runs the app behind the invented team and gives the tools' and the page's sign-ins.
func startPage(t *testing.T, findMy, page bool, keeper findmy.Caller) (listen string, tm team, tools, pages string) {
	t.Helper()
	auditLog := ownContainer(t)
	listen = freeAddress(t)
	tm = newTeam(t)
	startServe(t, starter{
		load: func() (config.Config, error) {
			cfg := pageConfig(t, listen, auditLog, findMy, page)
			cfg.GatewaySecret = config.NewSecret(proxySecret)
			return cfg, nil
		},
		openAudit: auditOpener,
		keeper: func(string) findmy.Caller {
			if !findMy {
				t.Error("a keeper was made while Find My is off")
			}
			return keeper
		},
		words:  inventedWords,
		access: tm.access,
	}, listen)
	return listen, tm, tm.token(t, toolsAudience, "sam@example.com"), tm.token(t, pageAudience, "sam@example.com")
}

func proxied(r *http.Request) { r.Header.Set("X-Gateway-Secret", proxySecret) }

const listTools = `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`

// callTools posts to /mcp as Claude does, through the proxy.
func callTools(t *testing.T, listen, assertion string, change func(*http.Request)) (int, string) {
	t.Helper()
	return do(t, listen, http.MethodPost, "/mcp", assertion, listTools, func(r *http.Request) {
		proxied(r)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Accept", "application/json, text/event-stream")
		if change != nil {
			change(r)
		}
	})
}

func TestThePageAndTheToolsEachHaveTheirOwnSignIn(t *testing.T) {
	listen, tm, tools, pages := startPage(t, true, true, canned{})
	stranger := func(audience string) string { return tm.token(t, audience, "robin@example.com") }

	if code, body := get(t, listen, pages, proxied); code != http.StatusOK || !strings.Contains(body, "<title>Find My: Working</title>") {
		t.Errorf("the page with its sign-in: %d %s", code, body)
	}
	if code, body := callTools(t, listen, tools, nil); code != http.StatusOK || !strings.Contains(body, "findmy_devices") {
		t.Errorf("the tools with their sign-in: %d %.200s", code, body)
	}

	for name, got := range map[string]func() (int, string){
		"the page's sign-in at the tools": func() (int, string) { return callTools(t, listen, pages, nil) },
		"the tools' sign-in at the page":  func() (int, string) { return get(t, listen, tools, proxied) },
		"another person at the page":      func() (int, string) { return get(t, listen, stranger(pageAudience), proxied) },
		"another person at the tools":     func() (int, string) { return callTools(t, listen, stranger(toolsAudience), nil) },
		"no sign-in at the page":          func() (int, string) { return get(t, listen, "", proxied) },
		"no proxy secret at the page":     func() (int, string) { return get(t, listen, pages, nil) },
		"a wrong proxy secret at the page": func() (int, string) {
			return get(t, listen, pages, func(r *http.Request) { r.Header.Set("X-Gateway-Secret", "nope") })
		},
		"a web page of the same host at the tools": func() (int, string) {
			return callTools(t, listen, tools, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") })
		},
	} {
		if code, body := got(); code != http.StatusForbidden || strings.Contains(body, "Working") {
			t.Errorf("%s: %d %.200s", name, code, body)
		}
	}

	wrongHost := func(r *http.Request) { proxied(r); r.Host = "server.example.com" }
	if code, _ := get(t, listen, pages, wrongHost); code != http.StatusMisdirectedRequest {
		t.Errorf("a wrong host: %d", code)
	}
	if code, _ := do(t, listen, http.MethodPost, "/", pages, "", proxied); code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d", code)
	}
	if code, _ := do(t, listen, http.MethodGet, "/?x=1", pages, "", proxied); code != http.StatusNotFound {
		t.Errorf("GET /?x=1: %d", code)
	}
}

func TestWithoutTheSettingThereIsNoPageAndTheToolsAnswer(t *testing.T) {
	listen, _, tools, pages := startPage(t, true, false, canned{})
	for _, assertion := range []string{pages, tools} {
		if code, body := get(t, listen, assertion, proxied); code != http.StatusNotFound {
			t.Errorf("GET /: %d %.200s", code, body)
		}
	}
	if code, body := callTools(t, listen, tools, nil); code != http.StatusOK {
		t.Errorf("the tools: %d %.200s", code, body)
	}
}

func TestThePageWorksWithFindMyOff(t *testing.T) {
	listen, _, _, pages := startPage(t, false, true, nil)
	if code, body := get(t, listen, pages, proxied); code != http.StatusOK || !strings.Contains(body, "<title>Find My: Turned off</title>") {
		t.Errorf("%d %s", code, body)
	}
}

// The page keeps one answer for 10 seconds, so this moves its clock past that.
func TestThePageFollowsTheKeeperFromNotSignedInToWorking(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &findWorld{t: t, dir: dir, renew: 200}
	w.restart()
	// Put back only after the server has stopped, which is registered later.
	var ahead atomic.Int64
	clock := page.Clock
	t.Cleanup(func() { page.Clock = clock })
	page.Clock = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
	listen, _, _, pages := startPage(t, true, true, w)
	shows := func(when, title string) {
		t.Helper()
		if code, body := get(t, listen, pages, proxied); code != http.StatusOK || !strings.Contains(body, "<title>Find My: "+title+"</title>") {
			t.Fatalf("%s: %d %s", when, code, body)
		}
	}
	shows("before the sign-in", "Not signed in")
	w.signIn()
	shows("with the answer still kept", "Not signed in")
	ahead.Store(int64(11 * time.Second))
	shows("after it is old", "Working")
}
