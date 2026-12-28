#import <Foundation/Foundation.h>
#include <xpc/xpc.h>
#include "door.h"
#include "_cgo_export.h"

@interface Door : NSObject {
@public
	dispatch_queue_t queue; // everything about the door and its callers happens on it, one at a time
	xpc_connection_t conn; // nil once it is gone
	NSString *requirement;
	uintptr_t listener;
	NSMutableArray *callers; // the oldest first
	size_t open;             // callers whose last event is still to come
	bool closing, cancelled;
}
@end
@implementation Door
@end

@interface Caller : NSObject {
@public
	Door *door;
	xpc_connection_t conn; // nil once it is gone
	xpc_object_t reply;    // while its request is served
	uintptr_t request;
	bool asked;
}
@end
@implementation Caller
@end

// finish ends a closing door once its callers are gone.
static void finish(Door *d) {
	if (!d->closing || d->open > 0) return;
	if (!d->conn) {
		doorClosed(d->listener);
	} else if (!d->cancelled) {
		d->cancelled = true;
		xpc_connection_cancel(d->conn);
		xpc_connection_resume(d->conn); // suspended, it would not get its last event
	}
}

static void dismiss(Caller *c) {
	[c->door->callers removeObjectIdenticalTo:c];
	if (c->conn) xpc_connection_cancel(c->conn);
}

static void dismiss_soon(Caller *c) {
	dispatch_after(dispatch_time(DISPATCH_TIME_NOW, DOOR_LAST_WAIT_MS * NSEC_PER_MSEC), c->door->queue, ^{
		if (!c->reply) dismiss(c);
	});
}

// one_value returns the message's data when that is all it holds and its length is right.
static xpc_object_t one_value(xpc_object_t message, const char *key, size_t max) {
	if (xpc_get_type(message) != XPC_TYPE_DICTIONARY || xpc_dictionary_get_count(message) != 1) return nil;
	xpc_object_t value = xpc_dictionary_get_value(message, key);
	if (!value || xpc_get_type(value) != XPC_TYPE_DATA) return nil;
	size_t len = xpc_data_get_length(value);
	return len > 0 && len <= max ? value : nil;
}

static void ask(Caller *c, xpc_object_t message) {
	xpc_object_t data = c->asked ? nil : one_value(message, DOOR_KEY_REQUEST, DOOR_MAX_REQUEST);
	// There is no reply for a message that awaits none.
	xpc_object_t reply = data ? xpc_dictionary_create_reply(message) : nil;
	c->asked = true;
	if (!reply) {
		dismiss(c);
		return;
	}
	void *held = (void *)CFBridgingRetain(c);
	c->reply = reply;
	c->request = doorAsked(c->door->listener, held, xpc_connection_get_euid(c->conn),
	                       (void *)xpc_data_get_bytes_ptr(data), xpc_data_get_length(data));
	if (!c->request) {
		CFRelease(held);
		c->reply = nil;
		dismiss(c);
	}
}

static void arrive(Door *d, xpc_connection_t conn) {
	if (d->callers.count >= DOOR_CALLERS) {
		for (Caller *c in d->callers) {
			if (!c->reply) {
				dismiss(c);
				break;
			}
		}
	}
	// Set before the connection is resumed, so that XPC checks each message before it is seen here.
	if (d->cancelled || d->callers.count >= DOOR_CALLERS ||
	    xpc_connection_set_peer_code_signing_requirement(conn, d->requirement.UTF8String) != 0) {
		xpc_connection_cancel(conn);
		return;
	}
	Caller *c = [Caller new];
	c->door = d;
	c->conn = conn;
	[d->callers addObject:c];
	d->open++;
	xpc_connection_set_target_queue(conn, d->queue);
	xpc_connection_set_event_handler(conn, ^(xpc_object_t event) {
		if (event == XPC_ERROR_CONNECTION_INVALID) { // the last event, also after a cancel
			if (!c->conn) return;
			if (c->reply) doorLeft(c->request);
			dismiss(c);
			c->conn = nil;
			d->open--;
			finish(d);
		} else if (event != XPC_ERROR_TERMINATION_IMMINENT && [d->callers containsObject:c]) {
			ask(c, event);
		}
	});
	xpc_connection_resume(conn);
	if (d->closing) dismiss_soon(c);
}

