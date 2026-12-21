// Package osa runs AppleScript handlers in-process through NSAppleScript, so a
// sandboxed program needs no child process to drive other apps.
package osa

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreServices
#include <stdlib.h>
#include "osa.h"
*/
import "C"

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
	"unsafe"
)

func init() { runtime.LockOSThread() } // keeps the main goroutine on the main thread

// RunMain runs fn in a new goroutine and serves the main thread's run loop,
// which NSAppleScript needs, until fn returns. Call it from main() on the main
// goroutine; Call blocks for ever without it.
func RunMain(fn func()) {
	go func() {
		defer C.osaStopLoop()
		fn()
	}()
	C.osaRunLoop()
}

// Script is a compiled AppleScript.
type Script struct {
	// App names the application the script drives, for permission errors.
	App    string
	handle unsafe.Pointer
}

// Compile compiles source on the main thread. Pass only constant, embedded
// sources: untrusted input goes to Call as arguments, never into source.
func Compile(app, source string) (*Script, error) {
	cs := C.CString(source)
	defer C.free(unsafe.Pointer(cs))
	var msg *C.char
	h := C.osaCompile(cs, &msg)
	if h == nil {
		defer C.free(unsafe.Pointer(msg))
		return nil, &Error{Kind: KindScript, App: app, detail: C.GoString(msg)}
	}
	return &Script{App: app, handle: h}, nil
}

// ErrNotStarted means the context ended before the script began, so nothing ran.
// The error also wraps the context's own error.
var ErrNotStarted = errors.New("osa: call not started")

// slot lets one call at a time into cgo; waiters hold no OS thread.
var slot = make(chan struct{}, 1)

// inCgo counts calls inside cgo, for tests.
var inCgo atomic.Int32

type result struct {
	v   any
	err error
}

// Call runs the handler with args on the main thread; calls run one at a time.
// If ctx ends before the call starts, Call returns ErrNotStarted. If it ends
// after, Call returns ctx.Err(), but the main-thread call may still run to its
// end and the next call waits for it.
func (s *Script) Call(ctx context.Context, handler string, args ...any) (any, error) {
	if err := ctx.Err(); err != nil {
		return nil, notStarted(err)
	}
	enc := make([]any, len(args))
	for i, a := range args {
		v, err := encode(a)
		if err != nil {
			return nil, err
		}
		enc[i] = v
	}
	js, err := json.Marshal(enc)
	if err != nil {
		return nil, fmt.Errorf("osa: encode arguments: %w", err)
	}
	select {
	case slot <- struct{}{}:
	case <-ctx.Done():
		return nil, notStarted(ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		<-slot
		return nil, notStarted(err)
	}
	ch := make(chan result, 1)
	go func() {
		defer func() { <-slot }()
		inCgo.Add(1)
		defer inCgo.Add(-1)
		ch <- s.run(strings.ToLower(handler), string(js))
	}()
	select {
	case r := <-ch:
		return r.v, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func notStarted(err error) error { return fmt.Errorf("%w: %w", ErrNotStarted, err) }

func (s *Script) run(handler, argsJSON string) result {
	ch, ca := C.CString(handler), C.CString(argsJSON)
	defer C.free(unsafe.Pointer(ch))
	defer C.free(unsafe.Pointer(ca))
	var out, msg *C.char
	var num C.int
	rc := C.osaCall(s.handle, ch, ca, &out, &num, &msg)
	defer C.free(unsafe.Pointer(out))
	defer C.free(unsafe.Pointer(msg))
	if rc != 0 {
		return result{err: newError(s.App, int(num), C.GoString(msg))}
	}
	var wrapped []any
	dec := json.NewDecoder(strings.NewReader(C.GoString(out)))
	dec.UseNumber()
	if err := dec.Decode(&wrapped); err != nil || len(wrapped) != 1 {
		return result{err: errors.New("osa: unreadable result")}
	}
	v, err := decode(wrapped[0])
	return result{v: v, err: err}
}

func encode(a any) (any, error) {
	switch v := a.(type) {
	case nil:
		return nil, nil
	case string:
		return map[string]any{"s": v}, nil
	case int:
		return map[string]any{"i": int64(v)}, nil
	case int32:
		return map[string]any{"i": int64(v)}, nil
	case int64:
		return map[string]any{"i": v}, nil
	case float64:
		return map[string]any{"f": v}, nil
	case bool:
		return map[string]any{"b": v}, nil
	case time.Time:
		return map[string]any{"d": v.Unix()}, nil
	case []string:
		l := make([]any, len(v))
		for i, s := range v {
			l[i] = map[string]any{"s": s}
		}
		return map[string]any{"l": l}, nil
	case []any:
		l := make([]any, len(v))
		for i, e := range v {
			x, err := encode(e)
			if err != nil {
				return nil, err
			}
			l[i] = x
		}
		return map[string]any{"l": l}, nil
	case map[string]any:
		r := make(map[string]any, len(v))
		for k, e := range v {
			x, err := encode(e)
			if err != nil {
				return nil, err
			}
			r[k] = x
		}
		return map[string]any{"r": r}, nil
	}
	return nil, fmt.Errorf("osa: unsupported argument type %T", a)
}

func decode(x any) (any, error) {
	if x == nil {
		return nil, nil
	}
	m, ok := x.(map[string]any)
	if !ok || len(m) != 1 {
		return nil, errors.New("osa: unreadable result")
	}
	for tag, val := range m {
		switch tag {
		case "s":
			s, _ := val.(string)
			return s, nil
		case "i":
			n, _ := val.(json.Number).Int64()
			return n, nil
		case "f":
			f, _ := val.(json.Number).Float64()
			return f, nil
		case "b":
			b, _ := val.(bool)
			return b, nil
		case "d":
			n, _ := val.(json.Number).Int64()
			return time.Unix(n, 0), nil
		case "l":
			in, _ := val.([]any)
			out := make([]any, len(in))
			for i, e := range in {
				v, err := decode(e)
				if err != nil {
					return nil, err
				}
				out[i] = v
			}
			return out, nil
		case "r":
			in, _ := val.(map[string]any)
			out := make(map[string]any, len(in))
			for k, e := range in {
				v, err := decode(e)
				if err != nil {
					return nil, err
				}
				out[k] = v
			}
			return out, nil
		}
	}
	return nil, errors.New("osa: unreadable result")
}
