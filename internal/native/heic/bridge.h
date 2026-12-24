#ifndef HEIC_BRIDGE_H
#define HEIC_BRIDGE_H

#include <CoreGraphics/CoreGraphics.h>

enum { HEIC_OK, HEIC_UNREADABLE, HEIC_TOO_LARGE };

// heic_decode gives the picture upright, in sRGB, its longer side at most
// max_side (0 keeps its size). The caller releases it with CGImageRelease.
int heic_decode(const void *data, size_t len, long max_side, long max_pixels, CGImageRef *out);

// heic_encode returns a malloc'd JPEG of the picture, or NULL; the caller frees it.
void *heic_encode(CGImageRef image, double quality, size_t *len);

#endif
