package mcp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rossetv/icloud-mcp/internal/waiting"
)

// Question is what a call of an asking tool comes down to.
type Question[Out any] struct {
	// Words is what the person is asked: one plain paragraph, with any text
	// from outside passed through quoted.
	Words string
	// Bound is what a yes is also tied to though the words may not tell it
	// apart, such as a file's id and content hash, or the exact recipient. The
	// order counts.
	Bound []string
	// Until is when what would be sent is gone, or zero.
	Until time.Time
	// Yes does what was asked. It runs only after the person's yes.
	Yes func(context.Context) (Out, error)
}

// Asker works out a call's question and changes nothing. It runs for the call
// that asks and again for the call that brings the answer.
type Asker[In, Out any] func(ctx context.Context, in In) (Question[Out], error)

// Asking adds a destructive tool that puts a question to the person and acts
// only on their yes. Its Out must be Audited. no, when not nil, runs when the
// person declines or closes a question of this server, however late; a late
// answer sent twice runs it twice.
func Asking[In, Out any](ts *Toolset, t Tool, ask Asker[In, Out], no func(In)) {
	if ts.asks == nil {
		ts.asks = newAsks()
	}
	t.OpenWorld = true
	add(ts, t, kindAsking, func(req *sdk.CallToolRequest) Handler[In, Out] {
		return func(ctx context.Context, in In) (Out, error) {
			return consent(ctx, ts, t.Name, req, ask, no, in)
		}
	})
}

const (
	answerFor = 5 * time.Minute
	// The first protocol on which a question can be put by a server that keeps no session.
	askProtocol = "2026-07-28"
	questionID  = "confirm"
	maxWords    = 4000
)

const (
	cannotAsk Problem = "nothing was sent: this app cannot put the question to the person in the chat, so it cannot be sent from here"
	noState   Problem = "nothing was sent: the answer came without its question; call again without an answer to ask"
	forged    Problem = "nothing was sent: that question was not asked by this server, or it has restarted since; call again to ask anew"
	used      Problem = "nothing was sent: that answer was already used; do not send again unless the person asks you to"
	notYes    Problem = "the person did not say yes, so nothing was sent; do not try again unless they tell you to"
	expired   Problem = "nothing was sent: the question ran out of time; call again to ask anew"
	changed   Problem = "something changed since the question; nothing was sent; call again to ask anew"
	tooLong   Problem = "nothing was sent: the question would be over 4,000 characters; shorten the message, or send fewer files or to fewer people"
)

// asked is the error that carries a question out to the person.
type asked struct{ result *sdk.CallToolResult }

func (*asked) Error() string { return "asked" }

// asks is what the server remembers of its questions. A restart forgets it,
// and with the key gone every open question is void.
type asks struct {
	key   []byte
	mu    sync.Mutex
	spent map[string]time.Time // answered questions, by id, until they expire
}

func newAsks() *asks {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return &asks{key: key, spent: map[string]time.Time{}}
}

// A sealed state is the question's id, its expiry, the hash of what was asked
// and the HMAC of those three.
const (
	idLen     = 16
	bodyLen   = idLen + 8 + sha256.Size
	sealedLen = bodyLen + sha256.Size
)

func (a *asks) mac(body []byte) []byte {
	h := hmac.New(sha256.New, a.key)
	h.Write(body)
	return h.Sum(nil)
}

func (a *asks) seal(until time.Time, what []byte) string {
	b := make([]byte, idLen, sealedLen)
	_, _ = rand.Read(b)
	b = binary.BigEndian.AppendUint64(b, uint64(until.UnixNano()))
	b = append(b, what...)
	return base64.RawURLEncoding.EncodeToString(append(b, a.mac(b)...))
}

func (a *asks) open(state string) (id string, until time.Time, what []byte, ok bool) {
	b, err := base64.RawURLEncoding.DecodeString(state)
	if err != nil || len(b) != sealedLen || !hmac.Equal(b[bodyLen:], a.mac(b[:bodyLen])) {
		return "", time.Time{}, nil, false
	}
	until = time.Unix(0, int64(binary.BigEndian.Uint64(b[idLen:])))
	return string(b[:idLen]), until, b[idLen+8 : bodyLen], true
}

// claim uses a question up; it reports false if it already was. until must not have passed.
func (a *asks) claim(id string, until, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for old, end := range a.spent {
		if !now.Before(end) {
			delete(a.spent, old)
		}
	}
	if _, ok := a.spent[id]; ok {
		return false
	}
	a.spent[id] = until
	return true
}

