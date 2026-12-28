package keeper

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/apple"
	"github.com/rossetv/icloud-mcp/internal/keeper/history"
)

const (
	listFresh = 15 * time.Second
	locateFor = 45 * time.Second
	nameRunes = 64
)

// When the list is read again after a device was asked, counted from the asking.
var locateAfter = []time.Duration{3, 8, 15, 25, 40}

// cached is the last list, for the login it was read with.
type cached struct {
	id   string
	at   time.Time
	list apple.List
}

// fetch reads the list from Apple and remembers it.
func (k *Keeper) fetch(ctx context.Context, purpose string) (apple.List, findmy.Fault) {
	st, _ := k.load() // exchange says why, if it cannot be read
	var list apple.List
	f := k.exchange(ctx, purpose, func(ctx context.Context, c *apple.Client) (err error) {
		list, err = c.Devices(ctx)
		return err
	})
	if f == findmy.FaultNone {
		k.mu.Lock()
		k.list = cached{id: st.ID, at: k.now(), list: list}
		k.mu.Unlock()
	}
	return list, f
}

// lookUp is the list a lookup answers from: one just read, or a new one.
func (k *Keeper) lookUp(ctx context.Context) (apple.List, findmy.Fault) {
	st, f := k.load()
	if f == findmy.FaultNone {
		f = standing(st, k.now(), forLookup)
	}
	if f != findmy.FaultNone {
		return apple.List{}, f
	}
	k.mu.Lock()
	last := k.list
	k.mu.Unlock()
	if last.id == st.ID && k.now().Sub(last.at) < listFresh {
		return last.list, findmy.FaultNone
	}
	list, f := k.fetch(ctx, forLookup)
	for _, wait := range []time.Duration{2 * time.Second, 4 * time.Second} {
		if f != findmy.FaultNone || !list.Partial || k.o.Sleep(ctx, wait) != nil {
			break
		}
		again, failed := k.fetch(ctx, forLookup)
		if failed != findmy.FaultNone {
			break
		}
		list = again
	}
	return list, f
}

func (k *Keeper) devices(ctx context.Context) findmy.Answer {
	list, f := k.lookUp(ctx)
	a := findmy.Answer{Fault: f, Partial: list.Partial}
	// What is recorded can be asked about whatever Apple says, or no longer
	// lists. A record that cannot be read is left out.
	for _, r := range k.recorded().Recorded {
		if k.shows(r.Family, nil) {
			a.Recorded = append(a.Recorded, r)
		}
	}
	for _, d := range list.Devices {
		a.Devices = append(a.Devices, k.device(d))
	}
	return a
}

// shows says whether the app may have anything of a recorded device: with family
// off none of the family's, and a mark that could not be read counts as theirs.
func (k *Keeper) shows(family bool, err error) bool {
	if !k.o.Settings.Family && err != nil && !errors.Is(err, history.ErrNoDevice) {
		k.o.Log.Error("a device's mark could not be read", "error", err)
	}
	return k.o.Settings.Family || !family && err == nil
}

// device is a device as it is given out: our id, and names cleaned.
func (k *Keeper) device(d apple.Device) findmy.Device {
	out := findmy.Device{ID: history.Ref(k.keys.History, d.ID), Name: clean(d.Name), Model: clean(d.Model), Kind: clean(d.Kind), Owner: owner(d), Family: d.Family}
	if d.Fix != nil {
		fix := findmy.Fix(*d.Fix)
		out.Fix = &fix
	}
	return out
}

// clean takes out of a stranger's text what cannot be seen, and cuts it.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsGraphic(r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) {
			return -1
		}
		return r
	}, s)
	runes := []rune(strings.TrimSpace(s))
	return strings.TrimSpace(string(runes[:min(len(runes), nameRunes)]))
}

// owner is empty for one's own device only.
func owner(d apple.Device) string {
	if name := clean(d.Owner); name != "" || !d.Family {
		return name
	}
	return "a family member"
}

// locate asks one device for a fresh location and waits a while for it.
func (k *Keeper) locate(ctx context.Context, ref string) findmy.Answer {
	// The whole call has this long: the list reads count against it too.
	deadline := k.now().Add(locateFor)
	ctx, cancel := context.WithTimeout(ctx, locateFor)
	defer cancel()
	list, f := k.lookUp(ctx)
	if f != findmy.FaultNone {
		return fault(f)
	}
	named := func(d apple.Device) bool { return history.Ref(k.keys.History, d.ID) == ref }
	i := slices.IndexFunc(list.Devices, named)
	if i < 0 {
		return findmy.Answer{Fault: findmy.FaultNoDevice, Partial: list.Partial}
	}
	found := list.Devices[i]
	// With no time left to read an answer the device is not asked, nor counted.
	if deadline.Sub(k.now()) <= locateAfter[0]*time.Second {
		return findmy.Answer{Fault: findmy.FaultTrouble, Devices: []findmy.Device{k.device(found)}}
	}
	if a, full := k.limitedLocate(ref); full {
		return a
	}
	asked := k.now()
	if f := k.exchange(ctx, forLookup, func(ctx context.Context, c *apple.Client) error { return c.Ask(ctx, found.ID) }); f != findmy.FaultNone {
		return findmy.Answer{Fault: f, Devices: []findmy.Device{k.device(found)}}
	}
	fresh := false
	for _, after := range locateAfter {
		next := asked.Add(after * time.Second)
		if !next.Before(deadline) {
			break
		}
		if wait := next.Sub(k.now()); wait > 0 && k.o.Sleep(ctx, wait) != nil {
			break
		}
		if !k.now().Before(deadline) {
			break
		}
		list, f := k.fetch(ctx, forLookup)
		if f == findmy.FaultNoNetwork || f == findmy.FaultTrouble {
			continue
		} else if f != findmy.FaultNone {
			break
		}
		// A list without a location for it must not lose the one already known.
		if i := slices.IndexFunc(list.Devices, named); i >= 0 && list.Devices[i].Fix != nil {
			found = list.Devices[i]
			if fresh = found.Fix.At.After(asked.Add(-time.Minute)); fresh {
				break
			}
		}
	}
	return findmy.Answer{Devices: []findmy.Device{k.device(found)}, Fresh: fresh}
}