void *door_listen(const char *name, const char *requirement, uintptr_t listener) {
	@autoreleasepool {
		Door *d = [Door new];
		d->queue = dispatch_queue_create(name, DISPATCH_QUEUE_SERIAL_WITH_AUTORELEASE_POOL);
		d->requirement = @(requirement);
		d->listener = listener;
		d->callers = [NSMutableArray new];
		xpc_connection_t conn = xpc_connection_create_mach_service(name, d->queue, XPC_CONNECTION_MACH_SERVICE_LISTENER);
		// On the listener too, so that another program does not even take a place among the callers.
		int bad = !d->requirement || xpc_connection_set_peer_code_signing_requirement(conn, requirement);
		if (bad) {
			xpc_connection_set_event_handler(conn, ^(xpc_object_t event) {});
			xpc_connection_cancel(conn);
			xpc_connection_resume(conn); // one never resumed may not be released
			return NULL;
		}
		d->conn = conn;
		xpc_connection_set_event_handler(conn, ^(xpc_object_t event) {
			if (xpc_get_type(event) == XPC_TYPE_CONNECTION) {
				arrive(d, event);
			} else if (event == XPC_ERROR_CONNECTION_INVALID && d->conn) {
				d->conn = nil;
				finish(d);
			}
		});
		xpc_connection_resume(conn);
		return (void *)CFBridgingRetain(d);
	}
}

void door_close(void *door) {
	Door *d = CFBridgingRelease(door);
	dispatch_async(d->queue, ^{
		d->closing = true;
		// Cancelling the listener cuts off its callers too, so that waits until they are gone.
		if (d->conn) xpc_connection_suspend(d->conn);
		for (Caller *c in d->callers) dismiss_soon(c);
		finish(d);
	});
}

void door_answer(void *caller, const void *answer, size_t len) {
	@autoreleasepool {
		Caller *c = CFBridgingRelease(caller);
		dispatch_sync(c->door->queue, ^{
			xpc_object_t reply = c->reply;
			c->reply = nil;
			if (!c->conn) return;
			if (!len) {
				dismiss(c);
				return;
			}
			xpc_dictionary_set_data(reply, DOOR_KEY_ANSWER, answer, len);
			xpc_connection_send_message(c->conn, reply);
			if (c->door->closing) dismiss_soon(c);
		});
	}
}

void *door_call(const char *name, const char *requirement, bool privileged, const void *request,
                size_t len, uintptr_t call) {
	@autoreleasepool {
		xpc_connection_t conn = xpc_connection_create_mach_service(name, NULL,
			privileged ? XPC_CONNECTION_MACH_SERVICE_PRIVILEGED : 0);
		xpc_connection_set_event_handler(conn, ^(xpc_object_t event) {}); // the reply says it all
		if (xpc_connection_set_peer_code_signing_requirement(conn, requirement) != 0) {
			xpc_connection_cancel(conn);
			xpc_connection_resume(conn); // one never resumed may not be released
			return NULL;
		}
		xpc_connection_resume(conn);
		xpc_object_t message = xpc_dictionary_create(NULL, NULL, 0);
		xpc_dictionary_set_data(message, DOOR_KEY_REQUEST, request, len);
		xpc_connection_send_message_with_reply(conn, message, NULL, ^(xpc_object_t reply) {
			xpc_object_t data = one_value(reply, DOOR_KEY_ANSWER, DOOR_MAX_ANSWER);
			if (data) {
				doorAnswered(call, DOOR_ANSWERED, (void *)xpc_data_get_bytes_ptr(data), xpc_data_get_length(data));
			} else {
				int status = DOOR_CUT;
				if (reply == XPC_ERROR_CONNECTION_INVALID) status = DOOR_NOT_THERE;
				if (reply == XPC_ERROR_PEER_CODE_SIGNING_REQUIREMENT) status = DOOR_REFUSED;
				doorAnswered(call, status, NULL, 0);
			}
		});
		return (void *)CFBridgingRetain(conn);
	}
}

void door_hang_up(void *call) {
	xpc_connection_t conn = CFBridgingRelease(call);
	xpc_connection_cancel(conn);
}
