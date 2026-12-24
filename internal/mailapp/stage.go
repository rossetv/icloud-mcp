package mailapp

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// tempPrefix starts the name of every temporary folder made here, so that ClearStale knows them.
const tempPrefix = "icloud-mcp-"

// eventKitCopies matches the folders that EventKit makes, under the name of this program, for its
// own copy of a file it is given to attach.
const eventKitCopies = "TemporaryItems/NSIRD_icloud-mcp_*"

// ClearStale removes the temporary folders under dir that an earlier run was ended before it could
// remove. Call it before any other call here, and only while no other copy of the program runs.
func ClearStale(dir string) error {
	return clearFolders(dir, func(os.FileInfo) bool { return true })
}

// ClearOlder removes the temporary folders under dir that were made more than age before now. A
// staged file that Messages or Calendar reads after the call returned is removed this way.
func ClearOlder(dir string, age time.Duration, now time.Time) error {
	return clearFolders(dir, func(info os.FileInfo) bool { return now.Sub(info.ModTime()) > age })
}

func clearFolders(dir string, old func(os.FileInfo) bool) error {
	if _, err := os.ReadDir(dir); err != nil {
		return err
	}
	var errs []error
	for _, pattern := range []string{tempPrefix + "*", eventKitCopies} {
		found, _ := fs.Glob(os.DirFS(dir), pattern) // fails only on a bad pattern
		for _, name := range found {
			p := filepath.Join(dir, name)
			if info, err := os.Lstat(p); err == nil && info.IsDir() && old(info) {
				errs = append(errs, os.RemoveAll(p))
			}
		}
	}
	return errors.Join(errs...)
}

// Stage writes data as a file called name (cleaned) in a fresh 0700 folder
// under base and returns its path and a cleanup that removes the folder. Hand
// cleanup to Mailer.AfterCall so the file outlives the call that attaches it.
func Stage(base, name string, data []byte) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp(base, tempPrefix)
	if err != nil {
		return "", nil, err
	}
	cleanup = func() { _ = os.RemoveAll(dir) }
	path = filepath.Join(dir, SafeName(name))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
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
