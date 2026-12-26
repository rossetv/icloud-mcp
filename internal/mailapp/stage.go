package mailapp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/rossetv/icloud-mcp/internal/config"
)

// tempPrefix starts the name of every temporary folder made here, so that ClearStale knows them.
const tempPrefix = "icloud-mcp-"

// copyPrefix starts the name of the folders that EventKit makes for its own copy of a file it is
// given to attach, one for each. The rest of the name is the app's display name.
const copyPrefix = "NSIRD_"

// held are the folders whose call still uses them, which no sweep by age takes.
var held sync.Map

// ClearStale removes the temporary folders under dir that an earlier run was ended before it could
// remove. Call it before any other call here, and only while no other copy of the program runs.
func ClearStale(dir string) error {
	return clearFolders(dir, func(string, os.FileInfo) bool { return true })
}

// ClearOlder removes the temporary folders under dir that were made more than age before now and
// that no call holds. A staged file that Messages or Calendar may read late is removed this way.
func ClearOlder(dir string, age time.Duration, now time.Time) error {
	return clearFolders(dir, func(p string, info os.FileInfo) bool {
		_, busy := held.Load(p)
		return !busy && now.Sub(info.ModTime()) > age
	})
}

// Older lists the temporary folders under dir that were made age or more before now.
func Older(dir string, age time.Duration, now time.Time) []string {
	var old []string
	eachFolder(dir, func(p string, info os.FileInfo) {
		if now.Sub(info.ModTime()) >= age {
			old = append(old, p)
		}
	})
	return old
}

func clearFolders(dir string, old func(string, os.FileInfo) bool) error {
	if _, err := os.ReadDir(dir); err != nil {
		return err
	}
	var errs []error
	eachFolder(dir, func(p string, info os.FileInfo) {
		if old(p, info) {
			errs = append(errs, os.RemoveAll(p))
		}
	})
	return errors.Join(errs...)
}

// ownTemp reports whether the folders of other names under dir are this program's too: it has a
// home of its own, as the App Sandbox gives it, and dir lies in that.
func ownTemp(realHome, home, dir string) bool {
	rel, err := filepath.Rel(home, dir)
	return home != realHome && err == nil && filepath.IsLocal(rel)
}

func eachFolder(dir string, do func(string, os.FileInfo)) {
	patterns := []string{tempPrefix + "*"}
	realHome, err := config.RealHome()
	if home, herr := os.UserHomeDir(); err == nil && herr == nil && ownTemp(realHome, home, dir) {
		patterns = append(patterns, "TemporaryItems/"+copyPrefix+"*")
	}
	for _, pattern := range patterns {
		found, _ := fs.Glob(os.DirFS(dir), pattern) // fails only on a bad pattern
		for _, name := range found {
			p := filepath.Join(dir, name)
			if info, err := os.Lstat(p); err == nil && info.IsDir() {
				do(p, info)
			}
		}
	}
}

// RemoveCopy removes the folder of one copy that EventKit made under dir; path is the copy. A path
// that does not lie in such a folder is left alone.
func RemoveCopy(dir, path string) error {
	folder := filepath.Dir(path)
	if !strings.HasPrefix(filepath.Base(folder), copyPrefix) {
		return nil
	}
	// macOS may name the same place through a symbolic link.
	want, err := filepath.EvalSymlinks(filepath.Join(dir, "TemporaryItems"))
	if err != nil {
		return nil
	}
	if in, err := filepath.EvalSymlinks(filepath.Dir(folder)); err != nil || in != want {
		return nil
	}
	return os.RemoveAll(folder)
}

// Stage writes data as a file called name (cleaned) in a fresh 0700 folder
// under base and returns its path and a cleanup that removes the folder. Hand
// cleanup to Mailer.AfterCall so the file outlives the call that attaches it:
// until cleanup runs, ClearOlder leaves the folder.
func Stage(base, name string, data []byte) (path string, cleanup func(), err error) {
	path, remove, err := StageWith(base, name, func(p string) error { return os.WriteFile(p, data, 0o600) })
	if err != nil {
		return "", nil, err
	}
	dir := filepath.Dir(path)
	held.Store(dir, true)
	return path, func() { held.Delete(dir); remove() }, nil
}

// StageWith is Stage for a file that fill makes at the path it is given. ClearOlder does not wait
// for the cleanup of such a file.
func StageWith(base, name string, fill func(path string) error) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp(base, tempPrefix)
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	path = filepath.Join(dir, SafeName(name))
	if err := fill(path); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

// heldFolder makes an empty folder for Mail to work in, which ClearOlder leaves until the cleanup.
func heldFolder() (dir string, cleanup func(), err error) {
	if dir, err = os.MkdirTemp("", tempPrefix); err != nil {
		return "", nil, err
	}
	held.Store(dir, true)
	return dir, func() { held.Delete(dir); _ = os.RemoveAll(dir) }, nil
}

// SafeName makes name fit to be a file's name: no separators, control characters or leading dots, never empty.
func SafeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '/' || r == '\\' || r == ':' || r < 0x20 || r == 0x7f {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return "attachment"
	}
	return name
}
