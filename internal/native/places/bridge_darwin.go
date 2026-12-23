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

func nativeExample() string { return taken(C.places_example()) }

func taken(out *C.char) string {
	defer C.free(unsafe.Pointer(out))
	return C.GoString(out)
}
