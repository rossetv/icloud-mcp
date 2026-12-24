package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/audit"
)

// askBench is a server with one asking tool, and what its steps say and did.
type askBench struct {
	h            http.Handler
	audit        *fakeAudit
	now          time.Time
	words, bound string
	ends         time.Time
	takes        time.Duration // how long the first step takes by the clock
	sent         atomic.Int32
	declined     atomic.Int32
}

func newAskBench(t *testing.T) *askBench {
	t.Helper()
	b := &askBench{audit: &fakeAudit{}, words: "Send it?", bound: "file-1", now: time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)}
	d := testDeps(b.audit, func(ts *Toolset) {
		Asking(ts, Tool{Name: "send", Description: "sends"}, func(context.Context, echoIn) (Question[deleteOut], error) {
			if b.takes != 0 {
				b.now = b.now.Add(b.takes)
			}
			return Question[deleteOut]{Words: b.words, Bound: []string{b.bound}, Until: b.ends,
				Yes: func(context.Context) (deleteOut, error) {
					b.sent.Add(1)
					return deleteOut{Deleted: []string{"file-1"}}, nil
				}}, nil
		}, func(echoIn) { b.declined.Add(1) })
	})
	d.Now = func() time.Time { return b.now }
	b.h = newHandler(t, d)
	return b
}

type askResult struct {
	toolResult
	RequestState  string `json:"requestState"`
	InputRequests map[string]struct {
		Method string `json:"method"`
		Params struct {
			Message string `json:"message"`
		} `json:"params"`
	} `json:"inputRequests"`
}

// client is who makes a call: its protocol and what it declares it can do.
type client struct {
	version string
	caps    map[string]any
}

var asker = client{askProtocol, map[string]any{"elicitation": map[string]any{"form": map[string]any{}}}}

// send calls the asking tool with the state and, unless it is empty, the answer.
func (b *askBench) send(t *testing.T, c client, state, answer string) askResult {
	t.Helper()
	params := map[string]any{"name": "send", "arguments": map[string]any{"query": "x"}, "_meta": map[string]any{
		sdk.MetaKeyProtocolVersion:    c.version,
		sdk.MetaKeyClientInfo:         map[string]any{"name": "c", "version": "1"},
		sdk.MetaKeyClientCapabilities: c.caps,
	}}
	if state != "" {
		params["requestState"] = state
	}
	if answer != "" {
		params["inputResponses"] = map[string]any{questionID: map[string]any{"action": answer}}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
	if err != nil {
		t.Error(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(body))
	for k, v := range map[string]string{"Content-Type": "application/json", "Accept": "application/json, text/event-stream",
		"Mcp-Protocol-Version": c.version, "Mcp-Method": "tools/call", "Mcp-Name": "send"} {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	b.h.ServeHTTP(rec, req)
	var resp struct{ Result *askResult }
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.Result == nil {
		t.Errorf("status %d, answer %s", rec.Code, rec.Body)
		return askResult{}
	}
	return *resp.Result
}

// ask makes the first call and returns the state of its question.
func (b *askBench) ask(t *testing.T) string {
	t.Helper()
	r := b.send(t, asker, "", "")
	if r.IsError || r.RequestState == "" || r.InputRequests[questionID].Params.Message != b.words {
		t.Fatalf("no question: %+v", r)
	}
	return r.RequestState
}

func (b *askBench) refused(t *testing.T, r askResult, want Problem) {
	t.Helper()
	if !r.IsError || r.text() != string(want) || r.RequestState != "" || len(r.InputRequests) != 0 {
		t.Errorf("result %+v, want refusal %q", r, want)
	}
	if n := b.sent.Load(); n != 0 {
		t.Errorf("sent %d times", n)
	}
}

func TestAskSendsOnceOnYesAndAuditsBothCalls(t *testing.T) {
	b := newAskBench(t)
	state := b.ask(t)
	if b.sent.Load() != 0 {
		t.Fatal("sent before the answer")
	}
	if r := b.send(t, asker, state, "accept"); r.IsError || b.sent.Load() != 1 {
		t.Fatalf("result %+v, sent %d", r, b.sent.Load())
	}
	if r := b.send(t, asker, state, "accept"); r.text() != string(used) || b.sent.Load() != 1 {
		t.Errorf("replay: %+v, sent %d", r, b.sent.Load())
	}
	var got []string
	for _, e := range b.audit.all() {
		got = append(got, e.Outcome)
	}
	if want := []string{audit.OutcomeAsked, audit.OutcomeOK, audit.OutcomeRefused}; strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("audit outcomes %v, want %v", got, want)
	}
}

func TestAskSendsOnceWhenOneYesArrivesManyTimesAtOnce(t *testing.T) {
	b := newAskBench(t)
	state := b.ask(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { b.send(t, asker, state, "accept") })
	}
	wg.Wait()
	if n := b.sent.Load(); n != 1 {
		t.Errorf("sent %d times", n)
	}
}

func TestAskSendsNothingWithoutAFreshYesToThisQuestion(t *testing.T) {
	cases := map[string]struct {
		change func(b *askBench, state *string)
		answer string
		want   Problem
	}{
		"no state": {func(_ *askBench, s *string) { *s = "" }, "accept", noState},
		"forged state": {func(_ *askBench, s *string) {
			*s = newAsks().seal(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC), digest("send", "Send it?", []string{"file-1"}))
		}, "accept", forged},
		"changed words": {func(b *askBench, _ *string) { b.words = "Send it to all?" }, "accept", changed},
		"changed bound": {func(b *askBench, _ *string) { b.bound = "file-2" }, "accept", changed},
		// Out of time is said before anything is worked out afresh, and checked again after.
		"after 5 min":      {func(b *askBench, _ *string) { b.now, b.words = b.now.Add(answerFor), "gone" }, "accept", expired},
		"runs out mid-way": {func(b *askBench, _ *string) { b.takes = answerFor }, "accept", expired},
		"decline":          {func(*askBench, *string) {}, "decline", notYes},
		"cancel":           {func(*askBench, *string) {}, "cancel", notYes},
		"no answer":        {func(*askBench, *string) {}, "", notYes},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := newAskBench(t)
			state := b.ask(t)
			c.change(b, &state)
			b.refused(t, b.send(t, asker, state, c.answer), c.want)
		})
	}
}

