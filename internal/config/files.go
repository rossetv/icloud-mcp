package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// fileCheck holds the current user, so tests can cover each owner case
// without root.
type fileCheck struct {
	uid uint32
}

func realFileCheck() fileCheck {
	return fileCheck{uid: uint32(os.Getuid())}
}

const (
	secretForbidden = 0o027 // group write, any other access
	configForbidden = 0o022 // group or other write
	maxSecretBytes  = 4 << 10
)

// checkInfo refuses a file that is not a regular file owned by root or the
// current user, or whose mode has any of the forbidden bits.
func (c fileCheck) checkInfo(fi fs.FileInfo, forbidden fs.FileMode) error {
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

// readChecked opens path without following a symbolic link, checks the open
// handle and reads at most max bytes from that same handle.
func (c fileCheck) readChecked(path string, forbidden fs.FileMode, max int64) ([]byte, error) {
	f, err := os.OpenFile(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errors.New("must not be a symbolic link")
		}
		return nil, errors.New("cannot be read")
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if err := c.checkInfo(fi, forbidden); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, errors.New("cannot be read")
	}
	if int64(len(b)) > max {
		return nil, errors.New("is too large")
	}
	return b, nil
}

// readSecret reads a checked secret file and trims one trailing line ending.
func (c fileCheck) readSecret(path string, minLen int) (Secret, error) {
	b, err := c.readChecked(path, secretForbidden, maxSecretBytes)
	if err != nil {
		return Secret{}, err
	}
	b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\r\n")), []byte("\n"))
	if len(b) < minLen {
		return Secret{}, fmt.Errorf("must hold at least %d characters", minLen)
	}
	return Secret{string(b)}, nil
}
