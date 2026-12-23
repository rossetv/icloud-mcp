package messages

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"
)

// ErrEmptySearch means there was no text to look for.
var ErrEmptySearch = errors.New("search text is empty")

// maxBlobScan bounds how many text-less messages Search decodes.
const maxBlobScan = 500

// SearchResult holds matches newest first. Partial says messages whose text
// is only in encoded form were not all checked.
type SearchResult struct {
	Messages []Message
	Partial  bool
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

const searchFilter = `AND (? IS NULL OR EXISTS(SELECT 1 FROM chat_message_join j WHERE j.message_id=m.ROWID AND j.chat_id=?))
 AND (? IS NULL OR m.date >= ?) AND (? IS NULL OR m.date < ?) `

// Search finds messages containing text, case-insensitively.
func (s *Store) Search(ctx context.Context, text string, chatID *int64, since, before *time.Time, limit int) (SearchResult, error) {
	if strings.TrimSpace(text) == "" {
		return SearchResult{}, ErrEmptySearch
	}
	limit = clamp(limit)
	var chat, lo, hi any
	if chatID != nil {
		chat = *chatID
	}
	if since != nil {
		lo = s.fromTime(*since)
	}
	if before != nil {
		hi = s.fromTime(*before)
	}
	rows, err := s.db.Query(ctx, msgSelect+searchFilter+`AND m.text LIKE ? ESCAPE '\' ORDER BY m.date DESC, m.ROWID DESC LIMIT ?`,
		chat, chat, lo, lo, hi, hi, "%"+likeEscaper.Replace(text)+"%", limit)
	if err != nil {
		return SearchResult{}, err
	}
	res := SearchResult{}
	if res.Messages, err = s.scanMessages(rows); err != nil {
		return SearchResult{}, err
	}

	rows, err = s.db.Query(ctx, msgSelect+searchFilter+`AND (m.text IS NULL OR m.text = '' OR m.is_audio_message = 1) AND m.attributedBody IS NOT NULL ORDER BY m.date DESC, m.ROWID DESC LIMIT ?`,
		chat, chat, lo, lo, hi, hi, maxBlobScan)
	if err != nil {
		return SearchResult{}, err
	}
	scanned, err := s.scanMessages(rows)
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		res.Partial = true
	case err != nil:
		return SearchResult{}, err
	default:
		res.Partial = len(scanned) >= maxBlobScan
	}
	needle := strings.ToLower(text)
	byText := res.Messages
	for _, m := range scanned {
		if slices.ContainsFunc(byText, func(f Message) bool { return f.ID == m.ID }) {
			continue
		}
		if strings.Contains(strings.ToLower(m.Text), needle) || strings.Contains(strings.ToLower(m.Transcript), needle) {
			res.Messages = append(res.Messages, m)
		}
	}
	sort.SliceStable(res.Messages, func(i, j int) bool {
		a, b := res.Messages[i], res.Messages[j]
		if !a.Date.Equal(b.Date) {
			return a.Date.After(b.Date)
		}
		return a.ID > b.ID
	})
	if len(res.Messages) > limit {
		res.Messages = res.Messages[:limit]
	}
	if ctx.Err() != nil {
		return res, nil
	}
	return res, s.fillAttachments(ctx, res.Messages)
}
