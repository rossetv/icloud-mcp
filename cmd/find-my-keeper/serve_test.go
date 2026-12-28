package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/native/confine"
)

func synctestWait() { synctest.Wait() }

func health(m *mac) bool {
	_, ok := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskHealth})
	return ok
}

func TestAStartWithNothingToDoLastsTenSecondsAndShutsItsDoors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		if got := m.start().wait(t); got != quiet {
			t.Errorf("it lasted %v", got)
		}
		if health(m) {
			t.Error("a door still answers")
		}
	})
}

func TestEachRequestKeepsAStartUpForTenSecondsMore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		r := m.start()
		for range 2 {
			time.Sleep(9 * time.Second)
			if !health(m) {
				t.Fatal("not answered")
			}
		}
		if got := r.wait(t); got != 28*time.Second {
			t.Errorf("it lasted %v", got)
		}
	})
}

func TestAStartEndsAfterTenMinutesWithTheRequestInHandAnswered(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		r := m.start()
		for time.Since(r.started) < lifetime-9*time.Second {
			time.Sleep(9 * time.Second)
			health(m)
		}
		// A lookup that waits for a fresh location for most of a minute.
		list, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskDevices})
		answered := make(chan findmy.Answer, 1)
		go func() {
			a, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskLocate, Device: list.Devices[0].ID})
			answered <- a
		}()
		// Somebody asks on, so it does not end for want of requests.
		go func() {
			for health(m) && time.Since(r.started) < 2*lifetime {
				time.Sleep(9 * time.Second)
			}
		}()
		took := r.wait(t)
		if a := <-answered; a.Fault != findmy.FaultNone || len(a.Devices) != 1 {
			t.Errorf("the lookup got %q, %d devices", a.Fault, len(a.Devices))
		}
		time.Sleep(9 * time.Second) // the asker sees the door shut
		if took <= lifetime || took > lifetime+time.Minute {
			t.Errorf("it lasted %v", took)
		}
	})
}

func TestAStartEndsAfterTwoThousandRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		r := m.start()
		asked := 0
		for asked < maxRequests+10 && health(m) {
			asked++
			synctest.Wait()
		}
		if took := r.wait(t); asked != maxRequests || took != 0 {
			t.Errorf("%d requests answered, it lasted %v", asked, took)
		}
	})
}

func TestToldToStopItEndsAtOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		r := m.start()
		list, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskDevices})
		answered := make(chan findmy.Answer, 1)
		go func() {
			a, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskLocate, Device: list.Devices[0].ID})
			answered <- a
		}()
		time.Sleep(2 * time.Second)
		r.stop()
		// The lookup is told to hurry a second later, and is answered.
		if took := r.wait(t); took < 3*time.Second || took > 4*time.Second {
			t.Errorf("it lasted %v", took)
		}
		if a := <-answered; len(a.Devices) != 1 {
			t.Errorf("the lookup got %q, %d devices", a.Fault, len(a.Devices))
		}
	})
}

func TestToldToStopDuringARenewalItLetsTheRenewalFinish(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		time.Sleep(10 * time.Minute) // a check is due
		m.apple.set(func(a *fakeApple) { a.lapsed, a.renewTakes = true, 30*time.Second })
		r := m.start()
		time.Sleep(5 * time.Second)
		r.stop()
		took := r.wait(t)
		if !m.apple.renewed || took < 30*time.Second {
			t.Errorf("renewed %v, it lasted %v", m.apple.renewed, took)
		}
	})
}

func TestItRecordsAtTheStartAndAtTheEndWhenDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		time.Sleep(10 * time.Minute)
		before := m.apple.total()
		r := m.start()
		atStart := m.apple.total() - before
		// Kept up past the next due time: the last look makes that check.
		for time.Since(r.started) < 5*time.Minute {
			time.Sleep(9 * time.Second)
			health(m)
		}
		during := m.apple.total() - before
		r.wait(t)
		if atStart == 0 || during != atStart || m.apple.total()-before <= during {
			t.Errorf("%d at the start, %d before the end, %d in all", atStart, during, m.apple.total()-before)
		}
	})
}

func TestWhileOffTheLoginAndHistoryCanStillBeRemovedAndAppleIsNotAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		m.on = false
		before := m.apple.total()
		for start := range 96 {
			r := m.start()
			status, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskStatus})
			devices, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskDevices})
			if status.On || status.PublicKey == "" || devices.Fault != findmy.FaultOff {
				t.Fatalf("status %+v, devices %q", status, devices.Fault)
			}
			if start == 50 {
				removed, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskRemoveLogin})
				deleted, _ := m.ask(findmy.CommandDoor, 0, findmy.Request{Ask: findmy.AskDeleteHistory, All: true})
				after, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskStatus})
				if removed.Fault != "" || deleted.Fault != "" || after.Fault != findmy.FaultNotSignedIn {
					t.Fatalf("remove %q, delete %q, then %q", removed.Fault, deleted.Fault, after.Fault)
				}
			}
			r.wait(t)
			time.Sleep(15 * time.Minute)
		}
		if got := m.apple.total() - before; got != 0 {
			t.Errorf("%d requests to Apple while off", got)
		}
	})
}

