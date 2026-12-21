package contacts

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fakeBridge struct {
	status AuthStatus
	ops    []string
	reqs   []map[string]any
	reply  func(op string, req map[string]any) string
}

// install swaps the bridge for a fake and restores it when the test ends.
func install(t *testing.T, f *fakeBridge) {
	t.Helper()
	oldS, oldR, oldC := statusFn, requestFn, callFn
	t.Cleanup(func() { statusFn, requestFn, callFn = oldS, oldR, oldC })
	statusFn = func() AuthStatus { return f.status }
	requestFn = func(context.Context) error { return &PermissionError{} }
	callFn = func(op string, body []byte) ([]byte, error) {
		var req map[string]any
		if err := json.Unmarshal(body, &req); err != nil {
			t.Fatalf("request is not json: %v", err)
		}
		f.ops = append(f.ops, op)
		f.reqs = append(f.reqs, req)
		return []byte(f.reply(op, req)), nil
	}
}

func TestNotAuthorisedNamesContacts(t *testing.T) {
	f := &fakeBridge{status: Denied, reply: func(string, map[string]any) string { return `{}` }}
	install(t, f)
	_, err := Search(context.Background(), "ann", 5)
	var pe interface{ MissingPermission() string }
	if !errors.As(err, &pe) || pe.MissingPermission() != "Contacts" {
		t.Fatalf("want a Contacts permission error, got %v", err)
	}
	if len(f.ops) != 0 {
		t.Fatal("the bridge must not be called without permission")
	}
}

func TestDeniedReplyBecomesPermissionError(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"error":"denied","denied":true}` }}
	install(t, f)
	_, err := Get(context.Background(), "x")
	var pe interface{ MissingPermission() string }
	if !errors.As(err, &pe) {
		t.Fatalf("got %v", err)
	}
}

func TestSearchMergesDedupesAndCaps(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(op string, req map[string]any) string {
		if req["kind"] == "name" {
			return `{"contacts":[{"id":"1","name":"Ann"},{"id":"2","name":"Bob"}]}`
		}
		return `{"contacts":[{"id":"2","name":"Bob"},{"id":"3","name":"Cy"}]}`
	}}
	install(t, f)
	got, err := Search(context.Background(), "ann@example.com", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 || got[2].ID != "3" {
		t.Fatalf("got %+v", got)
	}
	got, _ = Search(context.Background(), "ann@example.com", 2)
	if len(got) != 2 {
		t.Fatalf("limit not applied: %+v", got)
	}
}

func TestSearchLimitIsCapped(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"contacts":[]}` }}
	install(t, f)
	for _, l := range []int{0, -1, 5000} {
		if _, err := Search(context.Background(), "ann", l); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range f.reqs {
		if r["limit"] != float64(MaxLimit) {
			t.Fatalf("limit %v, want %d", r["limit"], MaxLimit)
		}
	}
}

func TestSearchRunsOnlyThePredicatesThatFit(t *testing.T) {
	cases := map[string][]string{
		"Ann Lee":         {"name"},
		"ann@example.com": {"name", "email"},
		"+1 555 0100":     {"name", "phone"},
	}
	for q, want := range cases {
		f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"contacts":[]}` }}
		install(t, f)
		if _, err := Search(context.Background(), q, 10); err != nil {
			t.Fatal(err)
		}
		var kinds []string
		for _, r := range f.reqs {
			kinds = append(kinds, r["kind"].(string))
		}
		if len(kinds) != len(want) {
			t.Fatalf("%q ran %v, want %v", q, kinds, want)
		}
		for i := range want {
			if kinds[i] != want[i] {
				t.Fatalf("%q ran %v, want %v", q, kinds, want)
			}
		}
	}
}

func TestSearchRefusesEmptyQuery(t *testing.T) {
	install(t, &fakeBridge{status: Authorized})
	if _, err := Search(context.Background(), "  ", 5); !isInvalid(err) {
		t.Fatalf("got %v", err)
	}
}

func TestCreateValidation(t *testing.T) {
	bad := map[string]ContactInput{
		"empty":     {},
		"job only":  {JobTitle: "Chef"},
		"bad email": {GivenName: "Ann", Emails: []Labelled{{Value: "ann@@example.com"}}},
		"no tld":    {GivenName: "Ann", Emails: []Labelled{{Value: "ann@localhost"}}},
		"bad phone": {GivenName: "Ann", Phones: []Labelled{{Value: "call me"}}},
		"short":     {GivenName: "Ann", Phones: []Labelled{{Value: "12"}}},
		"bad bday":  {GivenName: "Ann", Birthday: "1990-13-01"},
	}
	for name, in := range bad {
		f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"contact":{}}` }}
		install(t, f)
		if _, err := Create(context.Background(), in); !isInvalid(err) {
			t.Errorf("%s: got %v", name, err)
		}
		if len(f.ops) != 0 {
			t.Errorf("%s reached the bridge", name)
		}
	}
}

