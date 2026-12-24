package files

/*
#include <sys/resource.h>
*/
import "C"

import "runtime"

// MayFetch lets the calling goroutine open files that are only in iCloud. macOS
// refuses them with EDEADLK to a job that launchd started.
func MayFetch() error {
	// Never unlocked: the thread ends with the goroutine, and the policy with it,
	// so listing and searching go on never downloading a folder.
	runtime.LockOSThread()
	if rc, err := C.setiopolicy_np(C.IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES, C.IOPOL_SCOPE_THREAD, //nolint:misspell // the system's own name
		C.IOPOL_MATERIALIZE_DATALESS_FILES_ON); rc != 0 { //nolint:misspell // the system's own name
		return err
	}
	return nil
}
