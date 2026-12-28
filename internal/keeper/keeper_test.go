package keeper

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

func TestADayOfStartsAsksAppleExactlySoOften(t *testing.T) {
	for name, c := range map[string]struct {
		family           bool
		time             time.Duration
		lists, own, sams int
		recorded         int
	}{
		"a day with the family": {true, 24 * time.Hour, 288, 48, 48, 4},
		"without the family":    {false, 2 * time.Hour, 24, 4, 0, 3},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.set.Family = c.family
			// Only the count of requests matters: with no new location the
			// history is not written at every check.
			w.apple.set(func(a *fakeApple) { a.fixAt = start })
			w.restart()
			w.signIn()
			w.starts(c.time)
			// A check at each start, and every sixth also asks the iPhones.
			lists, own, sam := w.apple.count("list"), w.apple.count("ask:own"), w.apple.count("ask:sam")
			if lists != c.lists || own != c.own || sam != c.sams {
				t.Errorf("%d lists, %d asks of the own phone, %d of the family's", lists, own, sam)
			}
			if n := w.apple.total(); n != lists+own+sam {
				t.Error("an iPad, a Mac or something else was asked:", n)
			}
			if n := len(w.root(findmy.Request{Ask: findmy.AskRecorded}).Recorded); n != c.recorded {
				t.Error(n, "devices are recorded")
			}
		})
	}
}

func TestACheckIsNotRepeatedWithinItsTime(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	n := w.apple.total()
	w.pass(4 * time.Minute)
	w.check()
	if w.apple.total() != n {
		t.Error("checked again after four minutes")
	}
}

func TestOnlyTheRightDoorAndUserAreServed(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	app := []string{findmy.AskDevices, findmy.AskLocate, findmy.AskHistory, findmy.AskLastVisit, findmy.AskHealth}
	commands := []string{findmy.AskStatus, findmy.AskSaveLogin, findmy.AskRemoveLogin}
	roots := []string{findmy.AskRecorded, findmy.AskDeleteHistory}
	var wrong []findmy.Request
	for _, ask := range append(slices.Clone(commands), roots...) {
		if a := w.handle(findmy.Door, 501, findmy.Request{Ask: ask, All: true}); a.Fault != findmy.FaultNotAllowed {
			wrong = append(wrong, findmy.Request{Ask: ask})
		}
		if a := w.handle(findmy.Door, 0, findmy.Request{Ask: ask, All: true}); a.Fault != findmy.FaultNotAllowed {
			wrong = append(wrong, findmy.Request{Ask: ask})
		}
	}
	for _, ask := range app {
		if a := w.command(findmy.Request{Ask: ask}); a.Fault != findmy.FaultNotAllowed {
			wrong = append(wrong, findmy.Request{Ask: ask})
		}
	}
	for _, ask := range roots {
		if a := w.command(findmy.Request{Ask: ask, All: true}); a.Fault != findmy.FaultNotAllowed {
			wrong = append(wrong, findmy.Request{Ask: ask})
		}
	}
	for _, a := range []findmy.Answer{w.handle("other", 0, findmy.Request{Ask: findmy.AskDevices}), w.ask("login")} {
		if a.Fault != findmy.FaultNotAllowed {
			wrong = append(wrong, findmy.Request{Ask: string(a.Fault)})
		}
	}
	if len(wrong) > 0 {
		t.Error("served though not allowed:", wrong)
	}
	if w.apple.total() != 0 || w.ask(findmy.AskHealth).Fault != "" {
		t.Error("a refused request did something")
	}
}

func TestOffServesFourRequestsAndContactsNobody(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	w.set.On = false
	w.apple.set(func(a *fakeApple) { a.calls = nil })
	sealed := w.sealed()
	for _, r := range []findmy.Request{{Ask: findmy.AskDevices}, {Ask: findmy.AskLocate}, {Ask: findmy.AskHistory}, {Ask: findmy.AskLastVisit}, {Ask: findmy.AskHealth}} {
		w.restart()
		if a := w.app(r); a.Fault != findmy.FaultOff {
			t.Error(r.Ask, "answered", a.Fault)
		}
	}
	if a := w.save(sealed); a.Fault != findmy.FaultOff {
		t.Error("saveLogin answered", a.Fault)
	}
	w.starts(24 * time.Hour)
	if a := w.command(findmy.Request{Ask: findmy.AskStatus}); a.On || a.Fault != "" {
		t.Error("status", a.On, a.Fault)
	}
	if a := w.root(findmy.Request{Ask: findmy.AskRecorded}); len(a.Recorded) == 0 {
		t.Error("nothing recorded is listed")
	}
	if a := w.root(findmy.Request{Ask: findmy.AskDeleteHistory, All: true}); a.Fault != "" {
		t.Error("delete", a.Fault)
	}
	if a := w.command(findmy.Request{Ask: findmy.AskRemoveLogin}); a.Fault != "" {
		t.Error("remove", a.Fault)
	}
	if w.apple.total() != 0 {
		t.Error("Apple was contacted while off")
	}
}

