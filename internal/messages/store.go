// Package messages reads the Messages history read-only and sends through the
// Messages app. Text in messages is untrusted data written by others.
package messages

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
	"github.com/rossetv/icloud-mcp/internal/paging"
)

const (
	maxLimit  = 200
	appleBase = 978307200 // 2001-01-01 UTC as Unix seconds
	nanoCut   = 100_000_000_000
)

// ErrCursor means a page cursor was not one this package gave out.
var ErrCursor = errors.New("invalid cursor")

// Store reads chat.db.
type Store struct {
	db   *sqlite.DB
	home string
	unit int64 // database ticks per second
	now  func() time.Time

	// scanContext ends when a search must stop.
	scanContext func(context.Context) (context.Context, context.CancelFunc)

	// Transcribe turns a voice message Apple did not transcribe into text. Nil when no service is set.
	Transcribe func(ctx context.Context, audio []byte) (string, error)

	queries atomic.Int64 // attachment queries run, for tests
}

// Open opens <home>/Library/Messages/chat.db read-only.
func Open(home string) (*Store, error) {
	db, err := sqlite.Open(filepath.Join(home, "Library", "Messages", "chat.db"))
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, home: home, unit: 1_000_000_000, now: time.Now, scanContext: paging.ScanContext}
	var max int64
	rows, err := db.Query(context.Background(), `SELECT COALESCE(MAX(date),0) FROM message`)
	if err == nil {
		if rows.Next() {
			err = rows.Scan(&max)
		} else {
			err = rows.Err()
		}
		rows.Close()
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if max != 0 && max < nanoCut {
		s.unit = 1
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) toTime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	if v > nanoCut || v < -nanoCut {
		return time.Unix(appleBase+v/1_000_000_000, v%1_000_000_000).UTC()
	}
	return time.Unix(appleBase+v, 0).UTC()
}

// fromTime converts t to database ticks, clamping dates too far out to
// represent so the multiplication cannot overflow into a wrong date.
func (s *Store) fromTime(t time.Time) int64 {
	lim := math.MaxInt64/s.unit - 1
	return max(-lim, min(lim, t.Unix()-appleBase))*s.unit + int64(t.Nanosecond())*s.unit/1_000_000_000
}

// position is a message's place in a list, newest first.
type position struct{ ticks, id int64 }

func (p position) cursor() string {
	return paging.Position{At: p.ticks, ID: strconv.FormatInt(p.id, 10)}.Cursor()
}

func parseCursor(c string) (position, error) {
	if c == "" {
		return position{ticks: math.MaxInt64}, nil
	}
	p, err := paging.Parse(c)
	if err != nil {
		return position{}, err
	}
	id, err := strconv.ParseInt(p.ID, 10, 64)
	if err != nil {
		return position{}, paging.ErrCursor
	}
	return position{ticks: p.At, id: id}, nil
}

func clamp(limit int) int {
	if limit <= 0 {
		return 50
	}
	return min(limit, maxLimit)
}

// Chat is one conversation.
type Chat struct {
	ID           int64
	GUID         string
	Name         string // display name, or the participants' handles
	Service      string
	LastActivity time.Time
	Unread       int
}

// ChatPage is a page of chats; Next is empty on the last page.
type ChatPage struct {
	Chats []Chat
	Next  string
}

