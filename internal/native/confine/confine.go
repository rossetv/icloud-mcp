// Package confine has a program give up, for good, what it does not need.
package confine

/*
#include <dlfcn.h>
#include <stdint.h>
#include <stdlib.h>

typedef int (*sandbox_init_fn)(const char *profile, uint64_t flags, const char *const parameters[], char **error);

// confine_self returns 0, 1 when macOS has no such call, or 2 with a text to free.
static int confine_self(const char *call, const char *profile, char **parameters, char **error) {
	sandbox_init_fn init = (sandbox_init_fn)dlsym(RTLD_DEFAULT, call);
	if (!init) return 1;
	return init(profile, 0, (const char *const *)parameters, error) == 0 ? 0 : 2;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"strings"
	"unsafe"
)

// ErrMissing means this macOS has no way to do it, and nothing was given up.
var ErrMissing = errors.New("this macOS cannot confine a program to a profile")

var errZero = errors.New("the profile or a parameter holds a zero byte")

// Apple does not document the call, so it is looked up when it is needed.
var call = "sandbox_init_with_parameters"

// Self confines this process, and all it starts, to a sandbox profile, whose
// (param "NAME") are the parameters. It cannot be undone or done twice.
func Self(profile string, parameters map[string]string) error {
	texts := []string{call, profile}
	for name, value := range parameters {
		texts = append(texts, name, value)
	}
	list := make([]*C.char, 0, len(texts)+1)
	defer func() {
		for _, p := range list {
			C.free(unsafe.Pointer(p))
		}
	}()
	for _, text := range texts {
		if strings.ContainsRune(text, 0) {
			return errZero
		}
		list = append(list, C.CString(text))
	}
	list = append(list, nil)
	var text *C.char
	switch C.confine_self(list[0], list[1], &list[2], &text) {
	case 0:
		return nil
	case 1:
		return ErrMissing
	}
	defer C.free(unsafe.Pointer(text))
	return fmt.Errorf("confining the program: %s", strings.TrimSpace(C.GoString(text)))
}
