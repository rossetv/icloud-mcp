package config

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const secretA = "token-secret-0123456789abcdef0123456789"
const secretB = "gateway-secret-0123456789abcdef012345"

type env struct {
	dir, tokenFile, gwFile string
}

func newEnv(t *testing.T) env {
	t.Helper()
	d := t.TempDir()
	e := env{dir: d, tokenFile: filepath.Join(d, "token"), gwFile: filepath.Join(d, "gw")}
	for p, v := range map[string]string{e.tokenFile: secretA + "\n", e.gwFile: secretB + "\n"} {
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e env) cf(over map[string]string) string {
	m := map[string]string{
		"listen":  `"127.0.0.1:8765"`,
		"allow":   `false`,
		"host":    `"icloud.example.com"`,
		"auth":    `{"mode":"cloudflare","cloudflare":{"team_domain":"example.cloudflareaccess.com","audience":"aud123","allowed_emails":["You@Example.com"]}}`,
		"gateway": fmt.Sprintf("%q", e.gwFile),
		"audit":   `"/tmp/audit.log"`,
		"limits":  `{}`,

		"transcribe": `"http://127.0.0.1:8178/v1/audio/transcriptions"`,
		"uploads":    `["https://budget.example.com/drop#","https://b.example.com:8443/a/b.c#","https://192.0.2.1:8443/d#","https://a.example.com/x_1/~me/v1.2#"]`,
		"routes":     `{}`,
		"jpeg":       `{}`,
		"drop":       `""`,
		"upload":     `""`,
	}
	for k, v := range over {
		m[k] = v
	}
	return fmt.Sprintf(`{"listen":%s,"allow_non_loopback":%s,"public_host":%s,"auth":%s,"gateway_secret_file":%s,"audit_log":%s,"limits":%s,"transcribe_url":%s,"upload_links":%s,"upload_local_routes":%s,"upload_jpeg":%s,"drop_secret_file":%s,"upload_secret_file":%s}`,
		m["listen"], m["allow"], m["host"], m["auth"], m["gateway"], m["audit"], m["limits"], m["transcribe"], m["uploads"], m["routes"], m["jpeg"], m["drop"], m["upload"])
}

func (e env) load(t *testing.T, body string) (Config, error) {
	t.Helper()
	p := filepath.Join(e.dir, "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return load(p, e.check())
}

// check treats the test's own folder as the root-owned one.
func (e env) check() fileCheck {
	uid := uint32(os.Getuid())
	return fileCheck{uid: uid, configUID: uid, secretDir: e.dir}
}

func TestLoadValidCloudflare(t *testing.T) {
	e := newEnv(t)
	cfg, err := e.load(t, e.cf(nil))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.Auth.Cloudflare.AllowedEmails[0]; got != "you@example.com" {
		t.Errorf("email not lowercased: %q", got)
	}
	if cfg.Limits != defaultLimits {
		t.Errorf("limits %+v, want defaults", cfg.Limits)
	}
	if cfg.GatewaySecret.Reveal() != secretB {
		t.Error("gateway secret not loaded")
	}
}

func TestLoadValidTokenMode(t *testing.T) {
	e := newEnv(t)
	auth := fmt.Sprintf(`{"mode":"token","token_file":%q}`, e.tokenFile)
	cfg, err := e.load(t, e.cf(map[string]string{"auth": auth, "gateway": `""`}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Auth.Token.Reveal() != secretA {
		t.Error("token not loaded")
	}
	if cfg.GatewaySecret.IsSet() {
		t.Error("gateway secret set without a file")
	}
}

func TestLoadRefusals(t *testing.T) {
	e := newEnv(t)
	cfAuth := func(inner string) string {
		return `{"mode":"cloudflare","cloudflare":{` + inner + `}}`
	}
	good := `"team_domain":"example.cloudflareaccess.com","audience":"a","allowed_emails":["a@example.com"]`
	cases := []struct {
		name string
		over map[string]string
		want string
	}{
		{"unknown mode", map[string]string{"auth": `{"mode":"basic"}`}, "auth.mode"},
		{"cloudflare mode with token file", map[string]string{"auth": `{"mode":"cloudflare","token_file":"/x","cloudflare":{` + good + `}}`}, "auth.token_file"},
		{"token mode with cloudflare block", map[string]string{"auth": `{"mode":"token","token_file":"` + e.tokenFile + `","cloudflare":{` + good + `}}`}, "auth.cloudflare"},
		{"cloudflare mode without block", map[string]string{"auth": `{"mode":"cloudflare"}`}, "auth.cloudflare"},
		{"token mode without file", map[string]string{"auth": `{"mode":"token"}`}, "auth.token_file"},
		{"team domain with scheme", map[string]string{"auth": cfAuth(`"team_domain":"https://x.example.com","audience":"a","allowed_emails":["a@example.com"]`)}, "team_domain"},
		{"team domain with path", map[string]string{"auth": cfAuth(`"team_domain":"x.example.com/p","audience":"a","allowed_emails":["a@example.com"]`)}, "team_domain"},
		{"no audience", map[string]string{"auth": cfAuth(`"team_domain":"x.example.com","allowed_emails":["a@example.com"]`)}, "audience"},
		{"no emails", map[string]string{"auth": cfAuth(`"team_domain":"x.example.com","audience":"a","allowed_emails":[]`)}, "allowed_emails"},
		{"bad email", map[string]string{"auth": cfAuth(`"team_domain":"x.example.com","audience":"a","allowed_emails":["nope"]`)}, "allowed_emails[0]"},
		{"listen without port", map[string]string{"listen": `"127.0.0.1"`}, "listen"},
		{"listen bad port", map[string]string{"listen": `"127.0.0.1:99999"`}, "listen"},
		{"listen all interfaces", map[string]string{"listen": `"0.0.0.0:8765"`}, "listen"},
		{"listen empty host", map[string]string{"listen": `":8765"`}, "listen"},
		{"listen public ip", map[string]string{"listen": `"192.0.2.1:8765"`}, "listen"},
		{"public host with scheme", map[string]string{"host": `"https://icloud.example.com"`}, "public_host"},
		{"public host with path", map[string]string{"host": `"icloud.example.com/x"`}, "public_host"},
		{"public host empty", map[string]string{"host": `""`}, "public_host"},
		{"audit log relative", map[string]string{"audit": `"audit.log"`}, "audit_log"},
		{"transcribe url elsewhere", map[string]string{"transcribe": `"http://192.0.2.1:8178/x"`}, "transcribe_url"},
		{"transcribe url by name", map[string]string{"transcribe": `"http://localhost:8178/x"`}, "transcribe_url"},
		{"transcribe url with a user", map[string]string{"transcribe": `"http://127.0.0.1@example.com:80/x"`}, "transcribe_url"},
		{"transcribe url without port", map[string]string{"transcribe": `"http://127.0.0.1/x"`}, "transcribe_url"},
		{"transcribe url without path", map[string]string{"transcribe": `"http://127.0.0.1:8178"`}, "transcribe_url"},
		{"gateway file relative", map[string]string{"gateway": `"gw"`}, "gateway_secret_file"},
		{"drop file relative", map[string]string{"drop": `"drop"`}, "drop_secret_file"},
		{"upload file relative", map[string]string{"upload": `"upload"`}, "upload_secret_file"},
		{"limit zero", map[string]string{"limits": `{"requests_per_minute":0}`}, "requests_per_minute"},
		{"limit negative", map[string]string{"limits": `{"call_timeout_seconds":-1}`}, "call_timeout_seconds"},
		{"limit too big", map[string]string{"limits": `{"max_request_bytes":99999999999}`}, "max_request_bytes"},
		{"unknown field", map[string]string{"limits": `{"bogus":1}`}, "bogus"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.load(t, e.cf(tc.over))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want an error naming %q", err, tc.want)
			}
		})
	}
}

func TestLoadRefusesAnUploadAddressThatIsNotPlainHTTPS(t *testing.T) {
	e := newEnv(t)
	for _, v := range []string{
		"https://budget.example.com/drop/", "https://budget.example.com/drop", "https://budget.example.com/", "https://budget.example.com", "",
		"budget.example.com/drop#", "http://budget.example.com/drop#", "HTTPS://budget.example.com/drop#",
		"https://budget.example.com#", "https://budget.example.com/#", "https://budget.example.com/drop/#", "https:///drop#", "https://:443/drop#",
		"https://budget.example.com:0/drop#", "https://budget.example.com:+443/drop#", "https://budget.example.com:/drop#",
		"https://me@budget.example.com/drop#", "https://me:pw@budget.example.com/drop#", "https://*.example.com/drop#",
		"https://budget.example.com/drop##", "https://budget.example.com/drop#x", "https://budget.example.com/drop#/",
		"https://budget.example.com/drop?#", "https://budget.example.com/drop?a=1#", "https://budget.example.com/drop%23",
		"https://budget.example.com/a/../drop#", "https://budget.example.com/./drop#", "https://budget.example.com/a/..#", "https://budget.example.com//drop#",
		"https://budget.example.com/%64rop#", `https://budget.example.com\drop#`, "https://budget.example.com/drop #",
		"https://budget.example.com/drop# ", " https://budget.example.com/drop#", "https://budget.example.com/drop#\n",
	} {
		_, err := e.load(t, e.cf(map[string]string{"uploads": fmt.Sprintf(`["https://archive.example.com/in#",%q]`, v)}))
		if err == nil || !strings.Contains(err.Error(), "upload_links[1]") || !strings.Contains(err.Error(), "such as https://budget.example.com/drop#") {
			t.Errorf("%q: got %v", v, err)
		}
	}
}

func TestLoadTakesAnUploadRouteOnlyToThisMacAndForAListedAddress(t *testing.T) {
	e := newEnv(t)
	const listed = "https://budget.example.com/drop#"
	for _, to := range []string{"http://127.0.0.1:8179/drop", "http://[::1]:8179/a/drop", "http://127.0.0.2:1/d"} {
		cfg, err := e.load(t, e.cf(map[string]string{"routes": fmt.Sprintf(`{%q:%q}`, listed, to)}))
		if err != nil || cfg.UploadLocalRoutes[listed] != to {
			t.Errorf("%q: got %v, %v", to, cfg.UploadLocalRoutes, err)
		}
	}
	bad := map[string]string{
		"https://budget.example.com/drop":  "http://127.0.0.1:8179/drop",
		"https://other.example.com/drop#":  "http://127.0.0.1:8179/drop",
		"HTTPS://budget.example.com/drop#": "http://127.0.0.1:8179/drop",
	}
	for from, to := range bad {
		if _, err := e.load(t, e.cf(map[string]string{"routes": fmt.Sprintf(`{%q:%q}`, from, to)})); err == nil || !strings.Contains(err.Error(), "upload_local_routes") {
			t.Errorf("for %q: got %v", from, err)
		}
	}
	for _, to := range []string{
		"", "127.0.0.1:8179/drop", "https://127.0.0.1:8179/drop", "HTTP://127.0.0.1:8179/drop", "http://localhost:8179/drop",
		"http://192.0.2.1:8179/drop", "http://0.0.0.0:8179/drop", "http://[::]:8179/drop", "http://budget.example.com:80/drop", "http://127.1:8179/drop",
		"http://127.0.0.1/drop", "http://127.0.0.1:0/drop", "http://127.0.0.1:+80/drop", "http://127.0.0.1:99999/drop",
		"http://127.0.0.1:8179", "http://127.0.0.1:8179/", "http://127.0.0.1:8179/drop/", "http://127.0.0.1:8179/../drop", "http://127.0.0.1:8179//drop",
		"http://127.0.0.1:8179/drop?", "http://127.0.0.1:8179/drop?a=1", "http://127.0.0.1:8179/drop#", "http://127.0.0.1:8179/%64rop",
		"http://me@127.0.0.1:8179/drop", "http://127.0.0.1:80@evil.example:80/drop", "http://127.0.0.1:8179/drop ",
	} {
		if _, err := e.load(t, e.cf(map[string]string{"routes": fmt.Sprintf(`{%q:%q}`, listed, to)})); err == nil || !strings.Contains(err.Error(), "upload_local_routes") {
			t.Errorf("to %q: got %v", to, err)
		}
	}
}

func TestLoadAllowsNonLoopbackWhenSaid(t *testing.T) {
	e := newEnv(t)
	if _, err := e.load(t, e.cf(map[string]string{"listen": `"192.0.2.1:8765"`, "allow": `true`})); err != nil {
		t.Fatal(err)
	}
	for _, l := range []string{`"[::1]:8765"`, `"localhost:8765"`, `"127.5.5.5:1"`} {
		if _, err := e.load(t, e.cf(map[string]string{"listen": l})); err != nil {
			t.Errorf("%s refused: %v", l, err)
		}
	}
}

func TestLoadReportsAllProblemsWithoutValues(t *testing.T) {
	e := newEnv(t)
	_, err := e.load(t, e.cf(map[string]string{"listen": `"203.0.113.77:1"`, "host": `"https://leak.example.org"`, "audit": `"relative-audit-name"`}))
	if err == nil {
		t.Fatal("no error")
	}
	msg := err.Error()
	for _, name := range []string{"listen", "public_host", "audit_log"} {
		if !strings.Contains(msg, name) {
			t.Errorf("missing %s in %q", name, msg)
		}
	}
	for _, v := range []string{"203.0.113.77", "leak.example.org", "relative-audit-name"} {
		if strings.Contains(msg, v) {
			t.Errorf("error shows value %q", v)
		}
	}
}

func TestLoadRefusesBadSecretFiles(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(e.gwFile, []byte("short\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.load(t, e.cf(nil)); err == nil || !strings.Contains(err.Error(), "gateway_secret_file") {
		t.Fatalf("short secret: %v", err)
	}
	if err := os.WriteFile(e.gwFile, []byte(secretB), 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(e.gwFile, 0o666); err != nil {
		t.Fatal(err)
	}
	_, err := e.load(t, e.cf(nil))
	if err == nil || !strings.Contains(err.Error(), "too open") || strings.Contains(err.Error(), secretB) {
		t.Fatalf("open mode: %v", err)
	}
}

func TestLoadRefusesWritableConfigFile(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.dir, "config.json")
	if err := os.WriteFile(p, []byte(e.cf(nil)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := load(p, e.check()); err == nil {
		t.Fatal("world-writable config accepted")
	}
}

func TestLoadRefusesConfigAndFolderNotOwnedByTheConfigOwner(t *testing.T) {
	e := newEnv(t)
	p := filepath.Join(e.dir, "config.json")
	if err := os.WriteFile(p, []byte(e.cf(nil)), 0o600); err != nil {
		t.Fatal(err)
	}
	fc := e.check()
	fc.configUID++
	if _, err := load(p, fc); err == nil || !strings.Contains(err.Error(), "owner") {
		t.Fatalf("config owned by someone else: %v", err)
	}
	fc = e.check()
	if err := os.Chmod(e.dir, 0o777); err != nil {
		t.Fatal(err)
	}
	if _, err := load(p, fc); err == nil || !strings.Contains(err.Error(), "folder") {
		t.Fatalf("writable folder: %v", err)
	}
}

func TestLoadRefusesSecretFilesOutsideTheSecretFolder(t *testing.T) {
	e := newEnv(t)
	other := filepath.Join(t.TempDir(), "gw")
	if err := os.WriteFile(other, []byte(secretB), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := e.load(t, e.cf(map[string]string{"gateway": fmt.Sprintf("%q", other)}))
	if err == nil || !strings.Contains(err.Error(), "must be inside") {
		t.Fatalf("gateway secret outside: %v", err)
	}
	dotted := e.dir + "/../" + filepath.Base(filepath.Dir(other)) + "/gw"
	auth := fmt.Sprintf(`{"mode":"token","token_file":%q}`, dotted)
	if _, err := e.load(t, e.cf(map[string]string{"auth": auth})); err == nil || !strings.Contains(err.Error(), "must be inside") {
		t.Fatalf("token file reached by dots: %v", err)
	}
}

func TestLoadRefusesTooSmallResponseCap(t *testing.T) {
	e := newEnv(t)
	if _, err := e.load(t, e.cf(map[string]string{"limits": `{"max_response_bytes":1000}`})); err == nil || !strings.Contains(err.Error(), "max_response_bytes") {
		t.Fatalf("tiny response cap: %v", err)
	}
}

func TestLoadRefusesTrailingData(t *testing.T) {
	e := newEnv(t)
	if _, err := e.load(t, e.cf(nil)+` {}`); err == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestSecretsNeverPrint(t *testing.T) {
	e := newEnv(t)
	auth := fmt.Sprintf(`{"mode":"token","token_file":%q}`, e.tokenFile)
	cfg, err := e.load(t, e.cf(map[string]string{"auth": auth}))
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	logger.Info("cfg", "config", cfg, "token", cfg.Auth.Token, "gw", cfg.GatewaySecret)
	logger.Info("cfg", slog.Any("auth", cfg.Auth))
	out := buf.String() + fmt.Sprintf("%v|%+v|%#v|%s|%v", cfg, cfg, cfg, cfg.Auth.Token, cfg.GatewaySecret)
	for _, s := range []string{secretA, secretB} {
		if strings.Contains(out, s) {
			t.Fatalf("secret shown in output")
		}
	}
}

func TestRealHomeIsAbsolute(t *testing.T) {
	t.Setenv("HOME", "/nonexistent/container")
	h, err := RealHome()
	if err != nil {
		t.Skipf("no current user: %v", err)
	}
	if !filepath.IsAbs(h) || h == "/nonexistent/container" {
		t.Fatalf("home %q", h)
	}
}

func TestLoadTakesADropSecretOfItsOwn(t *testing.T) {
	e := newEnv(t)
	file := filepath.Join(e.dir, "drop")
	load := func(secret string) (Config, error) {
		if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return e.load(t, e.cf(map[string]string{"drop": fmt.Sprintf("%q", file)}))
	}
	const own = "drop-secret-0123456789abcdef0123456789"
	if cfg, err := load(own); err != nil || cfg.DropSecret.Reveal() != own {
		t.Errorf("got %v", err)
	}
	for name, secret := range map[string]string{"the gateway's": secretB, "short": "short"} {
		if _, err := load(secret); err == nil || !strings.Contains(err.Error(), "drop_secret_file") || strings.Contains(err.Error(), secret+"\n") || strings.Contains(err.Error(), secretB) {
			t.Errorf("%s: got %v", name, err)
		}
	}
	auth := fmt.Sprintf(`{"mode":"token","token_file":%q}`, e.tokenFile)
	if err := os.WriteFile(file, []byte(secretA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := e.load(t, e.cf(map[string]string{"auth": auth, "drop": fmt.Sprintf("%q", file)}))
	if err == nil || !strings.Contains(err.Error(), "drop_secret_file") || strings.Contains(err.Error(), secretA) {
		t.Errorf("the bearer token: got %v", err)
	}
	outside := filepath.Join(t.TempDir(), "drop")
	if err := os.WriteFile(outside, []byte(own), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.load(t, e.cf(map[string]string{"drop": fmt.Sprintf("%q", outside)})); err == nil || !strings.Contains(err.Error(), "must be inside") {
		t.Errorf("outside the secret folder: %v", err)
	}
}

func TestLoadTakesAnUploadSecretThatIsNoOther(t *testing.T) {
	e := newEnv(t)
	drop, upload := filepath.Join(e.dir, "drop"), filepath.Join(e.dir, "upload")
	const dropped, own = "drop-secret-0123456789abcdef0123456789", "upload-secret-0123456789abcdef0123456789"
	load := func(secret string) (Config, error) {
		for file, s := range map[string]string{drop: dropped, upload: secret} {
			if err := os.WriteFile(file, []byte(s+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return e.load(t, e.cf(map[string]string{"auth": fmt.Sprintf(`{"mode":"token","token_file":%q}`, e.tokenFile),
			"drop": fmt.Sprintf("%q", drop), "upload": fmt.Sprintf("%q", upload)}))
	}
	if cfg, err := load(own); err != nil || cfg.UploadSecret.Reveal() != own || cfg.UploadURL() != "https://icloud.example.com/upload" {
		t.Errorf("got %v", err)
	}
	for other, secret := range map[string]string{"gateway_secret_file": secretB, "auth.token_file": secretA, "drop_secret_file": dropped, "at least": "short"} {
		if _, err := load(secret); err == nil || !strings.Contains(err.Error(), "upload_secret_file: ") || !strings.Contains(err.Error(), other) || strings.Contains(err.Error(), secret+"\n") {
			t.Errorf("%s: got %v", other, err)
		}
	}
}

func TestLoadTakesAnUploadURLOnlyAsAPlainHTTPSAddress(t *testing.T) {
	e := newEnv(t)
	load := func(v string) (Config, error) {
		plain := e.cf(nil)
		return e.load(t, strings.Replace(plain, "{", fmt.Sprintf(`{"upload_url":%q,"heic_helper":true,`, v), 1))
	}
	if cfg, err := load("https://drop.example.test/icloud"); err != nil || cfg.UploadURL() != "https://drop.example.test/icloud" || !cfg.HEICHelper {
		t.Errorf("got %v", err)
	}
	if cfg, err := e.load(t, e.cf(nil)); err != nil || cfg.UploadURL() != "https://icloud.example.com/upload" || cfg.HEICHelper {
		t.Errorf("without them: %v", err)
	}
	for _, v := range []string{
		"http://drop.example.test/icloud", "https://drop.example.test/icloud#", "https://drop.example.test/icloud?x=1",
		"https://drop.example.test/icloud?", "https://a@drop.example.test/icloud", "https://drop.example.test/i'cloud", "drop.example.test/icloud",
	} {
		if _, err := load(v); err == nil || !strings.Contains(err.Error(), "upload_url") {
			t.Errorf("%s: got %v", v, err)
		}
	}
}

func TestLoadTakesJPEGLimitsOnlyForAListedAddress(t *testing.T) {
	e := newEnv(t)
	const budget, other = "https://budget.example.com/drop#", "https://192.0.2.1:8443/d#"
	cfg, err := e.load(t, e.cf(map[string]string{"jpeg": `{"` + budget + `":{"max_side":3200,"max_bytes":3145728},"` + other + `":{}}`}))
	if err != nil {
		t.Fatal(err)
	}
	for prefix, want := range map[string]JPEG{budget: {3200, 3145728}, other: {}} {
		if j, ok := cfg.JPEGFor(prefix); !ok || j != want {
			t.Errorf("%s: got %v, %v", prefix, j, ok)
		}
	}
	if _, ok := cfg.JPEGFor("https://a.example.com/x_1/~me/v1.2#"); ok {
		t.Error("an app that was not named gets a JPEG")
	}
	for name, jpeg := range map[string]string{
		"not listed":    `{"https://other.example.com/drop#":{}}`,
		"negative side": `{"` + budget + `":{"max_side":-1}}`,
		"negative size": `{"` + budget + `":{"max_bytes":-1}}`,
		"unknown key":   `{"` + budget + `":{"quality":90}}`,
	} {
		if _, err := e.load(t, e.cf(map[string]string{"jpeg": jpeg})); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestLoadRefusesThisAppsOwnDropLinkAmongTheUploadLinks(t *testing.T) {
	e := newEnv(t)
	for _, v := range []string{"https://icloud.example.com/drop#", "https://ICloud.example.com/drop#", "https://icloud.example.com:443/drop#"} {
		_, err := e.load(t, e.cf(map[string]string{"uploads": `["` + v + `"]`}))
		if err == nil || !strings.Contains(err.Error(), "own address") {
			t.Errorf("%s: got %v", v, err)
		}
	}
	cfg, err := e.load(t, e.cf(map[string]string{"uploads": `["https://icloud.example.com:8443/drop#"]`}))
	if err != nil || cfg.OwnDropLink() != "https://icloud.example.com/drop#" {
		t.Errorf("another port: %v", err)
	}
}

func TestThePageIsOffUntilItsAudienceIsSet(t *testing.T) {
	e := newEnv(t)
	auth := func(more string) map[string]string {
		return map[string]string{"auth": `{"mode":"cloudflare","cloudflare":{"team_domain":"example.cloudflareaccess.com","audience":"aud123","allowed_emails":["a@example.com"]` + more + `}}`}
	}
	for more, want := range map[string]string{``: "", `,"page_audience":""`: "", `,"page_audience":"  "`: "", `,"page_audience":" page456 "`: "page456"} {
		cfg, err := e.load(t, e.cf(auth(more)))
		if err != nil || cfg.Auth.Cloudflare.PageAudience != want {
			t.Errorf("%q: got %+v, %v, want %q", more, cfg.Auth.Cloudflare, err, want)
		}
	}
	for _, same := range []string{"aud123", " aud123 "} {
		_, err := e.load(t, e.cf(auth(`,"page_audience":"`+same+`"`)))
		if err == nil || !strings.Contains(err.Error(), "auth.cloudflare.page_audience: must differ") {
			t.Errorf("%q: got %v", same, err)
		}
	}
	token := fmt.Sprintf(`{"mode":"token","token_file":%q,"cloudflare":{"page_audience":"page456"}}`, e.tokenFile)
	_, err := e.load(t, e.cf(map[string]string{"auth": token}))
	if err == nil || !strings.Contains(err.Error(), "auth.cloudflare: not allowed in token mode") || strings.Contains(err.Error(), "page_audience") {
		t.Errorf("token mode: got %v", err)
	}
}
