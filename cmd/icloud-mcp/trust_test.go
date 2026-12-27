package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/access"
)

// Go loads the trusted certificates once a process, so each start is one of its own.
const trustChild = "ICLOUD_MCP_TRUST_CHILD"

func TestTheEnvironmentChangesNoTrust(t *testing.T) {
	if how := os.Getenv(trustChild); how != "" {
		fetchKeysAsTheApp(t, how == "after-main")
		return
	}
	t.Parallel()
	var asked atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) }))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	server.StartTLS()
	t.Cleanup(server.Close)
	dir := t.TempDir()
	file := filepath.Join(dir, "own.pem")
	own := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	if err := os.WriteFile(file, own, 0o600); err != nil {
		t.Fatal(err)
	}

	start := func(how, env string) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestTheEnvironmentChangesNoTrust$")
		cmd.Env = append(os.Environ(), trustChild+"="+how, "TRUST_SERVER="+server.Listener.Addr().String(), env)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s with %s: %v\n%s", how, strings.SplitN(env, "=", 2)[0], err, out)
		}
	}
	for _, env := range []string{"SSL_CERT_FILE=" + file, "SSL_CERT_DIR=" + dir} {
		// Without main the certificate is taken, so a refusal below is main's doing.
		asked.Store(0)
		start("without-main", env)
		if asked.Load() != 1 {
			t.Fatalf("%s: the server was not reached without main", env)
		}
		asked.Store(0)
		start("after-main", env)
		if asked.Load() != 0 {
			t.Errorf("%s: the keys were fetched from a server macOS does not trust", env)
		}
	}
	start("after-main", "GODEBUG=rsa1024min=0")
}

func fetchKeysAsTheApp(t *testing.T, afterMain bool) {
	if afterMain {
		os.Args = []string{"icloud-mcp", "version"}
		main()
		if _, err := rsa.GenerateKey(rand.Reader, 512); err == nil {
			t.Error("GODEBUG from the environment still holds")
		}
	}
	checker, err := access.New(os.Getenv("TRUST_SERVER"), "audience", []string{"alex@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","kid":"first"}`))
	if _, err := checker.Check(context.Background(), header+".e30.AA"); err == nil {
		t.Error("a made-up token got in")
	}
}
