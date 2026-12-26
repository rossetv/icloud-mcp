// What the app and the photo helper, an XPC service in its bundle, agree on.
#ifndef HEIC_HELPER_H
#define HEIC_HELPER_H

#include <stddef.h>
#include <stdint.h>

// The helper's bundle identifier is the app's with this added.
#define HEIC_HELPER_SUFFIX ".photo"

// The helper ends after this many requests, or this long without one: ImageIO
// keeps some memory for each photo.
#ifndef HEIC_HELPER_PHOTOS
#define HEIC_HELPER_PHOTOS 20
#endif
#ifndef HEIC_HELPER_IDLE
#define HEIC_HELPER_IDLE 60
#endif
// A conversion that takes longer ends the helper.
#ifndef HEIC_HELPER_SECONDS
#define HEIC_HELPER_SECONDS 20
#endif

// A request holds these: the photo, the longer side and the quality wanted.
#define HEIC_KEY_DATA "data"
#define HEIC_KEY_MAX_SIDE "max_side"
#define HEIC_KEY_QUALITY "quality"
// The reply holds the status (bridge.h), then the JPEG and its longer side,
// and HEIC_KEY_LAST when the helper ends after it.
#define HEIC_KEY_STATUS "status"
#define HEIC_KEY_JPEG "jpeg"
#define HEIC_KEY_SIDE "side"
#define HEIC_KEY_LAST "last"

// heic_ask has the helper convert the photo and waits at most wait_ns, also
// for a helper that is ending to be gone. On HEIC_OK the caller frees jpeg.
int heic_ask(const void *data, size_t len, long max_side, double quality, int64_t wait_ns,
             void **jpeg, size_t *jpeg_len, long *side);

#endif
