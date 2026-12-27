package main

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
	"github.com/rossetv/icloud-mcp/internal/native/door"
)

const (
	// A start lasts this long, and until this long after the last request.
	quiet = 10 * time.Second
	// However busy, a start ends after this long or this many requests: XPC
	// keeps some memory of each answered one, and launchd starts another.
	lifetime    = 10 * time.Minute
	maxRequests = 2000
	// What is in hand when told to stop has this long, but for a renewal.
	stopGrace = time.Second
)

type closer interface{ Close(context.Context) }

// listenFunc opens a door as door.Listen does.
type listenFunc func(name, requirement string, uids func(uint32) bool, serve func(context.Context, uint32, []byte) []byte) (closer, error)

func listenDoor(name, requirement string, uids func(uint32) bool, serve func(context.Context, uint32, []byte) []byte) (closer, error) {
	l, err := door.Listen(name, requirement, uids, serve)
	if err != nil {
		return nil, err
	}
	return l, nil
}

// serving is what one start of the keeper works with.
type serving struct {
	userID        uint32
	app, commands string // the doors' requirements
	dir, requests string
	settings      func() (findmy.Settings, error)
	transport     http.RoundTripper // nil: Apple's
	listen        listenFunc
	log           *slog.Logger
}

// serve answers both doors and checks when due, until nobody has asked for a
// while or stop is done.
func serve(stop context.Context, s serving) error {
	started := time.Now()
	settings, err := s.settings()
	if err != nil {
		// Off is the side that contacts nobody, and still lets the login be removed.
		s.log.Error("the setting cannot be read, so Find My is off", "error", err)
		settings = findmy.Settings{}
	}
	release, err := state.Lock(s.dir)
	if err != nil {
		return err
	}
	defer release()

	// work ends a moment after stop does; a renewal does not heed it.
	work, cancel := context.WithCancel(context.Background())
	defer cancel()
	defer context.AfterFunc(stop, func() { time.AfterFunc(stopGrace, cancel) })()

	// Root's installer makes the log; without it the keeper gives no location out.
	var requests io.Writer = noLog{}
	if f, err := os.OpenFile(s.requests, os.O_WRONLY|os.O_APPEND|syscall.O_NOFOLLOW, 0); err != nil {
		s.log.Error("the request log cannot be opened", "error", err)
	} else {
		defer func() { _ = f.Close() }()
		requests = f
	}
	k := keeper.New(keeper.Options{
		Dir: s.dir, Settings: settings, Transport: s.transport, Log: s.log, Requests: requests,
	})

	var asked atomic.Int64
	full := make(chan struct{})
	var fill sync.Once
	handler := func(name string) func(context.Context, uint32, []byte) []byte {
		return func(ctx context.Context, uid uint32, request []byte) []byte {
			if asked.Add(1) >= maxRequests {
				fill.Do(func() { close(full) })
			}
			return answer(ctx, k, s.log, name, uid, request)
		}
	}
	var doors []closer
	closeDoors := func() {
		var wg sync.WaitGroup
		for _, d := range doors {
			wg.Go(func() { d.Close(work) })
		}
		wg.Wait()
	}
	for _, d := range []struct {
		name, requirement string
		uids              func(uint32) bool
	}{
		{findmy.Door, s.app, func(uid uint32) bool { return uid == s.userID }},
		{findmy.CommandDoor, s.commands, func(uid uint32) bool { return uid == s.userID || uid == 0 }},
	} {
		l, err := s.listen(d.name, d.requirement, d.uids, handler(d.name))
		if err != nil {
			closeDoors()
			return errors.New("a door cannot be opened: " + err.Error())
		}
		doors = append(doors, l)
	}

	checked := make(chan struct{})
	go func() {
		defer close(checked)
		k.Check(work)
	}()

	end := time.NewTimer(lifetime)
	defer end.Stop()
wait:
	for {
		left := max(quiet-k.Idle(), quiet-time.Since(started))
		if left <= 0 {
			break
		}
		select {
		case <-stop.Done():
			break wait
		case <-end.C:
			break wait
		case <-full:
			break wait
		case <-time.After(left):
		}
	}

	// The doors first: what comes now waits in launchd for the next start.
	closeDoors()
	<-checked
	if stop.Err() == nil {
		k.Check(work)
	}
	return nil
}

// noLog is a request log that cannot be written.
type noLog struct{}

func (noLog) Write([]byte) (int, error) { return 0, errors.New("there is no request log") }

// answer is one message of a door to the message that goes back, or to none,
// which hangs up.
func answer(ctx context.Context, k *keeper.Keeper, log *slog.Logger, doorName string, uid uint32, request []byte) []byte {
	var a findmy.Answer
	r, err := findmy.DecodeRequest(request)
	switch {
	case errors.Is(err, findmy.ErrWire):
		a = findmy.Answer{Wire: findmy.Wire, Fault: findmy.FaultWire}
	case err != nil:
		return nil
	default:
		a = k.Handle(ctx, doorName, uid, r)
	}
	b, err := findmy.EncodeAnswer(a)
	if err != nil {
		log.Error("an answer is too long to send")
		return nil
	}
	return b
}
