package keeper

import (
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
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
