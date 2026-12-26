#import <Foundation/Foundation.h>
#include <stdlib.h>
#include <string.h>
#include <xpc/xpc.h>
#include "bridge.h"
#include "helper.h"

int heic_ask(const void *data, size_t len, long max_side, double quality, int64_t wait_ns,
             void **jpeg, size_t *jpeg_len, long *side) {
	@autoreleasepool {
		NSString *app = NSBundle.mainBundle.bundleIdentifier;
		if (!app) return HEIC_NO_HELPER;
		// A connection for each photo: none is left holding on to a helper that ended.
		xpc_connection_t conn = xpc_connection_create([app stringByAppendingString:@HEIC_HELPER_SUFFIX].UTF8String, NULL);
		dispatch_semaphore_t answered = dispatch_semaphore_create(0), gone = dispatch_semaphore_create(0);
		xpc_connection_set_event_handler(conn, ^(xpc_object_t event) {
			if (event == XPC_ERROR_CONNECTION_INTERRUPTED) dispatch_semaphore_signal(gone);
		});
		xpc_connection_resume(conn);

		xpc_object_t request = xpc_dictionary_create(NULL, NULL, 0);
		xpc_dictionary_set_data(request, HEIC_KEY_DATA, data, len);
		xpc_dictionary_set_int64(request, HEIC_KEY_MAX_SIDE, max_side);
		xpc_dictionary_set_double(request, HEIC_KEY_QUALITY, quality);
		dispatch_time_t deadline = dispatch_time(DISPATCH_TIME_NOW, wait_ns);
		__block xpc_object_t reply = nil;
		xpc_connection_send_message_with_reply(conn, request, dispatch_get_global_queue(QOS_CLASS_USER_INITIATED, 0), ^(xpc_object_t r) {
			reply = r;
			dispatch_semaphore_signal(answered);
		});

		int status = HEIC_SLOW;
		if (dispatch_semaphore_wait(answered, deadline) == 0) {
			status = reply == XPC_ERROR_CONNECTION_INVALID ? HEIC_NO_HELPER : HEIC_STOPPED;
			if (xpc_get_type(reply) == XPC_TYPE_DICTIONARY) {
				status = (int)xpc_dictionary_get_int64(reply, HEIC_KEY_STATUS);
				if (status == HEIC_OK) {
					size_t n = 0;
					const void *out = xpc_dictionary_get_data(reply, HEIC_KEY_JPEG, &n);
					*jpeg = out && n ? malloc(n) : NULL;
					if (*jpeg) {
						memcpy(*jpeg, out, n);
						*jpeg_len = n;
						*side = (long)xpc_dictionary_get_int64(reply, HEIC_KEY_SIDE);
					} else {
						status = HEIC_UNWRITABLE;
					}
				}
				// The next photo must not reach a helper on its way out.
				if (xpc_dictionary_get_bool(reply, HEIC_KEY_LAST)) dispatch_semaphore_wait(gone, deadline);
			}
		}
		xpc_connection_cancel(conn);
		return status;
	}
}
