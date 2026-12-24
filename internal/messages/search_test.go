package messages

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/paging"
)

func TestSearchReachesAnOldMessageBehindManyEncodedOnes(t *testing.T) {
	ms := []msg{{id: 1, chat: 1, handle: 1, body: blob("the needle"), at: base}}
	for i := 2; i <= 1200; i++ {
		ms = append(ms, msg{id: i, chat: 1, handle: 1, body: blob("hay"), at: base.Add(time.Duration(i) * time.Second)})
	}
	s := open(t, newHome(t, 1_000_000_000, "", ms...))
	r, err := s.Search(context.Background(), Query{Text: "Needle"})
	if err != nil || !slices.Equal(ids(r.Messages), []int64{1}) || r.Next != "" {
		t.Fatalf("%v %v next=%q", err, ids(r.Messages), r.Next)
	}
}

// askedCtx answers Err itself, so that a test can end it at any point of a search.
type askedCtx struct {
	context.Context
	err func() error
}

func (c askedCtx) Err() error { return c.err() }

func TestSearchPagesGiveEachMatchOnceWhereverTheTimeRunsOut(t *testing.T) {
	at := func(m int) time.Time { return base.Add(-time.Duration(m) * time.Minute) }
	s := open(t, newHome(t, 1_000_000_000, "",
		msg{id: 1, chat: 1, handle: 1, body: blob("hay"), at: at(1)},
		msg{id: 2, chat: 1, handle: 1, text: "needle", at: at(2)},
		msg{id: 3, chat: 2, handle: 1, body: blob("needle"), at: at(2)},
		msg{id: 4, chat: 1, handle: 1, body: blob("hay"), at: at(2)},
		msg{id: 5, chat: 1, handle: 1, body: blob("NEEDLE"), at: at(2)},
		msg{id: 6, chat: 1, handle: 1, text: "hay", at: at(3)},
		msg{id: 7, chat: 1, handle: 1, body: blob("hay"), at: at(4)},
		msg{id: 8, chat: 2, handle: 1, body: blob("needle"), at: at(5)},
	))
	want := []int64{5, 3, 2, 8}
	emptyPages := 0
	for _, limit := range []int{1, 2, 50} {
		for looks := range 12 {
			t.Run(fmt.Sprintf("limit %d looks %d", limit, looks), func(t *testing.T) {
				s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
					left := looks
					return askedCtx{ctx, func() error {
						if left--; left < 0 {
							return context.DeadlineExceeded
						}
						return nil
					}}, func() {}
				}
				got, cursor := []int64{}, ""
				for range 20 {
					p, err := s.Search(context.Background(), Query{Text: "needle", Limit: limit, Cursor: cursor})
					if errors.Is(err, context.DeadlineExceeded) && looks < 2 {
						return // not even one message was searched, and the call says so
					}
					if err != nil {
						t.Fatal(err)
					}
					if len(p.Messages) == 0 && p.Next != "" {
						emptyPages++
						if pos, err := parseCursor(p.Next); err != nil || !p.SearchedTo.Equal(s.toTime(pos.ticks)) {
							t.Fatalf("searched to %v, but the next page goes on from %+v, %v", p.SearchedTo, pos, err)
						}
					}
					if len(p.Messages) > limit {
						t.Fatalf("%d messages on a page of %d", len(p.Messages), limit)
					}
					got = append(got, ids(p.Messages)...)
					if cursor = p.Next; cursor == "" {
						break
					}
				}
				if cursor != "" || !slices.Equal(got, want) {
					t.Fatalf("got %v, want %v", got, want)
				}
			})
		}
	}
	if emptyPages == 0 {
		t.Error("the time never ran out before a match")
	}
}

func TestSearchCountsTheMessagesWhoseWordsItCannotRead(t *testing.T) {
	const voice = "create trigger voice after insert on message when new.ROWID < 4 begin update message set is_audio_message=1 where ROWID=new.ROWID; end;"
	s := open(t, newHome(t, 1_000_000_000, voice,
		msg{id: 1, chat: 1, handle: 1, body: blob("\uFFFC"), at: base},                          // voice, no transcript
		msg{id: 2, chat: 1, handle: 1, text: "needle", body: blob("needle"), at: base},          // the same, but its text matches
		msg{id: 3, chat: 1, handle: 1, body: voiceBlob("hay"), at: base},                        // voice, transcribed
		msg{id: 4, chat: 1, handle: 1, body: []byte("streamtyped, but not as known"), at: base}, // cannot be decoded
		msg{id: 5, chat: 1, handle: 1, body: blob("\uFFFC"), at: base, att: true},               // a photo
		msg{id: 6, chat: 1, handle: 1, body: blob(""), at: base},
		msg{id: 7, chat: 1, handle: 1, at: base},
	))
	r, err := s.Search(context.Background(), Query{Text: "needle"})
	if err != nil || !slices.Equal(ids(r.Messages), []int64{2}) || r.Unsearched != 2 {
		t.Errorf("%v %v, %d not searched, want 1 and 4", err, ids(r.Messages), r.Unsearched)
	}
}

func TestASearchThatCannotStartOrIsCancelledIsNoEmptyPage(t *testing.T) {
	s := std(t)
	s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 0)
	}
	if p, err := s.Search(context.Background(), Query{Text: "absent"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no time: %+v, %v", p, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	looks := 0
	s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return askedCtx{ctx, func() error {
			if looks++; looks == 3 {
				cancel()
			}
			return ctx.Err()
		}}, func() {}
	}
	if p, err := s.Search(ctx, Query{Text: "absent"}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %+v, %v", p, err)
	}
	if _, err := s.Search(context.Background(), Query{Text: "x", Cursor: "?"}); !errors.Is(err, paging.ErrCursor) {
		t.Errorf("bad cursor: %v", err)
	}
}
