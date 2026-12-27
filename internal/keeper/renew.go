package keeper

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/apple"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

// The most renewals in any 24 hours; Apple has been seen to ask for a second
// step after 11 to 16 in a few hours.
const (
	maxRenewals   = 6
	renewalWindow = 24 * time.Hour
)

// pausedUntil is when a pause for too many renewals ends; zero when there is
// none. A pause is a NotBefore that is when the sixth last renewal frees.
func pausedUntil(st state.State, now time.Time) time.Time {
	n := len(st.Renewals)
	if n < maxRenewals || !st.NotBefore.After(now) || !st.NotBefore.Equal(st.Renewals[n-maxRenewals].Add(renewalWindow)) {
		return time.Time{}
	}
	return st.NotBefore
}

// end forgets the login: no request is made again until a new one is saved.
func (k *Keeper) end(s *state.State) {
	s.Ended, s.Login, s.Waiting, s.NotBefore = k.now(), nil, false, time.Time{}
}

func (k *Keeper) endNow(id string) findmy.Fault {
	if k.change(id, func(s *state.State) error { k.end(s); return nil }) == nil {
		k.o.Log.Warn("the Find My login has ended")
	}
	return findmy.FaultEnded
}

// lapsed is what a lapse leads to: the one renewal of this gap, or the end. The
// try is saved before the renewal is sent, so that no restart sends a second.
func (k *Keeper) lapsed(ctx context.Context, id, purpose string, c *apple.Client, renewable bool, do call) findmy.Fault {
	now := k.now()
	var verdict findmy.Fault
	var until time.Time
	err := k.change(id, func(s *state.State) error {
		recent := slices.DeleteFunc(s.Renewals, func(at time.Time) bool { return !at.After(now.Add(-renewalWindow)) })
		slices.SortFunc(recent, time.Time.Compare)
		switch {
		case !renewable || s.Tried:
			k.end(s)
			verdict = findmy.FaultEnded
		case len(recent) >= maxRenewals:
			until = recent[len(recent)-maxRenewals].Add(renewalWindow)
			s.Renewals, s.NotBefore = recent, until
			verdict = findmy.FaultPaused
		default:
			// The renewal and the call that is repeated after it.
			if !takeApple(s, purpose, 2, now) {
				return errFull
			}
			s.Tried, s.Renewals = true, append(recent, now)
		}
		return nil
	})
	switch {
	case errors.Is(err, errGone):
		return findmy.FaultTrouble
	case errors.Is(err, errFull):
		return findmy.FaultLimit
	case err != nil:
		return findmy.FaultDamaged
	case verdict == findmy.FaultEnded:
		k.o.Log.Warn("the Find My login has ended")
		return verdict
	case verdict == findmy.FaultPaused:
		k.o.Log.Warn("Find My is paused: too many renewals", "until", until)
		return verdict
	}

	// A caller who gives up must not cut a renewal off; the client limits it.
	ctx = context.WithoutCancel(ctx)
	err = c.Renew(ctx)
	var network apple.NetworkError
	switch {
	case err == nil:
		if cookies, jerr := c.Login().JSON(); jerr == nil {
			_ = k.change(id, func(s *state.State) error { s.Login, s.Tried = cookies, false; return nil })
		}
		if err = do(ctx, c); errors.Is(err, apple.ErrLapsed) {
			return k.endNow(id)
		}
	case errors.Is(err, apple.ErrRefused):
		return k.endNow(id)
	case errors.As(err, &network) && !network.Sent:
		// It never left, so this gap has not had its renewal.
		_ = k.change(id, func(s *state.State) error {
			s.Tried = false
			s.Renewals = slices.DeleteFunc(s.Renewals, now.Equal)
			return nil
		})
	default:
		// It may have reached Apple: the next check's list tells.
		_ = k.change(id, func(s *state.State) error { s.Waiting = true; return nil })
	}
	return k.settle(id, purpose, c, err)
}
