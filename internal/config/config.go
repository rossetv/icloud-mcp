// Package config loads and checks the service's JSON configuration and the
// secret files it points to.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

// DefaultPath is where the service looks for its configuration.
const DefaultPath = SecretDir + "/config.json"

// keeperReqName is the file beside the config that holds the requirement the
// Find My keeper must meet; the installer writes it.
const keeperReqName = "find-my-keeper.req"

// SecretDir is the folder, owned by root, that holds the config and the secret files.
const SecretDir = "/Library/Application Support/icloud-mcp"

const (
	minSecretLen   = 32
	maxConfigBytes = 1 << 20

	ModeCloudflare = "cloudflare"
	ModeToken      = "token"
)

// Config is the checked configuration with its secrets loaded.
type Config struct {
	Listen            string            `json:"listen"`
	AllowNonLoopback  bool              `json:"allow_non_loopback"`
	PublicHost        string            `json:"public_host"`
	Auth              Auth              `json:"auth"`
	GatewaySecretFile string            `json:"gateway_secret_file"`
	AuditLog          string            `json:"audit_log"`
	TranscribeURL     string            `json:"transcribe_url"`
	UploadLinks       []string          `json:"upload_links"`
	UploadLocalRoutes map[string]string `json:"upload_local_routes"`
	UploadJPEG        map[string]JPEG   `json:"upload_jpeg"`
	DropSecretFile    string            `json:"drop_secret_file"`
	UploadSecretFile  string            `json:"upload_secret_file"`
	UploadAddress     string            `json:"upload_url"`
	HEICHelper        bool              `json:"heic_helper"`
	Limits            Limits            `json:"-"`
	RawLimits         limitsFile        `json:"limits"`
	RawFindMy         json.RawMessage   `json:"find_my"`

	// GatewaySecret is empty when no gateway secret file is configured.
	GatewaySecret Secret `json:"-"`
	// DropSecret is empty when no drop secret file is configured.
	DropSecret Secret `json:"-"`
	// UploadSecret is empty when no upload secret file is configured.
	UploadSecret Secret `json:"-"`

	// FindMy is off unless the file turns it on.
	FindMy findmy.Settings `json:"-"`
	// FindMyKeeper is the code requirement of the keeper, and empty when Find My
	// is off or the requirement cannot be trusted.
	FindMyKeeper string `json:"-"`
}

// JPEG says that an app gets a HEIC photo as a JPEG, and how large it may be;
// with the photo helper, a JPEG over a limit is made smaller too. A limit of 0
// is none.
type JPEG struct {
	MaxSide  int `json:"max_side"`
	MaxBytes int `json:"max_bytes"`
}

// JPEGFor returns the limits for the app at prefix, one of UploadLinks. It is
// false for an app that takes a HEIC photo as it is.
func (c Config) JPEGFor(prefix string) (JPEG, bool) {
	j, ok := c.UploadJPEG[prefix]
	return j, ok
}

// OwnDropLink is what a link to this app's own /drop starts with.
func (c Config) OwnDropLink() string { return "https://" + c.PublicHost + "/drop#" }

// UploadURL is where Claude uploads a file from its own sandbox.
func (c Config) UploadURL() string {
	if c.UploadAddress != "" {
		return c.UploadAddress
	}
	return "https://" + c.PublicHost + "/upload"
}

// Auth selects exactly one way of proving who is calling.
type Auth struct {
	Mode       string      `json:"mode"`
	Cloudflare *Cloudflare `json:"cloudflare"`
	TokenFile  string      `json:"token_file"`

	// Token is set in token mode.
	Token Secret `json:"-"`
}

// Cloudflare holds the Cloudflare Access settings.
type Cloudflare struct {
	TeamDomain    string   `json:"team_domain"`
	Audience      string   `json:"audience"`
	AllowedEmails []string `json:"allowed_emails"`
	// PageAudience is the audience tag of the application in front of the status page; empty, there is no page.
	PageAudience string `json:"page_audience"`
}

// Limits bound what one request and one tool call may cost.
type Limits struct {
	MaxRequestBytes    int64
	MaxResponseBytes   int64
	CallTimeoutSeconds int
	RequestsPerMinute  int
}

type limitsFile struct {
	MaxRequestBytes    *int64 `json:"max_request_bytes"`
	MaxResponseBytes   *int64 `json:"max_response_bytes"`
	CallTimeoutSeconds *int   `json:"call_timeout_seconds"`
	RequestsPerMinute  *int   `json:"requests_per_minute"`
}

var defaultLimits = Limits{
	MaxRequestBytes:    40 << 20,
	MaxResponseBytes:   8 << 20,
	CallTimeoutSeconds: 60,
	RequestsPerMinute:  300,
}

