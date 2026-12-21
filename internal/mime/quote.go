package mime

import (
	"strings"
)

const (
	maxQuoteLines = 200
	maxQuoteChars = 20_000
)

// QuoteForReply returns the attribution line and the body of m quoted with
// "> ", capped in lines and characters.
func QuoteForReply(m *Message) string {
	var b strings.Builder
	from := "unknown sender"
	if len(m.From) > 0 {
		from = m.From[0].String()
	}
	if m.Date.IsZero() {
		b.WriteString(from + " wrote:\n")
	} else {
		b.WriteString("On " + m.Date.Format("Mon, 2 Jan 2006 at 15:04") + ", " + from + " wrote:\n")
	}
	text := cutRunes(m.Text, maxQuoteChars)
	lines := strings.Split(text, "\n")
	if len(lines) > maxQuoteLines {
		lines = lines[:maxQuoteLines]
	}
	for _, l := range lines {
		l = strings.TrimRight(l, " \t\r")
		if l == "" {
			b.WriteString(">\n")
		} else {
			b.WriteString("> " + l + "\n")
		}
	}
	return b.String()
}
