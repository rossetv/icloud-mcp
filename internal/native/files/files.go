// Package files moves files to the Trash and spots iCloud files not yet downloaded.
package files

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Foundation
#import <Foundation/Foundation.h>
#include <stdlib.h>
#include <string.h>

// plain is e in macOS's words without the file's name, which only its userInfo holds.
static char *plain(NSError *e) {
	NSError *bare = [NSError errorWithDomain:e.domain ?: @"none" code:e.code userInfo:nil];
	return strdup([NSString stringWithFormat:@"%@ %ld: %@", bare.domain, (long)bare.code, bare.localizedDescription].UTF8String);
}

// kind: 0 ok, 1 refused, 2 other.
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
			*msg = plain(e);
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
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const sfDataless = 0x40000000

// ErrRefused means macOS would not trash the file for this app, and left it where it was.
// iCloud's own service decides that, and refuses files the app can read and move, so it
// does not mean that a permission is missing.
var ErrRefused = errors.New("macOS refused to move it to the Trash")

// Error is any other failure, in the words of macOS.
type Error struct{ Msg string }

func (e *Error) Error() string { return e.Msg }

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
		return "", fmt.Errorf("%w: %s", ErrRefused, C.GoString(msg))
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
