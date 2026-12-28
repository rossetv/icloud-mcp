// Package door lets two programs of this Mac talk over a Mach service that
// launchd holds, when each is exactly the program the other expects. XPC checks
// the code signature of the sender of every message, on both sides.
package door

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Foundation
#include <stdlib.h>
#include "door.h"
*/
import "C"

import (
	"context"
	"errors"
	"runtime/cgo"
	"strings"
	"sync"
	"unsafe"
)

var (
	// ErrNotThere means nobody holds the name, or this program may not look it up.
	ErrNotThere = errors.New("nothing answers under this name")
	// ErrRefused means the program that holds the name is not the one wanted.
	ErrRefused = errors.New("another program answers under this name")
	// ErrCut means the other side went away before it answered. One that does
	// not take this program or its user looks the same.
	ErrCut = errors.New("the other side went away before it answered")

	errRequirement = errors.New("the code requirement is empty or cannot be read")
	errName        = errors.New("the name of the service is empty or cannot be used")
	errLength      = errors.New("the request is empty or too long")
)

// atOnce is how many requests a door serves at a time; the others wait.
const atOnce = 8

// privileged has Call look only among the services of the whole Mac, which root
// alone can add to. A test's own service is its user's.
var privileged = true

// Listener is an open door.
type Listener struct {
	uids  func(uint32) bool
	serve func(context.Context, uint32, []byte) []byte

	door    unsafe.Pointer
	ctx     context.Context // the parent of every request's
	end     context.CancelFunc
	slots   chan struct{}
	serving sync.WaitGroup
	shut    sync.Once
	closed  chan struct{}
}

// Listen opens the door that launchd holds under name to the programs that meet
// the code requirement and run as a user uids allows, and returns at once. uids
// must be quick; serve runs on goroutines of its own, and an empty answer hangs up.
// Call takes none over 1 MiB. Listen once for each door.
func Listen(name, requirement string, uids func(uid uint32) bool, serve func(ctx context.Context, uid uint32, request []byte) []byte) (*Listener, error) {
	if err := check(name, requirement); err != nil {
		return nil, err
	}
	l := &Listener{uids: uids, serve: serve, slots: make(chan struct{}, atOnce), closed: make(chan struct{})}
	l.ctx, l.end = context.WithCancel(context.Background())
	n, r := C.CString(name), C.CString(requirement)
	defer C.free(unsafe.Pointer(n))
	defer C.free(unsafe.Pointer(r))
	handle := cgo.NewHandle(l)
	l.door = C.door_listen(n, r, C.uintptr_t(handle))
	if l.door == nil {
		handle.Delete()
		l.end()
		return nil, errRequirement
	}
	return l, nil
}

// Close takes no new connection, waits until every serve has returned and its
// answer is sent, and returns. A request that comes later waits in launchd for
// the next start; while one is still served, XPC may have taken in one more,
// which gets ErrCut and can be sent again. When ctx ends first, the contexts the serves were given end
// too, and Close waits for them all the same. It is safe to call twice.
func (l *Listener) Close(ctx context.Context) {
	defer context.AfterFunc(ctx, l.end)()
	l.shut.Do(func() { C.door_close(l.door) })
	<-l.closed
	l.serving.Wait()
	l.end()
}

// Call sends a request to the service of the whole Mac with this name and waits
// for the answer, which it takes only from a program that meets the requirement.
func Call(ctx context.Context, name, requirement string, request []byte) ([]byte, error) {
	if err := check(name, requirement); err != nil {
		return nil, err
	}
	if len(request) == 0 || len(request) > C.DOOR_MAX_REQUEST {
		return nil, errLength
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n, r := C.CString(name), C.CString(requirement)
	defer C.free(unsafe.Pointer(n))
	defer C.free(unsafe.Pointer(r))
	back := make(chan answer, 1)
	handle := cgo.NewHandle(back)
	call := C.door_call(n, r, C.bool(privileged), unsafe.Pointer(&request[0]), C.size_t(len(request)), C.uintptr_t(handle))
	if call == nil {
		handle.Delete()
		return nil, errRequirement
	}
	defer C.door_hang_up(call)
	select {
	case a := <-back:
		return a.data, a.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// check refuses what C would read as another text than the one given.
func check(name, requirement string) error {
	if name == "" || strings.ContainsRune(name, 0) {
		return errName
	}
	if strings.TrimSpace(requirement) == "" || strings.ContainsRune(requirement, 0) {
		return errRequirement
	}
	return nil
}

type answer struct {
	data []byte
	err  error
}

//export doorAnswered
func doorAnswered(call C.uintptr_t, status C.int, data unsafe.Pointer, n C.size_t) {
	handle := cgo.Handle(call)
	back := handle.Value().(chan answer)
	handle.Delete()
	switch status {
	case C.DOOR_ANSWERED:
		back <- answer{data: C.GoBytes(data, C.int(n))}
	case C.DOOR_NOT_THERE:
		back <- answer{err: ErrNotThere}
	case C.DOOR_REFUSED:
		back <- answer{err: ErrRefused}
	default:
		back <- answer{err: ErrCut}
	}
}

// doorAsked starts on a request and returns what doorLeft takes, or 0 when the
// caller's user is not allowed.
//
//export doorAsked
func doorAsked(listener C.uintptr_t, caller unsafe.Pointer, uid C.uint32_t, data unsafe.Pointer, n C.size_t) C.uintptr_t {
	l := cgo.Handle(listener).Value().(*Listener)
	if !l.uids(uint32(uid)) {
		return 0
	}
	request := C.GoBytes(data, C.int(n))
	ctx, cancel := context.WithCancel(l.ctx)
	left := cgo.NewHandle(cancel)
	l.serving.Add(1)
	go func() {
		defer l.serving.Done()
		defer cancel()
		defer left.Delete()
		out := l.answer(ctx, uint32(uid), request)
		var p unsafe.Pointer
		if len(out) > 0 {
			p = unsafe.Pointer(&out[0])
		}
		C.door_answer(caller, p, C.size_t(len(out)))
	}()
	return C.uintptr_t(left)
}

// answer serves a request when its turn comes, unless its caller has gone by then.
func (l *Listener) answer(ctx context.Context, uid uint32, request []byte) []byte {
	select {
	case l.slots <- struct{}{}:
		defer func() { <-l.slots }()
	case <-ctx.Done():
	}
	if ctx.Err() != nil {
		return nil
	}
	return l.serve(ctx, uid, request)
}

//export doorLeft
func doorLeft(request C.uintptr_t) {
	cgo.Handle(request).Value().(context.CancelFunc)()
}

//export doorClosed
func doorClosed(listener C.uintptr_t) {
	handle := cgo.Handle(listener)
	l := handle.Value().(*Listener)
	handle.Delete()
	close(l.closed)
}
