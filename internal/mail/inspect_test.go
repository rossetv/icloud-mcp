package mail

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

const rawMail = "Received: from a.example.net by mx.example.com\r\nSubject: s\r\nContent-Type: text/html\r\n\r\n<a href=\"https://example.com/go\">Go</a>\r\n"

// storedAs overwrites the file of the inbox message id.
func (f *fixture) storedAs(id int64, content string) {
	f.t.Helper()
	found, err := filepath.Glob(filepath.Join(f.home, "Library", "Mail", "V10", acct, "INBOX.mbox", "UUID", "Data", "Messages", fmt.Sprintf("%d.emlx", id)))
	if err != nil || len(found) != 1 {
		f.t.Fatal(found, err)
	}
	if err := os.WriteFile(found[0], []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func TestOriginalAndInspectAgreeOnWhetherAMessageIsWhole(t *testing.T) {
	f := newFixture(t, true)
	for id := int64(1); id <= 6; id++ {
		f.add(msg{id: id, raw: rawMail, partial: id == 2})
	}
	f.add(msg{id: 7}) // no file
	s := f.open()
	f.storedAs(3, fmt.Sprintf("%d\n%s", len(rawMail)+50, rawMail))                    // cut short
	f.storedAs(4, fmt.Sprintf("%d\n%s%s", 60<<20, rawMail, make([]byte, 50<<20+100))) // over the limit
	f.storedAs(6, "not an emlx file")
	ctx := context.Background()

	for id, c := range map[int64]struct {
		stored, complete bool
		err              error
	}{
		1: {stored: true, complete: true},
		2: {stored: true, err: ErrPartial},
		3: {stored: true, err: ErrPartial},
		4: {stored: true, err: ErrPartial},
		7: {err: ErrNotDownloaded},
	} {
		in, err := s.Inspect(ctx, id)
		if err != nil {
			t.Fatalf("Inspect(%d): %v", id, err)
		}
		if in.Mailbox != "INBOX" || in.Stored != c.stored || in.Complete != c.complete || len(in.Links) != b2i(c.stored) {
			t.Errorf("Inspect(%d) = %q stored %v complete %v, %d links", id, in.Mailbox, in.Stored, in.Complete, len(in.Links))
		}
		raw, err := s.Original(ctx, id)
		if !errors.Is(err, c.err) {
			t.Errorf("Original(%d): %v, want %v", id, err, c.err)
		}
		if want := map[bool]string{true: rawMail}[c.complete]; string(raw) != want {
			t.Errorf("Original(%d) gave %d bytes, want %d", id, len(raw), len(want))
		}
	}
	for _, id := range []int64{6, 99} {
		if _, err := s.Inspect(ctx, id); err == nil || id == 99 && !errors.Is(err, ErrNotFound) {
			t.Errorf("Inspect(%d): %v", id, err)
		}
		if _, err := s.Original(ctx, id); err == nil || id == 99 && !errors.Is(err, ErrNotFound) {
			t.Errorf("Original(%d): %v", id, err)
		}
	}
}
