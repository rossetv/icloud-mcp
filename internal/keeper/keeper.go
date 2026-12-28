// Package keeper is what decides about Find My: who may ask what, when Apple is
// contacted, when the login is renewed and how much may be asked. A keeper
// lives seconds, so all that decides is in the sealed state.
package keeper

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/findmy/login"
	"github.com/rossetv/icloud-mcp/internal/findmy/seal"
	"github.com/rossetv/icloud-mcp/internal/keeper/apple"
	"github.com/rossetv/icloud-mcp/internal/keeper/history"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
)

const (
	historyFile = "history"

	// A login is taken for this long after the laptop sealed it, and from a
	// laptop whose clock runs this far ahead.
	handoverAge   = 15 * time.Minute
	handoverAhead = time.Minute
)

// Options are what a Keeper works with. Transport nil is Apple's own.
type Options struct {
	Dir       string
	Settings  findmy.Settings
	Transport http.RoundTripper
	Now       func() time.Time
	Sleep     func(context.Context, time.Duration) error
	Log       *slog.Logger
	Requests  io.Writer // one line for each request
}

// Keeper answers the two doors and runs the checks.
type Keeper struct {
	o Options

	open  sync.Mutex // guards keys and store
	keys  state.Keys
	store *state.Store

	apple sync.Mutex // one exchange with Apple at a time
	past  sync.Mutex // one use of the history at a time
	lines sync.Mutex // the request log

	mu      sync.Mutex // guards what follows
	running int
	ended   time.Time // when the last request or check ended
	list    cached
}

// New opens nothing: what cannot be opened is answered as a fault.
func New(o Options) *Keeper {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = sleep
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Keeper{o: o, ended: o.Now()}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (k *Keeper) now() time.Time { return k.o.Now() }

func (k *Keeper) historyPath() string { return filepath.Join(k.o.Dir, historyFile) }

// ready opens the keys and the state once.
func (k *Keeper) ready() error {
	k.open.Lock()
	defer k.open.Unlock()
	if k.store != nil {
		return nil
	}
	keys, err := state.OpenKeys(k.o.Dir)
	if err != nil {
		return err
	}
	store, err := state.Open(k.o.Dir, keys.State)
	if err != nil {
		return err
	}
	k.keys, k.store = keys, store
	return nil
}

// load gives the state, or why it cannot be read. Nothing is reset for that
// here: only remove-login may.
func (k *Keeper) load() (state.State, findmy.Fault) {
	if err := k.ready(); err != nil {
		k.o.Log.Error("the keys or the state cannot be opened", "error", err)
		return state.State{}, findmy.FaultDamaged
	}
	st, err := k.store.Load()
	if err != nil {
		return state.State{}, stateFault(err)
	}
	return st, findmy.FaultNone
}

func stateFault(err error) findmy.Fault {
	if errors.Is(err, state.ErrNewer) {
		return findmy.FaultNewer
	}
	return findmy.FaultDamaged
}

func (k *Keeper) begin() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.running++
}

func (k *Keeper) done() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.running--
	k.ended = k.now()
}

// Idle is how long since the last request or check ended, 0 while one runs.
func (k *Keeper) Idle() time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.running > 0 {
		return 0
	}
	return k.now().Sub(k.ended)
}

// Handle answers one request of one door; uid is who asked through it.
func (k *Keeper) Handle(ctx context.Context, door string, uid uint32, r findmy.Request) findmy.Answer {
	k.begin()
	defer k.done()
	a := k.answer(ctx, door, uid, r)
	a.Wire = findmy.Wire
	if st, f := k.load(); f == findmy.FaultNone {
		a.Health = health(st, k.now())
		switch {
		case a.Fault == findmy.FaultPaused:
			a.Until = a.Health.PausedUntil
		case a.Fault == findmy.FaultLimit && a.Until.IsZero():
			a.Until = appleFreed(st, k.now())
		}
	}
	return k.record(door, r.Ask, a)
}

func health(st state.State, now time.Time) findmy.Health {
	return findmy.Health{SignedIn: st.Saved, LastGood: st.LastGood, PausedUntil: pausedUntil(st, now), Ended: st.Ended}
}

// allowed is what each door, and each user behind it, may ask.
func allowed(door string, uid uint32, ask string) bool {
	switch ask {
	case findmy.AskDevices, findmy.AskLocate, findmy.AskHistory, findmy.AskLastVisit, findmy.AskHealth:
		return door == findmy.Door
	case findmy.AskStatus, findmy.AskSaveLogin, findmy.AskRemoveLogin:
		return door == findmy.CommandDoor
	case findmy.AskRecorded, findmy.AskDeleteHistory:
		return door == findmy.CommandDoor && uid == 0
	}
	return false
}

