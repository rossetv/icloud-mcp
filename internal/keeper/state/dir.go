package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/atomicfile"
)

// getuid is replaced in tests.
var getuid = os.Getuid

// checkDir refuses a folder that anybody but the keeper's own user could enter.
func checkDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("the Find My folder: %w", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || !fi.IsDir() || fi.Mode().Perm() != 0o700 || int(st.Uid) != getuid() {
		return errors.New("the Find My folder has to be a folder of the keeper's user with mode 0700")
	}
	return nil
}

// flock takes the lock of a file in dir; how is as for syscall.Flock. The
// kernel drops it when the process ends, however it ends.
func flock(dir, name string, how int) (release func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), how)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// writeLock is held around every write in dir. A temporary file seen under it
// is a killed writer's, and may hold a login that was since removed.
func writeLock(dir string) (release func(), err error) {
	release, err = flock(dir, "state.lock", syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		release()
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), atomicfile.TempPrefix) {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				release()
				return nil, err
			}
		}
	}
	return release, nil
}

// ErrTaken says that another keeper is running.
var ErrTaken = errors.New("another Find My keeper is running")

// Lock keeps to one keeper at a time, whoever started it.
func Lock(dir string) (release func(), err error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	release, err = flock(dir, "keeper.lock", syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, ErrTaken
	}
	if err != nil {
		return nil, fmt.Errorf("locking the Find My folder: %w", err)
	}
	return release, nil
}
