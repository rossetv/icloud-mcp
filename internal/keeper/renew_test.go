package keeper

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

// lapse makes Find My refuse the login until a renewal succeeds.
func (w *world) lapse() { w.apple.set(func(a *fakeApple) { a.lapsed = true }) }

func TestALapseIsRenewedOnceAndAGoodAnswerAllowsTheNext(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	for i := range 2 {
		w.lapse()
		w.starts(10 * time.Minute)
		if n := w.apple.count("renew"); n != i+1 {
			t.Fatalf("lapse %d: %d renewals", i+1, n)
		}
		if a := w.ask(findmy.AskHealth); a.Fault != "" || a.Health.LastGood.IsZero() {
			t.Fatal("not working after the renewal", a.Fault)
		}
	}
}

func TestARefusedRenewalEndsTheLoginAndNothingMoreIsSent(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.starts(10 * time.Minute)
	w.lapse()
	w.apple.set(func(a *fakeApple) { a.renew = refused })
	w.pass(5 * time.Minute)
	w.check()
	sent := w.apple.total()
	// At once, not at the next lapse.
	if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultEnded || w.apple.total() != sent {
		t.Fatal("the refusal did not end the login", a.Fault)
	}
	w.starts(24 * time.Hour)
	for range 10 {
		w.restart()
		a := w.ask(findmy.AskDevices)
		if a.Fault != findmy.FaultEnded || a.Health.Ended.IsZero() || len(a.Recorded) == 0 {
			t.Fatal("ended is not said, with what is recorded", a.Fault, len(a.Recorded))
		}
		w.pass(time.Minute)
	}
	if w.apple.total() != sent || w.apple.count("renew") != 1 {
		t.Error("Apple was contacted after the end", w.apple.total()-sent, w.apple.count("renew"))
	}
	if st, _ := w.k.load(); len(st.Login) != 0 {
		t.Error("the cookies or the token are still kept")
	}
	if n := strings.Count(w.log.String(), "login has ended"); n != 1 {
		t.Error("the end is logged", n, "times")
	}
}

func TestARenewalWithoutAnAnswerIsNeverFollowedByASecond(t *testing.T) {
	for name, answer := range map[string]outcome{"nothing": lost, "500": trouble, "429": busy429} {
		for _, then := range []string{"recovers", "lapses"} {
			t.Run(name+" "+then, func(t *testing.T) {
				w := newWorld(t)
				w.signIn()
				w.lapse()
				w.apple.set(func(a *fakeApple) { a.renew = answer })
				w.restart()
				w.k.Check(t.Context())
				sent := w.apple.total()
				w.restart()
				if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultTrouble {
					t.Error("a lookup says", a.Fault)
				}
				if w.apple.total() != sent {
					t.Error("a lookup asked Apple before the next check")
				}
				w.apple.set(func(a *fakeApple) { a.lapsed = then == "lapses" })
				w.starts(15 * time.Minute)
				if n := w.apple.count("renew"); n != 1 {
					t.Error(n, "renewals")
				}
				a := w.ask(findmy.AskDevices)
				if want := map[string]findmy.Fault{"recovers": "", "lapses": findmy.FaultEnded}[then]; a.Fault != want {
					t.Error("the login is", a.Fault, "want", want)
				}
			})
		}
	}
}

func TestARenewalThatNeverLeftIsSentAgainAndNotCounted(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.lapse()
	w.apple.set(func(a *fakeApple) { a.renew = unsent })
	w.check()
	if st, _ := w.k.load(); st.Tried || len(st.Renewals) != 0 {
		t.Fatal("counted", st.Tried, len(st.Renewals))
	}
	w.apple.set(func(a *fakeApple) { a.renew = ok })
	w.starts(10 * time.Minute)
	if st, _ := w.k.load(); len(st.Renewals) != 1 || !st.Ended.IsZero() || st.LastGood.IsZero() {
		t.Error("not renewed after all")
	}
}

func TestKilledAfterTheTryIsSavedNoSecondRenewalIsSent(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.lapse()
	w.apple.set(func(a *fakeApple) { a.renew = dies })
	func() {
		defer func() { _ = recover() }()
		w.check()
		t.Fatal("did not die")
	}()
	w.apple.set(func(a *fakeApple) { a.renew = ok })
	w.starts(15 * time.Minute)
	if w.apple.count("renew") != 0 {
		t.Error("a renewal was sent after the restart")
	}
	if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultEnded {
		t.Error("the login is", a.Fault)
	}
}