// historyFault is why the history could not answer. FaultNoDevice stands for
// no history, too.
func historyFault(err error) findmy.Fault {
	switch {
	case err == nil:
		return findmy.FaultNone
	case errors.Is(err, history.ErrNoDevice), errors.Is(err, history.ErrNone):
		return findmy.FaultNoDevice
	case errors.Is(err, history.ErrOtherKey):
		return findmy.FaultOtherKey
	case errors.Is(err, history.ErrNewer):
		return findmy.FaultNewer
	}
	return findmy.FaultDamaged
}

// reader opens the history without making one. The caller holds k.past.
func (k *Keeper) reader() (*history.Store, error) {
	if err := history.Inspect(k.historyPath(), k.keys.History); err != nil {
		return nil, err
	}
	return history.Open(k.historyPath(), k.keys.History)
}

// history needs no login: the record stays when the login has gone.
func (k *Keeper) history(ctx context.Context, r findmy.Request) findmy.Answer {
	if _, f := k.load(); f != findmy.FaultNone {
		return fault(f)
	}
	to := r.To
	if now := k.now(); to.After(now) {
		to = now
	}
	span := max(to.Sub(r.From), 0)
	if span > historyDays*day {
		return fault(findmy.FaultTooLong)
	}
	days := max(int((span+day-1)/day), 1)
	if a, full := k.limited(countHistory, "", days, historyPerDay); full {
		return a
	}
	k.past.Lock()
	defer k.past.Unlock()
	store, err := k.reader()
	if err != nil {
		return fault(historyFault(err))
	}
	if !k.shows(store.Family(ctx, r.Device)) {
		return fault(findmy.FaultNoDevice)
	}
	t, err := store.Timeline(ctx, r.Device, r.From, to, k.now())
	if err != nil {
		return fault(historyFault(err))
	}
	out := &findmy.Timeline{Since: t.Since}
	for _, p := range t.Parts {
		out.Parts = append(out.Parts, findmy.Part(p))
	}
	return findmy.Answer{Timeline: out}
}

func (k *Keeper) lastVisit(ctx context.Context, r findmy.Request) findmy.Answer {
	if _, f := k.load(); f != findmy.FaultNone {
		return fault(f)
	}
	if a, full := k.limited(countLastVisit, r.Device, 1, visitsPerDay); full {
		return a
	}
	k.past.Lock()
	defer k.past.Unlock()
	store, err := k.reader()
	if err != nil {
		return fault(historyFault(err))
	}
	if !k.shows(store.Family(ctx, r.Device)) {
		return fault(findmy.FaultNoDevice)
	}
	v, err := store.LastVisit(ctx, r.Device, r.Latitude, r.Longitude, min(r.Radius, maxRadius))
	if err != nil {
		return fault(historyFault(err))
	}
	visit := findmy.Visit(v)
	// A record that stopped long ago does not say where the device is now.
	visit.Latest = v.Latest && k.now().Sub(v.To) < history.GapMax
	return findmy.Answer{Visit: &visit}
}

// recorded lists the devices the history holds.
func (k *Keeper) recorded() findmy.Answer {
	if err := k.ready(); err != nil {
		return fault(findmy.FaultDamaged)
	}
	k.past.Lock()
	defer k.past.Unlock()
	store, err := k.reader()
	if errors.Is(err, history.ErrNone) {
		return findmy.Answer{}
	}
	if err != nil {
		return fault(historyFault(err))
	}
	devices, err := store.Devices(context.Background())
	if err != nil {
		return fault(historyFault(err))
	}
	var a findmy.Answer
	for _, d := range devices {
		a.Recorded = append(a.Recorded, findmy.Recorded{ID: d.Ref, Name: d.Name, Owner: d.Owner, Family: d.Family, Since: d.Since})
	}
	return a
}

// deleteHistory removes one device's record, or the file with all of them,
// also one that cannot be read.
func (k *Keeper) deleteHistory(ctx context.Context, r findmy.Request) findmy.Answer {
	k.past.Lock()
	defer k.past.Unlock()
	if r.All {
		if err := history.DeleteFile(k.historyPath()); err != nil {
			return fault(findmy.FaultDamaged)
		}
		return findmy.Answer{}
	}
	if err := k.ready(); err != nil {
		return fault(findmy.FaultDamaged)
	}
	store, err := k.reader()
	if err == nil {
		err = store.Delete(ctx, r.Device)
	}
	return fault(historyFault(err))
}
