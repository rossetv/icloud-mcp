package mail

import (
	"context"
	"encoding/base64"
	"runtime"
	"slices"
	"strings"
	"testing"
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
	text, err = s.searchText(ctx, &walkCache{}, items[0], new([]byte))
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
		text, err := s.searchText(ctx, &walkCache{}, it, &buf)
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
