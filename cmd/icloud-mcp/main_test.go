package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/mcp"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/heic"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/server"
	"github.com/rossetv/icloud-mcp/internal/waiting"
)

// serve compiles its scripts on the main thread.
func TestMain(m *testing.M) {
	code := 0
	osa.RunMain(func() { code = m.Run() })
	os.Exit(code)
}

func TestParseArgs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		args    []string
		name    string
		wantErr bool
	}{
		{args: nil, name: "serve"},
		{args: []string{"serve"}, name: "serve"},
		{args: []string{"version"}, name: "version"},
		{args: []string{"request-access"}, wantErr: true},
		{args: []string{"bogus"}, wantErr: true},
		{args: []string{"version", "extra"}, wantErr: true},
		{args: []string{"serve", "extra"}, wantErr: true},
		{args: []string{"-config", "/tmp/x.json"}, wantErr: true},
		{args: []string{"serve", "-config", "/tmp/x.json"}, wantErr: true},
		{args: []string{"-token", "abc"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			t.Parallel()
			got, err := parseArgs(tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("parseArgs(%q) = %+v, want an error", tt.args, got)
				}
				return
			}
			if err != nil || got.name != tt.name {
				t.Fatalf("parseArgs(%q) = %+v, %v; want %s", tt.args, got, err, tt.name)
			}
		})
	}
}

func TestListenAddr(t *testing.T) {
	t.Parallel()
	tests := []struct {
		listen  string
		allow   bool
		want    string
		wantErr bool
	}{
		{listen: "127.0.0.1:8787", want: "127.0.0.1:8787"},
		{listen: "localhost:8787", want: "127.0.0.1:8787"},
		{listen: "[::1]:8787", want: "[::1]:8787"},
		{listen: "0.0.0.0:8787", wantErr: true},
		{listen: "[::]:8787", wantErr: true},
		{listen: "192.0.2.10:8787", wantErr: true},
		{listen: "192.0.2.10:8787", allow: true, want: "192.0.2.10:8787"},
		{listen: "example.com:8787", allow: true, wantErr: true},
		{listen: ":8787", wantErr: true},
		{listen: "127.0.0.1", wantErr: true},
	}
	for _, tt := range tests {
		got, err := listenAddr(tt.listen, tt.allow)
		if tt.wantErr {
			if err == nil {
				t.Errorf("listenAddr(%q, %v) = %q, want an error", tt.listen, tt.allow, got)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("listenAddr(%q, %v) = %q, %v; want %q", tt.listen, tt.allow, got, err, tt.want)
		}
	}
}

func TestServeRefusesToStartWithoutConfig(t *testing.T) {
	t.Parallel()
	err := serve(t.Context(), starter{load: func() (config.Config, error) {
		return config.Load(filepath.Join(t.TempDir(), "missing.json"))
	}}, permissions{}, slog.New(slog.DiscardHandler))
	if err == nil || !strings.Contains(err.Error(), "config file") {
		t.Fatalf("serve with no config file = %v, want a config file error", err)
	}
}

func TestWriteTimeoutOutlastsASlowRequestAndACall(t *testing.T) {
	t.Parallel()
	call := 60 * time.Second
	srv := httpServer(http.NotFoundHandler(), call, slog.New(slog.DiscardHandler))
	// The write deadline starts at the end of the headers: a slow body, then the
	// front's wait past the call timeout, must both fit before the answer is written.
	if need := srv.ReadTimeout + call + server.CallMargin; srv.WriteTimeout <= need {
		t.Fatalf("WriteTimeout %v would cut the answer to a %v call after a %v body read", srv.WriteTimeout, call, srv.ReadTimeout)
	}
}

func TestRunStopsCleanlyWhenCancelled(t *testing.T) {
	t.Parallel()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	log := slog.New(slog.DiscardHandler)
	go func() { done <- run(ctx, httpServer(http.NotFoundHandler(), time.Second, log), ln, log) }()

	resp, err := http.Get("http://" + ln.Addr().String() + "/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("run after cancel = %v, want nil", err)
	}
}

func TestSweepStagedRemovesOldFoldersUntilCancelled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	old, other := filepath.Join(dir, "icloud-mcp-old"), filepath.Join(dir, "other")
	for _, p := range []string{old, other} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		sweepStaged(ctx, dir, 5*time.Millisecond, time.Hour, func() time.Time { return time.Now().Add(2 * time.Hour) }, nil, slog.New(slog.DiscardHandler))
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(old); err != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("an old staged folder was never swept")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("removed a folder that is not ours")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the sweep did not stop with its context")
	}
}