func TestAKeeperThatCannotBeConfinedActsAsOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		time.Sleep(10 * time.Minute) // a check is due
		var said strings.Builder
		s := m.serving()
		settings, err := confineSelf(func(string, map[string]string) error { return confine.ErrMissing },
			slog.New(slog.NewTextHandler(&said, nil)), s.dir, "config.json", s.requests, s.settings)
		if err != nil || !strings.Contains(said.String(), "no call to confine") {
			t.Fatalf("%v, logged %q", err, said.String())
		}
		s.settings = settings
		before := m.apple.total()
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		ended := make(chan error, 1)
		go func() { ended <- serve(ctx, s) }()
		synctest.Wait()

		devices, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskDevices})
		status, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskStatus})
		removed, _ := m.ask(findmy.CommandDoor, user, findmy.Request{Ask: findmy.AskRemoveLogin})
		if devices.Fault != findmy.FaultOff || status.On || status.PublicKey == "" || status.Fault != findmy.FaultNone ||
			removed.Fault != findmy.FaultNone {
			t.Errorf("devices %q, status %+v, remove %q", devices.Fault, status, removed.Fault)
		}
		if err := <-ended; err != nil {
			t.Fatal(err)
		}
		if got := m.apple.total() - before; got != 0 {
			t.Errorf("%d requests to Apple", got)
		}
	})
}

func TestAnyOtherFailureToConfineStopsTheKeeper(t *testing.T) {
	_, err := confineSelf(func(string, map[string]string) error { return errors.New("refused") },
		slog.New(slog.DiscardHandler), "", "", "", nil)
	if err == nil {
		t.Error("it went on")
	}
}

func TestASettingThatCannotBeReadCountsAsOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		time.Sleep(10 * time.Minute)
		m.err = errors.New("unreadable")
		before := m.apple.total()
		m.start().wait(t)
		if m.apple.total() != before {
			t.Error("Apple was asked")
		}
	})
}

func TestEachDoorHasItsRequirementAndItsUsers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		r := m.start()
		for _, tc := range []struct {
			name, requirement  string
			user, root, others bool
		}{
			{findmy.Door, "the app", true, false, false},
			{findmy.CommandDoor, "the commands", true, true, false},
		} {
			d := m.doors[tc.name]
			if d.requirement != tc.requirement || d.uids(user) != tc.user || d.uids(0) != tc.root || d.uids(user+1) != tc.others {
				t.Errorf("%s: %q, user %v, root %v, another %v", tc.name, d.requirement, d.uids(user), d.uids(0), d.uids(user+1))
			}
		}
		r.wait(t)
	})
}

func TestAMessageThatCannotBeReadHangsUpAndAnotherVersionIsSaid(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		r := m.start()
		if out, _ := m.send(context.Background(), findmy.Door, user, []byte("{")); out != nil {
			t.Errorf("answered %s", out)
		}
		out, _ := m.send(context.Background(), findmy.Door, user, []byte(`{"wire":2,"ask":"health"}`))
		var a findmy.Answer
		if json.Unmarshal(out, &a) != nil || a.Fault != findmy.FaultWire {
			t.Errorf("answered %s", out)
		}
		r.wait(t)
	})
}

func TestEveryRequestGoesToTheRequestLogAndWithoutOneNothingIsSaidOfAPlace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.signIn()
		r := m.start()
		m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskDevices})
		r.wait(t)
		lines, err := os.ReadFile(m.requests())
		if err != nil || !strings.Contains(string(lines), " app devices ok ") || !strings.Contains(string(lines), " command saveLogin ok 0\n") {
			t.Errorf("%v: %s", err, lines)
		}
		if err := os.Remove(m.requests()); err != nil {
			t.Fatal(err)
		}
		r = m.start()
		a, _ := m.ask(findmy.Door, user, findmy.Request{Ask: findmy.AskDevices})
		r.wait(t)
		if len(a.Devices) != 0 || a.Fault == findmy.FaultNone {
			t.Errorf("given without a request log: %q, %d devices", a.Fault, len(a.Devices))
		}
		if _, err := os.Stat(m.requests()); err == nil {
			t.Error("the keeper made the log itself")
		}
	})
}

func TestASecondKeeperDoesNotStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		r := m.start()
		if err := serve(context.Background(), m.serving()); err == nil {
			t.Error("two keepers at once")
		}
		r.wait(t)
	})
}
