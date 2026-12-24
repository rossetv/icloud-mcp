package eventkit

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework EventKit -framework Foundation -framework CoreGraphics -framework CoreLocation
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import "unsafe"

func nativeInvoke(request string) string {
	creq := C.CString(request)
	defer C.free(unsafe.Pointer(creq))
	out := C.ek_invoke(creq)
	if out == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(out))
	return C.GoString(out)
}
