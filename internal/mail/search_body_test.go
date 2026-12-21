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
	text, err = s.searchText(ctx, &walkCache{}, items[0])
	runtime.ReadMemStats(&after)
	if err != nil || strings.TrimSpace(text) != "the needle is here" {
		t.Fatalf("text %q, %v", text, err)
	}
	// Reading the file costs about its size; decoding the attachment would add that again.
	if got := after.TotalAlloc - before.TotalAlloc; got > uint64(len(raw))*5/2 {
		t.Errorf("searchText allocated %d KB for a %d KB message", got>>10, len(raw)>>10)
	}
}
