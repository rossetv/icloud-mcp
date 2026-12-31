package attach

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/rossetv/icloud-mcp/internal/pdf"
)

// pdfSlots bounds concurrent parses; a timed-out parse keeps its slot until it ends.
var pdfSlots = make(chan struct{}, 2)

const (
	noText       = "no text found"
	unreadText   = "the PDF's text could not be read"
	doubtText    = "the PDF is damaged; some of its text may be wrong"
	timedOutText = "reading the PDF timed out; text may be incomplete"
)

// pdfNote is what to say about a PDF's text. failed means that some of the
// document could not be read, damaged that what was read may be wrong.
func pdfNote(empty, timedOut, failed, damaged bool) string {
	switch {
	case timedOut && damaged:
		return timedOutText + "; " + doubtText
	case timedOut:
		return timedOutText
	case empty && (failed || damaged):
		return unreadText
	case empty:
		return noText
	case damaged:
		return doubtText
	}
	return ""
}

// maxPageStream bounds what one page's streams expand to, together; a few
// hundred KB of compressed data can otherwise expand to gigabytes.
const maxPageStream = 4 << 20

// pageTooBig reports whether reading the streams text extraction reads for
// the page costs more than maxPageStream between them: its content and each
// font's ToUnicode map. Form XObjects are left out because extraction never
// follows Do. The streams are only measured here, never held, and the
// measuring is not charged to the document's budget.
func pageTooBig(p pdf.Page) bool {
	left := int64(maxPageStream)
	over := func(v pdf.Value) bool {
		left -= measure(v, left)
		return left < 0
	}
	// Extraction stops at the first entry that is not a stream, so this does too.
	if c := p.V.Key("Contents"); c.Kind() == pdf.Array {
		for i := 0; i < c.Len(); i++ {
			v := c.Index(i)
			if v.Kind() != pdf.Stream {
				break
			}
			if over(v) {
				return true
			}
		}
	} else if c.Kind() == pdf.Stream && over(c) {
		return true
	}
	fonts := p.Resources().Key("Font")
	for _, name := range fonts.Keys() {
		if v := fonts.Key(name).Key("ToUnicode"); v.Kind() == pdf.Stream && over(v) {
			return true
		}
	}
	return false
}

// measure returns what reading v costs, up to limit+1. A stream the parser
// cannot read costs nothing, since the parser gives up on it too.
func measure(v pdf.Value, limit int64) (n int64) {
	defer func() {
		if recover() != nil {
			n = 0
		}
	}()
	return v.Measure(limit)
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
		failed    bool // see pdfNote
		damaged   bool
	)
	markFailed := func() {
		mu.Lock()
		truncated, failed = true, true
		mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, lim.DecodeTimeout)
	defer cancel()
	done := make(chan struct{})
	// The parser stops soon after ctx ends, which ends this goroutine and frees
	// its slot; until then MaxPDFBytes keeps what it can hold bounded.
	go func() {
		defer close(done)
		defer func() { <-pdfSlots }()
		// The reader fails, often by panicking, once the document's streams have
		// expanded past its budget or ctx has ended; what was read is kept.
		defer func() {
			if recover() != nil {
				markFailed()
			}
		}()
		r, err := pdf.NewReaderContext(ctx, bytes.NewReader(data), int64(len(data)))
		if err != nil {
			markFailed()
			return
		}
		if r.NumPage() < 1 {
			markFailed()
			return
		}
		pages := min(r.NumPage(), lim.MaxPDFPages)
		if r.NumPage() > pages {
			mu.Lock()
			truncated = true
			mu.Unlock()
		}
		for i := 1; i <= pages && ctx.Err() == nil; i++ {
			page := r.Page(i)
			if page.V.IsNull() || pageTooBig(page) {
				markFailed()
				continue
			}
			// A page past a bound fails on its own; once the budget is spent,
			// every page after it fails at its first read.
			text, err := page.GetPlainText(nil)
			if err != nil {
				markFailed()
				continue
			}
			mu.Lock()
			damaged = r.Damaged()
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
	timedOut := false
	select {
	case <-done:
	case <-ctx.Done():
		timedOut = true
	}
	mu.Lock()
	defer mu.Unlock()
	res.Text, res.Truncated = sb.String(), truncated || timedOut
	if strings.TrimSpace(res.Text) == "" {
		res.Text = ""
	}
	res.Note = pdfNote(res.Text == "", timedOut, failed, damaged)
	return res, nil
}