func TestSavingALoginTakesOnlyAFreshNewerOne(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.pass(2 * time.Minute)
	first := w.sealed()
	w.pass(2 * time.Minute)
	second := w.sealed()
	old := w.sealed()
	w.pass(16 * time.Minute)
	if a := w.save(old); a.Fault != findmy.FaultOldLogin {
		t.Error("a login sealed 16 minutes ago:", a.Fault)
	}
	w.pass(-10 * time.Minute)
	if a := w.save(second); a.Fault != "" {
		t.Fatal(a.Fault)
	}
	if a := w.save(first); a.Fault != findmy.FaultOldLogin {
		t.Error("an older login was taken:", a.Fault)
	}
	if a := w.save(second); a.Fault != "" || a.Unchecked {
		t.Error("the same handover again:", a.Fault, a.Unchecked)
	}
	ahead := w.sealedAt(w.now().Add(time.Hour))
	if a := w.save(ahead); a.Fault != findmy.FaultOldLogin {
		t.Error("a login from the future:", a.Fault)
	}
	foreign := makeWorld(t)
	if a := w.save(foreign.sealed()); a.Fault != findmy.FaultBadLogin {
		t.Error("another keeper's:", a.Fault)
	}
	before := w.sealed()
	if a := w.command(findmy.Request{Ask: findmy.AskRemoveLogin}); a.Fault != "" {
		t.Fatal(a.Fault)
	}
	if a := w.save(before); a.Fault != findmy.FaultOldLogin {
		t.Error("sealed before the removal:", a.Fault)
	}
	if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultNotSignedIn {
		t.Error("after the removal:", a.Fault)
	}
}

// The guide says to remove the login and sign in, one after the other.
func TestSigningInSoonAfterRemovingTheLoginIsTaken(t *testing.T) {
	for _, after := range []time.Duration{5 * time.Second, 30 * time.Second, 61 * time.Second} {
		t.Run(after.String(), func(t *testing.T) {
			w := newWorld(t)
			w.signIn()
			w.command(findmy.Request{Ask: findmy.AskRemoveLogin})
			w.pass(after)
			if a := w.save(w.sealed()); a.Fault != "" {
				t.Error("refused:", a.Fault)
			}
		})
	}
}

func TestARemovedLoginFromALaptopThatRunsAheadStaysRemoved(t *testing.T) {
	w := newWorld(t)
	ahead := w.sealedAt(w.now().Add(30 * time.Second))
	if a := w.save(ahead); a.Fault != "" {
		t.Fatal(a.Fault)
	}
	w.command(findmy.Request{Ask: findmy.AskRemoveLogin})
	if a := w.save(ahead); a.Fault != findmy.FaultOldLogin {
		t.Error("brought back:", a.Fault)
	}
}

func TestARefusedLoginLeavesTheOldOneAndAnUnreachableAppleSaves(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.pass(2 * time.Minute)
	kept, _ := w.k.load()
	w.apple.set(func(a *fakeApple) { a.find = refused })
	if a := w.save(w.sealed()); a.Fault != findmy.FaultRefused {
		t.Error("refused login:", a.Fault)
	}
	if st, _ := w.k.load(); st.ID != kept.ID {
		t.Error("the old login went")
	}
	if w.apple.count("renew") != 0 {
		t.Error("a sign-in renewed")
	}
	w.pass(2 * time.Minute)
	w.apple.set(func(a *fakeApple) { a.find = unsent })
	a := w.save(w.sealed())
	if st, _ := w.k.load(); a.Fault != "" || !a.Unchecked || st.ID == kept.ID {
		t.Error("unreachable: not kept unchecked", a.Fault, a.Unchecked)
	}
}

