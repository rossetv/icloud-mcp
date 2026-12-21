package mime

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func fixture(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func parseFixture(t *testing.T, name string) *Message {
	t.Helper()
	m, err := Parse(bytes.NewReader(fixture(t, name)), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAlternativePrefersPlainAndDecodesHeaders(t *testing.T) {
	m := parseFixture(t, "alternative.eml")
	if m.Text != "Hello plain world" {
		t.Errorf("text = %q", m.Text)
	}
	if m.Subject != "Café menu" {
		t.Errorf("subject = %q", m.Subject)
	}
	if len(m.From) != 1 || m.From[0].Name != "Renée Example" || m.From[0].Address != "renee@example.com" {
		t.Errorf("from = %+v", m.From)
	}
	if len(m.To) != 2 || m.To[1].Address != "carol@example.org" {
		t.Errorf("to = %+v", m.To)
	}
	if m.Date.IsZero() || m.MessageID != "<a1@example.com>" || m.InReplyTo != "<z0@example.org>" || len(m.References) != 2 {
		t.Errorf("headers = %v %q %q %v", m.Date, m.MessageID, m.InReplyTo, m.References)
	}
	if len(m.Parts) != 0 {
		t.Errorf("parts = %+v", m.Parts)
	}
}

func TestMixedAttachmentNameSizeAndBytes(t *testing.T) {
	m := parseFixture(t, "mixed.eml")
	if m.Text != "See attached." || len(m.Parts) != 1 {
		t.Fatalf("text %q parts %+v", m.Text, m.Parts)
	}
	p := m.Parts[0]
	if p.Index != "1.2" || p.Filename != "résumé.pdf" || p.ContentType != "application/pdf" || p.ContentID != "pdf1@example.com" || p.Size != 20 {
		t.Errorf("part = %+v", p)
	}
	data, got, err := Attachment(fixture(t, "mixed.eml"), "1.2", Limits{})
	if err != nil || !strings.HasPrefix(string(data), "%PDF-1.4") || got.Filename != p.Filename {
		t.Errorf("attachment = %q %+v %v", data, got, err)
	}
	if _, _, err := Attachment(fixture(t, "mixed.eml"), "1.9", Limits{}); !errors.Is(err, ErrNoPart) {
		t.Errorf("missing index err = %v", err)
	}
}

func TestAttachmentSizeCap(t *testing.T) {
	_, _, err := Attachment(fixture(t, "mixed.eml"), "1.2", Limits{MaxAttachmentBytes: 5})
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("err = %v", err)
	}
}

func TestEncodedWordFilename(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nx\n--b\nContent-Type: application/octet-stream; name=\"=?UTF-8?B?cmVwb3J0LeKckC5wZGY=?=\"\n\nabc\n--b--\n"
	m, _ := Parse(strings.NewReader(raw), Limits{})
	if len(m.Parts) != 1 || m.Parts[0].Filename != "report-✐.pdf" {
		t.Errorf("parts = %+v", m.Parts)
	}
}

func TestFilenameCannotCarryAPath(t *testing.T) {
	raw := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: application/x-a\nContent-Disposition: attachment; filename=\"../../etc/passwd\"\n\nabc\n--b--\n"
	m, _ := Parse(strings.NewReader(raw), Limits{})
	if len(m.Parts) != 1 || m.Parts[0].Filename != "passwd" {
		t.Errorf("parts = %+v", m.Parts)
	}
}

func TestNestedMessageIsWalked(t *testing.T) {
	m := parseFixture(t, "forwarded.eml")
	if !strings.Contains(m.Text, "Forwarding this.") || !strings.Contains(m.Text, "Inner words.") {
		t.Errorf("text = %q", m.Text)
	}
	var idx []string
	for _, p := range m.Parts {
		idx = append(idx, p.Index+":"+p.ContentType)
	}
	want := "1.2:message/rfc822 1.2.1.2:image/png"
	if strings.Join(idx, " ") != want {
		t.Errorf("parts = %v, want %s", idx, want)
	}
	data, _, err := Attachment(fixture(t, "forwarded.eml"), "1.2.1.2", Limits{})
	if err != nil || !bytes.HasPrefix(data, []byte("\x89PNG")) {
		t.Errorf("inner attachment = %q %v", data, err)
	}
}

func TestLatin1QuotedPrintableBody(t *testing.T) {
	if got := parseFixture(t, "latin1_qp.eml").Text; got != "Café crème brûlée" {
		t.Errorf("text = %q", got)
	}
}

func TestHTMLOnlyMessageHidesInvisibleText(t *testing.T) {
	m := parseFixture(t, "hidden.eml")
	for _, bad := range []string{"HIDDEN", "alert", "nested", "margin:0", "javascript"} {
		if strings.Contains(m.Text, bad) {
			t.Errorf("text leaks %q: %q", bad, m.Text)
		}
	}
	for _, want := range []string{"Visible one", "Small but visible", "Go to our site (https://example.com/x) & read <this>"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q: %q", want, m.Text)
		}
	}
}

func TestZeroFontContainerShowsChildrenThatSetTheirOwnSize(t *testing.T) {
	m := parseFixture(t, "fontzero.eml")
	for _, want := range []string{"Order shipped", "Track it today", "Thanks"} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q: %q", want, m.Text)
		}
	}
	for _, bad := range []string{"ZERO", "Preview"} {
		if strings.Contains(m.Text, bad) {
			t.Errorf("text leaks %q: %q", bad, m.Text)
		}
	}
}

