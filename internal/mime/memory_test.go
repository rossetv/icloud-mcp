package mime

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// allocated returns the bytes allocated while f runs.
func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func nested(levels int, leaf string) string {
	var b strings.Builder
	for i := 0; i < levels; i++ {
		fmt.Fprintf(&b, "Content-Type: multipart/mixed; boundary=b%d\n\n--b%d\n", i, i)
	}
	b.WriteString(leaf)
	for i := levels - 1; i >= 0; i-- {
		fmt.Fprintf(&b, "\n--b%d--\n", i)
	}
	return "Subject: x\n" + b.String()
}

func TestNestedPartsDoNotCopyTheBodyPerLevel(t *testing.T) {
	leaf := "Content-Type: text/plain\n\n" + strings.Repeat("abcdefghij\n", 1_000_000)
	one := nested(1, leaf)
	ten := nested(9, leaf)
	lim := Limits{MaxMessageBytes: 64 << 20}
	var m *Message
	a1 := allocated(func() { m, _ = Parse(strings.NewReader(one), lim) })
	a10 := allocated(func() { m, _ = Parse(strings.NewReader(ten), lim) })
	if !strings.HasPrefix(m.Text, "abcdefghij") {
		t.Fatalf("text = %.20q", m.Text)
	}
	t.Logf("1 level %d MB, 10 levels %d MB", a1>>20, a10>>20)
	if a10 > a1*2 {
		t.Errorf("10 levels allocated %d MB, 1 level %d MB", a10>>20, a1>>20)
	}
}

func TestAttachmentSizeComesWithoutDecoding(t *testing.T) {
	raw := make([]byte, 5<<20+1)
	enc := base64.StdEncoding.EncodeToString(raw)
	msg := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nhi\n--b\nContent-Type: application/zip\nContent-Transfer-Encoding: base64\nContent-Disposition: attachment; filename=a.zip\n\n" + enc + "\n--b--\n"
	data := []byte(msg)
	var m *Message
	full := allocated(func() { m, _ = parseBytes(data, Limits{}.withDefaults()) })
	if len(m.Parts) != 1 || m.Parts[0].Size != len(raw) {
		t.Fatalf("parts %+v", m.Parts)
	}
	var only *Message
	textOnly := allocated(func() { only, _ = parseBytes(data, Limits{TextOnly: true}.withDefaults()) })
	t.Logf("full %d KB, text-only %d KB", full>>10, textOnly>>10)
	if only.Text != m.Text || len(only.Parts) != 0 {
		t.Errorf("text %q vs %q, parts %d", only.Text, m.Text, len(only.Parts))
	}
	// Decoding the attachment would cost about its size.
	for name, got := range map[string]uint64{"full": full, "text-only": textOnly} {
		if got > uint64(len(msg))/4 {
			t.Errorf("%s parse allocated %d KB for a %d KB message", name, got>>10, len(msg)>>10)
		}
	}
}

func TestTextPartsPastTheCapAreNotKept(t *testing.T) {
	var b strings.Builder
	b.WriteString("Content-Type: multipart/mixed; boundary=b\n\n")
	chunk := strings.Repeat("0123456789", 100_000) // 1 MB
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&b, "--b\nContent-Type: text/plain\n\n%s%d\n", chunk, i)
	}
	b.WriteString("--b--\n")
	msg := b.String()
	data := []byte(msg)
	var m *Message
	lim := Limits{MaxMessageBytes: 64 << 20, MaxParts: 100}.withDefaults()
	got := allocated(func() { m, _ = parseBytes(data, lim) })
	t.Logf("%d MB message allocated %d MB", len(msg)>>20, got>>20)
	if !m.Truncated || len([]rune(m.Text)) != 200_000 || !strings.HasPrefix(m.Text, "0123456789") {
		t.Errorf("truncated %v, %d runes", m.Truncated, len([]rune(m.Text)))
	}
	// Parts past the cap must not be decoded or kept.
	if limit := uint64(len(msg)) / 8; got > limit {
		t.Errorf("allocated %d MB for a %d MB message", got>>20, len(msg)>>20)
	}
}

func TestPartSizeMatchesDecodedBytes(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString([]byte("0123456789abcdefg"))
	msg := "Content-Type: multipart/mixed; boundary=b\r\n\r\npreamble\r\n--b\r\nContent-Type: application/x-a\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		b64[:8] + "\r\n" + b64[8:] + "\r\n--b\r\nContent-Type: application/x-b\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\na=3Db=\r\nc\r\n--b--\r\nepilogue\r\n"
	m, err := Parse(strings.NewReader(msg), Limits{})
	if err != nil || len(m.Parts) != 2 {
		t.Fatalf("err %v parts %+v", err, m)
	}
	if m.Parts[0].Size != 17 || m.Parts[1].Size != 4 {
		t.Errorf("sizes %d, %d; want 17, 4", m.Parts[0].Size, m.Parts[1].Size)
	}
	data, _, err := Attachment([]byte(msg), "1.2", Limits{})
	if err != nil || string(data) != "a=bc" {
		t.Errorf("attachment %q, %v", data, err)
	}
}

