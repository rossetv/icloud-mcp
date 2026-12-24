package messages

import (
	"context"
	"errors"
	"strings"
	"time"
)

// ErrEmptySearch means there was no text to look for.
var ErrEmptySearch = errors.New("search text is empty")

// Query says what Search looks for; a zero field does not filter.
type Query struct {
	Text          string
	ChatID        *int64
	Since, Before *time.Time
	Limit         int
	Cursor        string // the Next of a previous page
}

// SearchPage is one page of matches, newest first.
type SearchPage struct {
	Messages   []Message
	Next       string    // empty once every message was searched
	SearchedTo time.Time // with Next: the date the search got back to
	Unsearched int       // messages without a match that have words the search cannot read
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

const searchSQL = msgSelect + `AND (? IS NULL OR EXISTS(SELECT 1 FROM chat_message_join j WHERE j.message_id=m.ROWID AND j.chat_id=?))
 AND (? IS NULL OR m.date >= ?) AND (? IS NULL OR m.date < ?) ` + olderThan

// Search finds messages containing text, case-insensitively. Most have their text only in an
// encoded form that SQL cannot search, so it reads them one by one, newest first, until the page
// is full, there are no more or its time is up.
func (s *Store) Search(ctx context.Context, q Query) (SearchPage, error) {
	if strings.TrimSpace(q.Text) == "" {
		return SearchPage{}, ErrEmptySearch
	}
	cur, err := parseCursor(q.Cursor)
	if err != nil {
		return SearchPage{}, err
	}
	var chat, lo, hi any
	if q.ChatID != nil {
		chat = *q.ChatID
	}
	if q.Since != nil {
		lo = s.fromTime(*q.Since)
	}
	if q.Before != nil {
		hi = s.fromTime(*q.Before)
	}
	limit, needle := clamp(q.Limit), strings.ToLower(q.Text)
	holds := func(text string) bool { return strings.Contains(strings.ToLower(text), needle) }

	sctx, cancel := s.scanContext(ctx)
	defer cancel()
	rows, err := s.db.Query(sctx, searchSQL, chat, chat, lo, lo, hi, hi, cur.ticks, cur.id)
	if err != nil {
		return SearchPage{}, err
	}
	defer rows.Close()
	var page SearchPage
	reached, finished := cur, false
	for sctx.Err() == nil {
		if !rows.Next() {
			finished = rows.Err() == nil
			break
		}
		if len(page.Messages) == limit {
			break
		}
		m, err := s.scanMessage(rows)
		if err != nil {
			return SearchPage{}, err
		}
		reached = m.pos
		switch {
		case holds(m.Text) || holds(m.Transcript):
			page.Messages = append(page.Messages, m)
		case m.unsearchable:
			page.Unsearched++
		}
	}
	if err := ctx.Err(); err != nil {
		return SearchPage{}, err
	}
	if err := rows.Err(); err != nil && sctx.Err() == nil {
		return SearchPage{}, err
	}
	if !finished {
		if reached == cur {
			return SearchPage{}, sctx.Err() // a page whose cursor stands still would be followed for ever
		}
		page.Next, page.SearchedTo = reached.cursor(), s.toTime(reached.ticks)
	}
	return page, s.fillAttachments(ctx, page.Messages)
}
