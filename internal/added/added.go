// Package added remembers which numbers and addresses Claude put into the contacts, so that a name
// it gave a stranger is not taken for one the person gave.
package added

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// maxNoted keeps the file under 2 MB. At the limit nothing is forgotten: Note refuses.
const maxNoted = 20_000

// Book keeps the SHA-256 of each number and address with the time it was noted, in one file.
type Book struct {
	path string

	mu    sync.Mutex
	noted map[string]time.Time // nil until the file is read
}

// Open gives the book kept in the file at path, which need not exist yet. A file that cannot be
// read makes Note and Since fail until it can.
func Open(path string) *Book { return &Book{path: path} }

// Same reports whether two values are one number or address, however each is written.
func Same(a, b string) bool { return plain(a) == plain(b) }

func plain(value string) string {
	if strings.Contains(value, "@") {
		return strings.ToLower(strings.TrimSpace(value))
	}
	return strings.Map(func(r rune) rune {
		if r < '0' || r > '9' {
			return -1
		}
		return r
	}, value)
}

func key(value string) string {
	sum := sha256.Sum256([]byte(plain(value)))
	return hex.EncodeToString(sum[:])
}

// Note remembers values as put into the contacts by Claude at now. Call it before the contact is
// written, and do not write the contact when it fails.
func (b *Book) Note(now time.Time, values ...string) error {
	if len(values) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.read(); err != nil {
		return err
	}
	noted := maps.Clone(b.noted)
	for _, v := range values {
		noted[key(v)] = now.UTC()
	}
	if len(noted) > maxNoted {
		return errors.New("too many contacts noted")
	}
	if err := b.write(noted); err != nil {
		return fmt.Errorf("contacts noted: %w", err)
	}
	b.noted = noted
	return nil
}

// Since gives when Claude put values into the contacts, the latest time of them, or zero when any
// of them was not put there by Claude.
func (b *Book) Since(values ...string) (time.Time, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.read(); err != nil {
		return time.Time{}, err
	}
	var latest time.Time
	for _, v := range values {
		at, ok := b.noted[key(v)]
		if !ok {
			return time.Time{}, nil
		}
		if at.After(latest) {
			latest = at
		}
	}
	return latest, nil
}

func (b *Book) read() error {
	if b.noted != nil {
		return nil
	}
	noted := map[string]time.Time{}
	raw, err := os.ReadFile(b.path)
	if err == nil {
		err = json.Unmarshal(raw, &noted)
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if err == nil && noted == nil {
		err = errors.New("the file is empty")
	}
	if err != nil {
		return fmt.Errorf("contacts noted: %w", err)
	}
	b.noted = noted
	return nil
}

// write replaces the file in one step, and has it on disk before it returns.
func (b *Book) write(noted map[string]time.Time) error {
	raw, err := json.Marshal(noted)
	if err != nil {
		return err
	}
	tmp := b.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, b.path); err != nil {
		return err
	}
	d, err := os.Open(filepath.Dir(b.path))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
