package keeper

import (
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
)

// The own phone is listed, and so asked, before Sam's.
func TestAPhoneThatCannotBeAskedDoesNotKeepTheOthersFromIt(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"400": 400, "404": 404, "450": 450} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := makeWorld(t)
			w.signIn()
			w.apple.set(func(a *fakeApple) { a.asks = map[string]outcome{"own": {status: status}} })
			w.check()
			if w.apple.count("ask:sam") != 1 {
				t.Error("the next phone was not asked")
			}
		})
	}
}

// Recording must not wait because a phone cannot be asked.
func TestRefusedAsksAreNotCountedAsMissedChecks(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.apple.set(func(a *fakeApple) { a.asks = map[string]outcome{"sam": {status: 400}} })
	w.check()
	if st, _ := w.k.load(); st.Misses != 0 || !st.NotBefore.IsZero() {
		t.Error("backed off:", st.Misses)
	}
}

func TestAnOutageStopsTheRoundOfAsking(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]outcome{"429": busy429, "500": trouble, "408": {status: 408}, "no answer": lost, "no network": unsent} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := makeWorld(t)
			w.signIn()
			w.apple.set(func(a *fakeApple) { a.asks = map[string]outcome{"own": answer} })
			w.check()
			if w.apple.count("list") != 1 || w.apple.count("ask:sam") != 0 {
				t.Error("asked on:", w.apple.count("list"), w.apple.count("ask:sam"))
			}
		})
	}
}

// An ask follows a list that has just worked, so its refusal says nothing
// about the login.
func TestAnAskRefusedAsALapseLeavesTheLogin(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"401": 401, "403": 403, "421": 421, "450": 450} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := makeWorld(t)
			w.signIn()
			w.apple.set(func(a *fakeApple) { a.asks = map[string]outcome{"own": {status: status}} })
			w.check()
			st, _ := w.k.load()
			if w.apple.count("ask:own") != 1 || w.apple.count("renew") != 0 {
				t.Error("asked", w.apple.count("ask:own"), "times,", w.apple.count("renew"), "renewals")
			}
			if a := w.ask(findmy.AskDevices); a.Fault != "" || !st.Ended.IsZero() || len(st.Login) == 0 {
				t.Error("the login did not stay:", a.Fault)
			}
		})
	}
}

// Apple may still be fetching the family's devices at any check.
func TestAPartialListIsReadOnceMoreAlsoWhenNoPhoneIsAsked(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	before, asks := w.apple.count("list"), w.apple.count("ask:")
	w.apple.set(func(a *fakeApple) { a.loading = 3 })
	w.pass(5 * time.Minute)
	w.check()
	if n := w.apple.count("list") - before; n != 2 || w.apple.count("ask:") != asks {
		t.Error(n, "lists,", w.apple.count("ask:")-asks, "asks")
	}
}

// A check that failed while the clock ran ahead leaves a wait until that date.
func TestAWaitLongerThanAnyBackOffDoesNotStopTheChecks(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	w.pass(24 * time.Hour)
	w.apple.set(func(a *fakeApple) { a.find = trouble })
	w.check()
	w.pass(-24 * time.Hour)
	w.apple.set(func(a *fakeApple) { a.find = ok })
	before := w.apple.count("list")
	w.starts(5 * time.Minute)
	if w.apple.count("list") == before {
		t.Error("no check after the clock was set right")
	}
}

func TestARoundWithRefusedPhonesIsLoggedOnceWithTheirNumber(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	if strings.Contains(w.log.String(), "refused") {
		t.Error("logged though none refused:", w.log.String())
	}
	w.apple.set(func(a *fakeApple) { a.asks = map[string]outcome{"own": {status: 400}, "sam": {status: 400}} })
	w.pass(30 * time.Minute)
	w.check()
	log := w.log.String()
	if strings.Count(log, "refused") != 1 || !strings.Contains(log, "phones=2") || strings.Contains(log, "iPhone") {
		t.Error("log:", log)
	}
}
