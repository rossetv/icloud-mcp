package mailapp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

// The mail every send below sends.
var (
	sentTo  = []any{"a@example.com", "b@example.com"}
	sentBcc = []any{"c@example.net"}
)

const (
	sentSubject = "Quarterly report"
	sentFrom    = "me@example.com"
)

// draft is one row of a look at Drafts, by default the copy of the mail sent.
type draft struct {
	id          int64
	subject     string
	from        string
	to, cc, bcc []any
}

func copyOf(id int64, edit ...func(*draft)) []any {
	d := draft{id: id, subject: sentSubject, from: sentFrom, to: sentTo, cc: []any{}, bcc: sentBcc}
	for _, e := range edit {
		e(&d)
	}
	return []any{d.id, d.subject, []any{d.from, d.to, d.cc, d.bcc}}
}

func rows(r ...[]any) []any {
	out := []any{}
	for _, x := range r {
		out = append(out, x)
	}
	return out
}

var nothing = rows()

// drafts is a Mail app whose Drafts mailbox the test scripts.
type drafts struct {
	mu      sync.Mutex
	looks   []any // what each look finds, rows or an error; the last one repeats
	before  []any // the drafts there before the send: {ids, subjects}
	cc      []any // the Cc of the mail sent
	bcc     []any // the Bcc of the mail sent
	result  []any // overrides what the send returns
	sendErr error
	moveErr error
	kept    bool // sendDraft could not trash its own draft
	during  func(handler string, look int)

	looked int
	moved  []int64
}

func newDrafts(looks ...any) *drafts {
	return &drafts{looks: looks, before: []any{[]any{}, []any{}}, cc: []any{}, bcc: sentBcc}
}

