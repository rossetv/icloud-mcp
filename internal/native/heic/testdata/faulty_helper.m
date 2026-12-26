// Stands between the helper and the system in the tests: a longest side of 1
// crashes the helper, one of 2 holds it up, and it is slow to leave.
#include <stdlib.h>
#include <unistd.h>
#include "bridge.h"

int real_heic_decode(const void *data, size_t len, long max_side, long max_pixels, CGImageRef *out);

int heic_decode(const void *data, size_t len, long max_side, long max_pixels, CGImageRef *out) {
	if (max_side == 1) abort();
	if (max_side == 2) sleep(60);
	return real_heic_decode(data, len, max_side, max_pixels, out);
}

// What the helper's _exit is renamed to.
void slow_exit(int status) {
	usleep(300000);
	_exit(status);
}
