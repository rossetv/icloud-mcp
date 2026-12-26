package mailapp

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// CopyState says what became of the copy Mail may leave in Drafts after a send.
type CopyState int

const (
	CopyNone      CopyState = iota // no copy seen
	CopyTrashed                    // it was moved to Trash
	CopyKept                       // found, but it could not be moved
	CopyUnsure                     // one or more may be it, but that is not certain: none moved
	CopyUnchecked                  // Drafts could not be read
)

// LeftCopy is what was found in Drafts after a send; IDs names the copy, moved or not, or the drafts that may be it.
type LeftCopy struct {
	State CopyState
	IDs   []int64
}

// Drafts is looked at this often, and once more when the last look is the first to find a match.
const looks = 8

// message is what tells Mail's copy of a sent mail from other drafts.
type message struct {
	id          int64 // 0 for the mail sent
	subject     string
	sender      string
	to, cc, bcc []string // lower case, sorted, each once
}

func (a message) same(b message) bool {
	return a.subject == b.subject && strings.EqualFold(a.sender, b.sender) &&
		slices.Equal(a.to, b.to) && slices.Equal(a.cc, b.cc) && slices.Equal(a.bcc, b.bcc)
}

// readMessage reads {sender, to, cc, bcc} as the script gives it.
func readMessage(id int64, subject string, v any) (message, bool) {
	l, _ := v.([]any)
	if len(l) != 4 {
		return message{}, false
	}
	set := func(v any) []string {
		out := stringList(v)
		for i, a := range out {
			out[i] = strings.ToLower(a)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	sender, _ := l[0].(string)
	return message{id: id, subject: subject, sender: sender, to: set(l[1]), cc: set(l[2]), bcc: set(l[3])}, sender != ""
}

// readSend takes from a send's result the mail sent and the ids of the drafts that were there
// before it, each with whether it had the same subject.
func readSend(v any) (sent message, before map[int64]bool, ok bool) {
	l, _ := v.([]any)
	if len(l) < 7 {
		return
	}
	subject, _ := l[1].(string)
	if sent, ok = readMessage(0, subject, l[5]); !ok {
		return
	}
	listed, _ := l[6].([]any)
	if len(listed) != 2 {
		return sent, nil, false
	}
	ids, _ := listed[0].([]any)
	subjects, _ := listed[1].([]any)
	if len(ids) != len(subjects) {
		return sent, nil, false
	}
	before = make(map[int64]bool, len(ids))
	for i, x := range ids {
		id, isID := x.(int64)
		if !isID {
			return sent, nil, false
		}
		s, _ := subjects[i].(string)
		before[id] = s == subject
	}
	return sent, before, true
}

// lookAtDrafts returns the drafts with a subject. Mail's own filter ignores case.
func (m *Mailer) lookAtDrafts(ctx context.Context, subject string) ([]message, error) {
	select {
	case <-ctx.Done():
	case <-time.After(m.pause):
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	v, err := m.call(ctx, "draftsLike", subject)
	if err != nil {
		return nil, err
	}
	rows, _ := v.([]any)
	out := make([]message, 0, len(rows))
	for _, r := range rows {
		l, _ := r.([]any)
		if len(l) != 3 {
			return nil, errors.New("unreadable list of drafts")
		}
		id, _ := l[0].(int64)
		s, _ := l[1].(string)
		// A draft without a sender is listed all the same: it matches nothing.
		d, _ := readMessage(id, s, l[2])
		out = append(out, d)
	}
	return out, nil
}

// clearCopy moves to Trash the copy of a sent mail that Mail left in Drafts: a draft that is new,
// matches the mail in every part and is found so twice in a row. On any doubt nothing is moved.
// ownDraft is the draft that was sent, or 0; overlapped says whether another message was made meanwhile.
func (m *Mailer) clearCopy(ctx context.Context, result any, ownDraft int64, overlapped func() bool) LeftCopy {
	sent, before, ok := readSend(result)
	if !ok {
		return LeftCopy{State: CopyUnchecked}
	}
	var last int64    // the one match of the look before, to be seen again
	var sighted int64 // the one match of the latest look that succeeded
	seen, failed := false, false
	for look, limit := 1, looks; look <= limit; look++ {
		rows, err := m.lookAtDrafts(ctx, sent.subject)
		failed = err != nil
		if failed {
			last = 0
			continue
		}
		var found []int64
		present := make(map[int64]bool, len(rows))
		for _, d := range rows {
			present[d.id] = true
			if _, old := before[d.id]; !old && d.same(sent) {
				found = append(found, d.id)
			}
		}
		if len(found) == 0 {
			last, sighted = 0, 0
			continue
		}
		// Mail may give an older draft a new id, which would then pass for the copy.
		for id, sameSubject := range before {
			if sameSubject && id != ownDraft && !present[id] {
				return LeftCopy{State: CopyUnsure, IDs: found}
			}
		}
		if len(found) > 1 {
			return LeftCopy{State: CopyUnsure, IDs: found}
		}
		if found[0] == last {
			if overlapped() {
				return LeftCopy{State: CopyUnsure, IDs: found}
			}
			return m.trashCopy(ctx, last)
		}
		if !seen && look == looks {
			limit++
		}
		last, sighted, seen = found[0], found[0], true
	}
	switch {
	case sighted != 0:
		return LeftCopy{State: CopyUnsure, IDs: []int64{sighted}}
	case failed && !seen:
		return LeftCopy{State: CopyUnchecked}
	}
	return LeftCopy{State: CopyNone}
}

func (m *Mailer) trashCopy(ctx context.Context, id int64) LeftCopy {
	_, err := m.call(ctx, "trashCopy", id)
	switch {
	case err == nil:
		return LeftCopy{State: CopyTrashed, IDs: []int64{id}}
	case errors.Is(err, ErrNotFound) || errors.Is(err, ErrInTrash):
		return LeftCopy{State: CopyNone}
	}
	return LeftCopy{State: CopyKept, IDs: []int64{id}}
}
