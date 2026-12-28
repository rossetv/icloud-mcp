package keeper

import (
	"context"
	"errors"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/keeper/apple"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

// The two askers of Apple, which the hour's limit tells apart.
const (
	forLookup = "lookup"
	forCheck  = "check"
)

// The waits after failed checks, the last one from then on.
var backoff = []time.Duration{5 * time.Minute, 5 * time.Minute, 10 * time.Minute, 20 * time.Minute, 30 * time.Minute}

// early is taken off each wait: launchd's starts are not to the second.
const early = 30 * time.Second

var errGone = errors.New("another login has taken this one's place")

// call is one request to Find My.
type call func(context.Context, *apple.Client) error

// standing is why the login as it stands may not be used; FaultNone if it may.
func standing(st state.State, now time.Time, purpose string) findmy.Fault {
	switch {
	case !st.Ended.IsZero():
		return findmy.FaultEnded
	case len(st.Login) == 0:
		return findmy.FaultNotSignedIn
	case !readable(st.Login):
		return findmy.FaultDamaged
	case !pausedUntil(st, now).IsZero():
		return findmy.FaultPaused
	case st.Waiting && purpose == forLookup:
		return findmy.FaultTrouble
	}
	return findmy.FaultNone
}

func readable(kept []byte) bool {
	_, err := login.Parse(kept)
	return err == nil
}

// exchange makes one call to Find My with the kept login, and whatever its
// answer asks for.
func (k *Keeper) exchange(ctx context.Context, purpose string, do call) findmy.Fault {
	k.apple.Lock()
	defer k.apple.Unlock()
	st, f := k.load()
	if f == findmy.FaultNone {
		f = standing(st, k.now(), purpose)
	}
	if f != findmy.FaultNone {
		return f
	}
	l, err := login.Parse(st.Login)
	if err != nil {
		return findmy.FaultDamaged
	}
	if f := k.count(func(s *state.State) bool { return takeApple(s, purpose, 1, k.now()) }); f != findmy.FaultNone {
		return f
	}
	c := apple.New(l, k.o.Settings.Family, k.o.Transport)
	err = do(ctx, c)
	if errors.Is(err, apple.ErrLapsed) {
		return k.lapsed(ctx, st.ID, purpose, c, l.Token.Token != "", do)
	}
	return k.settle(st.ID, purpose, c, err)
}

// change writes the state, unless another login has come since id was read.
func (k *Keeper) change(id string, f func(*state.State) error) error {
	err := k.store.Update(func(s *state.State) error {
		if s.ID != id {
			return errGone
		}
		return f(s)
	})
	if err != nil && !errors.Is(err, errGone) && !errors.Is(err, errFull) {
		k.o.Log.Error("the state could not be written", "error", err)
	}
	return err
}

// settle keeps what an answer, or the lack of one, leaves behind.
func (k *Keeper) settle(id, purpose string, c *apple.Client, err error) findmy.Fault {
	cookies, jerr := c.Login().JSON()
	now := k.now()
	_ = k.change(id, func(s *state.State) error {
		if jerr == nil {
			s.Login = cookies
		}
		switch {
		case err == nil:
			s.LastGood, s.NotBefore, s.Misses, s.Tried, s.Waiting = now, time.Time{}, 0, false, false
		// A device that cannot be asked must not hold the recording back.
		case purpose == forCheck && !errors.Is(err, apple.ErrDenied):
			s.Misses++
			s.NotBefore = now.Add(backoff[min(s.Misses, len(backoff))-1] - early)
		}
		return nil
	})
	var network apple.NetworkError
	switch {
	case err == nil:
		return findmy.FaultNone
	case errors.As(err, &network):
		return findmy.FaultNoNetwork
	}
	return findmy.FaultTrouble
}
