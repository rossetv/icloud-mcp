// Package paging holds what the searches that go on from page to page share.
package paging

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"
)

// maxScanTime is the most time one page of a search spends looking.
const maxScanTime = 20 * time.Second

// ErrCursor means a page cursor was not one this server gave out.
var ErrCursor = errors.New("invalid cursor")

// Position is an item's place in a list that is ordered by a number, such as a date, and then by id.
type Position struct {
	At int64  `json:"at"`
	ID string `json:"id"`
}

// Cursor is the position as an opaque string, for the caller to pass back.
func (p Position) Cursor() string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(p.At, 10) + ":" + p.ID))
}

// Parse reads what Cursor made.
func Parse(cursor string) (Position, error) {
	b, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return Position{}, ErrCursor
	}
	at, id, ok := strings.Cut(string(b), ":")
	if !ok {
		return Position{}, ErrCursor
	}
	n, err := strconv.ParseInt(at, 10, 64)
	if err != nil {
		return Position{}, ErrCursor
	}
	return Position{At: n, ID: id}, nil
}

// ScanContext bounds the time one page of a search spends looking: half of what the
// call has left, so that the answer gets back before the call times out.
func ScanContext(ctx context.Context) (context.Context, context.CancelFunc) {
	d := maxScanTime
	if end, ok := ctx.Deadline(); ok {
		d = min(d, time.Until(end)/2)
	}
	return context.WithTimeout(ctx, d)
}
