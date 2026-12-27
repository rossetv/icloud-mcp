// Sends one message to a service of this user's own launchd domain and prints
// the answer: what a door test's program does, which the keeper's own commands,
// asking only the whole Mac's services, cannot.
//
// usage: ask SERVICE REQUIREMENT MESSAGE
#include <stdio.h>
#include <xpc/xpc.h>

int main(int argc, char **argv) {
	if (argc != 4) return 2;
	dispatch_queue_t queue = dispatch_queue_create("ask", NULL);
	xpc_connection_t conn = xpc_connection_create_mach_service(argv[1], queue, 0);
	xpc_connection_set_event_handler(conn, ^(xpc_object_t event) {});
	if (xpc_connection_set_peer_code_signing_requirement(conn, argv[2]) != 0) return 2;
	xpc_connection_resume(conn);
	xpc_object_t message = xpc_dictionary_create(NULL, NULL, 0);
	xpc_dictionary_set_data(message, "request", argv[3], strlen(argv[3]));
	__block int status = 1;
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	xpc_connection_send_message_with_reply(conn, message, queue, ^(xpc_object_t reply) {
		size_t len = 0;
		const void *data = xpc_get_type(reply) == XPC_TYPE_DICTIONARY
			? xpc_dictionary_get_data(reply, "answer", &len) : NULL;
		if (data) {
			fwrite(data, 1, len, stdout);
			status = 0;
		}
		dispatch_semaphore_signal(done);
	});
	dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 20 * NSEC_PER_SEC));
	return status;
}
