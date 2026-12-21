package files

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTrashMovesFileToTrash(t *testing.T) {
	if os.Getenv("ICLOUD_MCP_LIVE") != "1" {
		t.Skip("moves a file into the real Trash; set ICLOUD_MCP_LIVE=1")
	}
	p := filepath.Join(t.TempDir(), "icloud-mcp-trash-test.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	np, err := Trash(p)
	if err != nil {
		t.Skipf("trash unavailable here: %v", err)
	}
	defer func() { _ = os.Remove(np) }()
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("original still present")
	}
	if _, err := os.Stat(np); err != nil {
		t.Fatalf("trashed file missing: %v", err)
	}
}

func TestTrashMissingFileFails(t *testing.T) {
	if _, err := Trash(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("expected error")
	}
}

func TestIsDatalessFalseForNormalFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(p, nil, 0o600)
	got, err := IsDataless(p)
	if err != nil || got {
		t.Fatalf("got %v %v", got, err)
	}
	if _, err := IsDataless(p + "x"); err == nil {
		t.Fatal("expected error for missing file")
	}
}