func TestHTMLToTextStructure(t *testing.T) {
	got := HTMLToText(strings.NewReader("<p>One</p><p>Two<br>three</p>  <ul><li>a</li><li>b</li></ul><div hidden><b>x</b></div>after"), 1000)
	if got != "One\n\nTwo\nthree\n\na\nb\n\nafter" {
		t.Errorf("got %q", got)
	}
	if got := HTMLToText(strings.NewReader("<p>"+strings.Repeat("word ", 100)+"</p>"), 10); len([]rune(got)) > 10 {
		t.Errorf("not capped: %q", got)
	}
	// An unclosed hidden element hides the rest, never the reverse.
	if got := HTMLToText(strings.NewReader(`<div hidden>secret<p>more`), 100); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestMalformedBoundariesKeepContent(t *testing.T) {
	if got := parseFixture(t, "badboundary.eml").Text; !strings.Contains(got, "no boundary lines") {
		t.Errorf("text = %q", got)
	}
	if got := parseFixture(t, "unterminated.eml").Text; !strings.Contains(got, "no closing boundary") {
		t.Errorf("text = %q", got)
	}
}

func TestTooDeepNestingStopsWithFlag(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 30; i++ {
		b.WriteString("Content-Type: multipart/mixed; boundary=b" + string(rune('a'+i)) + "\n\n--b" + string(rune('a'+i)) + "\n")
	}
	b.WriteString("Content-Type: text/plain\n\ndeep\n")
	m, err := Parse(strings.NewReader(b.String()), Limits{})
	if err != nil || !m.Incomplete {
		t.Fatalf("err %v incomplete %v", err, m != nil && m.Incomplete)
	}
}

func TestPartCountLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=b\n\n")
	for i := 0; i < 50; i++ {
		b.WriteString("--b\nContent-Type: application/x-a\n\nxx\n")
	}
	b.WriteString("--b--\n")
	m, _ := Parse(strings.NewReader(b.String()), Limits{MaxParts: 10})
	if !m.Incomplete || len(m.Parts) > 10 {
		t.Errorf("incomplete %v parts %d", m.Incomplete, len(m.Parts))
	}
}

func TestOversizedMessageAndTextAreCut(t *testing.T) {
	raw := "Subject: big\n\n" + strings.Repeat("abcdefghij\n", 1000)
	m, err := Parse(strings.NewReader(raw), Limits{MaxMessageBytes: 2000})
	if err != nil || !m.Incomplete || len(m.Text) > 2000 {
		t.Errorf("err %v incomplete %v len %d", err, m.Incomplete, len(m.Text))
	}
	m, _ = Parse(strings.NewReader(raw), Limits{MaxTextChars: 100})
	if !m.Truncated || len([]rune(m.Text)) != 100 {
		t.Errorf("truncated %v len %d", m.Truncated, len([]rune(m.Text)))
	}
}

func TestHugeHeaderIsBounded(t *testing.T) {
	raw := "Subject: " + strings.Repeat("a", 1<<20) + "\n\nbody\n"
	m, err := Parse(strings.NewReader(raw), Limits{MaxHeaderBytes: 1000})
	if err != nil || len(m.Subject) > 1000 {
		t.Errorf("err %v subject len %d", err, len(m.Subject))
	}
}

