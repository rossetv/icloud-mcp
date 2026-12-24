package heic

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Foundation -framework CoreGraphics -framework ImageIO
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import "unsafe"

// picture is a decoded photo, held outside Go's memory until released.
type picture struct{ ref C.CGImageRef }

// decode takes data that is not empty.
func decode(data []byte, maxSide int) (picture, error) {
	var p picture
	switch C.heic_decode(unsafe.Pointer(&data[0]), C.size_t(len(data)), C.long(maxSide), maxPixels, &p.ref) {
	case C.HEIC_OK:
		return p, nil
	case C.HEIC_TOO_LARGE:
		return p, errPixels
	}
	return p, errRead
}

func (p picture) side() int {
	return int(max(C.CGImageGetWidth(p.ref), C.CGImageGetHeight(p.ref)))
}

func (p picture) encode(quality float64) ([]byte, error) {
	var n C.size_t
	out := C.heic_encode(p.ref, C.double(quality), &n)
	if out == nil {
		return nil, errWrite
	}
	defer C.free(out)
	return C.GoBytes(out, C.int(n)), nil
}

// release does nothing for a picture that failed to decode.
func (p picture) release() { C.CGImageRelease(p.ref) }
