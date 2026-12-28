package keeper

import (
	"context"
	"errors"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/apple"
	"github.com/rossetv/icloud-mcp/internal/keeper/history"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

const (
	checkEvery = 4*time.Minute + 30*time.Second
	askEvery   = 29 * time.Minute // the iPhones, for a fresh location
	quietAfter = time.Hour
)

var errNotDue = errors.New("no check is due")

// due reports whether every has passed; a last time ahead of the clock is one
// from before the clock was set back.
func due(last, now time.Time, every time.Duration) bool {
	return last.IsZero() || last.After(now) || now.Sub(last) >= every
}

// Check records where the devices are, and now and then asks the iPhones for a
// fresh location, whose answers the next check takes. It does nothing when off
// or when none is due.
func (k *Keeper) Check(ctx context.Context) {
	if !k.o.Settings.On {
		return
	}
	if err := k.ready(); err != nil {
		k.o.Log.Error("the keys or the state cannot be opened", "error", err)
		return
	}
	now := k.now()
	var last, asked time.Time
	err := k.store.Update(func(s *state.State) error {
		// A wait longer than any back-off is from a clock that ran ahead; a
		// pause is what standing says.
		waiting := s.NotBefore.After(now) && s.NotBefore.Sub(now) <= backoff[len(backoff)-1]
		if standing(*s, now, forCheck) != findmy.FaultNone || waiting || !due(s.LastCheck, now, checkEvery) {
			return errNotDue
		}
		last, asked, s.LastCheck = s.LastCheck, s.LastAsk, now
		return nil
	})
	if err != nil {
		if !errors.Is(err, errNotDue) {
			k.o.Log.Error("the state could not be read or written", "error", err)
		}
		return
	}
	k.begin()
	defer k.done()

	list, f := k.fetch(ctx, forCheck)
	if f != findmy.FaultNone {
		k.quiet(last, now)
		return
	}
	ask := due(asked, now, askEvery)
	// Apple may still be fetching the family's iPhones.
	if list.Partial && k.o.Sleep(ctx, 2*time.Second) == nil {
		if again, f := k.fetch(ctx, forCheck); f == findmy.FaultNone {
			list = again
		}
	}
	k.keep(ctx, list)
	if ask {
		k.askPhones(ctx, list)
	}
}

// keep records what a check saw.
func (k *Keeper) keep(ctx context.Context, list apple.List) {
	seen := make([]history.Sighting, 0, len(list.Devices))
	for _, d := range list.Devices {
		s := history.Sighting{AppleID: d.ID, Name: clean(d.Name), Model: clean(d.Model), Kind: clean(d.Kind), Owner: owner(d), Family: d.Family}
		if d.Fix != nil {
			p := history.Point(*d.Fix)
			s.Point = &p
		}
		seen = append(seen, s)
	}
	k.past.Lock()
	defer k.past.Unlock()
	store, err := history.Open(k.historyPath(), k.keys.History)
	if err == nil {
		_, err = store.Record(ctx, k.now(), seen)
	}
	if err != nil {
		k.o.Log.Error("the history could not be written", "error", err)
	}
}

func (k *Keeper) askPhones(ctx context.Context, list apple.List) {
	// Noted first, so that a failure does not have them asked at every check.
	now := k.now()
	if err := k.store.Update(func(s *state.State) error { s.LastAsk = now; return nil }); err != nil {
		k.o.Log.Error("the state could not be written", "error", err)
		return
	}
	refused := 0
	for _, d := range list.Devices {
		if d.Kind != "iPhone" {
			continue
		}
		var asked error
		f := k.exchange(ctx, forCheck, func(ctx context.Context, c *apple.Client) error {
			asked = c.Ask(ctx, d.ID)
			return asked
		})
		if errors.Is(asked, apple.ErrDenied) {
			refused++
		} else if f != findmy.FaultNone {
			// Anything but a refusal of this one device would meet the next too.
			break
		}
	}
	if refused > 0 {
		k.o.Log.Warn("Apple refused to wake phones", "phones", refused)
	}
}

// quiet says once that Apple has not answered for an hour: a steady failure
// sends no renewal and would else go unnoticed.
func (k *Keeper) quiet(last, now time.Time) {
	st, f := k.load()
	if f != findmy.FaultNone || !st.Ended.IsZero() {
		return
	}
	since := st.LastGood
	if st.Saved.After(since) {
		since = st.Saved
	}
	if now.Sub(since) > quietAfter && last.Sub(since) <= quietAfter {
		k.o.Log.Warn("no good answer from Apple for an hour", "since", since)
	}
}
