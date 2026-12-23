package mail

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rossetv/icloud-mcp/internal/mime"
)

const (
	defaultLimit = 25
	maxLimit     = 100

	// maxScanTime is the most time one search spends inside message bodies.
	maxScanTime = 20 * time.Second
)

// Summary is one message in a list.
type Summary struct {
	ID             int64
	MailboxID      int64
	Mailbox        string
	From           string
	To             []string
	Subject        string
	Date           time.Time
	Unread         bool
	Flagged        bool
	HasAttachments bool
	Snippet        string

	mailboxURL string
}

// Page is one page of results.
type Page struct {
	Items      []Summary
	NextCursor string    // empty on the last page
	Partial    bool      // the text search left older mail for the next page
	SearchedTo time.Time // with Partial: the date the text search got back to
	More       bool      // NewSince: the limit left messages for the next call
}

// Query filters a search; zero fields do not filter.
type Query struct {
	MailboxIDs []int64
	From       string
	To         string
	Subject    string
	Text       string
	Since      time.Time
	Before     time.Time
	Unread     *bool
	Flagged    *bool
	Limit      int
	Cursor     string
}

const summaryColumns = `SELECT m.ROWID, m.mailbox, mb.url, COALESCE(a.address,''), COALESCE(a.comment,''),
	COALESCE(s.subject,''), COALESCE(m.date_received,0), COALESCE(m.read,0), COALESCE(m.flagged,0),
	EXISTS(SELECT 1 FROM attachments t WHERE t.message = m.ROWID), COALESCE(sm.summary,'')
FROM messages m
JOIN mailboxes mb ON mb.ROWID = m.mailbox
LEFT JOIN addresses a ON a.ROWID = m.sender
LEFT JOIN subjects s ON s.ROWID = m.subject
LEFT JOIN summaries sm ON sm.ROWID = m.summary
`

const (
	// ?6: 0 ignore text, 1 require a metadata match, 2 require none.
	searchSQL = summaryColumns + `WHERE COALESCE(m.deleted,0) = 0
AND (?1 = '' OR instr(?1, ',' || m.mailbox || ',') > 0
	OR EXISTS(SELECT 1 FROM labels l WHERE l.message_id = m.ROWID AND instr(?1, ',' || l.mailbox_id || ',') > 0))
AND (?2 = '' OR a.address LIKE ?2 ESCAPE '\' OR a.comment LIKE ?2 ESCAPE '\')
AND (?3 = '' OR EXISTS(SELECT 1 FROM recipients r JOIN addresses ra ON ra.ROWID = r.address
	WHERE r.message = m.ROWID AND (ra.address LIKE ?3 ESCAPE '\' OR ra.comment LIKE ?3 ESCAPE '\')))
AND (?4 = '' OR s.subject LIKE ?4 ESCAPE '\')
AND (?6 = 0 OR (CASE WHEN (s.subject LIKE ?5 ESCAPE '\' OR a.address LIKE ?5 ESCAPE '\'
	OR a.comment LIKE ?5 ESCAPE '\' OR sm.summary LIKE ?5 ESCAPE '\'
	OR EXISTS(SELECT 1 FROM recipients r JOIN addresses ra ON ra.ROWID = r.address
		WHERE r.message = m.ROWID AND (ra.address LIKE ?5 ESCAPE '\' OR ra.comment LIKE ?5 ESCAPE '\')))
	THEN 1 ELSE 2 END) = ?6)
AND m.date_received >= ?7 AND m.date_received < ?8
AND (?9 < 0 OR COALESCE(m.read,0) = ?9)
AND (?10 < 0 OR COALESCE(m.flagged,0) = ?10)
AND (m.date_received < ?11 OR (m.date_received = ?11 AND m.ROWID < ?12))
ORDER BY m.date_received DESC, m.ROWID DESC LIMIT ?13`

	recipientsSQL = `SELECT COALESCE(ra.address,''), COALESCE(ra.comment,'') FROM recipients r
JOIN addresses ra ON ra.ROWID = r.address WHERE r.message = ?1 ORDER BY r.type, r.position LIMIT ?2`
)