func (f *drafts) Call(_ context.Context, h string, args ...any) (any, error) {
	f.mu.Lock()
	if h == "draftsLike" {
		f.looked++
	}
	look, during := f.looked, f.during
	f.mu.Unlock()
	if during != nil {
		during(h, look)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch h {
	case "draftsLike":
		if args[0] != sentSubject {
			return nil, errors.New("looked for another subject")
		}
		r := f.looks[min(look, len(f.looks))-1]
		if err, ok := r.(error); ok {
			return nil, err
		}
		return r, nil
	case "trashCopy":
		f.moved = append(f.moved, args[0].(int64))
		return row(0), f.moveErr
	case "settle":
		return nil, nil
	}
	send := args[len(args)-1] == true // composeMessage, replyTo
	switch h {
	case "forwardMessage":
		send = args[8] == true
	case "sendDraft":
		send = true
	}
	if !send {
		return row(1), nil
	}
	if f.result != nil {
		return f.result, f.sendErr
	}
	return []any{int64(0), sentSubject, "", "", !f.kept, []any{sentFrom, sentTo, f.cc, f.bcc}, f.before}, f.sendErr
}

const ownDraftID = 3

var sends = map[string]func(m *Mailer, ctx context.Context) (Acted, error){
	"send new": func(m *Mailer, ctx context.Context) (Acted, error) {
		return m.Compose(ctx, Draft{To: []string{"a@example.com"}, Send: true})
	},
	"reply": func(m *Mailer, ctx context.Context) (Acted, error) {
		return m.Reply(ctx, Ref{ID: 8}, ReplyOpts{Send: true})
	},
	"forward": func(m *Mailer, ctx context.Context) (Acted, error) {
		return m.Forward(ctx, Ref{ID: 8}, ForwardOpts{To: []string{"a@example.com"}, Send: true})
	},
	"send draft": func(m *Mailer, ctx context.Context) (Acted, error) {
		return m.SendDraft(ctx, Ref{ID: ownDraftID}, nil, 0)
	},
}

func mailer(f Runner) *Mailer {
	m := New(f)
	m.pause = 0
	return m
}

// forEachSend runs one case through each of the four sends.
func forEachSend(t *testing.T, check func(t *testing.T, send func(*Mailer, context.Context) (Acted, error))) {
	t.Helper()
	for name, send := range sends {
		t.Run(name, func(t *testing.T) { check(t, send) })
	}
}

func TestOnlyTheCopyOfTheMailJustSentIsMovedAfterTwoLooks(t *testing.T) {
	older := []any{[]any{int64(5)}, []any{sentSubject}}
	otherSubjectGone := []any{[]any{int64(5)}, []any{"Lunch"}}
	later := func(n int, then ...any) []any {
		return append(slices.Repeat([]any{nothing}, n), then...)
	}
	gone := func(n int) error { return &osa.Error{Kind: osa.KindScript, App: "Mail", Number: n} }
	broken := errors.New("broken")
	bcc := func(v ...any) func(*draft) { return func(d *draft) { d.bcc = v } }
	to := func(v ...any) func(*draft) { return func(d *draft) { d.to = v } }

	for name, c := range map[string]struct {
		looks   []any
		before  []any
		sentBcc []any
		sentCc  []any
		moveErr error
		state   CopyState
		ids     []int64
		moved   []int64
		looked  int
	}{
		"no copy":                              {looks: []any{nothing}, state: CopyNone, looked: 8},
		"one new copy":                         {looks: []any{rows(copyOf(10))}, state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 2},
		"a copy that appears later":            {looks: later(2, rows(copyOf(10))), state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 4},
		"recipients in another order and case": {looks: []any{rows(copyOf(10, to("B@Example.com", "a@example.com"), func(d *draft) { d.from = "Me@Example.com" }))}, state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 2},
		"several new copies":                   {looks: []any{rows(copyOf(10), copyOf(11))}, state: CopyUnsure, ids: []int64{10, 11}, looked: 1},
		"an older draft alone":                 {looks: []any{rows(copyOf(5))}, before: older, state: CopyNone, looked: 8},
		"an older draft and a new copy":        {looks: []any{rows(copyOf(5), copyOf(10))}, before: older, state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 2},
		"an older twin that vanished":          {looks: []any{rows(copyOf(10))}, before: older, state: CopyUnsure, ids: []int64{10}, looked: 1},
		"another draft that vanished":          {looks: []any{rows(copyOf(10))}, before: otherSubjectGone, state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 2},
		"another To":                           {looks: []any{rows(copyOf(10, to("a@example.com")))}, state: CopyNone, looked: 8},
		"another Cc":                           {looks: []any{rows(copyOf(10))}, sentCc: []any{"d@example.org"}, state: CopyNone, looked: 8},
		"another Bcc":                          {looks: []any{rows(copyOf(10, bcc("d@example.org")))}, state: CopyNone, looked: 8},
		"a Bcc on the mail only":               {looks: []any{rows(copyOf(10, bcc()))}, state: CopyNone, looked: 8},
		"a Bcc on the draft only":              {looks: []any{rows(copyOf(10))}, sentBcc: []any{}, state: CopyNone, looked: 8},
		"another sender":                       {looks: []any{rows(copyOf(10, func(d *draft) { d.from = "other@example.com" }))}, state: CopyNone, looked: 8},
		"a subject that differs in case":       {looks: []any{rows(copyOf(10, func(d *draft) { d.subject = "quarterly report" }))}, state: CopyNone, looked: 8},
		"a copy that Mail removes":             {looks: []any{rows(copyOf(10)), nothing}, state: CopyNone, looked: 8},
		"a copy gone when it is moved":         {looks: []any{rows(copyOf(10))}, moveErr: gone(errNoMessage), state: CopyNone, moved: []int64{10}, looked: 2},
		"a copy already in Trash":              {looks: []any{rows(copyOf(10))}, moveErr: gone(errInTrash), state: CopyNone, moved: []int64{10}, looked: 2},
		"a move that fails":                    {looks: []any{rows(copyOf(10))}, moveErr: gone(errNoTrash), state: CopyKept, ids: []int64{10}, moved: []int64{10}, looked: 2},
		"first seen on the 8th look":           {looks: later(7, rows(copyOf(10))), state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 9},
		"seen on the 8th, gone on the 9th":     {looks: later(7, rows(copyOf(10)), nothing), state: CopyNone, looked: 9},
		"seen on the 8th, the 9th fails":       {looks: later(7, rows(copyOf(10)), broken), state: CopyUnsure, ids: []int64{10}, looked: 9},
		"another id on the last look":          {looks: append(later(6, rows(copyOf(10))), rows(copyOf(11))), state: CopyUnsure, ids: []int64{11}, looked: 8},
		"every look fails":                     {looks: []any{broken}, state: CopyUnchecked, looked: 8},
		"a failure, then a copy":               {looks: []any{broken, rows(copyOf(10))}, state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 3},
		"a failure between two sightings":      {looks: []any{rows(copyOf(10)), broken, rows(copyOf(10))}, state: CopyTrashed, ids: []int64{10}, moved: []int64{10}, looked: 4},
		"a later look fails":                   {looks: []any{nothing, broken}, state: CopyUnchecked, looked: 8},
		"a failure, then only empty looks":     {looks: []any{broken, nothing}, state: CopyNone, looked: 8},
		"a look fails after a sighting":        {looks: []any{rows(copyOf(10)), broken}, state: CopyUnsure, ids: []int64{10}, looked: 8},
		"a look fails after it is gone":        {looks: []any{rows(copyOf(10)), nothing, broken}, state: CopyNone, looked: 8},
		"Drafts unreadable before":             {looks: []any{rows(copyOf(10))}, before: []any{nil}, state: CopyUnchecked},
	} {
		t.Run(name, func(t *testing.T) {
			forEachSend(t, func(t *testing.T, send func(*Mailer, context.Context) (Acted, error)) {
				f := newDrafts(c.looks...)
				f.moveErr = c.moveErr
				if c.before != nil {
					f.before = c.before
				}
				if c.sentBcc != nil {
					f.bcc = c.sentBcc
				}
				if c.sentCc != nil {
					f.cc = c.sentCc
				}
				a, err := send(mailer(f), context.Background())
				if err != nil {
					t.Fatalf("a sent mail came out as an error: %v", err)
				}
				if a.Copy.State != c.state || !slices.Equal(a.Copy.IDs, c.ids) {
					t.Errorf("copy %+v, want state %d ids %v", a.Copy, c.state, c.ids)
				}
				if !slices.Equal(f.moved, c.moved) {
					t.Errorf("moved %v, want %v", f.moved, c.moved)
				}
				if f.looked != c.looked {
					t.Errorf("looked %d times, want %d", f.looked, c.looked)
				}
			})
		})
	}
}

func TestAResultWithoutTheSendersDetailsLooksAtNothing(t *testing.T) {
	for name, result := range map[string][]any{
		"short":          {int64(0), sentSubject, "", "", true},
		"no details":     {int64(0), sentSubject, "", "", true, nil, []any{[]any{}, []any{}}},
		"no sender":      {int64(0), sentSubject, "", "", true, []any{"", sentTo, []any{}, []any{}}, []any{[]any{}, []any{}}},
		"uneven listing": {int64(0), sentSubject, "", "", true, []any{sentFrom, sentTo, []any{}, []any{}}, []any{[]any{int64(5)}, []any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDrafts(rows(copyOf(10)))
			f.result = result
			a, err := mailer(f).Compose(context.Background(), Draft{To: []string{"a@example.com"}, Send: true})
			if err != nil || a.Copy.State != CopyUnchecked || f.looked != 0 {
				t.Errorf("copy %+v, err %v, %d looks", a.Copy, err, f.looked)
			}
		})
	}
}

func TestAfterASendThatDidNotSucceedDraftsIsNotLookedAt(t *testing.T) {
	for name, fail := range map[string]error{
		"unknown outcome": &osa.Error{Kind: osa.KindTimeout, App: "Mail"},
		"never started":   osa.ErrNotStarted,
		"refused":         &osa.Error{Kind: osa.KindScript, App: "Mail", Number: errSendFail},
	} {
		t.Run(name, func(t *testing.T) {
			forEachSend(t, func(t *testing.T, send func(*Mailer, context.Context) (Acted, error)) {
				f := newDrafts(rows(copyOf(10)))
				f.sendErr = fail
				if _, err := send(mailer(f), context.Background()); err == nil {
					t.Fatal("no error")
				}
				if f.looked != 0 || len(f.moved) != 0 {
					t.Errorf("looked %d times, moved %v", f.looked, f.moved)
				}
			})
		})
	}
}

func TestACallThatEndsDuringTheLooksStillReportsTheSend(t *testing.T) {
	for name, c := range map[string]struct {
		look  any
		state CopyState
		ids   []int64
	}{
		"nothing seen": {nothing, CopyUnchecked, nil},
		"a copy seen":  {rows(copyOf(10)), CopyUnsure, []int64{10}},
	} {
		t.Run(name, func(t *testing.T) {
			forEachSend(t, func(t *testing.T, send func(*Mailer, context.Context) (Acted, error)) {
				ctx, cancel := context.WithCancel(context.Background())
				f := newDrafts(c.look)
				f.during = func(h string, _ int) {
					if h == "draftsLike" {
						cancel()
					}
				}
				a, err := send(mailer(f), ctx)
				if err != nil || a.Copy.State != c.state || !slices.Equal(a.Copy.IDs, c.ids) || len(f.moved) != 0 {
					t.Errorf("copy %+v, err %v, moved %v", a.Copy, err, f.moved)
				}
			})
		})
	}
}

func TestACopyIsNotMovedWhenAnotherMessageWasMadeMeanwhile(t *testing.T) {
	compose := func(m *Mailer, send bool) {
		if _, err := m.Compose(context.Background(), Draft{To: []string{"a@example.com"}, Send: send}); err != nil {
			t.Error(err)
		}
	}
	// A save that starts during the looks, and one that started before the send and has not ended.
	t.Run("saved during the looks", func(t *testing.T) {
		forEachSend(t, func(t *testing.T, send func(*Mailer, context.Context) (Acted, error)) {
			f := newDrafts(rows(copyOf(10)))
			m := mailer(f)
			f.during = func(h string, look int) {
				if h == "draftsLike" && look == 1 {
					compose(m, false)
				}
			}
			a, err := send(m, context.Background())
			if err != nil || a.Copy.State != CopyUnsure || !slices.Equal(a.Copy.IDs, []int64{10}) || len(f.moved) != 0 {
				t.Errorf("copy %+v, err %v, moved %v", a.Copy, err, f.moved)
			}
		})
	})
	t.Run("a save still running from before", func(t *testing.T) {
		f := newDrafts(rows(copyOf(10)))
		m := mailer(f)
		inSave, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once sync.Once
		f.during = func(h string, _ int) {
			first := false
			if h == "composeMessage" {
				once.Do(func() { first = true })
			}
			if first {
				close(inSave)
				<-release
			}
		}
		go func() {
			defer close(done)
			compose(m, false)
		}()
		<-inSave
		a, err := m.Reply(context.Background(), Ref{ID: 8}, ReplyOpts{Send: true})
		close(release)
		<-done
		if err != nil || a.Copy.State != CopyUnsure || len(f.moved) != 0 {
			t.Errorf("copy %+v, err %v, moved %v", a.Copy, err, f.moved)
		}
	})
	t.Run("a save that ended before", func(t *testing.T) {
		f := newDrafts(rows(copyOf(10)))
		m := mailer(f)
		compose(m, false)
		a, err := m.Reply(context.Background(), Ref{ID: 8}, ReplyOpts{Send: true})
		if err != nil || a.Copy.State != CopyTrashed {
			t.Errorf("copy %+v, err %v", a.Copy, err)
		}
	})
}

func TestASavedDraftIsNotLookedFor(t *testing.T) {
	f := newDrafts(rows(copyOf(10)))
	a, err := mailer(f).Compose(context.Background(), Draft{})
	if err != nil || a.Copy.State != CopyNone || f.looked != 0 {
		t.Errorf("copy %+v, err %v, %d looks", a.Copy, err, f.looked)
	}
}

func TestTheDraftBeingSentIsNotTakenForAnOlderTwin(t *testing.T) {
	// The sent draft has gone from Drafts, to Trash, by the time of the looks. Whether that
	// move worked or not, Mail's copy is cleared and a kept draft is still reported.
	for name, kept := range map[string]bool{"trashed": false, "kept": true} {
		t.Run(name, func(t *testing.T) {
			f := newDrafts(rows(copyOf(10)))
			f.kept = kept
			f.before = []any{[]any{int64(ownDraftID)}, []any{sentSubject}}
			a, err := mailer(f).SendDraft(context.Background(), Ref{ID: ownDraftID}, nil, 0)
			if errors.Is(err, ErrDraftKept) != kept || err != nil && !kept || a.Copy.State != CopyTrashed {
				t.Errorf("copy %+v, err %v", a.Copy, err)
			}
		})
	}
}

func TestDraftsAreListedBeforeTheMessageIsMade(t *testing.T) {
	inOrder(t, "composeMessage", "my draftsNow()", "my buildMessage(")
	inOrder(t, "replyTo", "my draftsNow()", "to reply orig")
	inOrder(t, "forwardMessage", "my draftsNow()", "to forward orig")
	inOrder(t, "sendDraft", "my draftsNow()", "my buildMessage(")
	inOrder(t, "finish", "my addressesOf(m)", "(send m)")
}

func TestOnlyADraftsMessageCanBeTrashedAsACopy(t *testing.T) {
	inOrder(t, "trashCopy", "messages of drafts mailbox whose id is pId", "number 9001", "my toTrash(")
	h := handlerOf(t, "trashCopy")
	if strings.Contains(h, "findMsg") || strings.Contains(h, "findDraft") {
		t.Error("trashCopy looks outside the drafts mailbox")
	}
}
