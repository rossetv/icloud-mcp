package mail

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestLocateLookupAnswersFromTheDatabaseAlone(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, from: "ann@example.com", to: []string{"bob@example.com", "cy@example.com"}, subject: "Hi", body: "Hello."})
	s := f.open()
	ctx := context.Background()

	sum, err := s.Lookup(ctx, 1)
	if err != nil || sum.MailboxID == 0 || !strings.Contains(sum.From, "ann@example.com") || !slices.Equal(sum.To, []string{"bob@example.com", "cy@example.com"}) {
		t.Errorf("summary = %+v %v", sum, err)
	}
	if _, err := s.Lookup(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("a message the database lacks gave %v", err)
	}
}

func TestLocateLookupDoesNotReadTheMessageFile(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 1, from: "ann@example.com", to: []string{"bob@example.com"}, subject: "Big", body: strings.Repeat("lorem ipsum ", 200000)})
	s := f.open()
	ctx := context.Background()

	lookup := testing.AllocsPerRun(5, func() { _, _ = s.Lookup(ctx, 1) })
	full := testing.AllocsPerRun(5, func() { _, _ = s.Message(ctx, 1) })
	if lookup >= full/2 {
		t.Errorf("Lookup made %v allocations, Message %v", lookup, full)
	}
}

func TestLocateRecipientCountTakesEveryToAndCcRowAndNoBcc(t *testing.T) {
	f := newFixture(t, true)
	var to []string
	for i := range 120 {
		to = append(to, fmt.Sprintf("to%d@example.com", i))
	}
	f.add(msg{id: 1, to: to, subject: "Hi", body: "Hello."})
	fmt.Fprintf(&f.sql, "INSERT INTO recipients(message,address,type,position) VALUES(1,%d,1,0);\n", f.addr("cc@example.com", ""))
	fmt.Fprintf(&f.sql, "INSERT INTO recipients(message,address,type,position) VALUES(1,%d,2,0);\n", f.addr("bcc@example.com", ""))
	s := f.open()
	n, err := s.RecipientCount(context.Background(), 1)
	if err != nil || n != 121 {
		t.Errorf("count = %d %v, want 121", n, err)
	}
}

func TestLocateNewestIDIsTheHighestMessageRow(t *testing.T) {
	f := newFixture(t, true)
	f.add(msg{id: 3, subject: "A", body: "x"})
	f.add(msg{id: 7, subject: "B", body: "x"})
	if id, err := f.open().NewestID(context.Background()); err != nil || id != 7 {
		t.Errorf("newest = %d %v", id, err)
	}
}
