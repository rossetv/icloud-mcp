package heic

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreGraphics -framework ImageIO
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import "unsafe"

// picture is a photo decoded here, held outside Go's memory until released.
type picture struct {
	data []byte
	ref  C.CGImageRef
}

// decode takes data that is not empty.
func decode(data []byte, maxSide int) (*picture, error) {
	p := &picture{data: data}
	return p, p.shrink(maxSide)
}

func (p *picture) shrink(maxSide int) error {
	p.release()
	p.ref = 0
	switch C.heic_decode(unsafe.Pointer(&p.data[0]), C.size_t(len(p.data)), C.long(maxSide), C.HEIC_MAX_PIXELS, &p.ref) {
	case C.HEIC_OK:
		return nil
	case C.HEIC_TOO_LARGE:
		return errPixels
	}
	return errRead
}

func (p *picture) side() int {
	return int(max(C.CGImageGetWidth(p.ref), C.CGImageGetHeight(p.ref)))
}

func (p *picture) encode(quality float64) ([]byte, error) {
	var n C.size_t
	out := C.heic_encode(p.ref, C.double(quality), &n)
	if out == nil {
		return nil, errWrite
	}
	defer C.free(out)
	return C.GoBytes(out, C.int(n)), nil
}

// release does nothing for a picture that failed to decode.
func (p *picture) release() { C.CGImageRelease(p.ref) }
