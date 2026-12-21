package attach

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/rossetv/icloud-mcp/internal/pdf"
)

// pdfSlots bounds concurrent parses; a timed-out parse keeps its slot until it ends.
var pdfSlots = make(chan struct{}, 2)

const noText = "no text found"

// maxPageStream bounds what one page's streams expand to, together; a few
// hundred KB of compressed data can otherwise expand to gigabytes.
const maxPageStream = 4 << 20

// pageTooBig reports whether the streams text extraction expands for the page
// pass maxPageStream between them: its content and each font's ToUnicode map.
// Form XObjects are left out because extraction never follows Do. The streams
// are only counted here, never held.
func pageTooBig(p pdf.Page) bool {
	c := p.V.Key("Contents")
	var streams []pdf.Value
	if c.Kind() == pdf.Array {
		for i := 0; i < c.Len(); i++ {
			streams = append(streams, c.Index(i))
		}
	} else {
		streams = append(streams, c)
	}
	fonts := p.Resources().Key("Font")
	for _, name := range fonts.Keys() {
		streams = append(streams, fonts.Key(name).Key("ToUnicode"))
	}
	left := int64(maxPageStream)
	for _, v := range streams {
		if v.Kind() != pdf.Stream {
			continue
		}
		n := streamLen(v, left+1)
		if n > left {
			return true
		}
		left -= n
	}
	return false
}

// streamLen counts v's expanded bytes up to limit. A stream the parser cannot
// read counts as empty, since the parser gives up on it too.
func streamLen(v pdf.Value, limit int64) (n int64) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	rd := v.Reader()
	defer func() { _ = rd.Close() }()
	n, _ = io.Copy(io.Discard, io.LimitReader(rd, limit))
	return n
}

func openPDF(ctx context.Context, data []byte, res Result, lim Limits) (Result, error) {
	res.Kind = Text
	if len(data) > lim.MaxPDFBytes {
		res.Kind, res.Note = Other, "PDF too large to read"
		return res, nil
	}
	select {
	case pdfSlots <- struct{}{}:
	default:
		res.Kind, res.Note = Other, "too many documents being read right now; try again shortly"
		return res, nil
	}
	var (
		mu        sync.Mutex
		sb        strings.Builder
		runes     int
		truncated bool
	)
	markTruncated := func() {
		mu.Lock()
		truncated = true
		mu.Unlock()
	}
	done := make(chan struct{})
	// The parser cannot be cancelled, so a stuck goroutine outlives the timeout;
	// MaxPDFBytes keeps what it can hold bounded.
	go func() {
		defer close(done)
		defer func() { <-pdfSlots }()
		// The reader fails, often by panicking, once the document's streams have
		// expanded past its budget; what was read before that is kept.
		defer func() {
			if recover() != nil {
				markTruncated()
			}
		}()
		r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			markTruncated()
			return
		}
		pages := min(r.NumPage(), lim.MaxPDFPages)
		if r.NumPage() > pages {
			markTruncated()
		}
		for i := 1; i <= pages; i++ {
			page := r.Page(i)
			if pageTooBig(page) {
				markTruncated()
				continue
			}
			text, err := page.GetPlainText(nil)
			if err != nil {
				markTruncated()
				return
			}
			mu.Lock()
			cut, over := cutRunes(text, lim.MaxTextChars-runes)
			if over {
				truncated = true
			}
			sb.WriteString(cut)
			runes += utf8.RuneCountInString(cut)
			full := runes >= lim.MaxTextChars
			mu.Unlock()
			if full {
				return
			}
		}
	}()
	timer := time.NewTimer(lim.DecodeTimeout)
	defer timer.Stop()
	timedOut := false
	select {
	case <-done:
	case <-timer.C:
		timedOut = true
	case <-ctx.Done():
		timedOut = true
	}
	mu.Lock()
	defer mu.Unlock()
	res.Text, res.Truncated = sb.String(), truncated
	switch {
	case timedOut:
		res.Truncated = true
		res.Note = "reading the PDF timed out; text may be incomplete"
	case strings.TrimSpace(res.Text) == "":
		res.Text, res.Note = "", noText
	}
	return res, nil
}
