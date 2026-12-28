package keeper

import (
	"errors"
	"slices"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

// What may be asked. The counts are in the state, so they hold across starts;
// a count from ahead of the clock still counts, so that setting it back frees
// nothing.
const (
	applePerHour  = 360
	lookupPerHour = 300 // the rest is the recording's

	historyDays    = 7   // in one question
	historyPerDay  = 400 // device-days
	visitsPerDay   = 30
	maxRadius      = 500 // metres
	locatePerDay   = 120
	locateEvery    = 2 * time.Minute // for each device
	day            = 24 * time.Hour
	countApple     = "apple"
	countHistory   = "history"
	countLastVisit = "lastVisit"
	countLocate    = "locate"
)

var errFull = errors.New("a limit is used up")

// count runs take on the state and says why nothing may be done, if so.
func (k *Keeper) count(take func(*state.State) bool) findmy.Fault {
	err := k.store.Update(func(s *state.State) error {
		if !take(s) {
			return errFull
		}
		return nil
	})
	switch {
	case errors.Is(err, errFull):
		return findmy.FaultLimit
	case err != nil:
		return stateFault(err)
	}
	return findmy.FaultNone
}

// recent is the counts of a name that are still within the window.
func recent(s *state.State, name string, window time.Duration, now time.Time) []state.Use {
	if s.Used == nil {
		s.Used = map[string][]state.Use{}
	}
	uses := slices.DeleteFunc(s.Used[name], func(u state.Use) bool { return !u.At.After(now.Add(-window)) })
	s.Used[name] = uses
	return uses
}

// sum adds the counts of of, or all of them for "".
func sum(uses []state.Use, of string) (n int) {
	for _, u := range uses {
		if of == "" || u.Of == of {
			n += u.N
		}
	}
	return n
}

// freed is when n more will fit under most again.
func freed(uses []state.Use, n, most int, window time.Duration) time.Time {
	sorted := slices.Clone(uses)
	slices.SortFunc(sorted, func(a, b state.Use) int { return a.At.Compare(b.At) })
	total := sum(sorted, "")
	for _, u := range sorted {
		if total -= u.N; total+n <= most {
			return u.At.Add(window)
		}
	}
	return time.Time{}
}

// take counts n of of against a limit, if there is room for them. Counts within
// a sixtieth of the window are kept as one, at the latest of their times: the
// state is rewritten at every request and has to stay small.
func take(s *state.State, name, of string, n, most int, window time.Duration, now time.Time) bool {
	uses := recent(s, name, window, now)
	if sum(uses, "")+n > most {
		return false
	}
	slot := window / 60
	i := slices.IndexFunc(uses, func(u state.Use) bool { return u.Of == of && u.At.Truncate(slot).Equal(now.Truncate(slot)) })
	if i < 0 {
		uses = append(uses, state.Use{At: now, Of: of})
		i = len(uses) - 1
	}
	uses[i].N += n
	if now.After(uses[i].At) {
		uses[i].At = now
	}
	s.Used[name] = uses
	return true
}

func takeApple(s *state.State, purpose string, n int, now time.Time) bool {
	if purpose == forLookup && sum(recent(s, countApple, time.Hour, now), forLookup)+n > lookupPerHour {
		return false
	}
	return take(s, countApple, purpose, n, applePerHour, time.Hour, now)
}

// limited counts a question against a limit of the day; when it is used up, the
// answer says until when.
func (k *Keeper) limited(name, of string, n, most int) (findmy.Answer, bool) {
	now := k.now()
	var until time.Time
	f := k.count(func(s *state.State) bool {
		if take(s, name, of, n, most, day, now) {
			return true
		}
		until = freed(s.Used[name], n, most, day)
		return false
	})
	return findmy.Answer{Fault: f, Until: until}, f != findmy.FaultNone
}

// limitedLocate is limited, and keeps one device from being asked twice in a row.
func (k *Keeper) limitedLocate(device string) (findmy.Answer, bool) {
	now := k.now()
	var until time.Time
	f := k.count(func(s *state.State) bool {
		for _, u := range recent(s, countLocate, day, now) {
			if u.Of == device && u.At.After(now.Add(-locateEvery)) {
				until = u.At.Add(locateEvery)
				return false
			}
		}
		if take(s, countLocate, device, 1, locatePerDay, day, now) {
			return true
		}
		until = freed(s.Used[countLocate], 1, locatePerDay, day)
		return false
	})
	return findmy.Answer{Fault: f, Until: until}, f != findmy.FaultNone
}

// appleFreed is when the hour's limit lets a lookup through again.
func appleFreed(st state.State, now time.Time) (until time.Time) {
	all := recent(&st, countApple, time.Hour, now)
	lookups := slices.DeleteFunc(slices.Clone(all), func(u state.Use) bool { return u.Of != forLookup })
	if sum(lookups, "") >= lookupPerHour {
		until = freed(lookups, 1, lookupPerHour, time.Hour)
	}
	if sum(all, "") >= applePerHour {
		if t := freed(all, 1, applePerHour, time.Hour); t.After(until) {
			until = t
		}
	}
	return until
}