// digest is what a yes is given to. Each part carries its length, so that no
// two lists of parts read the same.
func digest(tool, words string, bound []string) []byte {
	h := sha256.New()
	for _, part := range append([]string{tool, words}, bound...) {
		_, _ = fmt.Fprintf(h, "%d:%s", len(part), part)
	}
	return h.Sum(nil)
}

func canAsk(req *sdk.CallToolRequest) bool {
	if req.ProtocolVersion() < askProtocol {
		return false
	}
	c := req.ClientCapabilities()
	// An elicitation capability that names no mode means form.
	return c != nil && c.Elicitation != nil && (c.Elicitation.Form != nil || c.Elicitation.URL == nil)
}

// consent is an asking tool's handler: it asks, or acts on the person's yes.
func consent[In, Out any](ctx context.Context, ts *Toolset, tool string, req *sdk.CallToolRequest, ask Asker[In, Out], no func(In), in In) (Out, error) {
	var zero Out
	if !canAsk(req) {
		return zero, cannotAsk
	}
	state, answers := req.Params.RequestState, req.Params.InputResponses
	if state == "" {
		if len(answers) > 0 {
			return zero, noState
		}
		return zero, put(ctx, ts, tool, ask, in)
	}
	id, until, what, ok := ts.asks.open(state)
	if !ok {
		return zero, forged
	}
	now := ts.deps.Now()
	// The answer uses the question up, whatever it says and whatever follows.
	open := now.Before(until)
	if open && !ts.asks.claim(id, until, now) {
		return zero, used
	}
	if r, _ := answers[questionID].(*sdk.ElicitResult); r == nil || r.Action != "accept" {
		if no != nil && r != nil && (r.Action == "decline" || r.Action == "cancel") {
			no(in)
		}
		return zero, notYes
	}
	if !now.Before(until) {
		return zero, expired
	}
	q, err := ask(ctx, in)
	if err != nil {
		return zero, err
	}
	if !hmac.Equal(what, digest(tool, q.Words, q.Bound)) {
		return zero, changed
	}
	if !ts.deps.Now().Before(until) {
		return zero, expired
	}
	return q.Yes(ctx)
}

// put returns the error that asks the person.
func put[In, Out any](ctx context.Context, ts *Toolset, tool string, ask Asker[In, Out], in In) error {
	q, err := ask(ctx, in)
	if err != nil {
		return err
	}
	// As the apps that show it count: an emoji is two.
	if len(utf16.Encode([]rune(q.Words))) > maxWords {
		return tooLong
	}
	until := ts.deps.Now().Add(answerFor)
	if !q.Until.IsZero() && q.Until.Before(until) {
		until = q.Until
	}
	return &asked{&sdk.CallToolResult{
		InputRequests: sdk.InputRequestMap{questionID: &sdk.ElicitParams{Mode: "form", Message: q.Words,
			RequestedSchema: map[string]any{"type": "object", "properties": map[string]any{}}}},
		RequestState: ts.asks.seal(until, digest(tool, q.Words, q.Bound)),
	}}
}

// quoteLike is every single quotation mark and what looks like one in Unicode's
// confusables, but for the Hebrew letter yod, without which Hebrew cannot be read.
const quoteLike = "`\u00b4\u2018\u2019\u201a\u201b\u2032\u2035\u275b\u275c\u275f\uff07\uff40" +
	"\u02b9\u02bb\u02bc\u02bd\u02be\u02bf\u02c8\u02ca\u02cb\u02f4\ua78b\ua78c" + // modifier letters
	"\u0313\u0314\u0315\u0343" + // commas set over or after a letter
	"\u0374\u0384\u1fbd\u1fbf\u1fef\u1ffd\u1ffe" + // Greek
	"\u0559\u055a\u055b\u055d\u05f3\u07f4\u07f5" + // Armenian, Hebrew, N'Ko
	"\u144a\u16cc\u2cff\U00016f51\U00016f52\U0001e94b" // Cree, runes, Coptic, Miao, Adlam

// plainQuotes writes each of them as the plain apostrophe, which cannot be taken for ‘ or ’.
func plainQuotes(s string) string {
	return strings.Map(func(r rune) rune {
		if strings.ContainsRune(quoteLike, r) {
			return '\''
		}
		return r
	}, s)
}

// quoted is text from outside as a question shows it: between quotes it cannot
// close, on one line, without control, direction or other unseen characters,
// and cut after most characters.
func quoted(s string, most int) string {
	s = plainQuotes(strings.Join(strings.Fields(waiting.Visible(s, -1)), " "))
	if r := []rune(s); len(r) > most {
		s = string(r[:most]) + "..."
	}
	return "‘" + s + "’"
}
