package notes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/paging"
)

type madeUp struct {
	id, name, text string
	hour           int // when it was made
	changed        int // hours after that
	locked, broken bool
	trashed        bool
}

var day = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

// app answers the script's handlers as Notes would, from notes. A search goes through at most
// perCall notes, as if its time was over then; 0 is no limit.
type app struct {
	*fake
	notes   []madeUp
	perCall int
}

func newApp(ns ...madeUp) *app {
	a := &app{fake: &fake{}, notes: ns}
	describe := func(n madeUp) any {
		r := row(n.id, n.locked, n.text)
		r["nname"] = n.name
		return r
	}
	find := func(id string) madeUp {
		return a.notes[slices.IndexFunc(a.notes, func(n madeUp) bool { return n.id == id })]
	}
	a.reply = map[string]func([]any) (any, error){
		"listNotes": func([]any) (any, error) {
			col := map[string][]any{"ids": {}, "nnames": {}, "ctimes": {}, "mtimes": {}, "lockeds": {}, "trashed": {}}
			for _, n := range a.notes {
				made := day.Add(time.Duration(n.hour) * time.Hour)
				for k, v := range map[string]any{"ids": n.id, "nnames": n.name, "ctimes": made, "mtimes": made.Add(time.Duration(n.changed) * time.Hour), "lockeds": n.locked} {
					col[k] = append(col[k], v)
				}
				if n.trashed {
					col["trashed"] = append(col["trashed"], n.id)
				}
			}
			out := map[string]any{}
			for k, v := range col {
				out[k] = v
			}
			return out, nil
		},
		"describeNotes": func(args []any) (any, error) {
			out := []any{}
			for _, id := range args[0].([]string) {
				if n := find(id); !n.broken {
					out = append(out, describe(n))
				}
			}
			return out, nil
		},
		"searchNotes": func(args []any) (any, error) {
			ids, limit := args[1].([]string), args[2].(int)
			hits, passed, skipped := []any{}, 0, 0
			for _, id := range ids {
				if a.perCall > 0 && passed == a.perCall || len(hits) == limit {
					break
				}
				passed++
				switch n := find(id); {
				case n.locked:
					return nil, errors.New("the text of a locked note was asked for")
				case n.broken:
					skipped++
				case strings.Contains(strings.ToLower(n.text), strings.ToLower(args[0].(string))):
					hits = append(hits, describe(n))
				}
			}
			return map[string]any{"hits": hits, "passed": int64(passed), "skipped": int64(skipped)}, nil
		},
	}
	return a
}

func (a *app) asked(handler string) (out []call) {
	for _, c := range a.calls {
		if c.handler == handler {
			out = append(out, c)
		}
	}
	return out
}

func noteIDs(ns []Note) []string {
	out := []string{}
	for _, n := range ns {
		out = append(out, n.ID)
	}
	return out
}

func TestFindPagesGiveEachMatchOnceWhereverTheTimeRunsOut(t *testing.T) {
	a := newApp(
		madeUp{id: "a", name: "old needle", text: "old needle", hour: 1},
		madeUp{id: "b", name: "plan", text: "a Needle", hour: 2},
		madeUp{id: "c", name: "plan", text: "hay", hour: 3},
		madeUp{id: "d", name: "safe", locked: true, hour: 4},
		madeUp{id: "e", name: "plan", text: "needle", hour: 5},
		madeUp{id: "f", name: "plan", text: "needle", hour: 5},
		madeUp{id: "g", name: "gone needle", text: "needle", hour: 6, trashed: true},
		madeUp{id: "h", name: "NEEDLE safe", locked: true, hour: 7},
		madeUp{id: "i", name: "plan", text: "hay", hour: 8},
		madeUp{id: "j", name: "safe", locked: true, hour: 9},
	)
	want := []string{"h", "a", "f", "e", "b"}
	for _, limit := range []int{1, 2, 20} {
		for perCall := range 6 {
			t.Run(fmt.Sprintf("limit %d, %d a call", limit, perCall), func(t *testing.T) {
				a.perCall = perCall
				got, cursor, locked := []string{}, "", 0
				for page := range 20 {
					f, err := New(a).Find(context.Background(), "needle", "", limit, cursor)
					if err != nil {
						t.Fatal(err)
					}
					if len(f.Notes) > limit {
						t.Fatalf("%d notes on a page of %d", len(f.Notes), limit)
					}
					if len(f.Notes) == 0 && f.Next != "" && f.SearchedTo.IsZero() {
						t.Fatal("an empty page does not say how far it got")
					}
					got, locked = append(got, noteIDs(f.Notes)...), locked+f.Locked
					a.notes[2].changed = page // an edit while the search goes on
					if cursor = f.Next; cursor == "" {
						break
					}
				}
				if cursor != "" || !slices.Equal(got, want) || locked != 2 {
					t.Errorf("got %v and %d locked, want %v and 2", got, locked, want)
				}
			})
		}
	}
}

