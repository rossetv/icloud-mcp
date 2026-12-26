package mail

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/rossetv/icloud-mcp/internal/attach"
	"github.com/rossetv/icloud-mcp/internal/marker"
	"github.com/rossetv/icloud-mcp/internal/mime"
)

const (
	markerName  = "mail"
	maxThread   = 50
	newSinceAge = 24 * time.Hour
)

// AttachmentInfo describes one attachment of a message.
type AttachmentInfo struct {
	Index     int
	Name      string
	Type      string
	Size      int
	Available bool // the content is stored locally
}

// Message is one message in full.
type Message struct {
	Summary
	Cc            []string
	MessageID     string
	InReplyTo     string
	Text          string
	Truncated     bool
	BodyAvailable bool // the message file is stored locally
	Attachments   []AttachmentInfo
	LinksNotShown int  // addresses in the HTML part that Text does not hold
	LinksCut      bool // not every link could be read, so LinksNotShown may be low
	AttachedMails int  // mails attached to this one, whose text Text does not hold
}

const (
	messageSQL  = summaryColumns + `WHERE m.ROWID = ?1`
	newSinceSQL = summaryColumns + `WHERE COALESCE(m.deleted,0) = 0 AND instr(?1, ',' || m.mailbox || ',') > 0
AND NOT EXISTS(SELECT 1 FROM labels l WHERE l.message_id = m.ROWID AND instr(?5, ',' || l.mailbox_id || ',') > 0)
AND m.ROWID > ?2 AND (m.date_received >= ?3 OR (?6 AND COALESCE(m.read,0) = 0)) ORDER BY m.ROWID ASC LIMIT ?4`
	threadKeysSQL       = `SELECT COALESCE(conversation_id,0), COALESCE(subject,0) FROM messages WHERE ROWID = ?1`
	threadKeysNoConvSQL = `SELECT 0, COALESCE(subject,0) FROM messages WHERE ROWID = ?1`
	threadSQL           = summaryColumns + `WHERE COALESCE(m.deleted,0) = 0
AND (m.ROWID = ?1 OR (?2 > 0 AND m.conversation_id = ?2) OR (?2 <= 0 AND ?3 > 0 AND m.subject = ?3))
ORDER BY m.date_received DESC, m.ROWID DESC LIMIT 50`
	threadNoConvSQL = summaryColumns + `WHERE COALESCE(m.deleted,0) = 0
AND (m.ROWID = ?1 OR (?2 = 0 AND ?3 > 0 AND m.subject = ?3))
ORDER BY m.date_received DESC, m.ROWID DESC LIMIT 50`
)

func (s *Store) summary(ctx context.Context, id int64) (Summary, error) {
	items, err := s.list(ctx, messageSQL, id)
	if err != nil {
		return Summary{}, err
	}
	if len(items) == 0 {
		return Summary{}, ErrNotFound
	}
	return items[0], nil
}

// emlxFile is where a message file was found.
type emlxFile struct {
	path    string
	partial bool
}

// walkCache holds, for one search, the files found by walking a mailbox folder.
type walkCache struct {
	byDir map[string]map[int64]emlxFile
}

// dataFolders returns the folders below Data that hold message id: its
// thousands, one digit per folder, last digit first.
func dataFolders(id int64) []string {
	var out []string
	for n := id / 1000; n > 0; n /= 10 {
		out = append(out, strconv.FormatInt(n%10, 10))
	}
	return out
}

