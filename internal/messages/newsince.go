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
		now := s.now()
		cond, arg = `m.date >= ?`, s.fromTime(now.Add(-24*time.Hour))
		pos.Time = now
		if pos.ID, err = s.newestID(ctx); err != nil {
			return nil, false, err
		}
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
		last := msgs[len(msgs)-1]
		pos = marker.Position{Time: last.Date, ID: last.ID}
	}
	// A first call that finds nothing is remembered too, or the next one would again look back only 24 hours.
	if len(msgs) > 0 || !ok {
		// A call cut short may not reach Claude, so the marker must not move past its results.
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		if err := markers.Set(markerName, pos); err != nil {
			return nil, false, err
		}
	}
	return msgs, more, nil
}

// newestID is the highest message id, 0 when there are none.
func (s *Store) newestID(ctx context.Context) (id int64, err error) {
	rows, err := s.db.Query(ctx, `SELECT COALESCE(MAX(ROWID),0) FROM message`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	if rows.Next() {
		err = rows.Scan(&id)
	} else {
		err = rows.Err()
	}
	return id, err
}
