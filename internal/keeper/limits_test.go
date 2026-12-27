package keeper

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

// A ride followed for two hours: one device asked every two minutes, whose
// answer is always late, the list read every minute, and the recording going on.
func TestARideCanBeFollowedForTwoHours(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.apple.set(func(a *fakeApple) { a.fixAt = start.Add(-time.Hour) })
	id := w.deviceID("My iPhone")
	begin := w.now()
	for m := range 120 {
		at := begin.Add(time.Duration(m) * time.Minute)
		w.pass(at.Sub(w.now()))
		if m%5 == 0 {
			sent := w.apple.total()
			w.check()
			if w.apple.total() == sent {
				t.Fatal("no check at minute", m)
			}
		}
		if m%2 == 0 {
			lists := w.apple.count("list")
			a := w.app(findmy.Request{Ask: findmy.AskLocate, Device: id})
			// Every poll went out: none was held back by a limit.
			if a.Fault != "" || w.apple.count("list")-lists < len(locateAfter) {
				t.Fatal("locate at minute", m, a.Fault, w.apple.count("list")-lists, "lists")
			}
		}
		// Long enough after the last poll that the list is read anew.
		w.pass(at.Add(57 * time.Second).Sub(w.now()))
		if a := w.ask(findmy.AskDevices); a.Fault != "" {
			t.Fatal("devices at minute", m, a.Fault)
		}
	}
}

func TestAMonthOfElevenDevicesCanBeAsked(t *testing.T) {
	w := newWorld(t)
	w.apple.set(func(a *fakeApple) {
		a.devices = nil
		for i := range 11 {
			a.devices = append(a.devices, phone{id: fmt.Sprint(idCanary, i), name: fmt.Sprint("Phone ", i), class: "iPhone"})
		}
	})
	w.signIn()
	w.check()
	recorded := w.root(findmy.Request{Ask: findmy.AskRecorded}).Recorded
	if len(recorded) != 11 {
		t.Fatal(len(recorded), "recorded")
	}
	for _, d := range recorded {
		for left := 31; left > 0; left -= 7 {
			from := w.now().Add(-time.Duration(left) * day)
			a := w.app(findmy.Request{Ask: findmy.AskHistory, Device: d.ID, From: from, To: from.Add(time.Duration(min(left, 7)) * day)})
			if a.Fault != "" {
				t.Fatal(d.Name, "with", left, "days left:", a.Fault)
			}
		}
	}
}

// The counts are rewritten with the state at every request, so they stay small.
func TestTheStateStaysSmallAtTheFullLimits(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	spread := func(s *state.State, name, of string, n int, window time.Duration) {
		for i := range n {
			now := w.now().Add(-window + time.Duration(i+1)*window/time.Duration(n))
			if !take(s, name, of, 1, 1<<20, window, now) {
				t.Fatal("refused")
			}
		}
	}
	if err := w.k.store.Update(func(s *state.State) error {
		spread(s, countApple, forLookup, lookupPerHour, time.Hour)
		spread(s, countApple, forCheck, applePerHour-lookupPerHour, time.Hour)
		spread(s, countHistory, "", historyPerDay, day)
		spread(s, countLocate, "0123456789ab", locatePerDay, day)
		spread(s, countLastVisit, "0123456789ab", visitsPerDay, day)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(w.dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Log("state at the full limits:", fi.Size(), "bytes")
	if fi.Size() > 32<<10 {
		t.Error(fi.Size(), "bytes")
	}
}