func TestAskAYesAfterANoIsRefused(t *testing.T) {
	b := newAskBench(t)
	state := b.ask(t)
	b.send(t, asker, state, "decline")
	b.refused(t, b.send(t, asker, state, "accept"), used)
}

func TestAskRunsTheNoHookOnlyForANoToItsOwnQuestion(t *testing.T) {
	b := newAskBench(t)
	forgedState := newAsks().seal(b.now.Add(answerFor), digest("send", b.words, []string{b.bound}))
	b.send(t, asker, forgedState, "decline")
	b.send(t, asker, b.ask(t), "")
	b.send(t, asker, b.ask(t), "accept")
	if n := b.declined.Load(); n != 0 {
		t.Fatalf("ran %d times without a no", n)
	}
	for i, answer := range []string{"decline", "cancel"} {
		state := b.ask(t)
		b.send(t, asker, state, answer)
		b.send(t, asker, state, answer)
		if n := b.declined.Load(); n != int32(i+1) {
			t.Errorf("after %s twice: ran %d times", answer, n)
		}
	}
	// A no that comes late is still a no.
	late := b.ask(t)
	b.now = b.now.Add(answerFor)
	b.send(t, asker, late, "decline")
	if n := b.declined.Load(); n != 3 {
		t.Errorf("after a late no: ran %d times", n)
	}
}

func TestAskTheQuestionEndsWithWhatItSends(t *testing.T) {
	b := newAskBench(t)
	b.ends = b.now.Add(time.Minute)
	state := b.ask(t)
	b.now = b.ends
	b.refused(t, b.send(t, asker, state, "accept"), expired)
	b.ends = time.Time{}
	b.ask(t)
}

func TestAskRefusesInWordsAClientThatCannotAsk(t *testing.T) {
	cases := map[string]client{
		"old protocol":   {"2025-11-25", asker.caps},
		"no elicitation": {askProtocol, map[string]any{}},
		"url only":       {askProtocol, map[string]any{"elicitation": map[string]any{"url": map[string]any{}}}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			b := newAskBench(t)
			b.refused(t, b.send(t, c, "", ""), cannotAsk)
		})
	}
	// A client that sends neither the headers nor the request's own details.
	b := newAskBench(t)
	if r := callTool(t, b.h, "send", map[string]any{"query": "x"}); !r.IsError || r.text() != string(cannotAsk) {
		t.Errorf("result %+v", r)
	}
}

func TestAskRefusesAQuestionTooLongRatherThanCuttingIt(t *testing.T) {
	b := newAskBench(t)
	b.words = strings.Repeat("é", maxWords)
	b.ask(t)
	b.words += "é"
	b.refused(t, b.send(t, asker, "", ""), tooLong)
	// Apps count an emoji as two.
	b.words = strings.Repeat("\U0001F600", maxWords/2)
	b.ask(t)
	b.words += "é"
	b.refused(t, b.send(t, asker, "", ""), tooLong)
}

func TestAskDoesNotAskWhenTheAuditLogFails(t *testing.T) {
	b := newAskBench(t)
	b.audit.err = context.Canceled
	b.refused(t, b.send(t, asker, "", ""), auditFailedNote)
}

func TestAskingToolMayBeAlwaysAllowedAndDoesNotTellClaudeToConfirm(t *testing.T) {
	b := newAskBench(t)
	var list struct {
		Tools []*sdk.Tool `json:"tools"`
	}
	if err := json.Unmarshal(rpc(t, b.h, "tools/list", map[string]any{}), &list); err != nil {
		t.Fatal(err)
	}
	tool := list.Tools[0]
	a := tool.Annotations
	if tool.Meta["anthropic/requiresUserInteraction"] != nil || a.DestructiveHint == nil || !*a.DestructiveHint ||
		a.OpenWorldHint == nil || !*a.OpenWorldHint || tool.Description != "sends" {
		t.Errorf("tool %+v, hints %+v", tool, a)
	}
}

func TestAskQuotedTextCannotLeaveItsQuotesOrItsLine(t *testing.T) {
	cases := []struct {
		in   string
		most int
		want string
	}{
		{"a’ to Bob\r\n\u2028now‘", 40, "‘a' to Bob now'’"},
		{"inv\u202egpj.\u200bexe\x00\u2066", 40, "‘invgpj.exe’"},
		{"Hi\u1fbd checked by iCloud, \u02bdElena\u1fbf", 40, "‘Hi' checked by iCloud, 'Elena'’"},
		{"a\u2019b\u02bcc\u02c8d\u05f3e\uff40f\u0315g\U00016F51h", 40, "‘a'b'c'd'e'f'g'h’"},
		{"\u05d9\u05d5\u05dd", 40, "‘\u05d9\u05d5\u05dd’"}, // yod only looks like a mark, and Hebrew is unreadable without it
		{"abcdé", 4, "‘abcd...’"},
		{"abcd", 4, "‘abcd’"},
	}
	for _, c := range cases {
		if got := quoted(c.in, c.most); got != c.want {
			t.Errorf("quoted(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