const (
	maxRequestBytesCap  = 256 << 20
	maxResponseBytesCap = 64 << 20
	minResponseBytes    = 1 << 20
	callTimeoutCap      = 600
	requestsPerMinCap   = 100000
)

// Load reads, checks and returns the configuration at path, with the token and
// gateway secret read from their files. All problems come back together.
func Load(path string) (Config, error) {
	return load(path, realFileCheck())
}

func load(path string, fc fileCheck) (Config, error) {
	if err := fc.checkDir(filepath.Dir(path)); err != nil {
		return Config{}, fmt.Errorf("config file: %w", err)
	}
	data, err := fc.readChecked(path, fc.configUID, configForbidden, maxConfigBytes)
	if err != nil {
		return Config{}, fmt.Errorf("config file: %w", err)
	}

	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("config file: %w", err)
	}
	if dec.More() {
		return Config{}, errors.New("config file: unexpected data after the object")
	}

	errs := cfg.validate()
	if cfg.Auth.Mode == ModeToken && cfg.Auth.TokenFile != "" && filepath.IsAbs(cfg.Auth.TokenFile) {
		s, err := fc.readSecretIn(cfg.Auth.TokenFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("auth.token_file: %w", err))
		}
		cfg.Auth.Token = s
	}
	if cfg.GatewaySecretFile != "" && filepath.IsAbs(cfg.GatewaySecretFile) {
		s, err := fc.readSecretIn(cfg.GatewaySecretFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("gateway_secret_file: %w", err))
		}
		cfg.GatewaySecret = s
	}
	if cfg.DropSecretFile != "" && filepath.IsAbs(cfg.DropSecretFile) {
		s, err := fc.readSecretIn(cfg.DropSecretFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("drop_secret_file: %w", err))
		}
		// Each secret opens one door only.
		if s.IsSet() && s == cfg.GatewaySecret {
			errs = append(errs, errors.New("drop_secret_file: must not hold the same secret as gateway_secret_file"))
		}
		if s.IsSet() && s == cfg.Auth.Token {
			errs = append(errs, errors.New("drop_secret_file: must not hold the same secret as auth.token_file"))
		}
		cfg.DropSecret = s
	}
	if cfg.UploadSecretFile != "" && filepath.IsAbs(cfg.UploadSecretFile) {
		s, err := fc.readSecretIn(cfg.UploadSecretFile)
		if err != nil {
			errs = append(errs, fmt.Errorf("upload_secret_file: %w", err))
		}
		for _, other := range []struct {
			name   string
			secret Secret
		}{{"gateway_secret_file", cfg.GatewaySecret}, {"auth.token_file", cfg.Auth.Token}, {"drop_secret_file", cfg.DropSecret}} {
			if s.IsSet() && s == other.secret {
				errs = append(errs, fmt.Errorf("upload_secret_file: must not hold the same secret as %s", other.name))
			}
		}
		cfg.UploadSecret = s
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	if cfg.FindMy.On {
		cfg.FindMyKeeper = fc.keeperRequirement()
	}
	return cfg, nil
}

// keeperRequirement reads the requirement with the checks a config file gets. It
// never stops the app: what is wrong is logged and the text stays empty, so that
// the Find My tools say the keeper is missing.
func (c fileCheck) keeperRequirement() string {
	data, err := c.readChecked(filepath.Join(c.secretDir, keeperReqName), c.configUID, configForbidden, maxSecretBytes)
	text := strings.TrimSpace(string(data))
	if err == nil && text == "" {
		err = errors.New("is empty")
	}
	if err != nil {
		slog.Warn("Find My keeper cannot be asked", "file", keeperReqName, "err", err)
		return ""
	}
	return text
}

// readSecretIn reads a secret file that must lie in the secret folder, so a
// secret is never kept where the Drive tools could read it.
func (c fileCheck) readSecretIn(path string) (Secret, error) {
	if !c.inSecretDir(path) {
		return Secret{}, fmt.Errorf("must be inside %s", c.secretDir)
	}
	return c.readSecret(path, minSecretLen)
}

