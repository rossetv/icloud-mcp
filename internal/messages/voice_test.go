package messages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/attach"
)

// voiceBlob is the body of a voice message that Apple transcribed.
func voiceBlob(transcript string) []byte {
	b := append(blob("\uFFFC"), "\x84\x96\x96\x14IMAudioTranscription\x86\x92\x84\x96\x96"...)
	if n := len(transcript); n < 0x80 {
		b = append(b, byte(n))
	} else {
		b = append(b, 0x81, byte(n), byte(n>>8))
	}
	return append(append(b, transcript...), 0x86)
}

// voiceStore holds three voice messages: 1 transcribed by Apple, 2 not, 3 not and its file gone.
// Message 4 is typed text that names Apple's attribute.
func voiceStore(t *testing.T, transcript string) *Store {
	t.Helper()
	home := newHome(t, 1_000_000_000, `
insert into attachment values (1,'~/Library/Messages/Attachments/ab/gone1.caf','Audio Message',NULL,3),
 (2,'~/Library/Messages/Attachments/ab/two.caf','Audio Message',NULL,9),
 (3,'~/Library/Messages/Attachments/ab/gone3.caf','Audio Message',NULL,3);
insert into message_attachment_join values (1,1),(2,2),(3,3);
create trigger voice after insert on message when new.ROWID < 4 begin update message set is_audio_message=1 where ROWID=new.ROWID; end;`,
		msg{id: 1, chat: 1, handle: 1, body: voiceBlob(transcript), at: base, att: true},
		msg{id: 2, chat: 1, handle: 1, body: blob("\uFFFC"), at: base, att: true},
		msg{id: 3, chat: 1, handle: 1, body: blob("\uFFFC"), at: base, att: true},
		msg{id: 4, chat: 1, handle: 1, body: voiceBlob("not a voice message"), at: base})
	if err := os.WriteFile(filepath.Join(home, "Library", "Messages", "Attachments", "ab", "two.caf"), []byte("caffaudio"), 0o600); err != nil {
		t.Fatal(err)
	}
	return open(t, home)
}

func TestVoiceMessagesCarryApplesTranscript(t *testing.T) {
	ctx := context.Background()
	for _, want := range []string{"See you at eight", strings.Repeat("Увидимся в восемь. ", 40) + "Да"} {
		s := voiceStore(t, want)
		p, err := s.Messages(ctx, 1, nil, 10, "")
		if err != nil || len(p.Messages) != 4 {
			t.Fatalf("%v %+v", err, p)
		}
		for _, m := range p.Messages {
			transcript := ""
			if m.ID == 1 {
				transcript = want
			}
			if m.Voice != (m.ID < 4) || m.Transcript != transcript || m.Text != "" {
				t.Errorf("%+v", m)
			}
		}
		r, err := s.Search(ctx, strings.ToUpper(want[:12]), nil, nil, nil, 10)
		if err != nil || len(r.Messages) != 1 || r.Messages[0].ID != 1 {
			t.Errorf("search: %v %+v", err, r.Messages)
		}
		s.Transcribe = func(context.Context, []byte) (string, error) {
			t.Error("asked the service for what Apple had transcribed")
			return "", nil
		}
		a, err := s.Attachment(ctx, 1)
		if err != nil || a.Kind != attach.Text || a.Text != want || a.Note != heard {
			t.Errorf("attachment: %v %+v", err, a)
		}
	}
}

// Messages sometimes puts the attachment's placeholder in text, or words beside it.
func TestSearchFindsTheTranscriptOfAVoiceMessageWithText(t *testing.T) {
	for _, text := range []string{"\uFFFC", "\uFFFC eight it is"} {
		s := open(t, newHome(t, 1_000_000_000,
			"create trigger voice after insert on message begin update message set is_audio_message=1 where ROWID=new.ROWID; end;",
			msg{id: 1, chat: 1, handle: 1, text: text, body: voiceBlob("See you at eight"), at: base}))
		r, err := s.Search(context.Background(), "eight", nil, nil, nil, 10)
		if err != nil || len(r.Messages) != 1 || r.Messages[0].Transcript != "See you at eight" {
			t.Errorf("%q: %v %+v", text, err, r.Messages)
		}
	}
}

func TestVoiceMessageWithoutATranscriptGoesToTheService(t *testing.T) {
	ctx := context.Background()
	s := voiceStore(t, "")
	if a, err := s.Attachment(ctx, 2); err != nil || a.Kind != attach.Other || a.Text != "" || a.Note == "" {
		t.Errorf("no service: %v %+v", err, a)
	}
	answer, fail := "On my way", error(nil)
	s.Transcribe = func(_ context.Context, audio []byte) (string, error) {
		if string(audio) != "caffaudio" {
			t.Errorf("sent %q", audio)
		}
		return answer, fail
	}
	if a, err := s.Attachment(ctx, 2); err != nil || a.Kind != attach.Text || a.Text != answer || a.Note != heard {
		t.Errorf("service: %v %+v", err, a)
	}
	if a, err := s.Attachment(ctx, 3); err != nil || a.Kind != attach.Other || a.Note != "not on this Mac" {
		t.Errorf("file gone: %v %+v", err, a)
	}
	answer = ""
	if a, err := s.Attachment(ctx, 2); err != nil || a.Kind != attach.Other || a.Note == heard {
		t.Errorf("silence: %v %+v", err, a)
	}
	fail = errors.New("down")
	if _, err := s.Attachment(ctx, 2); !errors.Is(err, fail) {
		t.Errorf("failure: %v", err)
	}
}

func TestVoiceTranscriptOfDamagedBodies(t *testing.T) {
	whole := voiceBlob(strings.Repeat("a", 300))
	for n := range whole[:len(whole)-1] {
		if got := voiceTranscript(whole[:n]); got != "" {
			t.Fatalf("cut at %d: %q", n, got)
		}
	}
}
