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

func fakeCheck(lstat, stat fakeInfo) fileCheck {
	return fileCheck{
		lstat: func(string) (fs.FileInfo, error) { return lstat, nil },
		stat:  func(string) (fs.FileInfo, error) { return stat, nil },
		uid:   501,
	}
}

func TestFileCheckSecret(t *testing.T) {
	cases := []struct {
		name  string
		lstat fakeInfo
		stat  fakeInfo
		want  string // empty means accepted
	}{
		{"owner 0600", fakeInfo{0o600, 501}, fakeInfo{0o600, 501}, ""},
		{"root 0640", fakeInfo{0o640, 0}, fakeInfo{0o640, 0}, ""},
		{"symlink", fakeInfo{fs.ModeSymlink | 0o777, 501}, fakeInfo{0o600, 501}, "symbolic link"},
		{"directory", fakeInfo{fs.ModeDir | 0o700, 501}, fakeInfo{fs.ModeDir | 0o700, 501}, "regular"},
		{"other user", fakeInfo{0o600, 502}, fakeInfo{0o600, 502}, "owned by"},
		{"group write", fakeInfo{0o620, 501}, fakeInfo{0o620, 501}, "too open"},
		{"other read", fakeInfo{0o604, 501}, fakeInfo{0o604, 501}, "too open"},
		{"other write", fakeInfo{0o602, 501}, fakeInfo{0o602, 501}, "too open"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := fakeCheck(tc.lstat, tc.stat).check("/x", secretForbidden)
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
	ok := fakeInfo{0o644, 501}
	if err := fakeCheck(ok, ok).check("/x", configForbidden); err != nil {
		t.Fatalf("0644 refused: %v", err)
	}
	for _, m := range []fs.FileMode{0o664, 0o646} {
		i := fakeInfo{m, 501}
		if err := fakeCheck(i, i).check("/x", configForbidden); err == nil {
			t.Fatalf("mode %o accepted", m)
		}
	}
}

func TestFileCheckMissingFile(t *testing.T) {
	c := realFileCheck()
	if err := c.check(filepath.Join(t.TempDir(), "nope"), secretForbidden); err == nil {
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
	if err := realFileCheck().check(link, secretForbidden); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestReadSecretTrimsOneNewlineAndChecksLength(t *testing.T) {
	dir := t.TempDir()
	write := func(content string) string {
		p := filepath.Join(dir, "s")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	long := strings.Repeat("a", 32)
	s, err := realFileCheck().readSecret(write(long+"\n\n"), 32)
	if err != nil || s.Reveal() != long+"\n" {
		t.Fatalf("got %q, %v; want exactly one newline trimmed", s.Reveal(), err)
	}
	if _, err := realFileCheck().readSecret(write(long[:31]+"\n"), 32); err == nil {
		t.Fatal("short secret accepted")
	}
}
