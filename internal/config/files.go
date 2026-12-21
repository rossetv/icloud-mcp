package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// fileCheck says who must own what, so tests can cover each owner case
// without root.
type fileCheck struct {
	uid       uint32 // the service user, who owns the secret files
	configUID uint32 // who owns the config file and its folder: root
	secretDir string // the only folder the secret files may be in
}

func realFileCheck() fileCheck {
	return fileCheck{uid: uint32(os.Getuid()), configUID: 0, secretDir: SecretDir}
}

const (
	secretForbidden = 0o077 // any group or other access
	configForbidden = 0o022 // group or other write
	maxSecretBytes  = 4 << 10
)

// checkInfo refuses anything that is not owned by owner or whose mode has any
// of the forbidden bits; a file must also be a regular file.
func checkInfo(fi fs.FileInfo, owner uint32, forbidden fs.FileMode) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("owner cannot be determined")
	}
	if st.Uid != owner {
		return errors.New("has the wrong owner")
	}
	if fi.Mode().Perm()&forbidden != 0 {
		return fmt.Errorf("mode %04o is too open", fi.Mode().Perm())
	}
	return nil
}

func (c fileCheck) checkFile(fi fs.FileInfo, owner uint32, forbidden fs.FileMode) error {
	if !fi.Mode().IsRegular() {
		return errors.New("must be a regular file")
	}
	return checkInfo(fi, owner, forbidden)
}

// checkDir refuses a folder that is not owned by the config's owner or that
// others can write to, since they could swap the file in it.
func (c fileCheck) checkDir(path string) error {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return errors.New("folder cannot be read")
	}
	if err := checkInfo(fi, c.configUID, configForbidden); err != nil {
		return fmt.Errorf("folder %w", err)
	}
	return nil
}

// inSecretDir reports whether path lies inside the folder the secrets must be in.
func (c fileCheck) inSecretDir(path string) bool {
	return strings.HasPrefix(filepath.Clean(path), c.secretDir+string(filepath.Separator))
}

// readChecked opens path without following a symbolic link, checks the open
// handle and reads at most max bytes from that same handle.
func (c fileCheck) readChecked(path string, owner uint32, forbidden fs.FileMode, max int64) ([]byte, error) {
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
	if err := c.checkFile(fi, owner, forbidden); err != nil {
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
	b, err := c.readChecked(path, c.uid, secretForbidden, maxSecretBytes)
	if err != nil {
		return Secret{}, err
	}
	b = bytes.TrimSuffix(bytes.TrimSuffix(b, []byte("\r\n")), []byte("\n"))
	if len(b) < minLen {
		return Secret{}, fmt.Errorf("must hold at least %d characters", minLen)
	}
	return Secret{string(b)}, nil
}