func TestSweepStagedKeepsFoldersYoungerThanTheAge(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	fresh := filepath.Join(dir, "icloud-mcp-fresh")
	if err := os.MkdirAll(fresh, 0o700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ticks := make(chan struct{})
	go func() {
		sweepStaged(ctx, dir, 5*time.Millisecond, time.Hour, func() time.Time {
			select {
			case ticks <- struct{}{}:
			default:
			}
			return time.Now()
		}, nil, slog.New(slog.DiscardHandler))
		close(ticks)
	}()
	<-ticks // a sweep has run with a clock that makes the folder young
	cancel()
	for range ticks { // until the sweep has stopped
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("a folder younger than the age was removed")
	}
}

// lines is a log that may be read while it is written.
type lines struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lines) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.b.String(), s)
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(25 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("never " + what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestACopyTooOldIsSaidOnce(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	handed, err := waiting.New(dir)
	if err != nil {
		t.Fatal(err)
	}
	code, _, _, err := handed.Create()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := handed.Take(code, "secret-name.pdf", waiting.Source{App: "archive"}, strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	// A staged file of a call still under way, which the sweep leaves.
	if _, done, err := mailapp.Stage(dir, "other-name.pdf", []byte("x")); err != nil {
		t.Fatal(err)
	} else {
		defer done()
	}
	var out lines
	var ticks atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		sweepStaged(ctx, dir, time.Millisecond, time.Minute, func() time.Time {
			ticks.Add(1)
			return time.Now().Add(waiting.TooOld + time.Second)
		}, handed, slog.New(slog.NewTextHandler(&out, nil)))
		close(done)
	}()
	until(t, "swept three times", func() bool { return ticks.Load() >= 3 })
	cancel()
	<-done
	if n := out.count("waiting copy too old"); n != 2 || out.count("-name") != 0 {
		t.Errorf("said %d times: %s", n, out.b.String())
	}
}

func TestServeWithNoDoorEmptiesTheWaitingFolderAndChecksThePhotoHelper(t *testing.T) {
	container, dir := t.TempDir(), t.TempDir()
	tmp := filepath.Join(container, "tmp")
	t.Setenv("HOME", container) // as the App Sandbox does
	t.Setenv("TMPDIR", filepath.Join(dir, "forbidden"))
	t.Cleanup(func() { heic.UseHelper(false) })
	left := filepath.Join(tmp, "icloud-mcp.waiting", "id", "a.pdf")
	if err := os.MkdirAll(filepath.Dir(left), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(left, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := free.Addr().String()
	_ = free.Close()
	auditLog := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(auditLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen: listen, PublicHost: "mcp.example.com", AuditLog: auditLog, HEICHelper: true,
		Auth:   config.Auth{Mode: config.ModeToken, Token: config.NewSecret(strings.Repeat("example-", 5))},
		Limits: config.Limits{MaxRequestBytes: 1 << 20, MaxResponseBytes: 1 << 20, CallTimeoutSeconds: 60, RequestsPerMinute: 60},
	}
	st := starter{
		load: func() (config.Config, error) { return cfg, nil },
		openAudit: func(path string) (*audit.Log, error) {
			return audit.OpenWith(path, func(os.FileInfo) uint32 { return 1 << 18 })
		},
	}
	p := permissions{
		eventStatus: func() (eventkit.AuthStatus, eventkit.AuthStatus) {
			return eventkit.Authorized, eventkit.Authorized
		},
		contactStatus: func() contacts.AuthStatus { return contacts.Authorized },
	}
	var out lines
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, st, p, slog.New(slog.NewTextHandler(&out, nil))) }()
	// The test program has no helper beside it, so the check says that.
	until(t, "said how the photo helper does", func() bool { return out.count("the photo helper does not work") == 1 })
	if _, err := os.Stat(left); !os.IsNotExist(err) {
		t.Errorf("a waiting file of an earlier run is still there: %v", err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("serve after cancel = %v", err)
	}
}

type permErr struct{}

func (permErr) Error() string             { return "open /Users/someone/Library/Mail: denied" }
func (permErr) MissingPermission() string { return "Full Disk Access" }

func TestLazyStoreRetriesUntilItOpens(t *testing.T) {
	t.Parallel()
	opens := 0
	results := []error{permErr{}, errors.New("open /Users/someone/Library/Mail: no such file"), nil}
	l := newLazy("mail", mcp.Problem("Mail has no data"), func() (int, error) {
		err := results[opens]
		opens++
		return 42, err
	}, slog.New(slog.DiscardHandler))

	if _, err := l.get(); !errors.Is(err, permErr{}) {
		t.Fatalf("first get = %v, want the permission error kept for the permission message", err)
	}
	_, err := l.get()
	var p mcp.Problem
	if !errors.As(err, &p) || strings.Contains(err.Error(), "/Users") {
		t.Fatalf("second get = %v, want the plain problem without the path", err)
	}
	for range 2 {
		if v, err := l.get(); err != nil || v != 42 {
			t.Fatalf("get after open = %v, %v; want 42", v, err)
		}
	}
	if opens != 3 {
		t.Fatalf("opened %d times, want 3: a store that opened is kept", opens)
	}
}

func TestTemporaryFilesGoToTheContainerUnderTheSandbox(t *testing.T) {
	// Sandbox set-up changes TMPDIR too late for Go to see it, so Go's copy names a folder the sandbox forbids.
	container := t.TempDir()
	t.Setenv("TMPDIR", "/var/folders/forbidden")
	if err := useContainerTemp("/Users/example", container); err != nil {
		t.Fatal(err)
	}
	if got := os.TempDir(); got != filepath.Join(container, "tmp") {
		t.Errorf("sandboxed: %q", got)
	}
	t.Setenv("TMPDIR", "/var/folders/own")
	if err := useContainerTemp("/Users/example", "/Users/example"); err != nil {
		t.Fatal(err)
	}
	if got := os.TempDir(); got != "/var/folders/own" {
		t.Errorf("not sandboxed: %q", got)
	}
}

func TestServeStartsInItsOwnTemporaryFolderAndAsksForPermissions(t *testing.T) {
	container, dir := t.TempDir(), t.TempDir()
	tmp := filepath.Join(container, "tmp")
	t.Setenv("HOME", container) // as the App Sandbox does
	t.Setenv("TMPDIR", filepath.Join(dir, "forbidden"))
	stale, kept := filepath.Join(tmp, "icloud-mcp-1"), filepath.Join(tmp, "other")
	for _, p := range []string{stale, kept} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	listen := free.Addr().String()
	_ = free.Close()
	auditLog := filepath.Join(dir, "audit.log")
	if err := os.WriteFile(auditLog, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen:     listen,
		PublicHost: "mcp.example.com",
		Auth:       config.Auth{Mode: config.ModeToken, Token: config.NewSecret(strings.Repeat("example-", 5))},
		AuditLog:   auditLog,
		// Alone, without the drop secret: each door opens by itself.
		UploadSecret: config.NewSecret(strings.Repeat("upload--", 5)),
		Limits: config.Limits{MaxRequestBytes: 1 << 20, MaxResponseBytes: 1 << 20,
			CallTimeoutSeconds: 60, RequestsPerMinute: 60},
	}
	st := starter{
		load: func() (config.Config, error) { return cfg, nil },
		openAudit: func(path string) (*audit.Log, error) {
			return audit.OpenWith(path, func(os.FileInfo) uint32 { return 1 << 18 })
		},
	}

	var events bool
	asked := make(chan struct{})
	p := permissions{
		eventStatus: func() (eventkit.AuthStatus, eventkit.AuthStatus) {
			return eventkit.NotDetermined, eventkit.NotDetermined
		},
		requestEvents:   func(context.Context) error { events = true; return nil },
		contactStatus:   func() contacts.AuthStatus { return contacts.NotDetermined },
		requestContacts: func(context.Context) error { close(asked); return nil },
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, st, p, slog.New(slog.DiscardHandler)) }()
	select {
	case <-asked:
	case err := <-done:
		t.Fatalf("serve ended before it asked for permissions: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("serve never asked for permissions")
	}
	if !events {
		t.Error("calendars and reminders were not asked for")
	}
	if got := os.TempDir(); got != tmp {
		t.Errorf("temporary files go to %s", got)
	}
	if _, err := os.Stat(stale); err == nil {
		t.Error("files of an earlier run are still there")
	}
	if _, err := os.Stat(kept); err != nil {
		t.Error("removed a folder that is not ours")
	}
	for path, want := range map[string]string{"/upload": "create_upload_link", "/drop": `{"error":"not found"}`} {
		req, err := http.NewRequest(http.MethodPost, "http://"+listen+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = cfg.PublicHost
		req.Header.Set("X-Upload-Secret", cfg.UploadSecret.Reveal())
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound || !strings.Contains(string(body), want) {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("serve after cancel = %v", err)
	}
}

func TestSetMemoryLimit(t *testing.T) {
	prev := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(prev) })

	debug.SetMemoryLimit(1 << 40)
	setMemoryLimit(func(string) (string, bool) { return "512MiB", true })
	if got := debug.SetMemoryLimit(-1); got != 1<<40 {
		t.Errorf("limit with GOMEMLIMIT set = %d, want it left alone", got)
	}

	setMemoryLimit(func(string) (string, bool) { return "", false })
	if got := debug.SetMemoryLimit(-1); got != defaultMemoryLimit {
		t.Errorf("limit with GOMEMLIMIT unset = %d, want %d", got, defaultMemoryLimit)
	}

	debug.SetMemoryLimit(1 << 40)
	setMemoryLimit(func(string) (string, bool) { return "", true })
	if got := debug.SetMemoryLimit(-1); got != defaultMemoryLimit {
		t.Errorf("limit with GOMEMLIMIT empty = %d, want %d", got, defaultMemoryLimit)
	}
}
