package heic

/*
#include <stdlib.h>
#include "bridge.h"
#include "helper.h"
*/
import "C"

import (
	"context"
	"time"
	"unsafe"
)

// helperTime is how long one photo may take in the helper, its start included.
// launchd can hold back the start of a helper that has just ended.
var helperTime = C.HEIC_HELPER_SECONDS * time.Second

// remote is a photo converted by the helper, which decodes it anew each time.
type remote struct {
	ctx      context.Context
	deadline time.Time
	data     []byte
	maxSide  int
	width    int  // the longer side of the last JPEG
	again    bool // the one second try is spent
}

func newRemote(ctx context.Context, data []byte, maxSide int) *remote {
	deadline := time.Now().Add(helperTime)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	return &remote{ctx: ctx, deadline: deadline, data: data, maxSide: maxSide}
}

func (r *remote) side() int { return r.width }

func (r *remote) release() {}

func (r *remote) shrink(maxSide int) error {
	r.maxSide = maxSide
	return nil
}

func (r *remote) encode(quality float64) ([]byte, error) {
	var out unsafe.Pointer
	var n C.size_t
	var side C.long
	ask := func() C.int {
		return C.heic_ask(unsafe.Pointer(&r.data[0]), C.size_t(len(r.data)), C.long(r.maxSide), C.double(quality),
			C.int64_t(max(0, time.Until(r.deadline))), &out, &n, &side)
	}
	status := ask()
	// The helper may have ended over the photo before this one, which it was still busy with.
	if status == C.HEIC_STOPPED && !r.again && time.Now().Before(r.deadline) {
		r.again = true
		status = ask()
	}
	switch status {
	case C.HEIC_OK:
		defer C.free(out)
		r.width = int(side)
		return answered(unsafe.Slice((*byte)(out), int(n)))
	case C.HEIC_UNREADABLE:
		return nil, errRead
	case C.HEIC_TOO_LARGE:
		return nil, errPixels
	case C.HEIC_UNWRITABLE:
		return nil, errWrite
	case C.HEIC_NO_HELPER:
		return nil, errNoHelper
	case C.HEIC_SLOW:
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		if d, ok := r.ctx.Deadline(); ok && !time.Now().Before(d) {
			return nil, context.DeadlineExceeded
		}
		return nil, errSlow
	}
	return nil, errStopped
}
