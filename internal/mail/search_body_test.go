package mail

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSearchTextFindsBodyAndIgnoresAttachments(t *testing.T) {
	zip := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("hidden-word ", 100_000)))
	raw := "From: a@example.com\r\nSubject: s\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\n\r\nthe needle is here\r\n" +
		"--b\r\nContent-Type: application/zip\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=a.zip\r\n\r\n" + zip + "\r\n--b--\r\n"
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "a", raw: raw, date: noon})
	s := f.open()
	ctx := context.Background()

	p, err := s.Search(ctx, Query{Text: "needle"})
	if err != nil || !slices.Equal(ids(p.Items), []int64{1}) {
		t.Fatalf("needle: %v %v", ids(p.Items), err)
	}
	items := p.Items
	var text string
	var after, before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	text, _, err = s.searchText(ctx, &walkCache{}, items[0], new([]byte))
	runtime.ReadMemStats(&after)
	if err != nil || strings.TrimSpace(text) != "the needle is here" {
		t.Fatalf("text %q, %v", text, err)
	}
	// Reading the file costs about its size; decoding the attachment would add that again.
	if got := after.TotalAlloc - before.TotalAlloc; got > uint64(len(raw))*5/2 {
		t.Errorf("searchText allocated %d KB for a %d KB message", got>>10, len(raw)>>10)
	}
}

func TestSearchTextReusesOneReadBufferAcrossCandidates(t *testing.T) {
	body := strings.Repeat("lorem ipsum dolor sit amet\r\n", 18_000) // ~500 KB, past the text cap
	f := newFixture(t, true)
	const n = 10
	for i := int64(1); i <= n; i++ {
		raw := "From: a@example.com\r\nSubject: s\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nmarker" + strings.Repeat("x", int(i)) + "\r\n" + body
		f.add(msg{id: i, subject: "a", raw: raw, date: noon})
	}
	s := f.open()
	ctx := context.Background()
	p, err := s.Search(ctx, Query{Text: "markerxxx"})
	if err != nil || len(p.Items) != n-2 {
		t.Fatalf("search found %d items, %v", len(p.Items), err)
	}
	var texts []string
	var buf []byte
	var after, before runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for _, it := range p.Items {
		text, _, err := s.searchText(ctx, &walkCache{}, it, &buf)
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, text)
	}
	runtime.ReadMemStats(&after)
	// A kept text must not change when the buffer is read into again.
	for i, it := range p.Items {
		if !strings.HasPrefix(texts[i], "marker"+strings.Repeat("x", int(it.ID))+"\n") {
			t.Fatalf("text %d starts %q", it.ID, texts[i][:12])
		}
	}
	// The text is copied twice per candidate (string, cleaned); reading must not add a fresh buffer each time.
	per := (after.TotalAlloc - before.TotalAlloc) / uint64(len(p.Items))
	if limit := uint64(len(body)) * 5 / 2; per > limit {
		t.Errorf("%d KB allocated per candidate for a %d KB body", per>>10, len(body)>>10)
	}
}

func TestSearchTextGoesOnThroughOlderMailUntilItFindsSomething(t *testing.T) {
	f := newFixture(t, true)
	for i := int64(1); i <= 7; i++ {
		f.add(msg{id: i, subject: "s", body: "nothing", date: noon.Add(-time.Duration(i) * time.Hour)})
	}
	f.add(msg{id: 8, subject: "a", body: "the needle is here", date: noon.Add(-8 * time.Hour)})
	f.add(msg{id: 9, subject: "s", body: "nothing", date: noon.Add(-9 * time.Hour)})
	f.add(msg{id: 10, subject: "s", body: "nothing", date: noon.Add(-10 * time.Hour)})
	f.add(msg{id: 11, subject: "s", body: "nothing", date: noon.Add(-11 * time.Hour)})
	f.add(msg{id: 12, subject: "needle in subject", date: noon.Add(-12 * time.Hour)})
	s := f.open()
	s.maxScan = 2
	ctx := context.Background()

	p, err := s.Search(ctx, Query{Text: "needle"})
	if err != nil || !slices.Equal(ids(p.Items), []int64{8}) || !p.Partial || p.NextCursor == "" {
		t.Fatalf("body match: %v partial=%v cursor=%q %v", ids(p.Items), p.Partial, p.NextCursor, err)
	}
	p, err = s.Search(ctx, Query{Text: "needle", Cursor: p.NextCursor})
	if err != nil || !slices.Equal(ids(p.Items), []int64{12}) || p.Partial || p.NextCursor != "" {
		t.Fatalf("subject match: %v partial=%v cursor=%q %v", ids(p.Items), p.Partial, p.NextCursor, err)
	}
	p, err = s.Search(ctx, Query{Text: "absent"})
	if err != nil || len(p.Items) != 0 || p.Partial || p.NextCursor != "" {
		t.Fatalf("no match: %v partial=%v cursor=%q %v", ids(p.Items), p.Partial, p.NextCursor, err)
	}
}