// Chats lists conversations, newest activity first. cursor is the Next of a
// previous page, or empty.
func (s *Store) Chats(ctx context.Context, limit int, cursor string) (ChatPage, error) {
	limit = clamp(limit)
	offset := 0
	if cursor != "" {
		n, err := strconv.Atoi(cursor)
		if err != nil || n < 0 {
			return ChatPage{}, ErrCursor
		}
		offset = n
	}
	rows, err := s.db.Query(ctx, `SELECT c.ROWID, COALESCE(c.guid,''), COALESCE(c.display_name,''), COALESCE(c.service_name,''),
 COALESCE((SELECT MAX(m.date) FROM chat_message_join j JOIN message m ON m.ROWID=j.message_id WHERE j.chat_id=c.ROWID),0) AS last,
 (SELECT COUNT(*) FROM chat_message_join j JOIN message m ON m.ROWID=j.message_id
   WHERE j.chat_id=c.ROWID AND m.is_from_me=0 AND m.is_read=0 AND COALESCE(m.associated_message_type,0)=0 AND m.item_type=0)
FROM chat c ORDER BY last DESC, c.ROWID DESC LIMIT ? OFFSET ?`, limit+1, offset)
	if err != nil {
		return ChatPage{}, err
	}
	var page ChatPage
	for rows.Next() {
		var c Chat
		var last, unread int64
		if err := rows.Scan(&c.ID, &c.GUID, &c.Name, &c.Service, &last, &unread); err != nil {
			rows.Close()
			return ChatPage{}, err
		}
		c.LastActivity, c.Unread = s.toTime(last), int(unread)
		page.Chats = append(page.Chats, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return ChatPage{}, err
	}
	if len(page.Chats) > limit {
		page.Chats = page.Chats[:limit]
		page.Next = strconv.Itoa(offset + limit)
	}
	for i := range page.Chats {
		if page.Chats[i].Name == "" {
			ids, err := s.participants(ctx, page.Chats[i].ID)
			if err != nil {
				return ChatPage{}, err
			}
			page.Chats[i].Name = strings.Join(ids, ", ")
		}
	}
	return page, nil
}

// ErrNoChat means no chat has that guid.
var ErrNoChat = errors.New("no such chat")

// ChatInfo says who a chat reaches.
type ChatInfo struct {
	Group        bool
	Name         string   // the display name; often empty
	Participants []string // their handles, without the person's own
}

// ChatByGUID looks up one chat by the guid that sending takes.
func (s *Store) ChatByGUID(ctx context.Context, guid string) (ChatInfo, error) {
	rows, err := s.db.Query(ctx, `SELECT ROWID, COALESCE(display_name,'') FROM chat WHERE guid=?`, guid)
	if err != nil {
		return ChatInfo{}, err
	}
	var id int64
	var c ChatInfo
	found := rows.Next()
	if found {
		err = rows.Scan(&id, &c.Name)
	} else {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return ChatInfo{}, err
	}
	if !found {
		return ChatInfo{}, ErrNoChat
	}
	if c.Participants, err = s.participants(ctx, id); err != nil {
		return ChatInfo{}, err
	}
	// One person can have a handle for each service.
	slices.Sort(c.Participants)
	c.Participants = slices.Compact(c.Participants)
	// ";+;" marks a group in a guid; a group everyone else left still is one.
	c.Group = strings.Contains(guid, ";+;") || len(c.Participants) > 1
	return c, nil
}

func (s *Store) participants(ctx context.Context, chatID int64) ([]string, error) {
	rows, err := s.db.Query(ctx, `SELECT h.id FROM chat_handle_join j JOIN handle h ON h.ROWID=j.handle_id WHERE j.chat_id=? ORDER BY h.ROWID`, chatID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Attachment describes a file sent with a message.
type Attachment struct {
	ID        int64
	Name      string
	MIME      string
	Size      int64
	Available bool // the file is on this Mac
}

// Message is one message.
type Message struct {
	ID             int64
	ChatID         int64
	Date           time.Time
	From           string // the sender's handle, or "me"
	Text           string
	Voice          bool   // a voice message
	Transcript     string // what a voice message says, where Apple transcribed it
	HasAttachments bool
	Attachments    []Attachment
	Status         string // for a message from me: one of the Status values; empty otherwise

	pos          position
	unsearchable bool // it has words that cannot be read: a voice message with no transcript, or an odd body
}

// The states of a message sent from this Mac, as Messages records them.
const (
	StatusPending   = "pending"
	StatusSent      = "sent"
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
)

func statusOf(sent, delivered, code int64) string {
	switch {
	case code != 0:
		return StatusFailed
	case delivered != 0:
		return StatusDelivered
	case sent != 0:
		return StatusSent
	}
	return StatusPending
}

// MessagePage is a page of messages, newest first; Next is empty on the last page.
type MessagePage struct {
	Messages []Message
	Next     string
}

const msgSelect = `SELECT m.ROWID, m.date, m.is_from_me, m.text, m.attributedBody, COALESCE(h.id,''),
 COALESCE(m.cache_has_attachments,0), COALESCE((SELECT chat_id FROM chat_message_join WHERE message_id=m.ROWID LIMIT 1),0),
 COALESCE(m.is_sent,0), COALESCE(m.is_delivered,0), COALESCE(m.error,0), COALESCE(m.is_audio_message,0)
FROM message m LEFT JOIN handle h ON h.ROWID=m.handle_id WHERE COALESCE(m.associated_message_type,0)=0 AND m.item_type=0 `

// olderThan goes on from a position, newest first.
const olderThan = `AND (m.date, m.ROWID) < (?, ?) ORDER BY m.date DESC, m.ROWID DESC `

// Messages returns up to limit messages of a chat older than before (or the newest when nil).
// cursor is the Next of a previous page, or empty.
func (s *Store) Messages(ctx context.Context, chatID int64, before *time.Time, limit int, cursor string) (MessagePage, error) {
	limit = clamp(limit)
	cur, err := parseCursor(cursor)
	if err != nil {
		return MessagePage{}, err
	}
	var b any
	if before != nil {
		b = s.fromTime(*before)
	}
	rows, err := s.db.Query(ctx, msgSelect+`AND EXISTS(SELECT 1 FROM chat_message_join j WHERE j.message_id=m.ROWID AND j.chat_id=?)
 AND (? IS NULL OR m.date < ?) `+olderThan+`LIMIT ?`, chatID, b, b, cur.ticks, cur.id, limit+1)
	if err != nil {
		return MessagePage{}, err
	}
	msgs, err := s.scanMessages(rows)
	if err != nil {
		return MessagePage{}, err
	}
	page := MessagePage{Messages: msgs}
	if len(msgs) > limit {
		page.Messages, page.Next = msgs[:limit], msgs[limit-1].pos.cursor()
	}
	return page, s.fillAttachments(ctx, page.Messages)
}

// scanMessages reads and closes rows.
func (s *Store) scanMessages(rows *sqlite.Rows) (msgs []Message, err error) {
	defer rows.Close()
	for rows.Next() {
		m, err := s.scanMessage(rows)
		if err != nil {
			return nil, err
		}
		msgs = append(msgs, m)
	}
	return msgs, rows.Err()
}

func (s *Store) scanMessage(rows *sqlite.Rows) (Message, error) {
	var m Message
	var fromMe, hasAtt, sent, delivered, code, voice int64
	var text sqlite.NullString
	var body []byte
	if err := rows.Scan(&m.ID, &m.pos.ticks, &fromMe, &text, &body, &m.From, &hasAtt, &m.ChatID, &sent, &delivered, &code, &voice); err != nil {
		return Message{}, err
	}
	m.pos.id = m.ID
	m.Date, m.HasAttachments = s.toTime(m.pos.ticks), hasAtt != 0
	if fromMe != 0 {
		m.From, m.Status = "me", statusOf(sent, delivered, code)
	}
	m.Text = text.String
	if m.Text == "" {
		t, ok := decodeAttributedBody(body)
		m.Text, m.unsearchable = t, !ok && len(body) > 0
	}
	m.Text = strings.TrimSpace(strings.ReplaceAll(m.Text, "\uFFFC", ""))
	if m.Voice = voice != 0; m.Voice {
		m.Transcript = voiceTranscript(body)
		m.unsearchable = m.Transcript == ""
	}
	return m, nil
}

// fillAttachments loads the attachments of every message that has some in one query.
func (s *Store) fillAttachments(ctx context.Context, msgs []Message) error {
	at := make(map[int64]int, len(msgs))
	var args []any
	for i := range msgs {
		if msgs[i].HasAttachments {
			at[msgs[i].ID] = i
			args = append(args, msgs[i].ID)
		}
	}
	if len(args) == 0 {
		return nil
	}
	s.queries.Add(1)
	rows, err := s.db.Query(ctx, `SELECT j.message_id, a.ROWID, COALESCE(a.transfer_name,''), COALESCE(a.mime_type,''), COALESCE(a.total_bytes,0), COALESCE(a.filename,'')
FROM attachment a JOIN message_attachment_join j ON j.attachment_id=a.ROWID
WHERE j.message_id IN (?`+strings.Repeat(",?", len(args)-1)+`) ORDER BY a.ROWID`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var a Attachment
		var mid int64
		var filename string
		if err := rows.Scan(&mid, &a.ID, &a.Name, &a.MIME, &a.Size, &filename); err != nil {
			return err
		}
		if a.Name == "" {
			a.Name = filepath.Base(filename)
		}
		a.Available = s.exists(filename)
		i := at[mid]
		msgs[i].Attachments = append(msgs[i].Attachments, a)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("attachments: %w", err)
	}
	return nil
}
