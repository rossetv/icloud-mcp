package keeper

import (
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/history"
)

func TestLocateKeepsTheLastLocationWhenALaterListHasNone(t *testing.T) {
	w := newWorld(t)
	w.signIn()
	old := start.Add(-time.Hour)
	w.apple.set(func(a *fakeApple) { a.fixAt = old })
	id := w.deviceID("My iPhone")
	w.apple.set(func(a *fakeApple) {
		for i := range a.devices {
			a.devices[i].located = false
		}
	})
	got := w.app(findmy.Request{Ask: findmy.AskLocate, Device: id})
	if got.Fresh || len(got.Devices) != 1 || got.Devices[0].Fix == nil || !got.Devices[0].Fix.At.Equal(old) {
		t.Error("got", got.Fresh, got.Fault, got.Devices)
	}
}

func TestALastVisitLongAgoIsNotStillThere(t *testing.T) {
	w, own := recordedWorld(t)
	visit := func() *findmy.Visit {
		return w.app(findmy.Request{Ask: findmy.AskLastVisit, Device: own, Latitude: 10, Longitude: 20}).Visit
	}
	if v := visit(); v == nil || !v.Latest {
		t.Fatalf("a visit just recorded: %+v", v)
	}
	w.pass(history.GapMax + time.Minute)
	if v := visit(); v == nil || !v.Found || v.Latest {
		t.Errorf("after a long silence: %+v", v)
	}
}
