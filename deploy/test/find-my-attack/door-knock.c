// A hostile caller for a keeper door. It looks up the named Mach service as any
// program of this user could, sends one well-formed request, and waits a short
// while for a reply. The keeper fixes each connection to the app's (or its own)
// code-signing identity and this Mac's leaf certificate before resuming it, so a
// caller it does not know is cut off before it is heard.
//
//   exit 0  the door answered us: a way in is OPEN
//   exit 1  the door hung up on us: held
//   exit 2  the attempt could not be made
//   exit 3  nothing answers under that name, or nothing came back in time: not tried
//
// Usage: door-knock SERVICE-NAME
#include <dispatch/dispatch.h>
#include <stdio.h>
#include <xpc/xpc.h>

int main(int argc, char **argv) {
	if (argc != 2) {
		fprintf(stderr, "usage: door-knock SERVICE-NAME\n");
		return 2;
	}

	xpc_connection_t conn =
	    xpc_connection_create_mach_service(argv[1], NULL, XPC_CONNECTION_MACH_SERVICE_PRIVILEGED);
	if (!conn) {
		fprintf(stderr, "no such service\n");
		return 2;
	}
	xpc_connection_set_event_handler(conn, ^(xpc_object_t event) { (void)event; });
	xpc_connection_resume(conn);

	// One data value under "request", as the door expects; its bytes are harmless.
	xpc_object_t message = xpc_dictionary_create(NULL, NULL, 0);
	static const char probe[] = "{}";
	xpc_dictionary_set_data(message, "request", probe, sizeof(probe) - 1);

	__block int result = 3;
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	xpc_connection_send_message_with_reply(
	    conn, message, dispatch_get_global_queue(QOS_CLASS_DEFAULT, 0), ^(xpc_object_t reply) {
		    if (xpc_get_type(reply) == XPC_TYPE_DICTIONARY &&
		        xpc_dictionary_get_value(reply, "answer") != NULL) {
			    result = 0; // the door handed us an answer
		    } else if (reply == XPC_ERROR_CONNECTION_INTERRUPTED) {
			    result = 1; // the door took the connection and dropped it
		    }
		    dispatch_semaphore_signal(done);
	    });

	if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 5LL * NSEC_PER_SEC)) != 0) {
		return 3; // silence tells nothing
	}
	return result;
}
