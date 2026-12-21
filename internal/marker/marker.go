// Package marker stores per-source "since last check" positions on disk.
package marker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

var validName = regexp.MustCompile(`^[a-z0-9-]+$`)

// Position is where the last check stopped: a store-specific increasing id
// (such as a ROWID) and its time.
type Position struct {
	Time time.Time `json:"time"`
	ID   int64     `json:"id"`
}

// Store keeps one file per name in a private directory.
type Store struct {
	dir string
	mu  sync.Mutex

	lockMu sync.Mutex
	locks  map[string]chan struct{}
}

// Lock holds the name's lock until the returned function is called, so that
// one caller's read, query and write of a position finish before another's start.
// It gives up with the context's error if ctx ends while it waits.
func (s *Store) Lock(ctx context.Context, name string) (unlock func(), err error) {
	s.lockMu.Lock()
	if s.locks == nil {
		s.locks = map[string]chan struct{}{}
	}
	l := s.locks[name]
	if l == nil {
		l = make(chan struct{}, 1)
		s.locks[name] = l
	}
	s.lockMu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// getuid is replaced in tests.
var getuid = os.Getuid

// Open creates dir with mode 0700 if it is missing, tightens a wider one to
// 0700, refuses one owned by another user, and removes temp files left by an
// interrupted write.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("marker directory: %w", err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("marker directory: %w", err)
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != getuid() {
		return nil, errors.New("marker directory is not owned by the service user")
	}
	if fi.Mode().Perm() != 0o700 {
		if err := os.Chmod(dir, 0o700); err != nil {
			return nil, fmt.Errorf("marker directory: %w", err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("marker directory: %w", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return &Store{dir: dir}, nil
}

func (s *Store) path(name string) (string, error) {
	if !validName.MatchString(name) {
		return "", errors.New("invalid marker name")
	}
	return filepath.Join(s.dir, name+".json"), nil
}

// Get returns the stored position, or false if none was set. A damaged file is an error.
func (s *Store) Get(name string) (Position, bool, error) {
	p, err := s.path(name)
	if err != nil {
		return Position{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return Position{}, false, nil
	}
	if err != nil {
		return Position{}, false, fmt.Errorf("marker read: %w", err)
	}
	var pos Position
	if err := json.Unmarshal(b, &pos); err != nil {
		return Position{}, false, fmt.Errorf("marker %s is damaged: %w", name, err)
	}
	return pos, true, nil
}

// Set replaces the position atomically.
func (s *Store) Set(name string, pos Position) error {
	p, err := s.path(name)
	if err != nil {
		return err
	}
	b, err := json.Marshal(pos)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("marker write: %w", err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("marker write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("marker write: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("marker write: %w", err)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return fmt.Errorf("marker write: %w", err)
	}
	d, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("marker write: %w", err)
	}
	defer func() { _ = d.Close() }()
	if err := d.Sync(); err != nil {
		return fmt.Errorf("marker write: %w", err)
	}
	return nil
}