func TestEMLX(t *testing.T) {
	m, err := ParseEMLX(bytes.NewReader(fixture(t, "message.emlx")), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "Lunch?" || m.Text != "Shall we meet at noon?\nBring the notes." {
		t.Errorf("subject %q text %q", m.Subject, m.Text)
	}
	if strings.Contains(m.Text, "plist") {
		t.Error("plist leaked into text")
	}
}

func TestPartialEMLXMarksAttachmentMissing(t *testing.T) {
	m, err := ParseEMLX(bytes.NewReader(fixture(t, "message.partial.emlx")), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Parts) != 1 || !m.Parts[0].Missing || m.Parts[0].Filename != "doc.pdf" {
		t.Fatalf("parts = %+v", m.Parts)
	}
	raw, _ := EMLX(bytes.NewReader(fixture(t, "message.partial.emlx")), Limits{})
	if _, _, err := Attachment(raw, "1.2", Limits{}); !errors.Is(err, ErrMissing) {
		t.Errorf("err = %v", err)
	}
}

func TestEMLXRejectsGarbageAndShortFiles(t *testing.T) {
	for _, in := range []string{"", "abc\nSubject: x\n", "99999999999999999999\nx", "-5\nx", "no newline"} {
		if _, err := ParseEMLX(strings.NewReader(in), Limits{}); err == nil {
			t.Errorf("%q: expected error", in)
		}
	}
	m, err := ParseEMLX(strings.NewReader("1000\nSubject: short\n\nbody"), Limits{})
	if err != nil || m.Subject != "short" || m.Text != "body" {
		t.Errorf("short file: %+v %v", m, err)
	}
}

func TestQuoteForReply(t *testing.T) {
	m := parseFixture(t, "alternative.eml")
	m.Text = "line one\n\nline two"
	got := QuoteForReply(m)
	want := "On Mon, 14 Dec 2026 at 09:30, Renée Example <renee@example.com> wrote:\n> line one\n>\n> line two\n"
	if got != want {
		t.Errorf("got %q", got)
	}
	m.Text = strings.Repeat("x\n", 1000)
	if n := strings.Count(QuoteForReply(m), "\n"); n > maxQuoteLines+1 {
		t.Errorf("lines = %d", n)
	}
}

func FuzzParse(f *testing.F) {
	entries, _ := os.ReadDir("testdata")
	for _, e := range entries {
		if b, err := os.ReadFile(filepath.Join("testdata", e.Name())); err == nil {
			f.Add(b)
		}
	}
	lim := Limits{MaxMessageBytes: 1 << 20, MaxTextChars: 5000}
	f.Fuzz(func(t *testing.T, data []byte) {
		if m, err := Parse(bytes.NewReader(data), lim); err == nil {
			for _, p := range m.Parts {
				_, _, _ = Attachment(data, p.Index, lim)
			}
			_ = QuoteForReply(m)
		}
		_, _ = ParseEMLX(bytes.NewReader(data), lim)
		_ = HTMLToText(bytes.NewReader(data), 1000)
	})
}

func TestNestedLinksStayLinear(t *testing.T) {
	// Time for 4x the links is compared with time for 1x, so machine load cancels out:
	// linear work gives about 4, quadratic about 16.
	best := func(n int) time.Duration {
		src := strings.Repeat(`<a href="https://example.com/x">word `, n) + strings.Repeat(`</a>`, n)
		lowest := time.Duration(1<<63 - 1)
		for range 3 {
			start := time.Now()
			HTMLToText(strings.NewReader(src), 1<<30)
			lowest = min(lowest, time.Since(start))
		}
		return lowest
	}
	small, large := best(20_000), best(80_000)
	if large > 8*small {
		t.Fatalf("4x the links took %v against %v", large, small)
	}
}

func TestLinkTargetShownAfterManyNestedLinks(t *testing.T) {
	src := strings.Repeat(`<a href="https://example.com/x">`, 40) + "hi" + strings.Repeat(`</a>`, 40) + " after"
	got := HTMLToText(strings.NewReader(src), 10_000)
	if want := "hi (https://example.com/x) after"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

const mixedHead = "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nhi\n"

func TestUnterminatedLastPartLosesItsTrailingNewline(t *testing.T) {
	src := []byte(mixedHead + "--b\nContent-Type: application/x-a\n\nabc\n")
	m, _ := Parse(bytes.NewReader(src), Limits{})
	if len(m.Parts) != 1 || m.Parts[0].Size != 3 {
		t.Fatalf("parts %+v", m.Parts)
	}
	data, _, err := Attachment(src, "1.2", Limits{})
	if err != nil || string(data) != "abc" {
		t.Errorf("data %q err %v", data, err)
	}
	crlf := []byte(strings.ReplaceAll(mixedHead+"--b\nContent-Type: application/x-a\n\nabc\n", "\n", "\r\n"))
	if data, _, _ := Attachment(crlf, "1.2", Limits{}); string(data) != "abc" {
		t.Errorf("crlf data %q", data)
	}
}

func TestPartCutOffInsideItsHeadersIsDropped(t *testing.T) {
	for _, tail := range []string{"--b\nContent-Type: tex", "--b\nContent-Type: application/x-a\n"} {
		m, _ := Parse(strings.NewReader(mixedHead+tail), Limits{})
		if len(m.Parts) != 0 || m.Text != "hi" {
			t.Errorf("%q: parts %+v text %q", tail, m.Parts, m.Text)
		}
	}
}

func TestClosingDelimiterWithoutNewlineEndsTheMessage(t *testing.T) {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: application/x-a\n\nxx\n--b")
	m, _ := Parse(strings.NewReader(b.String()), Limits{MaxParts: 2})
	if m.Incomplete || len(m.Parts) != 1 {
		t.Errorf("incomplete %v parts %+v", m.Incomplete, m.Parts)
	}
}

func TestEmptyPartDoesNotHideTheParts(t *testing.T) {
	for _, nl := range []string{"\n", "\r\n"} {
		hdr := "From: a@example.com" + nl + "Content-Type: multipart/mixed; boundary=b" + nl + nl
		text := "Content-Type: text/plain" + nl + nl
		cases := map[string]string{
			"first":  "--b" + nl + nl + "--b" + nl + text + "hi" + nl + "--b--" + nl,
			"middle": "--b" + nl + text + "hi" + nl + "--b" + nl + nl + "--b" + nl + text + "yo" + nl + "--b--" + nl,
		}
		for name, body := range cases {
			m, err := Parse(strings.NewReader(hdr+body), Limits{})
			if err != nil {
				t.Fatal(err)
			}
			want := "hi"
			if name == "middle" {
				if !strings.Contains(m.Text, "yo") {
					t.Errorf("%s %q: text %q lost the part after the empty one", name, nl, m.Text)
				}
			} else if strings.TrimSpace(m.Text) != want {
				t.Errorf("%s %q: text = %q, want %q", name, nl, m.Text, want)
			}
		}
	}
}

func TestReadUpToPresizesTheBufferAndStaysBounded(t *testing.T) {
	const size = 12<<20 + 12345
	path := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(fn func(f *os.File) ([]byte, error)) ([]byte, uint64) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		var b []byte
		a := allocated(func() { b, err = fn(f) })
		if err != nil {
			t.Fatal(err)
		}
		return b, a
	}
	b, old := read(func(f *os.File) ([]byte, error) { return io.ReadAll(io.LimitReader(f, 30<<20)) })
	b2, now := read(func(f *os.File) ([]byte, error) { return readUpTo(f, 30<<20, size) })
	t.Logf("io.ReadAll %d MB, readUpTo %d MB for a %d MB file", old>>20, now>>20, size>>20)
	if len(b) != size || len(b2) != size {
		t.Fatalf("read %d and %d of %d", len(b), len(b2), size)
	}
	if now > size+size/10 {
		t.Errorf("allocated %d bytes for a %d byte file", now, size)
	}

	// A hint too small, too large, or negative still reads everything up to the limit.
	for _, hint := range []int64{0, 5, size * 4, -1} {
		for _, limit := range []int64{size / 2, size, size * 2} {
			got, err := readUpTo(bytes.NewReader(b), limit, hint)
			want := min(limit+1, size)
			if err != nil || int64(len(got)) != want {
				t.Fatalf("hint %d limit %d: %d bytes, %v; want %d", hint, limit, len(got), err, want)
			}
		}
	}
}
