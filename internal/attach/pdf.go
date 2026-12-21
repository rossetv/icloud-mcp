package attach

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/ledongthuc/pdf"
)

// pdfSlots bounds concurrent parses; a timed-out parse keeps its slot until it ends.
var pdfSlots = make(chan struct{}, 2)

const noText = "no text found"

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
			text, err := r.Page(i).GetPlainText(nil)
			if err != nil {
				return
			}
			mu.Lock()
			room := lim.MaxTextChars - runes
			rs := []rune(text)
			if len(rs) > room {
				rs, truncated = rs[:room], true
			}
			sb.WriteString(string(rs))
			runes += len(rs)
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
