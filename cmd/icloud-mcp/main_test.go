package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/config"
	"github.com/rossetv/icloud-mcp/internal/mcp"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/server"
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
		args       []string
		name, path string
		wantErr    bool
	}{
		{args: nil, name: "serve", path: config.DefaultPath},
		{args: []string{"-config", "/etc/x.json"}, name: "serve", path: "/etc/x.json"},
		{args: []string{"serve", "-config", "/etc/x.json"}, name: "serve", path: "/etc/x.json"},
		{args: []string{"version"}, name: "version", path: config.DefaultPath},
		{args: []string{"request-access"}, wantErr: true},
		{args: []string{"bogus"}, wantErr: true},
		{args: []string{"version", "extra"}, wantErr: true},
		{args: []string{"serve", "extra"}, wantErr: true},
		{args: []string{"serve", "-config", ""}, wantErr: true},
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
			if err != nil || got.name != tt.name || got.configPath != tt.path {
				t.Fatalf("parseArgs(%q) = %+v, %v; want %s %s", tt.args, got, err, tt.name, tt.path)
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
	err := serve(t.Context(), filepath.Join(t.TempDir(), "missing.json"), permissions{}, slog.New(slog.DiscardHandler))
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
	conf, token, auditLog := filepath.Join(dir, "config.json"), filepath.Join(dir, "token"), filepath.Join(dir, "audit.log")
	for p, text := range map[string]string{
		token:    strings.Repeat("example-", 5),
		auditLog: "",
		conf: fmt.Sprintf(`{"listen":%q,"public_host":"mcp.example.com","auth":{"mode":"token","token_file":%q},"audit_log":%q}`,
			listen, token, auditLog),
	} {
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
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
	go func() { done <- serve(ctx, conf, p, slog.New(slog.DiscardHandler)) }()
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
	cancel()
	if err := <-done; err != nil {
		t.Errorf("serve after cancel = %v", err)
	}
}
