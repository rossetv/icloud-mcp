package contacts

/*
#cgo CFLAGS: -fobjc-arc -fobjc-arc-exceptions
#cgo LDFLAGS: -framework Contacts -framework Foundation
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"context"
	"errors"
	"unsafe"
)

func nativeStatus() AuthStatus { return AuthStatus(C.cn_status()) }

func nativeRequest(ctx context.Context) error {
	done := make(chan bool, 1)
	go func() { done <- C.cn_request() == 1 }()
	select {
	case granted := <-done:
		if !granted {
			return &PermissionError{}
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func nativeCall(op string, req []byte) ([]byte, error) {
	cop, creq := C.CString(op), C.CString(string(req))
	defer C.free(unsafe.Pointer(cop))
	defer C.free(unsafe.Pointer(creq))
	out := C.cn_call(cop, creq)
	if out == nil {
		return nil, errors.New("contacts request failed")
	}
	defer C.free(unsafe.Pointer(out))
	return []byte(C.GoString(out)), nil
}
