package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeInfo struct {
	mode fs.FileMode
	uid  uint32
}

func (f fakeInfo) Name() string       { return "f" }
func (f fakeInfo) Size() int64        { return 0 }
func (f fakeInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeInfo) ModTime() time.Time { return time.Time{} }
func (f fakeInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeInfo) Sys() any           { return &syscall.Stat_t{Uid: f.uid} }

func TestFileCheckSecret(t *testing.T) {
	cases := []struct {
		name string
		info fakeInfo
		want string // empty means accepted
	}{
		{"owner 0600", fakeInfo{0o600, 501}, ""},
		{"root 0640", fakeInfo{0o640, 0}, "owner"},
		{"owner group read", fakeInfo{0o640, 501}, "too open"},
		{"directory", fakeInfo{fs.ModeDir | 0o700, 501}, "regular"},
		{"other user", fakeInfo{0o600, 502}, "owner"},
		{"group write", fakeInfo{0o620, 501}, "too open"},
		{"other read", fakeInfo{0o604, 501}, "too open"},
		{"other write", fakeInfo{0o602, 501}, "too open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := fileCheck{uid: 501}.checkFile(tc.info, 501, secretForbidden)
			if tc.want == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("got %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestFileCheckConfigAllowsGroupReadButNotWrite(t *testing.T) {
	c := fileCheck{uid: 501}
	if err := c.checkFile(fakeInfo{0o644, 501}, 501, configForbidden); err != nil {
		t.Fatalf("0644 refused: %v", err)
	}
	for _, m := range []fs.FileMode{0o664, 0o646} {
		if err := c.checkFile(fakeInfo{m, 501}, 501, configForbidden); err == nil {
			t.Fatalf("mode %o accepted", m)
		}
	}
}

func TestFileCheckMissingFile(t *testing.T) {
	c := realFileCheck()
	if _, err := c.readChecked(filepath.Join(t.TempDir(), "nope"), 0, secretForbidden, 10); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestFileCheckRealSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "t")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "l")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := realFileCheck().readChecked(link, 0, secretForbidden, 10); err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Fatal("symlink accepted")
	}
}

func TestReadSecretTrimsOneLineEndingAndChecksLength(t *testing.T) {
	dir := t.TempDir()
	write := func(content string) string {
		p := filepath.Join(dir, "s")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	long := strings.Repeat("a", 32)
	for _, tc := range []struct{ in, want string }{
		{long + "\n\n", long + "\n"},
		{long + "\r\n", long},
		{long + "\n", long},
		{long + " \t\n", long + " \t"},
	} {
		s, err := realFileCheck().readSecret(write(tc.in), 32)
		if err != nil || s.Reveal() != tc.want {
			t.Fatalf("%q: got %q, %v; want %q", tc.in, s.Reveal(), err, tc.want)
		}
	}
	if _, err := realFileCheck().readSecret(write(long[:31]+"\r\n"), 32); err == nil {
		t.Fatal("short secret accepted")
	}
}

func TestReadCheckedRefusesTooLarge(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(p, []byte(strings.Repeat("a", maxSecretBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := realFileCheck().readSecret(p, 1); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("got %v, want too large", err)
	}
}