func TestCreateSendsRawLabelsAndReturnsWords(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string {
		return `{"contact":{"id":"9","name":"Ann Lee","emails":[{"label":"_$!<Work>!$_","value":"ann@example.com"}],
			"phones":[{"label":"Cabin","value":"+1 555 0100"}],"addresses":[{"label":"_$!<Home>!$_","city":"Springfield"}]}}`
	}}
	install(t, f)
	c, err := Create(context.Background(), ContactInput{GivenName: "Ann", Emails: []Labelled{{Label: "Work", Value: "ann@example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := f.reqs[0]["emails"].([]any)[0].(map[string]any)["label"]; got != "_$!<Work>!$_" {
		t.Fatalf("sent label %v", got)
	}
	if c.Emails[0].Label != "work" || c.Phones[0].Label != "Cabin" || c.Addresses[0].Label != "home" {
		t.Fatalf("labels not mapped back: %+v", c)
	}
}

func TestUpdateSendsOnlyGivenFields(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"contact":{"id":"9"}}` }}
	install(t, f)
	title := "Chef"
	if _, err := Update(context.Background(), "9", ContactPatch{JobTitle: &title, Phones: []Labelled{}}); err != nil {
		t.Fatal(err)
	}
	r := f.reqs[0]
	if r["id"] != "9" || r["jobTitle"] != "Chef" {
		t.Fatalf("got %v", r)
	}
	if _, ok := r["givenName"]; ok {
		t.Fatal("an unchanged field was sent")
	}
	if p, ok := r["phones"].([]any); !ok || len(p) != 0 {
		t.Fatalf("an empty list must clear: %v", r["phones"])
	}
	if r["emails"] != nil {
		t.Fatalf("a nil list must stay unchanged: %v", r["emails"])
	}
}

func TestUpdateRejectsBadEmail(t *testing.T) {
	install(t, &fakeBridge{status: Authorized})
	_, err := Update(context.Background(), "9", ContactPatch{Emails: []Labelled{{Value: "nope"}}})
	if !isInvalid(err) {
		t.Fatalf("got %v", err)
	}
}

func TestDeleteReturnsWhatWasDeleted(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string {
		return `{"contact":{"id":"4","name":"Cy Doe","email":"cy@example.org"}}`
	}}
	install(t, f)
	s, err := Delete(context.Background(), "4")
	if err != nil || s.Name != "Cy Doe" || s.Email != "cy@example.org" {
		t.Fatalf("got %+v, %v", s, err)
	}
}

func TestBridgeErrorReachesCaller(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"error":"contact not found"}` }}
	install(t, f)
	if _, err := Get(context.Background(), "zz"); err == nil || err.Error() != "contact not found" {
		t.Fatalf("got %v", err)
	}
}

func TestLabelMappingBothWays(t *testing.T) {
	for _, w := range []string{"home", "work", "other", "mobile", "iphone", "main", "home fax", "work fax", "pager", "homepage"} {
		if got := labelWord(rawLabel(w)); got != w {
			t.Errorf("%q round-trips to %q", w, got)
		}
		if rawLabel(w) == w && w != "iphone" {
			t.Errorf("%q was not mapped to a raw label", w)
		}
	}
	if rawLabel(" Work ") != "_$!<Work>!$_" {
		t.Error("words are matched ignoring case and spaces")
	}
	if rawLabel("Cabin") != "Cabin" || labelWord("Cabin") != "Cabin" {
		t.Error("a custom label must pass through")
	}
}