// askedCtx answers Err itself, so that a test can end it at any point of a search.
type askedCtx struct {
	context.Context
	err func() error
}

func (c askedCtx) Err() error { return c.err() }

func TestSearchTextPagesGiveEachMatchOnceWhereverTheTimeRunsOut(t *testing.T) {
	f := newFixture(t, true)
	hour := func(h int) time.Time { return noon.Add(-time.Duration(h) * time.Hour) }
	for _, m := range []msg{
		{id: 1, subject: "s", body: "nothing", date: hour(1)},
		{id: 2, subject: "s", date: hour(1)}, // no file
		{id: 3, subject: "s", body: "needle", elsewhere: true, date: hour(2)},
		{id: 4, subject: "needle", date: hour(2)},
		{id: 5, subject: "s", body: "needle", date: hour(2)},
		{id: 6, subject: "s", body: "nothing", date: hour(2)},
		{id: 7, subject: "s", body: "nothing", date: hour(3)},
		{id: 8, subject: "s", body: "nothing", elsewhere: true, date: hour(3)},
		{id: 9, subject: "s", body: "nothing", date: hour(4)},
		{id: 10, subject: "needle", date: hour(5)},
		{id: 11, subject: "s", body: "needle", date: hour(5)},
		{id: 12, subject: "needle", date: hour(6)},
	} {
		f.add(m)
	}
	s := f.open()
	want := []int64{5, 4, 3, 11, 10, 12}
	emptyPages := 0
	const enough = 30 // looks that always get past a message, even one Mail filed elsewhere
	for _, limit := range []int{1, 25} {
		for _, batch := range []int{1, 3} {
			for looks := range 40 {
				t.Run(fmt.Sprintf("limit %d batch %d looks %d", limit, batch, looks), func(t *testing.T) {
					s.maxScan = batch
					var left int
					s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
						left = looks
						return askedCtx{ctx, func() error {
							if left--; left < 0 {
								return context.DeadlineExceeded
							}
							return nil
						}}, func() {}
					}
					var got []int64
					cursor := ""
					for range 20 {
						p, err := s.Search(context.Background(), Query{Text: "needle", Limit: limit, Cursor: cursor})
						if errors.Is(err, context.DeadlineExceeded) && looks < enough {
							return // not even one message was searched, and the call says so
						}
						if err != nil {
							t.Fatal(err)
						}
						if len(p.Items) == 0 && p.NextCursor != "" {
							emptyPages++
							if left >= 0 || !p.Partial {
								t.Fatalf("an empty page with time left, partial=%v", p.Partial)
							}
							if at, err := decodeCursor(p.NextCursor); err != nil || p.SearchedTo.Unix() != at.date {
								t.Fatalf("searched to %v, but the next page goes on from %v, %v", p.SearchedTo, time.Unix(at.date, 0).UTC(), err)
							}
						}
						if len(p.Items) > limit {
							t.Fatalf("%d messages on a page of %d", len(p.Items), limit)
						}
						got = append(got, ids(p.Items)...)
						if cursor = p.NextCursor; cursor == "" {
							break
						}
					}
					if cursor != "" || !slices.Equal(got, want) {
						t.Fatalf("got %v, want %v", got, want)
					}
				})
			}
		}
	}
	if emptyPages == 0 {
		t.Error("the time never ran out before a match")
	}
}

func TestSearchTextFindsAMessageThatStartsToMatchDuringTheSearch(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "s", body: "nothing", date: noon})
	f.add(msg{id: 2, subject: "s", body: "nothing", date: noon.Add(-time.Hour)})
	s := f.open()
	s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		f.run("UPDATE summaries SET summary = 'about the needle' WHERE ROWID = 2;")
		return scanContext(ctx)
	}
	p, err := s.Search(context.Background(), Query{Text: "needle"})
	if err != nil || !slices.Equal(ids(p.Items), []int64{2}) {
		t.Errorf("got %v %v", ids(p.Items), err)
	}
}

