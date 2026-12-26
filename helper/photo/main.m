// The photo helper: an XPC service in the app bundle, sandboxed with no other
// right, that turns the bytes of a HEIC or JPEG photo into a JPEG.
#import <Foundation/Foundation.h>
#include <unistd.h>
#include <xpc/xpc.h>
#include "bridge.h"
#include "helper.h"

static dispatch_queue_t work; // serial: one photo at a time
static dispatch_source_t timer;
static int served;

// endAfter ends the process in that many seconds, unless it is set anew.
static void endAfter(int seconds) {
	dispatch_source_set_timer(timer, dispatch_time(DISPATCH_TIME_NOW, seconds * (int64_t)NSEC_PER_SEC), DISPATCH_TIME_FOREVER, 0);
}

static void answer(xpc_connection_t peer, xpc_object_t request) {
	xpc_object_t reply = xpc_dictionary_create_reply(request);
	if (!reply) return;
	endAfter(HEIC_HELPER_SECONDS);
	size_t len = 0;
	const void *data = xpc_dictionary_get_data(request, HEIC_KEY_DATA, &len);
	CGImageRef image = NULL;
	int status = HEIC_UNREADABLE;
	if (data && len) {
		status = heic_decode(data, len, (long)xpc_dictionary_get_int64(request, HEIC_KEY_MAX_SIDE), HEIC_MAX_PIXELS, &image);
	}
	if (status == HEIC_OK) {
		size_t n = 0;
		void *jpeg = heic_encode(image, xpc_dictionary_get_double(request, HEIC_KEY_QUALITY), &n);
		if (jpeg) {
			xpc_dictionary_set_data(reply, HEIC_KEY_JPEG, jpeg, n);
			size_t w = CGImageGetWidth(image), h = CGImageGetHeight(image);
			xpc_dictionary_set_int64(reply, HEIC_KEY_SIDE, (int64_t)(w > h ? w : h));
			free(jpeg);
		} else {
			status = HEIC_UNWRITABLE;
		}
		CGImageRelease(image);
	}
	xpc_dictionary_set_int64(reply, HEIC_KEY_STATUS, status);
	BOOL last = ++served >= HEIC_HELPER_PHOTOS;
	if (last) xpc_dictionary_set_bool(reply, HEIC_KEY_LAST, true);
	endAfter(HEIC_HELPER_IDLE);
	xpc_connection_send_message(peer, reply);
	if (last) {
		xpc_connection_send_barrier(peer, ^{
			_exit(0);
		});
	}
}

static void accept_peer(xpc_connection_t peer) {
	xpc_connection_set_target_queue(peer, work);
	xpc_connection_set_event_handler(peer, ^(xpc_object_t event) {
		if (xpc_get_type(event) == XPC_TYPE_DICTIONARY) {
			@autoreleasepool {
				answer(peer, event);
			}
		}
	});
	xpc_connection_resume(peer);
}

int main(void) {
	work = dispatch_queue_create("photo", DISPATCH_QUEUE_SERIAL);
	// Not on the work queue: it has to fire while a photo holds that one.
	timer = dispatch_source_create(DISPATCH_SOURCE_TYPE_TIMER, 0, 0, dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0));
	dispatch_source_set_event_handler(timer, ^{
		_exit(0);
	});
	endAfter(HEIC_HELPER_IDLE);
	dispatch_resume(timer);
	xpc_main(accept_peer);
}
