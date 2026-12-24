package messages

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestFileGivesTheWholeContentUnderItsSentNameAndDate(t *testing.T) {
	const attachments = `/Library/Messages/Attachments/ab/`
	home := newHome(t, 1_000_000_000, `
insert into attachment values (1,'~`+attachments+`0001.bin','Warranty.pdf','application/pdf',3),
 (2,'~`+attachments+`gone.bin','gone.pdf','',3), (3,'~`+attachments+`big.bin','big.pdf','',3);
insert into message_attachment_join values (1,1),(2,1);
`,
		msg{id: 1, chat: 1, at: base.Add(time.Hour), att: true, fromMe: true},
		msg{id: 2, chat: 1, handle: 1, at: base, att: true})
	dir := filepath.Join(home, filepath.FromSlash(attachments))
	if err := os.WriteFile(filepath.Join(dir, "0001.bin"), []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(filepath.Join(dir, "big.bin"), maxFileBytes+1); err != nil {
		t.Fatal(err)
	}
	s := open(t, home)
	f, err := s.File(context.Background(), 1)
	if err != nil || f.Name != "Warranty.pdf" || string(f.Data) != "pdf" || !f.Date.Equal(base) {
		t.Fatalf("%q %q %v %v", f.Name, f.Data, f.Date, err)
	}
	for id, want := range map[int64]error{2: ErrNotOnMac, 3: ErrTooBig, 9: ErrNoAttachment} {
		if _, err := s.File(context.Background(), id); !errors.Is(err, want) {
			t.Errorf("File(%d): %v, want %v", id, err, want)
		}
	}
}

func TestFileRefusesAPathOutsideTheAttachmentsFolder(t *testing.T) {
	home := newHome(t, 1_000_000_000, `
insert into attachment values (1,'~/secret.txt','a.txt','',1),
 (2,'~/Library/Messages/Attachments/ab/../../../../secret.txt','b.txt','',1),
 (3,'~/Library/Messages/Attachments/ab/link','c.txt','',1);
`)
	secret := filepath.Join(home, "secret.txt")
	if err := os.WriteFile(secret, []byte("s"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(home, "Library", "Messages", "Attachments", "ab", "link")); err != nil {
		t.Fatal(err)
	}
	s := open(t, home)
	for id := range int64(3) {
		if f, err := s.File(context.Background(), id+1); !errors.Is(err, ErrOutside) {
			t.Errorf("File(%d) = %q, %v", id+1, f.Data, err)
		}
	}
}

func TestChatByGUIDSaysWhetherItIsAGroupAndWhoIsInIt(t *testing.T) {
	s := open(t, newHome(t, 1_000_000_000, `
insert into handle values (3,'ann@example.com');
insert into chat values (3,'iMessage;+;chat3',NULL,'iMessage','chat3'),(4,'iMessage;-;ann@example.com','','iMessage','ann@example.com');
insert into chat_handle_join values (3,1),(3,2),(3,3),(4,2);
`))
	for guid, want := range map[string]ChatInfo{
		"iMessage;+;chat1":           {Group: true, Name: "Family"},
		"iMessage;+;chat3":           {Group: true, Participants: []string{"+15555550101", "ann@example.com"}},
		"iMessage;-;ann@example.com": {Participants: []string{"ann@example.com"}},
	} {
		got, err := s.ChatByGUID(context.Background(), guid)
		if err != nil || got.Group != want.Group || got.Name != want.Name || !slices.Equal(got.Participants, want.Participants) {
			t.Errorf("%s: %+v %v", guid, got, err)
		}
	}
	if _, err := s.ChatByGUID(context.Background(), "iMessage;+;none"); !errors.Is(err, ErrNoChat) {
		t.Fatal(err)
	}
}
