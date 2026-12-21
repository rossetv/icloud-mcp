// Package attach turns untrusted attachment and file bytes into something
// safe to show: bounded text, or a shrunk image. Only pure-Go decoders are used.
package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// Kind says how a Result is to be shown.
type Kind string

const (
	Text  Kind = "text"
	Image Kind = "image"
	Other Kind = "other"
)

// Limits bound every decode. All fields must be positive.
type Limits struct {
	MaxTextChars  int // runes of text returned
	MaxPDFPages   int
	MaxPDFBytes   int // PDFs larger than this are not parsed
	MaxPixels     int // width*height above this is refused before decoding
	MaxImageSide  int // long side of a returned image
	MaxImageBytes int // encoded size of a returned image
	DecodeTimeout time.Duration
}

// DefaultLimits returns the limits used unless a caller knows better.
func DefaultLimits() Limits {
	return Limits{
		MaxTextChars:  100_000,
		MaxPDFPages:   50,
		MaxPDFBytes:   20 << 20,
		MaxPixels:     40_000_000,
		MaxImageSide:  1568,
		MaxImageBytes: 3_500_000,
		DecodeTimeout: 10 * time.Second,
	}
}

// Result is what Open found in the bytes.
type Result struct {
	Kind      Kind
	Text      string
	Truncated bool
	Bytes     []byte
	MIME      string
	Name      string
	Size      int
	Note      string
}

var errLimits = errors.New("limits must all be positive")

func (l Limits) valid() bool {
	return l.MaxTextChars > 0 && l.MaxPDFPages > 0 && l.MaxPDFBytes > 0 && l.MaxPixels > 0 &&
		l.MaxImageSide > 0 && l.MaxImageBytes > 0 && l.DecodeTimeout > 0
}

// Open decodes data by what it really is, not by its name or declared type.
// Hostile input yields an error or an Other result, never a panic.
func Open(ctx context.Context, data []byte, name, declaredType string, lim Limits) (res Result, err error) {
	if !lim.valid() {
		return Result{}, errLimits
	}
	defer func() {
		if r := recover(); r != nil {
			res, err = Result{}, errors.New("could not decode this file")
		}
	}()
	mime := sniff(data)
	res = Result{MIME: mime, Name: name, Size: len(data)}
	switch {
	case mime == "application/pdf":
		return openPDF(ctx, data, res, lim)
	case mime == "image/jpeg", mime == "image/png", mime == "image/gif", mime == "image/webp":
		return openImage(ctx, data, res, lim)
	case mime == "image/heic" || mime == "image/heif":
		res.Kind, res.Note = Other, "HEIC/HEIF images can't be shown"
	case strings.HasPrefix(mime, "text/"):
		res.Kind = Text
		res.Text, res.Truncated = textOf(data, lim.MaxTextChars)
	default:
		res.Kind, res.Note = Other, fmt.Sprintf("a %s file can't be shown", mime)
	}
	return res, nil
}

// sniff reads the type from the bytes alone.
func sniff(b []byte) string {
	if bytes.HasPrefix(b, []byte("%PDF-")) {
		return "application/pdf"
	}
	if len(b) >= 12 && string(b[4:8]) == "ftyp" {
		switch string(b[8:12]) {
		case "heic", "heix", "hevc", "hevx", "heim", "heis", "mif1", "msf1", "heif":
			return "image/heic"
		}
	}
	if len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP" {
		return "image/webp"
	}
	mime, _, _ := strings.Cut(http.DetectContentType(b), ";")
	return mime
}

// textOf returns up to max runes, reading invalid UTF-8 as Latin-1.
func textOf(b []byte, max int) (string, bool) {
	if utf8.Valid(b) {
		return cutRunes(string(b), max)
	}
	r := make([]rune, 0, min(len(b), max))
	for _, c := range b {
		if len(r) == max {
			return string(r), true
		}
		r = append(r, rune(c))
	}
	return string(r), false
}

// cutRunes keeps the first n runes of s, without copying s into runes.
func cutRunes(s string, n int) (string, bool) {
	for i := range s {
		if n == 0 {
			return s[:i], true
		}
		n--
	}
	return s, false
}
