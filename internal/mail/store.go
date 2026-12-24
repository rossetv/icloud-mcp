// Package mail reads mail from the Mail app's local store, read-only.
package mail

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
	"github.com/rossetv/icloud-mcp/internal/paging"
)

// ErrNotFound is returned for a message id that is not in the store.
var ErrNotFound = errors.New("message not found")

var (
	// ErrNotDownloaded means the message body is not on this Mac yet.
	ErrNotDownloaded = errors.New("message is not downloaded")
	// ErrNoAttachment means the message has no attachment at that index.
	ErrNoAttachment = errors.New("no such attachment")
)

// Role is the special purpose of a mailbox.
type Role string

const (
	RoleInbox   Role = "inbox"
	RoleSent    Role = "sent"
	RoleDrafts  Role = "drafts"
	RoleTrash   Role = "trash"
	RoleJunk    Role = "junk"
	RoleArchive Role = "archive"
	RoleOther   Role = "other"
)

// Mailbox is one folder of one account.
type Mailbox struct {
	ID      int64
	Account string
	Name    string // decoded path, e.g. "Work/Projects"
	Unread  int64
	Total   int64
	Role    Role
	Local   bool // an On My Mac mailbox, which has a local:// URL and no account
}

// Store reads one Mail data directory.
type Store struct {
	db      *sqlite.DB
	root    string // .../Library/Mail/V<n>
	now     func() time.Time
	maxScan int // messages in one batch of a text search
	// scanContext ends when a text search must stop looking inside bodies.
	scanContext func(context.Context) (context.Context, context.CancelFunc)
}

// Open opens the newest Mail data version under home.
func Open(home string) (*Store, error) {
	base := filepath.Join(home, "Library", "Mail")
	ents, err := os.ReadDir(base)
	if errors.Is(err, fs.ErrPermission) {
		return nil, &sqlite.Error{Kind: sqlite.KindPermission}
	}
	if err != nil {
		return nil, errors.New("mail store not found")
	}
	best := -1
	for _, e := range ents {
		if n, ok := strings.CutPrefix(e.Name(), "V"); ok && e.IsDir() {
			if v, err := strconv.Atoi(n); err == nil && v > best {
				best = v
			}
		}
	}
	if best < 0 {
		return nil, errors.New("mail store not found")
	}
	root := filepath.Join(base, "V"+strconv.Itoa(best))
	db, err := sqlite.Open(filepath.Join(root, "MailData", "Envelope Index"))
	if err != nil {
		return nil, err
	}
	return &Store{db: db, root: root, now: time.Now, maxScan: 200, scanContext: paging.ScanContext}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

const mailboxesSQL = `SELECT ROWID, url, COALESCE(unread_count,0), COALESCE(total_count,0) FROM mailboxes ORDER BY ROWID`

// Mailboxes lists every mailbox.
func (s *Store) Mailboxes(ctx context.Context) ([]Mailbox, error) {
	rows, err := s.db.Query(ctx, mailboxesSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Mailbox
	for rows.Next() {
		var m Mailbox
		var u string
		if err := rows.Scan(&m.ID, &u, &m.Unread, &m.Total); err != nil {
			return nil, err
		}
		m.Account, m.Name, m.Role = parseMailboxURL(u)
		m.Local = isLocalURL(u)
		out = append(out, m)
	}
	return out, rows.Err()
}

// Lookup reads a message's row from the database alone: its mailbox, sender and
// recipients. It never opens the message file, so it costs the same for a message
// of any size. ErrNotFound means the database has no such message.
func (s *Store) Lookup(ctx context.Context, id int64) (Summary, error) {
	sum, err := s.summary(ctx, id)
	if err != nil {
		return Summary{}, err
	}
	if sum.To, err = s.recipients(ctx, id, 100); err != nil {
		return Summary{}, err
	}
	return sum, nil
}

// RecipientCount counts a message's To and Cc rows, however many there are.
// Bcc is left out: it is not stored where it can be read.
func (s *Store) RecipientCount(ctx context.Context, id int64) (int, error) {
	rows, err := s.db.Query(ctx, `SELECT COUNT(*) FROM recipients WHERE message = ?1 AND type IN (0, 1)`, id)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var n int64
	if rows.Next() {
		if err := rows.Scan(&n); err != nil {
			return 0, err
		}
	}
	return int(n), rows.Err()
}

// NewestID is the highest message row id in the database, 0 when it holds none.
func (s *Store) NewestID(ctx context.Context) (int64, error) {
	rows, err := s.db.Query(ctx, `SELECT COALESCE(MAX(ROWID), 0) FROM messages`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var id int64
	if rows.Next() {
		if err := rows.Scan(&id); err != nil {
			return 0, err
		}
	}
	return id, rows.Err()
}

func isLocalURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && strings.EqualFold(u.Scheme, "local")
}

// mailboxParts splits a mailbox URL into account and decoded path components.
func mailboxParts(raw string) (account string, parts []string) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", nil
	}
	for p := range strings.SplitSeq(u.EscapedPath(), "/") {
		if p == "" {
			continue
		}
		if d, err := url.PathUnescape(p); err == nil {
			p = d
		}
		parts = append(parts, p)
	}
	return u.Host, parts
}

func parseMailboxURL(raw string) (account, name string, role Role) {
	account, parts := mailboxParts(raw)
	if len(parts) == 0 {
		return account, "", RoleOther
	}
	return account, strings.Join(parts, "/"), roleOf(parts[len(parts)-1])
}

func roleOf(last string) Role {
	switch strings.ToLower(last) {
	case "inbox":
		return RoleInbox
	case "sent", "sent messages", "sent mail", "sent items":
		return RoleSent
	case "drafts", "draft":
		return RoleDrafts
	case "trash", "deleted messages", "deleted items", "bin":
		return RoleTrash
	case "junk", "spam", "junk e-mail", "junk email":
		return RoleJunk
	case "archive", "archives":
		return RoleArchive
	}
	return RoleOther
}

// idList renders ids as ",1,2," so one constant statement can test membership.
func idList(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	var b strings.Builder
	b.WriteByte(',')
	for _, id := range ids {
		b.WriteString(strconv.FormatInt(id, 10))
		b.WriteByte(',')
	}
	return b.String()
}
