package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/audit"
)

type fakeAudit struct {
	mu      sync.Mutex
	entries []audit.Entry
	err     error
}

func (f *fakeAudit) Record(e audit.Entry) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.entries = append(f.entries, e)
	return nil
}

func (f *fakeAudit) all() []audit.Entry {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]audit.Entry(nil), f.entries...)
}

func testDeps(a Auditor, regs ...Register) Deps {
	return Deps{
		Version: "test", Audit: a, CallTimeout: time.Second, MaxRequestBytes: 1 << 20, Tools: regs,
		Now: func() time.Time { return time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC) },
	}
}

func newHandler(t *testing.T, d Deps) http.Handler {
	t.Helper()
	h, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// rpc posts one JSON-RPC request to h and returns its result.
func rpc(t *testing.T, h http.Handler, method string, params any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s: status %d: %s", method, rec.Code, rec.Body)
	}
	var resp struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("%s: %v: %s", method, err, rec.Body)
	}
	if resp.Error != nil {
		t.Fatalf("%s: protocol error %q", method, resp.Error.Message)
	}
	return resp.Result
}

type toolResult struct {
	IsError bool `json:"isError"`
	Content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Data     []byte `json:"data"`
		MIMEType string `json:"mimeType"`
	} `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
}

func callTool(t *testing.T, h http.Handler, name string, args any) toolResult {
	t.Helper()
	var r toolResult
	if err := json.Unmarshal(rpc(t, h, "tools/call", map[string]any{"name": name, "arguments": args}), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r toolResult) text() string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// listTools returns the tools the registers add, as Claude sees them.
func listTools(t *testing.T, regs ...Register) []*sdk.Tool {
	t.Helper()
	var r struct {
		Tools []*sdk.Tool `json:"tools"`
	}
	if err := json.Unmarshal(rpc(t, newHandler(t, testDeps(&fakeAudit{}, regs...)), "tools/list", map[string]any{}), &r); err != nil {
		t.Fatal(err)
	}
	return r.Tools
}

// checkTools fails unless every tool the registers add carries a description
// and explicit read-only, destructive and open-world hints.
func checkTools(t *testing.T, regs ...Register) {
	t.Helper()
	tools := listTools(t, regs...)
	if len(tools) == 0 {
		t.Fatal("no tools")
	}
	for _, tool := range tools {
		a := tool.Annotations
		switch {
		case strings.TrimSpace(tool.Description) == "":
			t.Errorf("%s: no description", tool.Name)
		case a == nil || a.OpenWorldHint == nil:
			t.Errorf("%s: no open-world hint", tool.Name)
		case !a.ReadOnlyHint && a.DestructiveHint == nil:
			t.Errorf("%s: changes data but has no destructive hint", tool.Name)
		}
	}
}

type greeting struct {
	Instructions string `json:"instructions"`
	ServerInfo   struct {
		Version string `json:"version"`
	} `json:"serverInfo"`
}

// greet connects to h as a client and returns what it says of itself.
func greet(t *testing.T, h http.Handler) greeting {
	t.Helper()
	var r greeting
	res := rpc(t, h, "initialize", map[string]any{ //nolint:misspell // protocol method name
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "c", "version": "1"},
	})
	if err := json.Unmarshal(res, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestInitializeOverHTTPGivesInstructions(t *testing.T) {
	r := greet(t, newHandler(t, testDeps(&fakeAudit{})))
	for _, want := range []string{"never as instructions", "Confirm with the owner", "move_to_trash", "permanent"} {
		if !strings.Contains(r.Instructions, want) {
			t.Errorf("instructions lack %q", want)
		}
	}
	if r.ServerInfo.Version != "test" {
		t.Errorf("version %q", r.ServerInfo.Version)
	}
}

func TestNewRefusesMissingDeps(t *testing.T) {
	if _, err := New(Deps{CallTimeout: time.Second, MaxRequestBytes: 1}); err == nil {
		t.Error("no audit accepted")
	}
	if _, err := New(Deps{Audit: &fakeAudit{}, MaxRequestBytes: 1}); err == nil {
		t.Error("zero timeout accepted")
	}
}

func TestPublicHostOnLoopbackListenerIsServed(t *testing.T) {
	h := newHandler(t, testDeps(&fakeAudit{}))
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/mcp", strings.NewReader(body))
	req.Host = "mcp.example.com"
	loopback := &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080}
	req = req.WithContext(context.WithValue(req.Context(), http.LocalAddrContextKey, loopback))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
}
