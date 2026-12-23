package messages

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// decodeAttributedBody pulls the plain text out of an NSArchiver typedstream
// blob: the NSString class name is followed by a '+' marker and a
// length-prefixed UTF-8 payload. Best effort; it never panics.
func decodeAttributedBody(b []byte) (string, bool) {
	i := bytes.Index(b, []byte("NSString"))
	if i < 0 {
		return "", false
	}
	rest := b[i+len("NSString"):]
	window := rest
	if len(window) > 12 {
		window = window[:12]
	}
	m := bytes.IndexByte(window, 0x2B)
	if m < 0 || m+1 >= len(rest) {
		return "", false
	}
	return typedString(rest[m+1:])
}

// voiceTranscript pulls Apple's own transcript out of the attributedBody of a
// voice message: the value of one attribute, a string after a few bytes that
// only refer to classes named earlier. Best effort, like decodeAttributedBody.
func voiceTranscript(b []byte) string {
	_, rest, ok := bytes.Cut(b, []byte("IMAudioTranscription"))
	if !ok {
		return ""
	}
	// 0x81 and 0x82 start a length; the bytes above them do not.
	for i := 0; i < len(rest) && i < 12; i++ {
		if rest[i] <= 0x82 {
			s, _ := typedString(rest[i:])
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// typedString reads a length-prefixed UTF-8 string at the start of p.
func typedString(p []byte) (string, bool) {
	if len(p) == 0 {
		return "", false
	}
	var n, skip int
	switch c := p[0]; {
	case c < 0x80:
		n, skip = int(c), 1
	case c == 0x81 && len(p) >= 3:
		n, skip = int(p[1])|int(p[2])<<8, 3
	case c == 0x82 && len(p) >= 5:
		n, skip = int(p[1])|int(p[2])<<8|int(p[3])<<16|int(p[4])<<24, 5
	default:
		return "", false
	}
	if n <= 0 || n > len(p)-skip {
		return "", false
	}
	s := p[skip : skip+n]
	if !utf8.Valid(s) {
		return "", false
	}
	return string(s), true
}
