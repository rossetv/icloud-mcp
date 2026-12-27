package keeper

import (
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/history"
	"github.com/rossetv/icloud-mcp/internal/native/sqlitewrite"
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

func TestWithFamilyOffTheirPastIsKeptFromTheApp(t *testing.T) {
	w, own := recordedWorld(t)
	sam := w.deviceID("Sam's iPhone")
	set := func(family bool) {
		w.set.Family = family
		w.restart()
	}
	listed := func(a findmy.Answer) bool {
		return slices.ContainsFunc(a.Recorded, func(r findmy.Recorded) bool { return r.ID == sam })
	}
	past := func(id string) findmy.Answer {
		return w.app(findmy.Request{Ask: findmy.AskHistory, Device: id, From: w.now().Add(-time.Hour), To: w.now()})
	}
	visit := func(id string) findmy.Answer {
		return w.app(findmy.Request{Ask: findmy.AskLastVisit, Device: id, Latitude: 10, Longitude: 20})
	}
	given := func() {
		t.Helper()
		if !listed(w.ask(findmy.AskDevices)) {
			t.Error("family on: not listed")
		}
		if a := past(sam); a.Timeline == nil || len(a.Timeline.Parts) == 0 {
			t.Error("family on: no history:", a.Fault)
		}
		if a := visit(sam); a.Visit == nil || !a.Visit.Found {
			t.Error("family on: no last visit:", a.Fault)
		}
	}
	given()

	set(false)
	if a := w.ask(findmy.AskDevices); listed(a) || len(a.Recorded) != 3 {
		t.Error("family off: listed", a.Recorded)
	}
	// Nothing may tell a family device from one that does not exist.
	const nobody = "000000000000"
	if got, want := past(sam), past(nobody); want.Fault != findmy.FaultNoDevice || !reflect.DeepEqual(got, want) {
		t.Errorf("family off: history %+v, of nobody %+v", got, want)
	}
	if got, want := visit(sam), visit(nobody); want.Fault != findmy.FaultNoDevice || !reflect.DeepEqual(got, want) {
		t.Errorf("family off: last visit %+v, of nobody %+v", got, want)
	}
	if a := past(own); a.Timeline == nil {
		t.Error("family off: one's own history:", a.Fault)
	}
	if !listed(w.root(findmy.Request{Ask: findmy.AskRecorded})) {
		t.Error("family off: root cannot see what there is to delete")
	}

	set(true)
	given()

	set(false)
	if a := w.root(findmy.Request{Ask: findmy.AskDeleteHistory, Device: sam}); a.Fault != "" {
		t.Error("family off: delete:", a.Fault)
	}
	if listed(w.root(findmy.Request{Ask: findmy.AskRecorded})) {
		t.Error("family off: not deleted")
	}
}

func TestWithFamilyOffARecordThatCannotBeReadCountsAsFamily(t *testing.T) {
	w, own := recordedWorld(t)
	db, err := sqlitewrite.Open(filepath.Join(w.dir, historyFile))
	if err != nil {
		t.Fatal(err)
	}
	err = db.Exec(t.Context(), "UPDATE device SET about = x'00'")
	if cerr := db.Close(); err != nil || cerr != nil {
		t.Fatal(err, cerr)
	}
	w.set.Family = false
	w.restart()
	if a := w.app(findmy.Request{Ask: findmy.AskHistory, Device: own, From: w.now().Add(-time.Hour), To: w.now()}); a.Fault != findmy.FaultNoDevice {
		t.Error("history:", a.Fault)
	}
	if a := w.app(findmy.Request{Ask: findmy.AskLastVisit, Device: own, Latitude: 10, Longitude: 20}); a.Fault != findmy.FaultNoDevice {
		t.Error("last visit:", a.Fault)
	}
	// The answer is as for no device, so only the log tells the two apart.
	if n := strings.Count(w.log.String(), "mark could not be read"); n != 2 {
		t.Error("the failed reads are logged", n, "times")
	}
	w.app(findmy.Request{Ask: findmy.AskLastVisit, Device: "000000000000", Latitude: 10, Longitude: 20})
	if n := strings.Count(w.log.String(), "mark could not be read"); n != 2 {
		t.Error("a device that is not recorded is logged as a failed read")
	}
}

// The server gives a call 60 seconds, so a slow list leaves less to wait in.
func TestTheWaitForALocationCountsTheTimeTheListTook(t *testing.T) {
	for name, c := range map[string]struct {
		list  time.Duration
		asked int
	}{"slow": {30 * time.Second, 1}, "all the time": {50 * time.Second, 0}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.signIn()
			w.apple.set(func(a *fakeApple) { a.fixAt = start.Add(-time.Hour) })
			id := w.deviceID("My iPhone")
			w.pass(time.Minute)
			slow := true
			w.apple.set(func(a *fakeApple) {
				a.onCall = func(call string) {
					if call == "list" && slow {
						slow = false
						w.pass(c.list)
					}
				}
			})
			began := w.now()
			w.app(findmy.Request{Ask: findmy.AskLocate, Device: id})
			if took := w.now().Sub(began); took > max(c.list, locateFor) {
				t.Error("took", took)
			}
			if n := w.apple.count("ask:"); n != c.asked {
				t.Fatal(n, "asks")
			}
			// One that was never asked may be asked again at once.
			if a := w.app(findmy.Request{Ask: findmy.AskLocate, Device: id}); (a.Fault == findmy.FaultLimit) != (c.asked == 1) {
				t.Error("the next one:", a.Fault)
			}
		})
	}
}