func TestTextOnlyDoesNotRecordOrCopyAForwardedMessage(t *testing.T) {
	inner := "Subject: inner\nContent-Type: text/plain\n\nforwarded words\n" + strings.Repeat("0123456789abcdef\n", 500_000)
	enc := base64.StdEncoding.EncodeToString([]byte(inner))
	msg := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nhi\n--b\nContent-Type: message/rfc822\nContent-Transfer-Encoding: base64\n\n" + enc + "\n--b--\n"
	data := []byte(msg)
	var full, only *Message
	fullAlloc := allocated(func() { full, _ = parseBytes(data, Limits{}.withDefaults()) })
	onlyAlloc := allocated(func() { only, _ = parseBytes(data, Limits{TextOnly: true}.withDefaults()) })
	t.Logf("message %d KB, full %d KB, text-only %d KB", len(msg)>>10, fullAlloc>>10, onlyAlloc>>10)
	if len(full.Parts) != 1 || len(only.Parts) != 0 {
		t.Errorf("parts: full %d, text-only %d", len(full.Parts), len(only.Parts))
	}
	if !strings.Contains(only.Text, "forwarded words") {
		t.Errorf("text %.40q", only.Text)
	}
	if onlyAlloc > uint64(len(msg))*3/2 {
		t.Errorf("text-only allocated %d KB for a %d KB message", onlyAlloc>>10, len(msg)>>10)
	}
}

func TestAttachmentCopiesASmallPartOutOfALargeMessage(t *testing.T) {
	src := []byte("Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: application/x-a\n\nsmall\n--b\nContent-Type: text/plain\n\n" + strings.Repeat("x", 1<<20) + "\n--b--\n")
	data, _, err := Attachment(src, "1.1", Limits{})
	if err != nil || string(data) != "small" {
		t.Fatalf("data %q err %v", data, err)
	}
	src[bytes.Index(src, []byte("small"))] = 'X'
	if string(data) != "small" {
		t.Errorf("part still points into the source: %q", data)
	}
}

func TestEMLXAllocatesAboutTheMessageSizeOnce(t *testing.T) {
	const size = 12 << 20
	body := bytes.Repeat([]byte("x"), size)
	in := append([]byte(fmt.Sprintf("%d\n", size+1)), body...)
	var out []byte
	var err error
	got := allocated(func() { out, err = EMLX(bytes.NewReader(in), Limits{MaxMessageBytes: 30 << 20}) })
	if err != nil || len(out) != size {
		t.Fatalf("read %d bytes, %v", len(out), err)
	}
	if got > size+size/10 {
		t.Errorf("allocated %d bytes for a %d byte message", got, size)
	}
}

func TestParseAttachmentAgreesWithParseAndAttachment(t *testing.T) {
	src := []byte("Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nhi\n--b\nContent-Type: application/x-a\nContent-Transfer-Encoding: base64\n\naGVsbG8=\n--b\nContent-Type: application/x-b\nContent-Disposition: attachment; filename=b.bin\n\n\n--b\nContent-Type: message/rfc822\n\nSubject: in\nContent-Type: application/x-c\n\ninner\n--b--\n")
	want, err := ParseBytes(src, Limits{})
	if err != nil || len(want.Parts) != 4 {
		t.Fatalf("parts %+v, %v", want, err)
	}
	for i, p := range want.Parts {
		msg, data, err := ParseAttachment(src, Limits{}, i)
		if err != nil || !reflect.DeepEqual(msg, want) {
			t.Fatalf("part %d: message differs or %v", i, err)
		}
		old, _, oerr := Attachment(src, p.Index, Limits{})
		if oerr != nil && !errors.Is(oerr, ErrMissing) || !bytes.Equal(data, old) {
			t.Errorf("part %d: %q, want %q (%v)", i, data, old, oerr)
		}
	}
	if _, data, err := ParseAttachment(src, Limits{}, 9); err != nil || data != nil {
		t.Errorf("out of range: %q %v", data, err)
	}
	if _, _, err := ParseAttachment(src, Limits{MaxAttachmentBytes: 3}, 0); !errors.Is(err, ErrTooLarge) {
		t.Errorf("too large: %v", err)
	}
}

func TestParseBytesDoesNotCopyTheMessage(t *testing.T) {
	data := []byte("Subject: x\n\nhi\n" + strings.Repeat("0123456789\n", 1_000_000))
	got := allocated(func() { _, _ = ParseBytes(data, Limits{MaxMessageBytes: 64 << 20}) })
	if got > uint64(len(data))/2 {
		t.Errorf("allocated %d KB for a %d KB message", got>>10, len(data)>>10)
	}
}
