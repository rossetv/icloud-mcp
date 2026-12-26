#ifndef HEIC_BRIDGE_H
#define HEIC_BRIDGE_H

#include <CoreGraphics/CoreGraphics.h>

// A header that asks for more pixels than this is refused: more memory than
// any phone's camera needs; 48 megapixel photos are well inside it.
#define HEIC_MAX_PIXELS 100000000

// The last three come from asking the helper alone.
enum { HEIC_OK, HEIC_UNREADABLE, HEIC_TOO_LARGE, HEIC_UNWRITABLE, HEIC_NO_HELPER, HEIC_STOPPED, HEIC_SLOW };

// heic_decode gives the picture upright, in sRGB, its longer side at most
// max_side (0 keeps its size). The caller releases it with CGImageRelease.
int heic_decode(const void *data, size_t len, long max_side, long max_pixels, CGImageRef *out);

// heic_encode returns a malloc'd JPEG of the picture, or NULL; the caller frees it.
void *heic_encode(CGImageRef image, double quality, size_t *len);

#endif
