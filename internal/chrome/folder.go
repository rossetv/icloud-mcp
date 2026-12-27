package chrome

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const dirPrefix = "icloud-mcp-find-my-"

// newDir removes what killed sign-ins left in parent and makes the folder for one
// Chrome, locked: the lock says that the folder is in use, and lasts while any
// process holds the file open.
func newDir(parent string) (string, *os.File, error) {
	removeLeftovers(parent)
	dir, err := os.MkdirTemp(parent, dirPrefix) // mode 0700
	if err != nil {
		return "", nil, err
	}
	lock, err := lockDir(dir, syscall.LOCK_EX)
	if err != nil {
		_ = os.Remove(dir)
		return "", nil, err
	}
	return dir, lock, nil
}

// lockDir opens a folder of this user's, following no link, and locks it.
func lockDir(dir string, how int) (*os.File, error) {
	f, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && int(info.Sys().(*syscall.Stat_t).Uid) != os.Getuid() {
		err = errors.New("the folder is another user's")
	}
	if err == nil {
		err = syscall.Flock(int(f.Fd()), how)
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// removeLeftovers deletes the profiles that nobody uses: each may hold a whole
// iCloud session. One that cannot be deleted is tried again the next time.
func removeLeftovers(parent string) {
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), dirPrefix) {
			continue
		}
		dir := filepath.Join(parent, e.Name())
		lock, err := lockDir(dir, syscall.LOCK_EX|syscall.LOCK_NB)
		if err != nil {
			continue
		}
		// An empty one holds nothing, and may be about to be locked by its maker.
		if names, _ := lock.Readdirnames(1); len(names) > 0 {
			_ = os.RemoveAll(dir)
		}
		_ = lock.Close()
	}
}
