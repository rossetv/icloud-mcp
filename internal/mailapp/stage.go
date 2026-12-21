package mailapp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// tempPrefix starts the name of every temporary folder made here, so that ClearStale knows them.
const tempPrefix = "icloud-mcp-"

// ClearStale removes the temporary folders under dir that an earlier run was ended before it could
// remove. Call it before any other call here, and only while no other copy of the program runs.
func ClearStale(dir string) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if e.IsDir() && strings.HasPrefix(e.Name(), tempPrefix) {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// ClearOlder removes the temporary folders under dir that were made more than age before now. A
// staged file Messages reads after the send returned is removed this way.
func ClearOlder(dir string, age time.Duration, now time.Time) error {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), tempPrefix) {
			continue
		}
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) > age {
			errs = append(errs, os.RemoveAll(filepath.Join(dir, e.Name())))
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
	path = filepath.Join(dir, safeName(name))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

func safeName(name string) string {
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
