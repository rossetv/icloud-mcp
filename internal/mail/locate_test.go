package mail

import (
	"context"
	"errors"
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