func TestFindGoesOnThroughOlderNotesUntilItFindsSomething(t *testing.T) {
	var ns []madeUp
	for i := range 3 * searchBatch {
		ns = append(ns, madeUp{id: fmt.Sprintf("%03d", i), name: "plan", text: "hay", hour: i})
	}
	ns[searchBatch+20].text, ns[5].text = "needle", "needle"
	a := newApp(ns...)
	f, err := New(a).Find(context.Background(), "needle", "", 0, "")
	if err != nil || !slices.Equal(noteIDs(f.Notes), []string{"120"}) || f.Next == "" {
		t.Fatalf("%v %v next=%q", err, noteIDs(f.Notes), f.Next)
	}
	if n := len(a.asked("searchNotes")); n != 2 {
		t.Errorf("%d calls, want it to stop after the batch with a match", n)
	}
}

func TestFindCountsNotesItCannotRead(t *testing.T) {
	a := newApp(madeUp{id: "a", name: "needle", broken: true, hour: 1}, madeUp{id: "b", name: "plan", broken: true, hour: 2})
	f, err := New(a).Find(context.Background(), "needle", "", 0, "")
	if err != nil || !slices.Equal(noteIDs(f.Notes), []string{"a"}) || f.Notes[0].Name != "needle" || f.Skipped != 1 {
		t.Errorf("%+v, %v", f, err)
	}
}

func TestFindMatchesANameInAnotherUnicodeForm(t *testing.T) {
	a := newApp(madeUp{id: "a", name: "Cafe\u0301", locked: true})
	if f, err := New(a).Find(context.Background(), "caf\u00c9", "", 0, ""); err != nil || len(f.Notes) != 1 {
		t.Errorf("%+v, %v", f, err)
	}
}

func TestAFailedTextSearchIsNoEmptyPage(t *testing.T) {
	boom := errors.New("boom")
	a := newApp(madeUp{id: "a", name: "needle", hour: 1}, madeUp{id: "b", name: "plan", text: "needle", hour: 2})
	a.reply["searchNotes"] = func([]any) (any, error) { return nil, boom }
	c := New(a)
	f, err := c.Find(context.Background(), "needle", "", 0, "")
	if err != nil || !slices.Equal(noteIDs(f.Notes), []string{"a"}) || f.Next == "" {
		t.Fatalf("the names: %+v, %v", f, err)
	}
	if f, err := c.Find(context.Background(), "needle", "", 0, f.Next); !errors.Is(err, boom) {
		t.Errorf("the texts: %+v, %v", f, err)
	}
	a.reply["searchNotes"] = ret(map[string]any{"hits": []any{}, "passed": int64(0)})
	if f, err := c.Find(context.Background(), "plank", "", 0, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("no time: %+v, %v", f, err)
	}
	late := &osa.Error{Kind: osa.KindPermission, App: "Notes"}
	a.reply["listNotes"] = func([]any) (any, error) { return nil, late }
	if _, err := c.Find(context.Background(), "needle", "", 0, ""); !errors.Is(err, late) {
		t.Errorf("no access: %v", err)
	}
}

func TestFindRefusesACursorItDidNotGive(t *testing.T) {
	c := New(newApp())
	for _, cursor := range []string{"?", paging.Position{At: 5, ID: "7"}.Cursor()} {
		if _, err := c.Find(context.Background(), "x", "", 0, cursor); !errors.Is(err, paging.ErrCursor) {
			t.Errorf("%q: %v", cursor, err)
		}
	}
	if f, err := c.Find(context.Background(), "", "", 0, paging.Position{At: 5, ID: inTexts}.Cursor()); !errors.Is(err, paging.ErrCursor) {
		t.Errorf("a list has no pages, but a cursor gave %+v, %v", f, err)
	}
}