func TestANewLoginStartsWithNothingEndedAndKeepsTheCounts(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.lapse()
	w.apple.set(func(a *fakeApple) { a.renew = refused })
	w.check()
	w.apple.set(func(a *fakeApple) { a.lapsed, a.renew = false, ok })
	w.signIn()
	st, _ := w.k.load()
	if !st.Ended.IsZero() || st.Tried || len(st.Renewals) != 1 || len(st.Used) == 0 {
		t.Error("kept from before, or the counts lost")
	}
}

// Apple counts an account's renewals, however often one signs in.
func TestSigningInDuringAPauseDoesNotStartTheRenewalsOver(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]bool{"over the old login": false, "after removing it": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := makeWorld(t)
			w.signIn()
			for range 6 {
				w.lapse()
				w.starts(15 * time.Minute)
			}
			w.lapse()
			w.starts(10 * time.Minute)
			if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultPaused {
				t.Fatal("not paused:", a.Fault)
			}
			w.apple.set(func(a *fakeApple) { a.lapsed = false })
			if remove {
				w.command(findmy.Request{Ask: findmy.AskRemoveLogin})
			}
			w.signIn()
			if a := w.ask(findmy.AskDevices); a.Fault != "" {
				t.Fatal("the new login does not work at once:", a.Fault)
			}
			w.lapse()
			w.starts(10 * time.Minute)
			if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultPaused || w.apple.count("renew") != 0 {
				t.Error("after the next lapse:", a.Fault, w.apple.count("renew"), "renewals")
			}
		})
	}
}

func TestALoginRemovedDuringACheckStaysRemoved(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.apple.set(func(a *fakeApple) {
		a.onCall = func(string) {
			w.command(findmy.Request{Ask: findmy.AskRemoveLogin})
		}
	})
	w.check()
	if st, _ := w.k.load(); len(st.Login) != 0 {
		t.Error("the check brought the login back")
	}
}

func TestAnUnreadableStateIsOnlyRemovedByRemoveLogin(t *testing.T) {
	t.Parallel()
	// The first byte of the file is its version.
	for name, c := range map[string]struct {
		file  []byte
		fault findmy.Fault
	}{
		"damaged": {[]byte{1, 2, 3}, findmy.FaultDamaged},
		"newer":   {[]byte{2, 2, 3}, findmy.FaultNewer},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.signIn()
			w.check()
			before := w.sealed()
			path := filepath.Join(w.dir, "state")
			if err := os.WriteFile(path, c.file, 0o600); err != nil {
				t.Fatal(err)
			}
			w.apple.set(func(a *fakeApple) { a.calls = nil })
			for _, r := range []findmy.Request{{Ask: findmy.AskDevices}, {Ask: findmy.AskLocate}, {Ask: findmy.AskHistory}, {Ask: findmy.AskLastVisit}, {Ask: findmy.AskHealth}} {
				if a := w.app(r); a.Fault != c.fault {
					t.Error(r.Ask, "answered", a.Fault)
				}
			}
			w.check()
			if a := w.save(before); a.Fault != c.fault {
				t.Error("saveLogin answered", a.Fault)
			}
			if b, _ := os.ReadFile(path); string(b) != string(c.file) || w.apple.total() != 0 {
				t.Fatal("something other than remove-login wrote the state or called Apple")
			}
			if a := w.command(findmy.Request{Ask: findmy.AskRemoveLogin}); a.Fault != "" {
				t.Fatal("remove", a.Fault)
			}
			if a := w.save(before); a.Fault != findmy.FaultOldLogin {
				t.Error("sealed before the removal:", a.Fault)
			}
			if a := w.ask(findmy.AskDevices); a.Fault != findmy.FaultNotSignedIn {
				t.Error("after removing:", a.Fault)
			}
		})
	}
}