func likePattern(s string) string {
	if s == "" {
		return ""
	}
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

func clampLimit(n int) int {
	switch {
	case n <= 0:
		return defaultLimit
	case n > maxLimit:
		return maxLimit
	}
	return n
}

type position struct{ date, id int64 }

// newer reports whether a sorts newer than b (comes first).
func (a position) newer(b position) bool {
	return a.date > b.date || (a.date == b.date && a.id > b.id)
}

func (s Summary) pos() position { return position{s.Date.Unix(), s.ID} }

func encodeCursor(p position) string {
	return base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("%d:%d", p.date, p.id)))
}

// ErrCursor means a page cursor was not one this package gave out.
var ErrCursor = errors.New("invalid cursor")

func decodeCursor(c string) (position, error) {
	if c == "" {
		return position{date: math.MaxInt64}, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return position{}, ErrCursor
	}
	d, i, ok := strings.Cut(string(b), ":")
	if !ok {
		return position{}, ErrCursor
	}
	var p position
	if p.date, err = strconv.ParseInt(d, 10, 64); err != nil {
		return position{}, ErrCursor
	}
	if p.id, err = strconv.ParseInt(i, 10, 64); err != nil {
		return position{}, ErrCursor
	}
	return p, nil
}

// wantFlag maps a filter on a flag to the stored value to match, or -1 for any.
func wantFlag(b *bool, invert bool) int {
	if b == nil {
		return -1
	}
	if *b != invert {
		return 1
	}
	return 0
}

// scanContext bounds the time a search spends inside message bodies: half of what
// the call has left, so that the answer gets back before the call times out.
func scanContext(ctx context.Context) (context.Context, context.CancelFunc) {
	d := maxScanTime
	if end, ok := ctx.Deadline(); ok {
		d = min(d, time.Until(end)/2)
	}
	return context.WithTimeout(ctx, d)
}

// Search lists messages newest first. With Text set it also looks inside the bodies
// of the messages the metadata did not match, in batches from the newest on, until
// there is something to show, nothing is left to search or its time is up.
func (s *Store) Search(ctx context.Context, q Query) (Page, error) {
	limit := clampLimit(q.Limit)
	cur, err := decodeCursor(q.Cursor)
	if err != nil {
		return Page{}, err
	}
	before := int64(math.MaxInt64)
	if !q.Before.IsZero() {
		before = q.Before.Unix()
	}
	var since int64
	if !q.Since.IsZero() {
		since = q.Since.Unix()
	}
	boxes := idList(slices.Clone(q.MailboxIDs))
	run := func(ctx context.Context, mode int, from position, n int) ([]Summary, error) {
		return s.rows(ctx, searchSQL, boxes, likePattern(q.From), likePattern(q.To), likePattern(q.Subject),
			likePattern(q.Text), mode, since, before, wantFlag(q.Unread, true), wantFlag(q.Flagged, false),
			from.date, from.id, n)
	}
	mode := 0
	if q.Text != "" {
		mode = 1
	}
	items, err := run(ctx, mode, cur, limit+1)
	if err != nil {
		return Page{}, err
	}
	var page Page
	var boundary *position
	if q.Text != "" {
		sctx, cancel := s.scanContext(ctx)
		defer cancel()
		scan := bodyScan{needle: strings.ToLower(q.Text), files: &walkCache{}}
		reached, finished := cur, false
		// Anything older than the scan has reached waits: a newer body may still match.
		shown := func(m Summary) bool { return !reached.newer(m.pos()) }
		for !finished && !slices.ContainsFunc(items, shown) {
			cands, err := run(sctx, 2, reached, s.maxScan+1)
			if err != nil && sctx.Err() == nil {
				return Page{}, err
			}
			batch := cands[:min(len(cands), s.maxScan)]
			found, n := s.scanBodies(sctx, &scan, batch)
			items = append(items, found...)
			if n > 0 {
				reached = batch[n-1].pos()
			}
			if err != nil || n < len(batch) {
				break // out of time
			}
			finished = len(batch) == len(cands)
		}
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if !finished {
			if reached == cur {
				return Page{}, sctx.Err() // a page whose cursor stands still would be followed for ever
			}
			items = slices.DeleteFunc(items, func(m Summary) bool { return !shown(m) })
			page.Partial, page.SearchedTo = true, time.Unix(reached.date, 0).UTC()
			boundary = &reached
		}
		sort.Slice(items, func(i, j int) bool { return items[i].pos().newer(items[j].pos()) })
	}
	if len(items) > limit {
		items = items[:limit]
		p := items[limit-1].pos()
		boundary = &p
	}
	if boundary != nil {
		page.NextCursor = encodeCursor(*boundary)
	}
	if err := s.addRecipients(ctx, items); err != nil {
		return Page{}, err
	}
	page.Items = items
	return page, nil
}