func TestSixRenewalsInADayPauseUntilTheFirstIsADayOld(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	first := time.Time{}
	for i := range 6 {
		w.lapse()
		w.starts(15 * time.Minute)
		if i == 0 {
			st, _ := w.k.load()
			first = st.Renewals[0]
		}
	}
	w.lapse()
	w.starts(10 * time.Minute)
	sent, renewals := w.apple.total(), w.apple.count("renew")
	if renewals != 6 {
		t.Fatal(renewals, "renewals in a day")
	}
	w.restart()
	a := w.ask(findmy.AskDevices)
	until := first.Add(24 * time.Hour)
	if a.Fault != findmy.FaultPaused || !a.Until.Equal(until) || !a.Health.PausedUntil.Equal(until) || !a.Health.Ended.IsZero() {
		t.Fatal("not said as paused until the day is over", a.Fault, a.Until)
	}
	if s := w.command(findmy.Request{Ask: findmy.AskStatus}); s.Fault != findmy.FaultPaused {
		t.Error("status says", s.Fault)
	}
	w.pass(until.Sub(w.now()) - 10*time.Minute)
	w.check()
	w.ask(findmy.AskDevices)
	if w.apple.total() != sent {
		t.Error("Apple was contacted during the pause")
	}
	w.starts(15 * time.Minute)
	if w.apple.count("renew") != 7 || w.ask(findmy.AskDevices).Fault != "" {
		t.Error("did not go on by itself")
	}
	if n := strings.Count(w.log.String(), "is paused"); n != 1 {
		t.Error("the pause is logged", n, "times")
	}
}

func TestAnOutageSendsNoRenewalAndRecordingGoesOnAfterIt(t *testing.T) {
	for name, o := range map[string]struct {
		find   outcome
		outage time.Duration
	}{"a day of 500s": {trouble, 24 * time.Hour}, "no network": {unsent, 3 * time.Hour}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.signIn()
			w.starts(10 * time.Minute)
			w.apple.set(func(a *fakeApple) { a.find = o.find })
			w.starts(o.outage)
			if w.apple.count("renew") != 0 {
				t.Error("an outage renewed")
			}
			if n := strings.Count(w.log.String(), "no good answer"); n != 1 {
				t.Error("an hour without an answer is logged", n, "times")
			}
			before := w.records()
			w.apple.set(func(a *fakeApple) { a.find = ok; a.lapsed = true })
			w.starts(time.Hour)
			if w.apple.count("renew") != 1 || w.records() <= before {
				t.Error("recording did not go on", w.apple.count("renew"))
			}
		})
	}
}

// records is how many places the own phone's last hour holds.
func (w *world) records() int {
	id := ""
	for _, d := range w.root(findmy.Request{Ask: findmy.AskRecorded}).Recorded {
		if d.Name == "My iPhone" {
			id = d.ID
		}
	}
	a := w.app(findmy.Request{Ask: findmy.AskHistory, Device: id, From: w.now().Add(-time.Hour), To: w.now()})
	n := 0
	for _, p := range a.Timeline.Parts {
		if p.Kind != findmy.PartNoRecord {
			n++
		}
	}
	return n
}

// After checks fail, the next ones are 5, 5, 10, 20 and then every 30 minutes on.
func TestChecksBackOffAfterFailures(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.apple.set(func(a *fakeApple) { a.find = trouble })
	var at []int
	for i := range 36 { // three hours
		before := w.apple.total()
		w.pass(5 * time.Minute)
		w.check()
		if w.apple.total() > before {
			at = append(at, (i+1)*5)
		}
	}
	want := []int{5, 10, 15, 25, 45, 75, 105, 135, 165}
	if len(at) != len(want) {
		t.Fatal("checks at", at)
	}
	for i := range at {
		if at[i] != want[i] {
			t.Fatal("checks at", at)
		}
	}
	w.apple.set(func(a *fakeApple) { a.find = ok })
	w.starts(30 * time.Minute)
	before := w.apple.count("list")
	w.starts(10 * time.Minute)
	if w.apple.count("list")-before != 2 {
		t.Error("not back to five minutes after a good answer")
	}
}

func TestACallerWhoGivesUpDoesNotCutARenewalOff(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.lapse()
	ctx, cancel := context.WithCancel(t.Context())
	w.apple.set(func(a *fakeApple) {
		a.onCall = func(name string) {
			if name == "renew" {
				cancel()
			}
		}
	})
	w.apple.set(func(a *fakeApple) { a.renew = ok })
	w.k.Handle(ctx, findmy.Door, 501, findmy.Request{Ask: findmy.AskDevices})
	if st, _ := w.k.load(); w.apple.count("renew") != 1 || st.Tried || !st.Ended.IsZero() {
		t.Error("the renewal did not finish")
	}
}

func TestARenewalThatWorkedAllowsOneForTheNextLapseThoughItsListWasLost(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.lapse()
	w.apple.set(func(a *fakeApple) {
		a.onCall = func(name string) {
			if name == "renew" {
				a.set(func(a *fakeApple) { a.find = lost })
			}
		}
	})
	w.check()
	w.apple.set(func(a *fakeApple) { a.onCall, a.find, a.lapsed = nil, ok, true })
	w.starts(15 * time.Minute)
	if st, _ := w.k.load(); w.apple.count("renew") != 2 || !st.Ended.IsZero() || len(st.Renewals) != 2 {
		t.Error("not renewed again:", w.apple.count("renew"), "renewals, ended", st.Ended)
	}
}
