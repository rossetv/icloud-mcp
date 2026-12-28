// Package state keeps what the keeper has to remember across its starts: the
// login and what was done with it, sealed in one file, and the keys.
package state

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/rossetv/icloud-mcp/internal/atomicfile"
)

const (
	stateFile = "state"
	// version is the file's first byte, repeated as the sealing's additional data.
	version = 1
)

var (
	// ErrUnreadable is a damaged state, or one sealed with another key.
	ErrUnreadable = errors.New("the Find My state cannot be read")
	// ErrNewer is a state written by a later version.
	ErrNewer = errors.New("the Find My state was written by a newer version")
)

// writeFile is a variable only so that the keeper's tests, which write
// thousands of states, can leave the sync to disk out.
var writeFile = atomicfile.Write

// State is everything of the keeper's that outlives a start.
type State struct {
	ID    string
	Login json.RawMessage `json:",omitempty"` // without omitempty no login reads back as "null"
	// Sealed is the time inside the handover.
	Sealed, Saved time.Time
	// NotBefore is the pause after trouble.
	LastGood, LastCheck, LastAsk, NotBefore time.Time
	Misses                                  int
	// Waiting is a renewal without an answer; only the next check asks Apple.
	Waiting  bool
	Tried    bool
	Renewals []time.Time
	Ended    time.Time
	// Used is the limits' counts, the last 24 hours.
	Used map[string][]Use
}

// Use is one count against a limit.
type Use struct {
	At time.Time
	N  int
	Of string
}

// A State holds the login, so it prints and marshals as a placeholder.
func (State) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte(redacted)) }
func (State) LogValue() slog.Value         { return slog.StringValue(redacted) }
func (State) MarshalText() ([]byte, error) { return []byte(redacted), nil }

// stored is State without those methods: the form that is sealed.
type stored State

// Store is the state file in a folder of the keeper's own.
type Store struct {
	dir  string
	aead cipher.AEAD
}

// Open checks the folder; the file is read by Load.
func Open(dir string, key [32]byte) (*Store, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Store{dir: dir, aead: aead}, nil
}

func (s *Store) path() string { return filepath.Join(s.dir, stateFile) }

// Load gives the state, an empty one when there is none. It needs no lock: the
// file is only ever replaced whole.
func (s *Store) Load() (State, error) {
	raw, err := os.ReadFile(s.path())
	if errors.Is(err, fs.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return State{}, fmt.Errorf("reading the Find My state: %w", err)
	}
	if len(raw) == 0 || raw[0] < version {
		return State{}, ErrUnreadable
	}
	if raw[0] > version {
		return State{}, ErrNewer
	}
	plain, err := s.aead.Open(nil, nil, raw[1:], raw[:1])
	if err != nil {
		return State{}, ErrUnreadable
	}
	var st stored
	if err := json.Unmarshal(plain, &st); err != nil {
		return State{}, ErrUnreadable
	}
	return State(st), nil
}

// Update reads, changes and writes the state with no other writer in between.
// Nothing is written when the state cannot be read or change returns an error.
func (s *Store) Update(change func(*State) error) error {
	release, err := writeLock(s.dir)
	if err != nil {
		return fmt.Errorf("writing the Find My state: %w", err)
	}
	defer release()
	st, err := s.Load()
	if err != nil {
		return err
	}
	if err := change(&st); err != nil {
		return err
	}
	plain, err := json.Marshal(stored(st))
	if err != nil {
		// The encoder's own words may quote the login.
		return errors.New("the Find My state cannot be written: it does not encode")
	}
	head := []byte{version}
	if err := writeFile(s.path(), s.aead.Seal(head, nil, plain, head)); err != nil {
		return fmt.Errorf("writing the Find My state: %w", err)
	}
	return nil
}

// Reset removes a state that cannot be read, a newer version's included, and
// refuses any other: the counts that the limits rest on go with the file.
func (s *Store) Reset() error {
	release, err := writeLock(s.dir)
	if err != nil {
		return fmt.Errorf("removing the Find My state: %w", err)
	}
	defer release()
	if _, err := s.Load(); err == nil {
		return errors.New("the Find My state can be read, so it is not removed")
	} else if !errors.Is(err, ErrUnreadable) && !errors.Is(err, ErrNewer) {
		return err
	}
	if err := os.Remove(s.path()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("removing the Find My state: %w", err)
	}
	if err := atomicfile.SyncDir(s.dir); err != nil {
		return fmt.Errorf("removing the Find My state: %w", err)
	}
	return nil
}