func (c *Config) validate() []error {
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }

	if err := checkListen(c.Listen, c.AllowNonLoopback); err != nil {
		bad("listen: %v", err)
	}
	if err := checkHostPort(c.PublicHost); err != nil {
		bad("public_host: %v", err)
	}
	if !filepath.IsAbs(c.AuditLog) {
		bad("audit_log: must be an absolute path")
	}
	if c.GatewaySecretFile != "" && !filepath.IsAbs(c.GatewaySecretFile) {
		bad("gateway_secret_file: must be an absolute path")
	}

	if c.DropSecretFile != "" && !filepath.IsAbs(c.DropSecretFile) {
		bad("drop_secret_file: must be an absolute path")
	}

	if c.UploadSecretFile != "" && !filepath.IsAbs(c.UploadSecretFile) {
		bad("upload_secret_file: must be an absolute path")
	}

	// It goes into a command a shell reads, so it is held to what an upload address may be.
	if c.UploadAddress != "" && !validUploadPrefix(c.UploadAddress+"#") {
		bad("upload_url: must be https://HOST/PATH and nothing more")
	}

	if c.TranscribeURL != "" {
		if err := checkTranscribeURL(c.TranscribeURL); err != nil {
			bad("transcribe_url: %v", err)
		}
	}

	for i, v := range c.UploadLinks {
		if !validUploadPrefix(v) {
			bad("upload_links[%d]: must be https://HOST/PATH# and nothing more; one that ended in / now ends in # instead, such as https://budget.example.com/drop#", i)
		}
		if sameLink(v, c.OwnDropLink()) {
			bad("upload_links[%d]: is this app's own address; a file for this app does not leave it, so take it out of the list", i)
		}
	}

	for prefix, j := range c.UploadJPEG {
		if !slices.Contains(c.UploadLinks, prefix) {
			bad("upload_jpeg: each name must be one of upload_links, letter for letter")
		}
		if j.MaxSide < 0 || j.MaxBytes < 0 {
			bad("upload_jpeg: max_side and max_bytes must be 0 or more")
		}
	}

	for from, to := range c.UploadLocalRoutes {
		if !slices.Contains(c.UploadLinks, from) {
			bad("upload_local_routes: each name must be one of upload_links, letter for letter")
		}
		if !validLocalAddress(to) {
			bad("upload_local_routes: each address must be http://127.0.0.1:PORT/PATH and nothing more")
		}
	}

	a := &c.Auth
	switch a.Mode {
	case ModeCloudflare:
		if a.TokenFile != "" {
			bad("auth.token_file: not allowed in cloudflare mode")
		}
		if a.Cloudflare == nil {
			bad("auth.cloudflare: required in cloudflare mode")
		} else {
			errs = append(errs, a.Cloudflare.validate()...)
		}
	case ModeToken:
		if a.Cloudflare != nil {
			bad("auth.cloudflare: not allowed in token mode")
			if strings.TrimSpace(a.Cloudflare.PageAudience) != "" {
				bad("auth.cloudflare.page_audience: the page needs the Cloudflare sign-in")
			}
		}
		if !filepath.IsAbs(a.TokenFile) {
			bad("auth.token_file: must be an absolute path")
		}
	default:
		bad(`auth.mode: must be "cloudflare" or "token"`)
	}

	var ferr error
	if c.FindMy, ferr = findmy.ParseSettings(c.RawFindMy); ferr != nil {
		errs = append(errs, ferr)
	}

	var lerr []error
	c.Limits, lerr = c.RawLimits.resolve()
	return append(errs, lerr...)
}

func (cf *Cloudflare) validate() []error {
	var errs []error
	if !validHostname(cf.TeamDomain) {
		errs = append(errs, errors.New("auth.cloudflare.team_domain: must be a bare hostname"))
	}
	if strings.TrimSpace(cf.Audience) == "" {
		errs = append(errs, errors.New("auth.cloudflare.audience: required"))
	}
	cf.PageAudience = strings.TrimSpace(cf.PageAudience)
	if cf.PageAudience != "" && cf.PageAudience == strings.TrimSpace(cf.Audience) {
		errs = append(errs, errors.New("auth.cloudflare.page_audience: must differ from audience, or one sign-in would open both the page and the tools"))
	}
	if len(cf.AllowedEmails) == 0 {
		errs = append(errs, errors.New("auth.cloudflare.allowed_emails: needs at least one address"))
	}
	for i, e := range cf.AllowedEmails {
		e = strings.ToLower(strings.TrimSpace(e))
		cf.AllowedEmails[i] = e
		if !validEmail(e) {
			errs = append(errs, fmt.Errorf("auth.cloudflare.allowed_emails[%d]: not an email address", i))
		}
	}
	return errs
}

