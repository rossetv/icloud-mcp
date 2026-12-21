package attach

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ledongthuc/pdf"
)

// pdfSlots bounds concurrent parses; a timed-out parse keeps its slot until it ends.
var pdfSlots = make(chan struct{}, 2)

const noText = "no text found"

// maxPageStream bounds one page's expanded content stream; a few hundred KB of
// compressed data can otherwise expand to gigabytes before any text is cut.
const maxPageStream = 4 << 20

// pageTooBig reports whether the page's content, once expanded, passes maxPageStream.
// The stream is only counted here, never held.
func pageTooBig(p pdf.Page) bool {
	c := p.V.Key("Contents")
	var parts []pdf.Value
	if c.Kind() == pdf.Array {
		for i := 0; i < c.Len(); i++ {
			parts = append(parts, c.Index(i))
		}
	} else {
		parts = append(parts, c)
	}
	left := int64(maxPageStream)
	for _, v := range parts {
		rd := v.Reader()
		n, _ := io.Copy(io.Discard, io.LimitReader(rd, left+1))
		_ = rd.Close()
		if n > left {
			return true
		}
		left -= n
	}
	return false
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
	done := make(chan struct{})
	// The parser cannot be cancelled, so a stuck goroutine outlives the timeout;
	// MaxPDFBytes keeps what it can hold bounded.
	go func() {
		defer close(done)
		defer func() { <-pdfSlots }()
		defer func() { _ = recover() }()
		r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return
		}
		pages := min(r.NumPage(), lim.MaxPDFPages)
		if r.NumPage() > pages {
			mu.Lock()
			truncated = true
			mu.Unlock()
		}
		for i := 1; i <= pages; i++ {
			page := r.Page(i)
			if pageTooBig(page) {
				mu.Lock()
				truncated = true
				mu.Unlock()
				continue
			}
			text, err := page.GetPlainText(nil)
			if err != nil {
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