func TestSearchTextCountsTheMessagesItCouldNotSearchInFull(t *testing.T) {
	head := "From: a@example.com\r\nSubject: s\r\nContent-Type: "
	long := strings.Repeat("lorem ipsum dolor sit amet\r\n", 8_500) // past the text cap
	f := newFixture(t, true)
	for i, m := range []msg{
		{subject: "no file"},
		{subject: "cut", body: long + "needle"},
		{subject: "cut before its text", raw: head + "text/html\r\n\r\n<p>hello</p><style>" + strings.Repeat("p{} ", 250_000) + "</style><p>needle</p>\r\n"},
		{subject: "text not downloaded", partial: true, raw: head + "text/plain\r\n\r\n"},
		{subject: "more parts than are read", raw: head + "multipart/mixed; boundary=b\r\n\r\n" +
			strings.Repeat("--b\r\n\r\nhello\r\n", 250) + "--b\r\n\r\nneedle\r\n--b--\r\n"},
		{subject: "whole", body: "nothing"},
		{subject: "long, with the word at its start", body: "needle " + long},
	} {
		m.id, m.date = int64(i+1), noon.Add(-time.Duration(i)*time.Hour)
		f.add(m)
	}
	s := f.open()
	s.maxScan = 2
	ctx := context.Background()

	p, err := s.Search(ctx, Query{Text: "needle"})
	if err != nil || !slices.Equal(ids(p.Items), []int64{7}) || p.Unsearched != 5 {
		t.Errorf("a page with a match: %v, %d not searched in full, %v", ids(p.Items), p.Unsearched, err)
	}
	p, err = s.Search(ctx, Query{Text: "absent"})
	if err != nil || len(p.Items) != 0 || p.Partial || p.Unsearched != 6 {
		t.Errorf("no match: %v, %d not searched in full, partial=%v, %v", ids(p.Items), p.Unsearched, p.Partial, err)
	}
}

func TestSearchTextTimeAlsoEndsTheDatabaseQuery(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, subject: "s", body: "needle", date: noon})
	// Asking whether a message has a label never ends.
	f.sql.WriteString(`DROP TABLE labels; CREATE VIEW labels AS
WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x+1 FROM c) SELECT x AS message_id, x AS mailbox_id FROM c WHERE x < 0;`)
	s := f.open()
	s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, 10*time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := s.Search(ctx, Query{Text: "needle", MailboxIDs: []int64{6}})
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		t.Errorf("err = %v, and the call's own time: %v", err, ctx.Err())
	}
}

func TestSearchTextStopsWhenTheCallIsCancelled(t *testing.T) {
	f := newFixture(t, true)
	for i := int64(1); i <= 3; i++ {
		f.add(msg{id: i, subject: "s", body: "nothing", date: noon.Add(-time.Duration(i) * time.Hour)})
	}
	s := f.open()
	s.maxScan = 1
	ctx, cancel := context.WithCancel(context.Background())
	looks := 0
	s.scanContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return askedCtx{ctx, func() error {
			if looks++; looks == 3 { // the first message was searched by now
				cancel()
			}
			return ctx.Err()
		}}, func() {}
	}
	if p, err := s.Search(ctx, Query{Text: "needle"}); !errors.Is(err, context.Canceled) || looks > 5 {
		t.Errorf("got a page %+v, %v, after %d looks", p, err, looks)
	}
}

func TestSearchTextTimeIsHalfOfWhatTheCallHasLeftUpToACeiling(t *testing.T) {
	for left, want := range map[time.Duration]time.Duration{
		0:                20 * time.Second, // no deadline
		10 * time.Second: 5 * time.Second,
		time.Minute:      20 * time.Second,
		10 * time.Minute: 20 * time.Second,
	} {
		ctx, cancel := context.Background(), context.CancelFunc(func() {})
		if left > 0 {
			ctx, cancel = context.WithTimeout(ctx, left)
		}
		sctx, stop := scanContext(ctx)
		end, _ := sctx.Deadline()
		if got := time.Until(end); got > want || got < want-time.Second {
			t.Errorf("a call with %v left scans for %v, want %v", left, got, want)
		}
		stop()
		cancel()
	}
}
