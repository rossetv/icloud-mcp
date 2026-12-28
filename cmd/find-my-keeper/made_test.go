package main

import (
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The keeper holds the login, so what is linked into it is fixed: the standard
// library and these packages of ours, nothing that starts a program and nothing
// that listens.
func TestWhatTheKeeperIsMadeOf(t *testing.T) {
	const module = "github.com/rossetv/icloud-mcp/"
	ours := []string{
		"cmd/find-my-keeper", "internal/findmy", "internal/findmy/login", "internal/findmy/seal",
		"internal/keeper", "internal/keeper/apple", "internal/keeper/history", "internal/keeper/state",
		"internal/atomicfile", "internal/native/door", "internal/native/confine",
		"internal/native/sqlite", "internal/native/sqlitewrite",
	}
	goTool := func(args ...string) []string {
		t.Helper()
		out, err := exec.Command("go", args...).Output()
		if err != nil {
			t.Fatalf("go %v: %v", args, err)
		}
		return strings.Split(strings.TrimSpace(string(out)), "\n")
	}
	for _, line := range goTool("list", "-deps", "-f", "{{.ImportPath}} {{.Standard}}", ".") {
		path, standard, _ := strings.Cut(line, " ")
		if path == "os/exec" || (standard != "true" && !slices.Contains(ours, strings.TrimPrefix(path, module))) {
			t.Errorf("the keeper holds %s", path)
		}
	}
	// net/http is there to ask Apple; a server or a listener must not be.
	program := filepath.Join(t.TempDir(), "keeper")
	goTool("build", "-o", program, ".")
	listens := regexp.MustCompile(` (net\.Listen|net\.\(\*ListenConfig\)|net\.\(\*sysListener\)|net/http\.\(\*Server\)\.Serve)`)
	for _, symbol := range goTool("tool", "nm", program) {
		if listens.MatchString(symbol) {
			t.Errorf("the keeper can listen: %s", symbol)
		}
	}
}