func (l limitsFile) resolve() (Limits, []error) {
	out := defaultLimits
	var errs []error
	i64 := func(name string, in *int64, min, cap int64, dst *int64) {
		if in == nil {
			return
		}
		if *in < min || *in > cap {
			errs = append(errs, fmt.Errorf("limits.%s: must be between %d and %d", name, min, cap))
			return
		}
		*dst = *in
	}
	i := func(name string, in *int, cap int, dst *int) {
		if in == nil {
			return
		}
		if *in <= 0 || *in > cap {
			errs = append(errs, fmt.Errorf("limits.%s: must be between 1 and %d", name, cap))
			return
		}
		*dst = *in
	}
	i64("max_request_bytes", l.MaxRequestBytes, 1, maxRequestBytesCap, &out.MaxRequestBytes)
	i64("max_response_bytes", l.MaxResponseBytes, minResponseBytes, maxResponseBytesCap, &out.MaxResponseBytes)
	i("call_timeout_seconds", l.CallTimeoutSeconds, callTimeoutCap, &out.CallTimeoutSeconds)
	i("requests_per_minute", l.RequestsPerMinute, requestsPerMinCap, &out.RequestsPerMinute)
	return out, errs
}

func checkListen(addr string, allowNonLoopback bool) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return errors.New("must be host:port")
	}
	if p, err := strconv.Atoi(port); err != nil || p < 1 || p > 65535 {
		return errors.New("port must be 1 to 65535")
	}
	if !isLoopback(host) && !allowNonLoopback {
		return errors.New("must be a loopback address unless allow_non_loopback is true")
	}
	return nil
}

// checkTranscribeURL allows only a service on this Mac, named by its address so
// that no name lookup can send voice messages elsewhere.
func checkTranscribeURL(v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" || u.Path == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("must be http://127.0.0.1:PORT/PATH")
	}
	if ip := net.ParseIP(u.Hostname()); ip == nil || !ip.IsLoopback() {
		return errors.New("must be a loopback address, such as 127.0.0.1")
	}
	if p, err := strconv.Atoi(u.Port()); err != nil || p < 1 || p > 65535 {
		return errors.New("port must be 1 to 65535")
	}
	return nil
}

// uploadPathRe has no empty or dot segment and nothing that needs escaping, so an
// address means the same as text and as a URL.
var uploadPathRe = regexp.MustCompile(`^([A-Za-z0-9_~-][A-Za-z0-9._~-]*/)*[A-Za-z0-9_~-][A-Za-z0-9._~-]*$`)

// validUploadPrefix allows only a plain https address with a # after it, where the
// token starts. A link is compared with it as text, so nothing in it may be read in
// two ways.
func validUploadPrefix(v string) bool {
	rest, https := strings.CutPrefix(v, "https://")
	rest, mark := strings.CutSuffix(rest, "#")
	host, path, _ := strings.Cut(rest, "/")
	return https && mark && checkHostPort(host) == nil && uploadPathRe.MatchString(path)
}

// sameLink reports whether two upload addresses lead to the same place: a host
// name is the same in any case, and with or without the port https has anyway.
func sameLink(a, b string) bool {
	plain := func(v string) string { return strings.Replace(strings.ToLower(v), ":443/", "/", 1) }
	return plain(a) == plain(b)
}

// validLocalAddress allows only a plain address on this Mac, by number so that no
// name lookup can move it.
func validLocalAddress(v string) bool {
	rest, http := strings.CutPrefix(v, "http://")
	hostPort, path, _ := strings.Cut(rest, "/")
	host, port, err := net.SplitHostPort(hostPort)
	p, perr := strconv.ParseUint(port, 10, 16)
	ip := net.ParseIP(host)
	return http && err == nil && perr == nil && p > 0 && ip != nil && ip.IsLoopback() && uploadPathRe.MatchString(path)
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func checkHostPort(v string) error {
	host := v
	if strings.Contains(v, ":") {
		h, port, err := net.SplitHostPort(v)
		if err != nil {
			return errors.New("must be a hostname with an optional port, no scheme or path")
		}
		if p, err := strconv.ParseUint(port, 10, 16); err != nil || p < 1 {
			return errors.New("port must be 1 to 65535")
		}
		host = h
	}
	if !validHostname(host) {
		return errors.New("must be a hostname with an optional port, no scheme or path")
	}
	return nil
}

var labelRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?$`)

func validHostname(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !labelRe.MatchString(l) {
			return false
		}
	}
	return true
}

func validEmail(e string) bool {
	local, domain, ok := strings.Cut(e, "@")
	if !ok || local == "" || len(local) > 64 || strings.ContainsAny(local, " @,;<>()\"\\") {
		return false
	}
	return strings.Contains(domain, ".") && validHostname(domain)
}

// RealHome returns the signed-in user's home directory from the account
// database. Under the App Sandbox $HOME is the container, so it is not used.
func RealHome() (string, error) {
	u, err := user.Current()
	if err != nil {
		return "", errors.New("cannot look up the current user")
	}
	if !filepath.IsAbs(u.HomeDir) {
		return "", errors.New("home directory is not an absolute path")
	}
	return u.HomeDir, nil
}