// bodyScan is what the batches of one search share.
type bodyScan struct {
	needle string
	files  *walkCache
	buf    []byte
}

// scanBodies returns the messages of batch with the needle in their body, and how
// many were looked at before ctx ended.
func (s *Store) scanBodies(ctx context.Context, scan *bodyScan, batch []Summary) (found []Summary, n int) {
	for i, m := range batch {
		if ctx.Err() != nil {
			return found, i
		}
		text, err := s.searchText(ctx, scan.files, m, &scan.buf)
		if err != nil && ctx.Err() != nil {
			return found, i // cut short, not unreadable
		}
		if err == nil && strings.Contains(strings.ToLower(text), scan.needle) {
			found = append(found, m)
		}
	}
	return found, len(batch)
}

func (s *Store) list(ctx context.Context, sql string, args ...any) ([]Summary, error) {
	out, err := s.rows(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return out, s.addRecipients(ctx, out)
}

// rows is list without the recipients, which take a query for each message.
func (s *Store) rows(ctx context.Context, sql string, args ...any) ([]Summary, error) {
	rows, err := s.db.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	var out []Summary
	for rows.Next() {
		var m Summary
		var addr, name string
		var date, read, flagged, att int64
		if err := rows.Scan(&m.ID, &m.MailboxID, &m.mailboxURL, &addr, &name, &m.Subject, &date, &read, &flagged, &att, &m.Snippet); err != nil {
			rows.Close()
			return nil, err
		}
		_, m.Mailbox, _ = parseMailboxURL(m.mailboxURL)
		m.From = formatAddr(name, addr)
		m.Date = time.Unix(date, 0).UTC()
		m.Unread, m.Flagged, m.HasAttachments = read == 0, flagged != 0, att != 0
		m.Snippet = snippet(m.Snippet)
		out = append(out, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) addRecipients(ctx context.Context, items []Summary) error {
	for i := range items {
		var err error
		if items[i].To, err = s.recipients(ctx, items[i].ID, 3); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) recipients(ctx context.Context, id int64, n int) ([]string, error) {
	rows, err := s.db.Query(ctx, recipientsSQL, id, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var addr, name string
		if err := rows.Scan(&addr, &name); err != nil {
			return nil, err
		}
		out = append(out, formatAddr(name, addr))
	}
	return out, rows.Err()
}

func formatAddr(name, addr string) string {
	switch {
	case name == "":
		return addr
	case addr == "":
		return name
	}
	return name + " <" + addr + ">"
}

func snippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > 200 {
		return string([]rune(s)[:200])
	}
	return s
}

// searchText is a message's body text for a search, read through *buf, which the caller reuses; attachments are not decoded.
func (s *Store) searchText(ctx context.Context, c *walkCache, m Summary, buf *[]byte) (string, error) {
	p, _, err := s.emlxPath(ctx, c, m.ID, m.mailboxURL)
	if err != nil {
		return "", err
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	msg, err := mime.ParseEMLXReuse(f, mime.Limits{TextOnly: true}, buf)
	if err != nil {
		return "", err
	}
	return msg.Text, nil
}
