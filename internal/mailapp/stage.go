package mailapp

import (
	"os"
	"path/filepath"
	"strings"
)

// Stage writes data as a file called name (cleaned) in a fresh 0700 folder
// under base and returns its path and a cleanup that removes the folder. Hand
// cleanup to Mailer.AfterCall so the file outlives the call that attaches it.
func Stage(base, name string, data []byte) (path string, cleanup func(), err error) {
	dir, err := os.MkdirTemp(base, "attach")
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
