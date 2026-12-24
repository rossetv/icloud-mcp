#import <Foundation/Foundation.h>
#import <ImageIO/ImageIO.h>
#include <stdlib.h>
#include "bridge.h"

// redraw converts to sRGB, putting anything see-through on white.
static CGImageRef redraw(CGImageRef image) {
	size_t w = CGImageGetWidth(image), h = CGImageGetHeight(image);
	CGColorSpaceRef srgb = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
	CGContextRef ctx = CGBitmapContextCreate(NULL, w, h, 8, 0, srgb, (CGBitmapInfo)kCGImageAlphaNoneSkipLast);
	CGColorSpaceRelease(srgb);
	if (!ctx) return NULL;
	CGRect all = CGRectMake(0, 0, w, h);
	CGContextSetRGBFillColor(ctx, 1, 1, 1, 1);
	CGContextFillRect(ctx, all);
	CGContextDrawImage(ctx, all, image);
	CGImageRef out = CGBitmapContextCreateImage(ctx);
	CGContextRelease(ctx);
	return out;
}

int heic_decode(const void *data, size_t len, long max_side, long max_pixels, CGImageRef *out) {
	@autoreleasepool {
		*out = NULL;
		NSDictionary *noCache = @{(id)kCGImageSourceShouldCache : @NO};
		CGImageSourceRef src = CGImageSourceCreateWithData((__bridge CFDataRef)[NSData dataWithBytes:data length:len],
		                                                   (__bridge CFDictionaryRef)noCache);
		if (!src) return HEIC_UNREADABLE;
		size_t index = CGImageSourceGetPrimaryImageIndex(src);
		NSDictionary *props = CFBridgingRelease(CGImageSourceCopyPropertiesAtIndex(src, index, (__bridge CFDictionaryRef)noCache));
		long w = [props[(id)kCGImagePropertyPixelWidth] longValue];
		long h = [props[(id)kCGImagePropertyPixelHeight] longValue];
		int status = HEIC_UNREADABLE;
		if (w > 0 && h > 0 && w > max_pixels / h) {
			status = HEIC_TOO_LARGE;
		} else if (w > 0 && h > 0) {
			NSMutableDictionary *options = [noCache mutableCopy];
			options[(id)kCGImageSourceCreateThumbnailFromImageAlways] = @YES;
			options[(id)kCGImageSourceCreateThumbnailWithTransform] = @YES; // turns it the right way up
			if (max_side > 0) options[(id)kCGImageSourceThumbnailMaxPixelSize] = @(max_side);
			CGImageRef image = CGImageSourceCreateThumbnailAtIndex(src, index, (__bridge CFDictionaryRef)options);
			if (image) {
				*out = redraw(image);
				CGImageRelease(image);
				if (*out) status = HEIC_OK;
			}
		}
		CFRelease(src);
		return status;
	}
}

void *heic_encode(CGImageRef image, double quality, size_t *len) {
	@autoreleasepool {
		NSMutableData *data = [NSMutableData data];
		CGImageDestinationRef dst = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)data, CFSTR("public.jpeg"), 1, NULL);
		if (!dst) return NULL;
		// Only the quality: none of the photo's properties go along.
		CGImageDestinationAddImage(dst, image, (__bridge CFDictionaryRef)@{(id)kCGImageDestinationLossyCompressionQuality : @(quality)});
		bool done = CGImageDestinationFinalize(dst);
		CFRelease(dst);
		if (!done || data.length == 0) return NULL;
		void *out = malloc(data.length);
		if (!out) return NULL;
		memcpy(out, data.bytes, data.length);
		*len = data.length;
		return out;
	}
}