func (k *Keeper) answer(ctx context.Context, door string, uid uint32, r findmy.Request) findmy.Answer {
	if !allowed(door, uid, r.Ask) {
		return fault(findmy.FaultNotAllowed)
	}
	switch r.Ask {
	case findmy.AskStatus:
		return k.status()
	case findmy.AskRemoveLogin:
		return k.removeLogin()
	case findmy.AskRecorded:
		return k.recorded()
	case findmy.AskDeleteHistory:
		return k.deleteHistory(ctx, r)
	}
	if !k.o.Settings.On {
		return fault(findmy.FaultOff)
	}
	switch r.Ask {
	case findmy.AskDevices:
		return k.devices(ctx)
	case findmy.AskLocate:
		return k.locate(ctx, r.Device)
	case findmy.AskHistory:
		return k.history(ctx, r)
	case findmy.AskLastVisit:
		return k.lastVisit(ctx, r)
	case findmy.AskSaveLogin:
		return k.saveLogin(ctx, r.Sealed)
	}
	st, f := k.load() // health
	if f == findmy.FaultNone {
		f = standing(st, k.now(), forLookup)
	}
	return fault(f)
}

func fault(f findmy.Fault) findmy.Answer { return findmy.Answer{Fault: f} }

func (k *Keeper) status() findmy.Answer {
	a := findmy.Answer{On: k.o.Settings.On}
	st, f := k.load()
	if f == findmy.FaultNone {
		f = standing(st, k.now(), forCheck)
		if f == findmy.FaultNone && (st.Waiting || st.Misses > 0) {
			f = findmy.FaultTrouble
		}
	}
	a.Fault = f
	if k.ready() != nil {
		return a
	}
	a.PublicKey = seal.PublicKey(k.keys.Handover)
	k.past.Lock()
	defer k.past.Unlock()
	// No history at all is said as FaultNoDevice: nothing is recorded.
	a.History = historyFault(history.Inspect(k.historyPath(), k.keys.History))
	return a
}

// removeLogin forgets the login, also one in a state that cannot be read, a
// newer version's included. Nothing sealed up to now can bring one back, short
// of a laptop whose clock runs ahead with a handover held back. The
// limits stay counted where the state could be read. A fault means it was not
// removed.
func (k *Keeper) removeLogin() findmy.Answer {
	if err := k.ready(); err != nil {
		return fault(findmy.FaultDamaged)
	}
	// Only a state that was read and found unreadable is removed, never one
	// that the disk would not give. Any other is emptied, and keeps the counts.
	if _, err := k.store.Load(); errors.Is(err, state.ErrUnreadable) || errors.Is(err, state.ErrNewer) {
		if err := k.store.Reset(); err != nil {
			k.o.Log.Error("the state could not be removed", "error", err)
			return fault(findmy.FaultDamaged)
		}
	}
	err := k.store.Update(func(s *state.State) error {
		// Not past now: the next sign-in may follow at once. The login just
		// removed may be sealed later, by a laptop that runs ahead.
		sealed := k.now()
		if s.Sealed.After(sealed) {
			sealed = s.Sealed
		}
		*s = state.State{ID: rand.Text(), Sealed: sealed, LastAsk: s.LastAsk, Renewals: s.Renewals, Used: s.Used}
		return nil
	})
	if err != nil {
		k.o.Log.Error("the login could not be removed", "error", err)
		return fault(stateFault(err))
	}
	return findmy.Answer{}
}

var errOld = errors.New("an older login than the one kept")

// saveLogin takes a login sealed on the laptop, after one list with it.
func (k *Keeper) saveLogin(ctx context.Context, sealed []byte) findmy.Answer {
	k.apple.Lock()
	defer k.apple.Unlock()
	st, f := k.load()
	if f != findmy.FaultNone {
		return fault(f)
	}
	plain, at, err := seal.Open(k.keys.Handover, sealed)
	if err != nil {
		return fault(findmy.FaultBadLogin)
	}
	// ssh may have lost the first answer.
	if at.Equal(st.Sealed) && len(st.Login) > 0 {
		return findmy.Answer{Unchecked: st.LastGood.IsZero()}
	}
	now := k.now()
	if now.Sub(at) > handoverAge || at.Sub(now) > handoverAhead || !at.After(st.Sealed) {
		return fault(findmy.FaultOldLogin)
	}
	l, err := login.Parse(plain)
	if err != nil {
		return fault(findmy.FaultBadLogin)
	}
	c := apple.New(l, k.o.Settings.Family, k.o.Transport)
	checked := false
	if k.count(func(s *state.State) bool { return takeApple(s, forLookup, 1, now) }) == findmy.FaultNone {
		_, err := c.Devices(ctx)
		if errors.Is(err, apple.ErrLapsed) {
			return fault(findmy.FaultRefused)
		}
		checked = err == nil
	}
	kept, err := c.Login().JSON()
	if err != nil {
		return fault(findmy.FaultBadLogin)
	}
	err = k.store.Update(func(s *state.State) error {
		if !at.After(s.Sealed) {
			return errOld
		}
		// Renewals too: Apple counts them for the account, not for one login.
		*s = state.State{ID: rand.Text(), Login: kept, Sealed: at, Saved: now, LastAsk: s.LastAsk, Renewals: s.Renewals, Used: s.Used}
		if checked {
			s.LastGood = now
		}
		return nil
	})
	switch {
	case errors.Is(err, errOld):
		return fault(findmy.FaultOldLogin)
	case err != nil:
		k.o.Log.Error("the login could not be saved", "error", err)
		return fault(stateFault(err))
	}
	return findmy.Answer{Unchecked: !checked}
}
