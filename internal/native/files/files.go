// Package files moves files to the Trash and spots iCloud files not yet downloaded.
package files

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>
#include <stdlib.h>
#include <string.h>

// kind: 0 ok, 1 no permission, 2 other.
static int trashPath(const char *p, char **out, char **msg) {
	@autoreleasepool {
		@try {
			NSError *e = nil;
			NSURL *res = nil;
			NSURL *u = [NSURL fileURLWithPath:[NSString stringWithUTF8String:p]];
			if ([[NSFileManager defaultManager] trashItemAtURL:u resultingItemURL:&res error:&e]) {
				*out = strdup(res.path.UTF8String ?: "");
				return 0;
			}
			*msg = strdup(e.localizedDescription.UTF8String ?: "trash failed");
			return e.code == NSFileWriteNoPermissionError && [e.domain isEqualToString:NSCocoaErrorDomain] ? 1 : 2;
		} @catch (NSException *ex) {
			*msg = strdup("trash failed");
			return 2;
		}
	}
}
*/
import "C"

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

const sfDataless = 0x40000000

// Error is a failure that may be a missing macOS permission.
type Error struct {
	Msg        string
	Permission bool
}

func (e *Error) Error() string {
	if e.Permission {
		return "missing permission: Full Disk Access"
	}
	return e.Msg
}

// MissingPermission names the permission to grant, or "" when the failure is not about one.
func (e *Error) MissingPermission() string {
	if e.Permission {
		return "Full Disk Access"
	}
	return ""
}

// Trash moves path to the user's Trash and returns where it went.
func Trash(path string) (string, error) {
	if _, err := os.Lstat(path); err != nil {
		return "", err
	}
	cp := C.CString(path)
	defer C.free(unsafe.Pointer(cp))
	var out, msg *C.char
	rc := C.trashPath(cp, &out, &msg)
	if out != nil {
		defer C.free(unsafe.Pointer(out))
	}
	if msg != nil {
		defer C.free(unsafe.Pointer(msg))
	}
	switch rc {
	case 0:
		return C.GoString(out), nil
	case 1:
		return "", &Error{Msg: C.GoString(msg), Permission: true}
	}
	return "", &Error{Msg: C.GoString(msg)}
}

// IsDataless reports whether path is an iCloud placeholder whose content is not on this Mac.
func IsDataless(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false, errors.New("no file status")
	}
	return st.Flags&sfDataless != 0, nil
}
