// Package audit appends one JSON line per tool call to a log the installer
// created. Entries carry ids and counts only, never content.
package audit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
)

const (
	maxItems   = 50
	maxIDRunes = 200
)

// Outcomes of a tool call.
const (
	OutcomeOK      = "ok"
	OutcomeRefused = "refused"
	OutcomeError   = "error"
	OutcomeAsked   = "asked" // a question was put to the person; nothing was done
)

// Entry is what is recorded. It has no field for subjects, addresses, names or text.
type Entry struct {
	Tool       string
	Outcome    string
	ItemIDs    []string
	Recipients int
	Deleted    bool
	Permanent  bool
	// Span is "this" or "all": how many occurrences of a repeating event the call touched.
	Span string
}

type line struct {
	Time       string   `json:"time"`
	Tool       string   `json:"tool"`
	Outcome    string   `json:"outcome"`
	ItemIDs    []string `json:"item_ids,omitempty"`
	Recipients int      `json:"recipients,omitempty"`
	Deleted    bool     `json:"deleted,omitempty"`
	Permanent  bool     `json:"permanent,omitempty"`
	Span       string   `json:"span,omitempty"`
}

// Log is an append-only audit file.
type Log struct {
	mu  sync.Mutex
	f   *os.File
	now func() time.Time
}

// getuid is replaced in tests.
var getuid = os.Getuid

// sfAppend is the system append-only flag: not even the owner can rewrite the file.
const sfAppend = 0x00040000

func systemFlags(fi os.FileInfo) uint32 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Flags
	}
	return 0
}

// Open opens an existing log for appending. It never creates or truncates the
// file, and refuses a symlink, a file that is not regular, one that group or
// others can write, one owned by another user, or one without the system
// append-only flag. The program never rotates the file: the flag forbids
// renaming, and entries are small and hold no content.
func Open(path string) (*Log, error) { return OpenWith(path, systemFlags) }

// OpenWith is Open with another way to read the file's system flags, for tests.
func OpenWith(path string, flagsOf func(os.FileInfo) uint32) (*Log, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("audit log missing: check the audit_log setting")
		}
		return nil, fmt.Errorf("audit log cannot be opened (audit_log setting): %w", err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("audit log must be a regular file (audit_log setting)")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != getuid() {
		_ = f.Close()
		return nil, errors.New("audit log must be owned by the service user (audit_log setting)")
	}
	if fi.Mode().Perm()&0o022 != 0 {
		_ = f.Close()
		return nil, errors.New("audit log must not be writable by others (audit_log setting)")
	}
	if flagsOf(fi)&sfAppend == 0 {
		_ = f.Close()
		return nil, errors.New("audit log is not append-only: run the installer's audit step (chflags sappnd)")
	}
	return &Log{f: f, now: time.Now}, nil
}

// Record writes one line after the action has run. If it returns an error the
// action happened but the trail is incomplete, so the caller reports that instead of refusing.
func (l *Log) Record(e Entry) error {
	ids := make([]string, 0, min(len(e.ItemIDs), maxItems))
	for _, id := range e.ItemIDs {
		if len(ids) == maxItems {
			break
		}
		ids = append(ids, clean(id))
	}
	b, err := json.Marshal(line{
		Time:       l.now().UTC().Format(time.RFC3339),
		Tool:       clean(e.Tool),
		Outcome:    clean(e.Outcome),
		ItemIDs:    ids,
		Recipients: e.Recipients,
		Deleted:    e.Deleted,
		Permanent:  e.Permanent,
		Span:       clean(e.Span),
	})
	if err != nil {
		return err
	}
	b = append(b, '\n')
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.f.Write(b)
	if err == nil && n < len(b) {
		err = errors.New("short write")
	}
	if err != nil {
		return fmt.Errorf("audit write failed: %w", err)
	}
	return nil
}

// Close closes the file.
func (l *Log) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.f.Close()
}

// clean keeps printable runes and caps the length.
func clean(s string) string {
	var b strings.Builder
	n := 0
	for _, r := range s {
		if n == maxIDRunes {
			break
		}
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			n++
		}
	}
	return b.String()
}