func TestFindPassesHostileTextAsArgumentAndItsBudget(t *testing.T) {
	a := newApp(madeUp{id: "a", name: "plan"})
	if _, err := New(a).Find(context.Background(), hostile, "id1", 100000, ""); err != nil {
		t.Fatal(err)
	}
	if got := a.asked("listNotes"); len(got) != 1 || got[0].args[0] != "id1" {
		t.Errorf("listed %+v", got)
	}
	got := a.asked("searchNotes")
	if len(got) != 1 || got[0].args[0] != hostile || got[0].args[2] != maxLimit {
		t.Fatalf("searched %+v", got)
	}
	if budget := got[0].args[3].(int); budget < 15 || budget > 20 {
		t.Errorf("a budget of %d seconds", budget)
	}
}

func TestFindWithoutTextListsTheNewestNotesOnly(t *testing.T) {
	a := newApp(madeUp{id: "old", hour: 1}, madeUp{id: "changed", hour: 0, changed: 9}, madeUp{id: "gone", hour: 8, trashed: true}, madeUp{id: "middle", hour: 5})
	f, err := New(a).Find(context.Background(), "", "fid", 2, "")
	if err != nil || !slices.Equal(noteIDs(f.Notes), []string{"changed", "middle"}) || f.Total != 3 {
		t.Fatalf("%+v, %v", f, err)
	}
	if ids := a.asked("describeNotes")[0].args[0].([]string); len(ids) != 2 {
		t.Errorf("described %v", ids)
	}
}

func TestFindRefusesMismatchedLists(t *testing.T) {
	f := &fake{reply: map[string]func([]any) (any, error){
		"listNotes": ret(map[string]any{"ids": []any{"a", "b"}, "nnames": []any{"a"}}),
	}}
	if _, err := New(f).Find(context.Background(), "", "", 5, ""); !errors.Is(err, errShape) {
		t.Fatalf("err %v", err)
	}
}

func TestLockedNotesShowNoText(t *testing.T) {
	a := newApp(madeUp{id: "a", name: "needle", text: strings.Repeat("é", 300)}, madeUp{id: "b", name: "needle", text: "secret", locked: true, hour: 1})
	f, err := New(a).Find(context.Background(), "needle", "", 0, "")
	if err != nil || f.Notes[0].Snippet != "" || !f.Notes[0].Locked || len([]rune(f.Notes[1].Snippet)) != snippetLen {
		t.Errorf("%+v, %v", f.Notes, err)
	}
}

// The script's own loop, run on made-up notes in place of the Notes app's.
func TestTheScriptStopsAtItsLimitAndGoesPastANoteItCannotRead(t *testing.T) {
	stub := "on fakeNote(t)\nif t is \"bad\" then error \"unreadable\"\nreturn {ptext:t}\nend fakeNote\non describeNote(n)\nreturn ptext of n\nend describeNote\n"
	handler := strings.NewReplacer(`tell application "Notes"`, "tell me", "note id (contents of nid)", "my fakeNote(contents of nid)", "plaintext of n", "ptext of n").
		Replace("on searchNotes(" + handlerOf(t, "searchNotes") + "\nend searchNotes\n")
	s, err := osa.Compile("Notes", stub+handler)
	if err != nil {
		t.Fatal(err, errors.Unwrap(err))
	}
	for _, c := range []struct {
		limit, budget int
		want          string
	}{
		{10, 20, "map[hits:[a Needle needle] passed:4 skipped:1]"},
		{1, 20, "map[hits:[a Needle] passed:2 skipped:1]"},
		{10, -5, "map[hits:[] passed:0 skipped:0]"},
	} {
		got, err := s.Call(context.Background(), "searchNotes", "needle", []string{"bad", "a Needle", "hay", "needle"}, c.limit, c.budget)
		if err != nil || fmt.Sprint(got) != c.want {
			t.Errorf("limit %d, budget %d: %v, %v, want %s", c.limit, c.budget, got, err, c.want)
		}
	}
}