// emlxPath finds the message file of a message and whether it is a partial one.
// c may be nil; pass the same cache for every message of one search.
func (s *Store) emlxPath(ctx context.Context, c *walkCache, id int64, mailboxURL string) (path string, partial bool, err error) {
	account, parts := mailboxParts(mailboxURL)
	if account == "" || account == ".." || len(parts) == 0 {
		return "", false, fs.ErrNotExist
	}
	dir := filepath.Join(s.root, account)
	for _, p := range parts {
		if p == "." || p == ".." || strings.ContainsAny(p, `/\`) {
			return "", false, fs.ErrNotExist
		}
		dir = filepath.Join(dir, p+".mbox")
	}
	if f, ok := directFile(dir, id); ok {
		return f.path, f.partial, nil
	}
	if c == nil {
		c = &walkCache{}
	}
	files, err := c.files(ctx, dir)
	if err != nil {
		return "", false, err
	}
	f, ok := files[id]
	if !ok {
		return "", false, fs.ErrNotExist
	}
	return f.path, f.partial, nil
}

// directFile looks for the file where Mail stores it, below each store folder of dir.
func directFile(dir string, id int64) (emlxFile, bool) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return emlxFile{}, false
	}
	sub := append([]string{"Data"}, dataFolders(id)...)
	name := strconv.FormatInt(id, 10)
	for _, ext := range []string{".emlx", ".partial.emlx"} {
		for _, e := range ents {
			if !e.IsDir() || strings.HasSuffix(e.Name(), ".mbox") {
				continue
			}
			p := filepath.Join(append(append([]string{dir, e.Name()}, sub...), "Messages", name+ext)...)
			if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
				return emlxFile{p, ext == ".partial.emlx"}, true
			}
		}
	}
	return emlxFile{}, false
}

// files walks dir once and maps each message id to its file.
func (c *walkCache) files(ctx context.Context, dir string) (map[int64]emlxFile, error) {
	if m, ok := c.byDir[dir]; ok {
		return m, nil
	}
	m := map[int64]emlxFile{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, werr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if werr != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == "Attachments" || (p != dir && strings.HasSuffix(d.Name(), ".mbox")) {
				return filepath.SkipDir
			}
			return nil
		}
		partial := false
		num, ok := strings.CutSuffix(d.Name(), ".emlx")
		if n, isPartial := strings.CutSuffix(num, ".partial"); ok && isPartial {
			num, partial = n, true
		}
		if !ok {
			return nil
		}
		id, perr := strconv.ParseInt(num, 10, 64)
		if perr != nil {
			return nil
		}
		if old, seen := m[id]; !seen || (old.partial && !partial) {
			m[id] = emlxFile{p, partial}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if c.byDir == nil {
		c.byDir = map[string]map[int64]emlxFile{}
	}
	c.byDir[dir] = m
	return m, nil
}

// readEMLX reads the message in a file; whole is false when the end of it was
// left out, cut short on disk or over the size limit.
func readEMLX(path string) (data []byte, whole bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	return mime.WholeEMLX(f, mime.Limits{})
}

func addrStrings(as []mime.Address) []string {
	var out []string
	for _, a := range as {
		out = append(out, a.String())
	}
	return out
}

// partialFile finds the stored file of parts[i] of a partial message, and its size. Mail names the
// folder by the part's number inside the message, so our "1.2" is its "2"; a lone part is "1" in both.
func partialFile(emlx string, id int64, parts []mime.Part, i int) (string, int, bool) {
	index := parts[i].Index
	for _, p := range parts {
		// Inside an attached message the two numberings differ, and a guess could open another part's file.
		if p.ContentType == "message/rfc822" && strings.HasPrefix(index, p.Index+".") {
			return "", 0, false
		}
	}
	dir := filepath.Join(filepath.Dir(filepath.Dir(emlx)), "Attachments", strconv.FormatInt(id, 10), strings.TrimPrefix(index, "1."))
	ents, err := os.ReadDir(dir)
	if err != nil {
		return "", 0, false
	}
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Size() <= int64(mime.DefaultLimits().MaxAttachmentBytes) {
			return p, int(fi.Size()), true
		}
	}
	return "", 0, false
}

// Message returns one message with its text and attachment list.
func (s *Store) Message(ctx context.Context, id int64) (Message, error) {
	sum, err := s.summary(ctx, id)
	if err != nil {
		return Message{}, err
	}
	out := Message{Summary: sum}
	if out.To, err = s.recipients(ctx, id, 100); err != nil {
		return Message{}, err
	}
	path, partial, err := s.emlxPath(ctx, nil, id, sum.mailboxURL)
	if err != nil {
		return out, nil
	}
	data, whole, err := readEMLX(path)
	if err != nil {
		return out, nil
	}
	msg, err := mime.ParseBytes(data, mime.Limits{})
	if err != nil {
		return out, nil
	}
	out.BodyAvailable = true
	out.Text, out.Truncated = msg.Text, msg.Truncated
	in := mime.Inspect(data)
	out.LinksNotShown, out.LinksCut = in.LinksNotShown(msg.Text), in.LinksCut || !whole
	out.MessageID, out.InReplyTo = msg.MessageID, msg.InReplyTo
	if len(msg.To) > 0 {
		out.To = addrStrings(msg.To)
	}
	out.Cc = addrStrings(msg.Cc)
	for i, p := range msg.Parts {
		avail, size := !p.Missing, p.Size
		if partial {
			// What a partial message holds of an attached mail is not that mail; its file is.
			if p.Stub {
				avail, size = false, 0
			}
			if !avail || p.ContentType == "message/rfc822" {
				if _, n, ok := partialFile(path, id, msg.Parts, i); ok {
					size, avail = n, true
				}
			}
		}
		out.Attachments = append(out.Attachments, AttachmentInfo{Index: i, Name: p.Filename, Type: p.ContentType, Size: size, Available: avail})
	}
	// Mail's own flag, in the summary, can miss an attached mail.
	out.HasAttachments = out.HasAttachments || len(out.Attachments) > 0
	out.AttachedMails = mime.AttachedMails(msg.Parts)
	return out, nil
}

// Thread returns the messages of the same conversation, oldest first, from every mailbox.
func (s *Store) Thread(ctx context.Context, id int64) ([]Summary, error) {
	keys, sql := threadKeysSQL, threadSQL
	conv, subj, err := s.threadKeys(ctx, keys, id)
	if err != nil && ctx.Err() == nil && !errors.Is(err, ErrNotFound) {
		keys, sql = threadKeysNoConvSQL, threadNoConvSQL
		conv, subj, err = s.threadKeys(ctx, keys, id)
	}
	if err != nil {
		return nil, err
	}
	items, err := s.list(ctx, sql, id, conv, subj)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(items)-1; i < j; i, j = i+1, j-1 {
		items[i], items[j] = items[j], items[i]
	}
	return items, nil
}

func (s *Store) threadKeys(ctx context.Context, sql string, id int64) (conv, subj int64, err error) {
	rows, err := s.db.Query(ctx, sql, id)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return 0, 0, err
		}
		return 0, 0, ErrNotFound
	}
	err = rows.Scan(&conv, &subj)
	return conv, subj, err
}

// Raw returns the RFC 5322 bytes of a message.
func (s *Store) Raw(ctx context.Context, id int64) ([]byte, error) {
	sum, err := s.summary(ctx, id)
	if err != nil {
		return nil, err
	}
	path, _, err := s.emlxPath(ctx, nil, id, sum.mailboxURL)
	if err != nil {
		return nil, ErrNotDownloaded
	}
	data, _, err := readEMLX(path)
	return data, err
}

// ErrPartial means the server does not hold the whole original: Mail stores the
// message in its partial form, or the file is cut short or over the size limit.
var ErrPartial = errors.New("message is only partly downloaded")

// The two ways a file of a message can stop short of it; both are ErrPartial.
var (
	ErrCutShort = fmt.Errorf("%w: its file is cut short", ErrPartial)
	ErrTooLarge = fmt.Errorf("%w: it is over the size limit", ErrPartial)
)

// Inspection is where one message came from and where it leads.
type Inspection struct {
	Mailbox  string
	Stored   bool // the server holds a file of the message
	Complete bool // that file is the whole original
	mime.Inspection
}

// Inspect reads the headers, links and remote images of a message. One Mail has
// not downloaded gives only its mailbox.
func (s *Store) Inspect(ctx context.Context, id int64) (Inspection, error) {
	sum, data, cut, partial, err := s.stored(ctx, id)
	if errors.Is(err, ErrNotDownloaded) {
		return Inspection{Mailbox: sum.Mailbox}, nil
	}
	if err != nil {
		return Inspection{}, err
	}
	in := mime.Inspect(data)
	// What the file does not hold may hold more.
	in.LinksCut, in.ImagesCut = in.LinksCut || cut, in.ImagesCut || cut
	return Inspection{Mailbox: sum.Mailbox, Stored: true, Complete: !cut && !partial, Inspection: in}, nil
}

// Original returns a message's bytes as Mail stores them, or ErrPartial rather
// than a copy that is not the whole message.
func (s *Store) Original(ctx context.Context, id int64) ([]byte, error) {
	_, data, cut, partial, err := s.stored(ctx, id)
	switch {
	case err != nil:
		return nil, err
	case partial:
		return nil, ErrPartial
	case cut && len(data) >= mime.DefaultLimits().MaxMessageBytes:
		return nil, ErrTooLarge
	case cut:
		return nil, ErrCutShort
	}
	return data, nil
}

// stored reads the message file of id. cut says that the end of the message is
// not in data, partial that Mail stores it in its partial form.
func (s *Store) stored(ctx context.Context, id int64) (sum Summary, data []byte, cut, partial bool, err error) {
	if sum, err = s.summary(ctx, id); err != nil {
		return sum, nil, false, false, err
	}
	path, partial, err := s.emlxPath(ctx, nil, id, sum.mailboxURL)
	if err != nil {
		if ctx.Err() != nil {
			return sum, nil, false, false, ctx.Err()
		}
		return sum, nil, false, false, ErrNotDownloaded
	}
	data, whole, err := readEMLX(path)
	// Mail builds a partial file from pieces, so it is not the original even
	// when nothing seems to be left out of it.
	return sum, data, !whole, partial, err
}

// part reads attachment index of a message, as listed by Message. The bytes are
// nil when Mail has not downloaded them.
func (s *Store) part(ctx context.Context, msgID int64, index int) ([]byte, mime.Part, error) {
	sum, err := s.summary(ctx, msgID)
	if err != nil {
		return nil, mime.Part{}, err
	}
	path, partial, err := s.emlxPath(ctx, nil, msgID, sum.mailboxURL)
	if err != nil {
		return nil, mime.Part{}, ErrNotDownloaded
	}
	raw, _, err := readEMLX(path)
	if err != nil {
		return nil, mime.Part{}, err
	}
	msg, data, err := mime.ParseAttachment(raw, mime.Limits{}, index)
	if err != nil && !errors.Is(err, mime.ErrTooLarge) {
		return nil, mime.Part{}, err
	}
	if index < 0 || index >= len(msg.Parts) {
		return nil, mime.Part{}, ErrNoAttachment
	}
	part := msg.Parts[index]
	if partial {
		if p, _, ok := partialFile(path, msgID, msg.Parts, index); ok {
			if b, err := os.ReadFile(p); err == nil {
				part.Cut = false // the stored file is not the part that was decoded
				return b, part, nil
			}
		}
		if part.Stub {
			part.Size = 0
			return nil, part, nil
		}
	}
	if err != nil {
		return nil, mime.Part{}, err
	}
	return data, part, nil
}

// AttachmentBytes returns an attachment's content and file name; ErrNotDownloaded
// when Mail does not have the content.
func (s *Store) AttachmentBytes(ctx context.Context, msgID int64, index int) ([]byte, string, error) {
	data, part, err := s.part(ctx, msgID, index)
	if err != nil {
		return nil, "", err
	}
	if data == nil {
		return nil, "", ErrNotDownloaded
	}
	return data, part.Filename, nil
}

// Attachment opens attachment index of a message, as listed by Message.
func (s *Store) Attachment(ctx context.Context, msgID int64, index int) (attach.Result, error) {
	data, part, err := s.part(ctx, msgID, index)
	if err != nil {
		return attach.Result{}, err
	}
	if data == nil {
		return attach.Result{Kind: attach.Other, Name: part.Filename, MIME: part.ContentType, Size: part.Size, Note: "not downloaded"}, nil
	}
	res, err := attach.Open(ctx, data, part.Filename, part.ContentType, attach.DefaultLimits())
	if err == nil && part.Cut {
		res.Note = strings.TrimPrefix(res.Note+"; cut short: it does not decode to its end", "; ")
	}
	return res, err
}

// NewSince returns the messages received since the stored position, oldest
// first, from every mailbox but Sent, Drafts, Trash and Junk (a label counts
// as being in one), and moves the position past what it returned.
func (s *Store) NewSince(ctx context.Context, markers *marker.Store, limit int) (Page, error) {
	limit = clampLimit(limit)
	unlock, err := markers.Lock(ctx, markerName)
	if err != nil {
		return Page{}, err
	}
	defer unlock()
	pos, ok, err := markers.Get(markerName)
	if err != nil {
		return Page{}, err
	}
	boxes, err := s.Mailboxes(ctx)
	if err != nil {
		return Page{}, err
	}
	var ids, skipped []int64
	for _, b := range boxes {
		switch b.Role {
		case RoleSent, RoleDrafts, RoleTrash, RoleJunk:
			skipped = append(skipped, b.ID)
		default:
			ids = append(ids, b.ID)
		}
	}
	if len(ids) == 0 {
		return Page{}, nil
	}
	var after, since int64
	var keepUnread bool // past the first call, unread mail is delivered whatever its date
	var floor time.Time // the marker time that reproduces this query's lower bound
	if ok {
		after, keepUnread = pos.ID, true
		// Mail gives a moved message a new row id but keeps its date, so an old
		// message that was only moved is not new. A moved message is nearly always
		// read, so only a read message older than the window is left out: a late
		// sync gives unread mail new row ids and old dates, and that is delivered.
		// A read message moved within a day may be reported again.
		floor = pos.Time
		// A time ahead of now (stored by a clock that later stepped back) would start the window in the future.
		if now := s.now(); floor.After(now) {
			floor = now
		}
		if !floor.IsZero() {
			since = floor.Add(-newSinceAge).Unix()
		}
	} else {
		floor = s.now()
		since = floor.Add(-newSinceAge).Unix()
		if pos.ID, err = s.NewestID(ctx); err != nil {
			return Page{}, err
		}
	}
	items, err := s.list(ctx, newSinceSQL, idList(ids), after, since, limit+1, idList(skipped), keepUnread)
	if err != nil {
		return Page{}, err
	}
	var page Page
	if len(items) > limit {
		items, page.More = items[:limit], true
	}
	page.Items = items
	if len(items) > 0 {
		// A call cut short may not reach Claude, so the marker must not move past its results.
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		last := items[len(items)-1]
		// With more to come, the time stays put so the next page's window still
		// reaches every message this one left behind.
		next := marker.Position{ID: last.ID}
		if page.More {
			next.Time = floor
		} else {
			// The time never moves back: a late unread message with an old date must not
			// widen the window to weeks, or read mail moved later would be reported again.
			next.Time = pos.Time
			for _, it := range items {
				if it.Date.After(next.Time) {
					next.Time = it.Date
				}
			}
			// A date in the future (a skewed clock) must not set the window ahead of now for good.
			if now := s.now(); next.Time.After(now) {
				next.Time = now
			}
		}
		if err := markers.Set(markerName, next); err != nil {
			return Page{}, err
		}
	} else if !ok {
		// Remembered too, or the next call would again look back only 24 hours.
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		if err := markers.Set(markerName, marker.Position{ID: pos.ID, Time: floor}); err != nil {
			return Page{}, err
		}
	}
	return page, nil
}
