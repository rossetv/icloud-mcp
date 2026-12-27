// Package atomicfile replaces a file so that a reader, also after a crash,
// finds the old contents or the new ones and never a part.
package atomicfile

import (
	"os"
	"path/filepath"
)

// TempPrefix begins the name of the file a write fills before it takes the
// target's place; a killed writer leaves it behind.
const TempPrefix = ".tmp-"

// Write replaces path with data, mode 0600.
func Write(path string, data []byte) error {
	dir := filepath.Dir(path)
	// The temporary file must be beside the target: a rename does not cross volumes.
	tmp, err := os.CreateTemp(dir, TempPrefix+"*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return SyncDir(dir)
}

// SyncDir makes a rename or a removal in dir survive a power cut.
func SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return d.Sync()
}