func TestALoginThatCannotBeReadIsSaidAtOnce(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	if err := w.k.store.Update(func(s *state.State) error { s.Login = []byte(`{"other":1}`); return nil }); err != nil {
		t.Fatal(err)
	}
	w.apple.set(func(a *fakeApple) { a.calls = nil })
	for name, a := range map[string]findmy.Answer{
		"health": w.ask(findmy.AskHealth),
		"status": w.command(findmy.Request{Ask: findmy.AskStatus}),
	} {
		if a.Fault != findmy.FaultDamaged {
			t.Errorf("%s: %q", name, a.Fault)
		}
	}
	w.pass(time.Hour)
	w.check()
	if n := w.apple.total(); n != 0 {
		t.Error("Apple was asked", n, "times")
	}
}

func TestAStateTheDiskWillNotGiveIsNotRemoved(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	path := filepath.Join(w.dir, "state")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(path, 0o600) }()
	if a := w.command(findmy.Request{Ask: findmy.AskRemoveLogin}); a.Fault == "" {
		t.Error("removed")
	}
	if _, err := os.Stat(path); err != nil {
		t.Error("the state is gone")
	}
}

func TestWhatCannotBeLoggedIsNotGiven(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.check()
	id := w.deviceID("My iPhone")
	w.broken = true
	for _, r := range []findmy.Request{
		{Ask: findmy.AskDevices}, {Ask: findmy.AskLocate, Device: id},
		{Ask: findmy.AskHistory, Device: id, From: start, To: w.now()}, {Ask: findmy.AskLastVisit, Device: id, Latitude: 10, Longitude: 20},
	} {
		a := w.app(r)
		if a.Fault == "" || a.Devices != nil || a.Timeline != nil || a.Visit != nil {
			t.Error(r.Ask, "was given without a record")
		}
	}
	if a := w.command(findmy.Request{Ask: findmy.AskStatus}); a.Fault != "" {
		t.Error("status", a.Fault)
	}
}

func TestARequestLineHasNoDeviceOrPlace(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.starts(10 * time.Minute)
	id := w.deviceID("My iPhone")
	w.app(findmy.Request{Ask: findmy.AskLastVisit, Device: id, Latitude: 10, Longitude: 20})
	w.app(findmy.Request{Ask: "Sam's secret"})
	got := w.requests.String()
	if strings.Contains(got, id) || strings.Contains(got, "Sam") || strings.Contains(got, "My iPhone") {
		t.Error(got)
	}
	if !strings.Contains(got, "app lastVisit ok 1\n") || !strings.Contains(got, "app unknown notAllowed 0\n") {
		t.Error(got)
	}
}

func TestStrangersNamesAreCleanedAndCut(t *testing.T) {
	w := newWorld(t)
	w.apple.set(func(a *fakeApple) {
		a.devices = []phone{{id: idCanary + "x", name: "  A\u200b\u202e\x1b\n\u3164b" + strings.Repeat("é", 100), class: "iPhone"}}
	})
	w.signIn()
	w.check()
	want := "Ab" + strings.Repeat("é", 62)
	if a := w.ask(findmy.AskDevices); len(a.Devices) != 1 || a.Devices[0].Name != want {
		t.Errorf("given: %v", a.Devices)
	}
	if a := w.root(findmy.Request{Ask: findmy.AskRecorded}); len(a.Recorded) != 1 || a.Recorded[0].Name != want {
		t.Errorf("recorded: %v", a.Recorded)
	}
}

func TestLocateAsksOneDeviceAndStopsAtAFreshLocation(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.apple.set(func(a *fakeApple) { a.fixAt = start.Add(-time.Hour) })
	id := w.deviceID("Sam's iPhone")
	w.apple.set(func(a *fakeApple) {
		a.calls = nil
		a.onCall = func(name string) {
			if name == "list" && w.slept >= 10*time.Second {
				a.set(func(a *fakeApple) { a.fixAt = w.now() })
			}
		}
	})
	w.pass(time.Minute)
	got := w.app(findmy.Request{Ask: findmy.AskLocate, Device: id})
	if !got.Fresh || len(got.Devices) != 1 || got.Devices[0].ID != id || w.slept != 15*time.Second {
		t.Error("fresh", got.Fresh, len(got.Devices), "after", w.slept)
	}
	if w.apple.count("ask:sam") != 1 || w.apple.count("ask:") != 1 {
		t.Error("asked", w.apple.count("ask:"), "devices")
	}
}

