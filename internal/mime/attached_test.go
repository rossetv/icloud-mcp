package mime

import (
	"strings"
	"testing"
)

const strangerMail = "Subject: theirs\nContent-Type: text/plain\n\nstranger's words\n"

func TestADigestPartWithNoTypeIsAnAttachedMail(t *testing.T) {
	digest := "Content-Type: multipart/digest; boundary=d\n\n--d\n\n" + strangerMail + "--d--\n"
	for name, raw := range map[string]string{
		"the message itself": digest,
		"inside another multipart": "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nown words\n--b\n" +
			digest + "--b--\n",
	} {
		m, err := Parse(strings.NewReader(raw), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(m.Text, "stranger") {
			t.Errorf("%s: text = %q", name, m.Text)
		}
		if len(m.Parts) != 1 || AttachedMails(m.Parts) != 1 {
			t.Fatalf("%s: parts = %+v", name, m.Parts)
		}
		_, data, err := ParseAttachment([]byte(raw), Limits{}, 0)
		if err != nil || !strings.HasPrefix(string(data), "Subject: theirs") {
			t.Errorf("%s: opened %q, %v", name, data, err)
		}
		if got := Inspect([]byte(raw)).Attached; got != 1 {
			t.Errorf("%s: inspection counts %d", name, got)
		}
	}
}

func TestABadHeaderLineDoesNotHideTheTypeOfAnAttachedMail(t *testing.T) {
	for name, header := range map[string]string{
		"junk line before":       "not a header\nContent-Type: message/rfc822\n",
		"indented first line":    " stray\nContent-Type: message/rfc822\n",
		"space before the colon": "Content-Type : message/rfc822\n",
		"control character":      "X-Odd: a\x01b\nContent-Type: message/rfc822\n",
	} {
		raw := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: text/plain\n\nown words\n--b\n" +
			header + "\n" + strangerMail + "--b--\n"
		m, err := Parse(strings.NewReader(raw), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if m.Text != "own words" || AttachedMails(m.Parts) != 1 {
			t.Errorf("%s: text = %q, parts %+v", name, m.Text, m.Parts)
		}
	}
}

func TestEveryFormOfAttachedMailIsCounted(t *testing.T) {
	for _, ct := range []string{"message/global", "message/rfc822 (forwarded)", "message/rfc822(forwarded)"} {
		raw := "Content-Type: multipart/mixed; boundary=b\n\n--b\nContent-Type: " + ct + "\n\n" + strangerMail + "--b--\n"
		m, err := Parse(strings.NewReader(raw), Limits{})
		if err != nil {
			t.Fatal(err)
		}
		if got, seen := AttachedMails(m.Parts), Inspect([]byte(raw)).Attached; got != 1 || seen != 1 || m.Text != "" {
			t.Errorf("%s: counted %d, inspection %d, text %q", ct, got, seen, m.Text)
		}
	}
}

func TestAStubWithAColonInItsBoundaryIsAStub(t *testing.T) {
	raw := "Content-Type: message/rfc822\n\n--a:b\nContent-Type: text/plain\n\n\n--a:b--\n"
	m, err := Parse(strings.NewReader(raw), Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Parts) == 0 || !m.Parts[0].Stub {
		t.Errorf("parts = %+v", m.Parts)
	}
}

func TestASearchHoldsNoMoreAttachedTextThanItKeeps(t *testing.T) {
	part := "--b\nContent-Type: message/rfc822\n\nContent-Type: text/plain\n\n" + strings.Repeat("word ", 16) + "\n"
	raw := "Content-Type: multipart/mixed; boundary=b\n\n" + strings.Repeat(part, 5) + "--b--\n"
	m, w, err := parse([]byte(raw), Limits{TextOnly: true, MaxTextChars: 100}.withDefaults(), -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(w.attachedTexts) != 2 || !m.Truncated {
		t.Errorf("holds %d texts, truncated %v", len(w.attachedTexts), m.Truncated)
	}
}
