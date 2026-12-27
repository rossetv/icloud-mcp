package places

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework MapKit -framework Contacts -framework CoreLocation -framework Foundation
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"time"
	"unsafe"
)

func nativeFind(query string, limit time.Duration) string {
	q := C.CString(query)
	defer C.free(unsafe.Pointer(q))
	return taken(C.places_find(q, C.double(limit.Seconds())))
}

func nativeReverse(latitude, longitude float64, limit time.Duration) string {
	return taken(C.places_reverse(C.double(latitude), C.double(longitude), C.double(limit.Seconds())))
}

func nativeReverseExample(code int) string { return taken(C.places_reverse_example(C.int(code))) }

func nativeExample() string { return taken(C.places_example()) }

func taken(out *C.char) string {
	defer C.free(unsafe.Pointer(out))
	return C.GoString(out)
}