func TestLocateGivesTheLastLocationWhenNoneComes(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	old := start.Add(-time.Hour)
	w.apple.set(func(a *fakeApple) { a.fixAt = old })
	id := w.deviceID("My iPhone")
	asked := w.now()
	got := w.app(findmy.Request{Ask: findmy.AskLocate, Device: id})
	if got.Fresh || got.Fault != "" || len(got.Devices) != 1 || !got.Devices[0].Fix.At.Equal(old) {
		t.Error("got", got.Fresh, got.Fault, got.Devices)
	}
	if w.now().Sub(asked) > 45*time.Second {
		t.Error("waited", w.now().Sub(asked))
	}
}

func TestAListIsGivenAgainForFifteenSecondsAndAPartialOneAskedTwice(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	w.ask(findmy.AskDevices)
	w.pass(14 * time.Second)
	w.ask(findmy.AskDevices)
	if w.apple.count("list") != 1 {
		t.Error("asked again within 15 seconds")
	}
	w.pass(time.Second)
	w.apple.set(func(a *fakeApple) { a.loading = 3 })
	a := w.ask(findmy.AskDevices)
	if !a.Partial || w.apple.count("list") != 4 || w.slept != 6*time.Second {
		t.Error("partial", a.Partial, w.apple.count("list"), "lists,", w.slept)
	}
}

// recordedWorld puts a record into a world and gives the own phone's id.
func recordedWorld(t *testing.T) (*world, string) {
	w := newWorld(t)
	w.signIn()
	w.starts(time.Hour)
	return w, w.deviceID("My iPhone")
}

func TestHistoryIsLimitedPerQuestionAndPerDayAcrossStartsAndAClockSetBack(t *testing.T) {
	w, id := recordedWorld(t)
	ask := func(days time.Duration, extra time.Duration) findmy.Answer {
		w.restart()
		return w.app(findmy.Request{Ask: findmy.AskHistory, Device: id, From: w.now().Add(-days*24*time.Hour - extra), To: w.now()})
	}
	if a := ask(7, time.Second); a.Fault != findmy.FaultTooLong {
		t.Error("over 7 days:", a.Fault)
	}
	for range 57 { // 399 device-days
		if a := ask(7, 0); a.Fault != "" || a.Timeline == nil {
			t.Fatal("7 days:", a.Fault)
		}
	}
	w.pass(time.Hour)
	if a := ask(1, 0); a.Fault != "" { // 400
		t.Fatal(a.Fault)
	}
	w.pass(-2 * time.Hour)
	a := ask(1, 0)
	if a.Fault != findmy.FaultLimit || !a.Until.Equal(a.Until.Round(0)) || !a.Until.After(w.now().Add(24*time.Hour-time.Minute)) {
		t.Error("the 401st device-day, with the clock set back:", a.Fault, a.Until)
	}
	w.pass(27 * time.Hour)
	if a := ask(1, 0); a.Fault != "" {
		t.Error("a day later:", a.Fault)
	}
}

func TestAFuturePeriodIsClampedToNow(t *testing.T) {
	w, id := recordedWorld(t)
	a := w.app(findmy.Request{Ask: findmy.AskHistory, Device: id, From: w.now().Add(-time.Hour), To: w.now().Add(100 * 24 * time.Hour)})
	if a.Fault != "" || a.Timeline == nil || len(a.Timeline.Parts) == 0 {
		t.Fatal(a.Fault)
	}
	for _, p := range a.Timeline.Parts {
		if p.To.After(w.now()) {
			t.Error("a part in the future", p)
		}
	}
}

func TestLastVisitIsLimitedAndItsRadiusHeld(t *testing.T) {
	w, id := recordedWorld(t)
	visit := func(lat, radius float64) findmy.Answer {
		return w.app(findmy.Request{Ask: findmy.AskLastVisit, Device: id, Latitude: lat, Longitude: 20, Radius: radius})
	}
	// 0.0063 degrees of latitude are 700 m, further than 500 m and the accuracy.
	if a := visit(10.0063, math.Inf(1)); a.Visit == nil || a.Visit.Found {
		t.Error("a radius over 500 m was used", a.Fault)
	}
	for range 29 {
		if a := visit(10, 500); a.Fault != "" || !a.Visit.Found {
			t.Fatal(a.Fault)
		}
	}
	w.restart()
	if a := visit(10, 500); a.Fault != findmy.FaultLimit || a.Visit != nil || a.Until.IsZero() {
		t.Error("the 31st:", a.Fault)
	}
}

