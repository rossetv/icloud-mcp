package mime

import (
	"strings"
	"testing"
)

func TestABadByteDoesNotHideTheTextAfterIt(t *testing.T) {
	for _, c := range []struct {
		name, cte, body string
		truncated       bool
	}{
		{"control byte", "quoted-printable", "first line\nbad \x01 byte\nPay to account 1\n", false},
		{"broken soft break", "quoted-printable", "first line\nbad =\rbyte\nPay to account 1\n", true},
		{"base64 in padded pieces", "base64", "Zmlyc3QgbGluZQo=\nUGF5IHRvIGFjY291bnQgMQ==\n", false},
	} {
		for _, ct := range []string{"text/plain", "text/html"} {
			raw := "Content-Type: " + ct + "\nContent-Transfer-Encoding: " + c.cte + "\n\n" + c.body
			m, err := Parse(strings.NewReader(raw), Limits{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(m.Text, "first line") || !strings.Contains(m.Text, "Pay to account 1") || m.Truncated != c.truncated {
				t.Errorf("%s, %s: truncated %v, text %q", c.name, ct, m.Truncated, m.Text)
			}
		}
	}
}

func TestAFooterAfterPaddedBase64IsNotDecoded(t *testing.T) {
	raw := "Content-Type: text/plain\nContent-Transfer-Encoding: base64\n\nZmlyc3QgbGluZQo=\n" +
		"-- \nannounce mailing list\nUnsubscribe: https://example.com/\n"
	m, err := Parse(strings.NewReader(raw), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if m.Text != "first line" || m.Truncated {
		t.Errorf("truncated %v, text %q", m.Truncated, m.Text)
	}
}

func TestAWholeAttachmentIsNotCalledCut(t *testing.T) {
	for _, c := range []struct{ name, cte, body string }{
		{"footer after padding", "base64", "aGVsbG8=\n-- \nUnsubscribe: https://example.com/"},
		{"stray NUL after padding", "base64", "aGVsbG8=\x00"},
		{"lone soft break at the end", "quoted-printable", "hello\n="},
	} {
		raw := "Content-Type: application/x-a\nContent-Transfer-Encoding: " + c.cte + "\n\n" + c.body
		m, _, err := ParseAttachment([]byte(raw), Limits{}, 0)
		if err != nil || len(m.Parts) != 1 {
			t.Fatalf("%s: %+v, %v", c.name, m, err)
		}
		if m.Parts[0].Cut {
			t.Errorf("%s: called cut", c.name)
		}
	}
}

func TestABodyIsDecodedOnlyAsFarAsItsTextIsKept(t *testing.T) {
	data := []byte("Content-Type: text/plain\nContent-Transfer-Encoding: quoted-printable\n\n" + strings.Repeat("\x01", 4<<20) + "end")
	var m *Message
	got := allocated(func() { m, _ = ParseBytes(data, Limits{MaxTextChars: 1000}) })
	if got > 1<<20 || !m.Truncated {
		t.Errorf("allocated %d KB, truncated %v", got>>10, m.Truncated)
	}
}