func TestClassify(t *testing.T) {
	cases := map[string]queryKind{
		"Ann":             kindName,
		"ann@example.com": kindEmail,
		"@example.com":    kindName,
		"(555) 010-0199":  kindPhone,
		"+15550100":       kindPhone,
		"42":              kindName,
		"room 101":        kindName,
	}
	for q, want := range cases {
		if got := classify(q); got != want {
			t.Errorf("%q: got %v want %v", q, got, want)
		}
	}
}

func isInvalid(err error) bool {
	var iv Invalid
	return errors.As(err, &iv)
}

func TestBridgeNotFoundIsASentinel(t *testing.T) {
	install(t, &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{"error":"contact not found"}` }})
	if _, err := Get(context.Background(), "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestACallStuckInTheBridgeGivesUpWhenItsContextEnds(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{}` }}
	install(t, f)
	callFn = func(string, []byte) ([]byte, error) {
		started <- struct{}{}
		<-release
		return []byte(`{}`), nil
	}
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := Get(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	<-started
}

func TestAnAbandonedCallFinishesBeforeTheNextOneStarts(t *testing.T) {
	release := make(chan struct{})
	var running, overlap atomic.Int32
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{}` }}
	install(t, f)
	callFn = func(string, []byte) ([]byte, error) {
		if running.Add(1) > 1 {
			overlap.Add(1)
		}
		defer running.Add(-1)
		<-release
		return []byte(`{}`), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_, _ = Get(ctx, "a")
	second := make(chan struct{})
	go func() { _, _ = Get(context.Background(), "b"); close(second) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	<-second
	if overlap.Load() != 0 {
		t.Fatal("two calls were inside the contact store at once")
	}
}

func TestACallWhoseContextEndedWhileItWaitedNeverRuns(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{}` }}
	install(t, f)
	gate := make(chan struct{})
	entered := make(chan struct{})
	var ran []string
	var mu sync.Mutex
	callFn = func(op string, _ []byte) ([]byte, error) {
		mu.Lock()
		ran = append(ran, op)
		mu.Unlock()
		if op == "first" {
			close(entered)
			<-gate
		}
		return []byte(`{}`), nil
	}
	firstDone := make(chan struct{})
	go func() { _, _ = callSerial(context.Background(), "first", nil); close(firstDone) }()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	waiter := make(chan error, 1)
	go func() { _, err := callSerial(ctx, "late", nil); waiter <- err }()
	runtime.Gosched()
	cancel()
	if err := <-waiter; !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	close(gate)
	<-firstDone
	if _, err := callSerial(context.Background(), "last", nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(ran, ",") != "first,last" {
		t.Errorf("bridge ran %v", ran)
	}
}

func TestValidBirthdayRefusesImpossibleDates(t *testing.T) {
	for _, s := range []string{"2025-02-31", "04-31", "02-30", "0000-01-01", "2025-02-29"} {
		if validBirthday(s) {
			t.Errorf("validBirthday(%q) = true, want false", s)
		}
	}
	for _, s := range []string{"", "1990-05-17", "02-29", "2024-02-29", "12-31"} {
		if !validBirthday(s) {
			t.Errorf("validBirthday(%q) = false, want true", s)
		}
	}
}

func TestACallWaitingForTheBridgeGivesUpWhenItsContextEnds(t *testing.T) {
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{}` }}
	install(t, f)
	var ran atomic.Int32
	callFn = func(string, []byte) ([]byte, error) { ran.Add(1); return []byte(`{}`), nil }
	bridgeSlot <- struct{}{} // a stuck call holds the slot
	defer func() { <-bridgeSlot }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := Get(ctx, "x"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if ran.Load() != 0 {
		t.Fatal("the abandoned call ran anyway")
	}
}

func TestACallWithAnEndedContextNeverRunsEvenWhenTheSlotIsFree(t *testing.T) {
	var ran atomic.Int32
	f := &fakeBridge{status: Authorized, reply: func(string, map[string]any) string { return `{}` }}
	install(t, f)
	callFn = func(string, []byte) ([]byte, error) { ran.Add(1); return []byte(`{}`), nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 50 {
		if _, err := callSerial(ctx, "delete", nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	}
	if ran.Load() != 0 {
		t.Fatalf("the bridge ran %d times for an ended context", ran.Load())
	}
	select {
	case bridgeSlot <- struct{}{}:
		<-bridgeSlot
	default:
		t.Fatal("the slot was not given back")
	}
}