func TestADeviceIsAskedOnceInTwoMinutesAndAHundredAndTwentyTimesADayInAll(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	own, sam := w.deviceID("My iPhone"), w.deviceID("Sam's iPhone")
	locate := func(id string) findmy.Fault {
		w.restart()
		return w.app(findmy.Request{Ask: findmy.AskLocate, Device: id}).Fault
	}
	if f := locate(own); f != "" {
		t.Fatal(f)
	}
	w.pass(time.Minute)
	n := w.apple.count("ask:")
	if f := locate(own); f != findmy.FaultLimit || w.apple.count("ask:") != n {
		t.Error("the same device within two minutes:", f)
	}
	if f := locate(sam); f != "" {
		t.Error("another device:", f)
	}
	for range 118 {
		w.pass(2 * time.Minute)
		if f := locate(own); f != "" {
			t.Fatal(f)
		}
	}
	w.pass(2 * time.Minute)
	n = w.apple.count("ask:")
	if f := locate(sam); f != findmy.FaultLimit || w.apple.count("ask:") != n {
		t.Error("the 121st of the day:", f)
	}
}

func TestLookupsLeaveTheRecordingItsShareOfTheHour(t *testing.T) {
	w := newWorld(t)
	w.signIn() // one of the hour's lookups
	// All but a few of the lookups' share are used up already.
	used := func(purpose string, n int) {
		if err := w.k.store.Update(func(s *state.State) error {
			s.Used[countApple] = append(s.Used[countApple], state.Use{At: w.now(), N: n, Of: purpose})
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	used(forLookup, lookupPerHour-10)
	limited := 0
	for range 20 {
		w.pass(15 * time.Second)
		w.restart()
		if a := w.ask(findmy.AskDevices); a.Fault == findmy.FaultLimit {
			if !a.Until.Equal(start.Add(2*time.Minute + time.Hour)) {
				t.Fatal("until", a.Until)
			}
			limited++
		}
	}
	// The sign-in's one and the rest leave nine.
	if n := w.apple.count("list"); n != 9 || limited != 11 {
		t.Error(n, "lists,", limited, "refused")
	}
	w.check()
	if w.apple.count("ask:") == 0 || w.apple.count("list") != 10 {
		t.Error("the check did not get through")
	}
	// The hour's whole limit holds the recording too.
	used(forCheck, applePerHour-lookupPerHour)
	sent := w.apple.total()
	w.pass(5 * time.Minute)
	w.check()
	if w.apple.total() != sent {
		t.Error("asked beyond the hour's limit")
	}
}

func TestEveryListOfDevicesNamesWhatIsRecorded(t *testing.T) {
	w, _ := recordedWorld(t)
	names := func(state string, fault findmy.Fault) {
		t.Helper()
		w.pass(time.Minute)
		a := w.ask(findmy.AskDevices)
		got := slices.ContainsFunc(a.Recorded, func(r findmy.Recorded) bool { return r.Name == "Tablet" })
		if a.Fault != fault || !got {
			t.Error(state, "gives", a.Fault, "and", len(a.Recorded), "recorded")
		}
	}
	w.apple.set(func(a *fakeApple) { a.devices = []phone{ownPhone()} })
	names("a list without the device", "")
	w.apple.set(func(a *fakeApple) { a.find = trouble })
	names("a 500", findmy.FaultTrouble)
	w.apple.set(func(a *fakeApple) { a.find = unsent })
	names("no network", findmy.FaultNoNetwork)
	if err := w.k.store.Update(func(s *state.State) error {
		for range maxRenewals {
			s.Renewals = append(s.Renewals, w.now())
		}
		s.NotBefore = w.now().Add(renewalWindow)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	names("a pause", findmy.FaultPaused)
}

func TestAHistoryThatCannotBeReadIsLeftOutOfTheList(t *testing.T) {
	w, _ := recordedWorld(t)
	if err := os.WriteFile(filepath.Join(w.dir, "history"), []byte("not a database, and long enough to be read as one"), 0o600); err != nil {
		t.Fatal(err)
	}
	w.pass(time.Minute)
	if a := w.ask(findmy.AskDevices); a.Fault != "" || len(a.Devices) != 4 || a.Recorded != nil {
		t.Error("got", a.Fault, len(a.Devices), len(a.Recorded))
	}
}
