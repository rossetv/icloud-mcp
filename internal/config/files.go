package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// fileCheck holds the file system calls and the current user, so tests can
// cover each permission case without root.
type fileCheck struct {
	lstat func(string) (fs.FileInfo, error)
	stat  func(string) (fs.FileInfo, error)
	uid   uint32
}

func realFileCheck() fileCheck {
	return fileCheck{lstat: os.Lstat, stat: os.Stat, uid: uint32(os.Getuid())}
}

const (
	secretForbidden = 0o027 // group write, any other access
	configForbidden = 0o022 // group or other write
)

// check refuses a path that is not a plain regular file owned by root or the
// current user, or whose mode has any of the forbidden bits.
func (c fileCheck) check(path string, forbidden fs.FileMode) error {
	li, err := c.lstat(path)
	if err != nil {
		return errors.New("cannot be read")
	}
	if li.Mode()&fs.ModeSymlink != 0 {
		return errors.New("must not be a symbolic link")
	}
	fi, err := c.stat(path)
	if err != nil {
		return errors.New("cannot be read")
	}
	if !fi.Mode().IsRegular() {
		return errors.New("must be a regular file")
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("owner cannot be determined")
	}
	if st.Uid != 0 && st.Uid != c.uid {
		return errors.New("must be owned by root or the service user")
	}
	if bad := fi.Mode().Perm() & forbidden; bad != 0 {
		return fmt.Errorf("mode %04o is too open", fi.Mode().Perm())
	}
	return nil
}

// readSecret checks a secret file, reads it and trims one trailing newline.
func (c fileCheck) readSecret(path string, minLen int) (Secret, error) {
	if err := c.check(path, secretForbidden); err != nil {
		return Secret{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Secret{}, errors.New("cannot be read")
	}
	v := string(b)
	if len(v) > 0 && v[len(v)-1] == '\n' {
		v = v[:len(v)-1]
	}
	if len(v) < minLen {
		return Secret{}, fmt.Errorf("must hold at least %d characters", minLen)
	}
	return Secret{v}, nil
}
