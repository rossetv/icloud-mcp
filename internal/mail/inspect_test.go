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
		3: {stored: true, err: ErrCutShort},
		4: {stored: true, err: ErrTooLarge},
		7: {err: ErrNotDownloaded},
	} {
		in, err := s.Inspect(ctx, id)
		if err != nil {
			t.Fatalf("Inspect(%d): %v", id, err)
		}
		if in.Mailbox != "INBOX" || in.Stored != c.stored || in.Complete != c.complete || len(in.Links) != b2i(c.stored) {
			t.Errorf("Inspect(%d) = %q stored %v complete %v, %d links", id, in.Mailbox, in.Stored, in.Complete, len(in.Links))
		}
		// Where the file holds less than the message, its end may hold more links.
		m, err := s.Message(ctx, id)
		if err != nil {
			t.Fatalf("Message(%d): %v", id, err)
		}
		if cut := id == 3 || id == 4; in.LinksCut != cut || in.ImagesCut != cut || m.LinksCut != cut {
			t.Errorf("message %d: inspected cut %v %v, read cut %v", id, in.LinksCut, in.ImagesCut, m.LinksCut)
		}
		raw, err := s.Original(ctx, id)
		if !errors.Is(err, c.err) || id == 2 && (errors.Is(err, ErrCutShort) || errors.Is(err, ErrTooLarge)) || c.stored && !c.complete && !errors.Is(err, ErrPartial) {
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

func TestMessageReadCountsLinksNotShownAndKeepsItsText(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, raw: "Content-Type: multipart/alternative; boundary=b\r\n\r\n" +
		"--b\r\nContent-Type: text/plain\r\n\r\nNothing to see, https://example.com/ok\r\n" +
		"--b\r\nContent-Type: text/html\r\n\r\n<a href=\"https://example.net/r?c=1001\">Verify</a>" +
		"<a href=\"https://example.net/r?c=1001\">again</a><a href=\" https://example.com/ok \">ok</a>\r\n--b--\r\n"})
	f.add(msg{id: 2, body: "Hello."})
	// The reader takes this one for plain text, and the address is encoded there.
	f.add(msg{id: 3, raw: "From sender@example.com Tue Mar 10 12:00:00 2026\r\nContent-Type: text/html\r\nContent-Transfer-Encoding: base64\r\n\r\n" +
		"PGEgaHJlZj0iaHR0cHM6Ly9leGFtcGxlLm5ldC9nbyI+R288L2E+\r\n"})
	f.add(msg{id: 4, raw: "Content-Type: multipart/mixed\r\n\r\nno parts to find\r\n"})
	s := f.open()
	for id, want := range map[int64]struct {
		text  string
		count int
	}{1: {"Nothing to see, https://example.com/ok", 1}, 2: {"Hello.", 0},
		3: {"PGEgaHJlZj0iaHR0cHM6Ly9leGFtcGxlLm5ldC9nbyI+R288L2E+", 1}, 4: {"no parts to find", 0}} {
		m, err := s.Message(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if m.Text != want.text || m.LinksNotShown != want.count {
			t.Errorf("Message(%d) = %q, %d not shown", id, m.Text, m.LinksNotShown)
		}
		if m.LinksCut != (id == 4) {
			t.Errorf("Message(%d): LinksCut %v", id, m.LinksCut)
		}
	}
}
