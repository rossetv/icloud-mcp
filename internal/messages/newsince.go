package messages

import (
	"context"
	"time"

	"github.com/rossetv/icloud-mcp/internal/marker"
)

const markerName = "messages"

// NewSince returns messages received since the stored position, oldest first,
// across all chats; the first call covers the last 24 hours. The position
// moves only past what is returned, so More means call again for the rest.
func (s *Store) NewSince(ctx context.Context, markers *marker.Store, limit int) (msgs []Message, more bool, err error) {
	limit = clamp(limit)
	unlock, err := markers.Lock(ctx, markerName)
	if err != nil {
		return nil, false, err
	}
	defer unlock()
	pos, ok, err := markers.Get(markerName)
	if err != nil {
		return nil, false, err
	}
	cond, arg := `m.ROWID > ?`, any(pos.ID)
	if !ok {
		cond, arg = `m.date >= ?`, s.fromTime(s.now().Add(-24*time.Hour))
	}
	rows, err := s.db.Query(ctx, msgSelect+`AND m.is_from_me=0 AND `+cond+` ORDER BY m.ROWID ASC LIMIT ?`, arg, limit+1)
	if err != nil {
		return nil, false, err
	}
	if msgs, err = s.scanMessages(rows); err != nil {
		return nil, false, err
	}
	if len(msgs) > limit {
		msgs, more = msgs[:limit], true
	}
	if err := s.fillAttachments(ctx, msgs); err != nil {
		return nil, false, err
	}
	if len(msgs) > 0 {
		// A call cut short may not reach Claude, so the marker must not move past its results.
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		last := msgs[len(msgs)-1]
		if err := markers.Set(markerName, marker.Position{Time: last.Date, ID: last.ID}); err != nil {
			return nil, false, err
		}
	}
	return msgs, more, nil
}
