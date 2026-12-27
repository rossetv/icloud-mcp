// Attempts on a door. It talks to XPC itself, so it can send what door.Call never would.
#import <Foundation/Foundation.h>
#include <signal.h>
#include <spawn.h>
#include <xpc/xpc.h>

static dispatch_queue_t queue;

static xpc_connection_t reach(const char *name) {
	xpc_connection_t c = xpc_connection_create_mach_service(name, queue, 0);
	xpc_connection_set_event_handler(c, ^(xpc_object_t event) {});
	xpc_connection_resume(c);
	return c;
}

static xpc_object_t text(const char *s) {
	xpc_object_t m = xpc_dictionary_create(NULL, NULL, 0);
	xpc_dictionary_set_data(m, "request", s, strlen(s));
	return m;
}

static void report(const char *what, xpc_connection_t c, xpc_object_t message) {
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	__block const char *outcome = "nothing";
	xpc_connection_send_message_with_reply(c, message, queue, ^(xpc_object_t reply) {
		outcome = xpc_get_type(reply) == XPC_TYPE_DICTIONARY ? "answered" : "cut";
		dispatch_semaphore_signal(done);
	});
	dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 10 * NSEC_PER_SEC));
	printf("%s: %s\n", what, outcome);
}

static void malformed(const char *name) {
	report("right", reach(name), text("uid"));
	report("empty", reach(name), xpc_dictionary_create(NULL, NULL, 0));
	report("no bytes", reach(name), text(""));
	xpc_object_t m = xpc_dictionary_create(NULL, NULL, 0);
	xpc_dictionary_set_string(m, "request", "uid");
	report("a string", reach(name), m);
	m = xpc_dictionary_create(NULL, NULL, 0);
	xpc_dictionary_set_data(m, "other", "uid", 3);
	report("another key", reach(name), m);
	m = text("uid");
	xpc_dictionary_set_bool(m, "more", true);
	report("one key more", reach(name), m);
	m = xpc_dictionary_create(NULL, NULL, 0);
	xpc_object_t inner = xpc_array_create(NULL, 0);
	for (int i = 0; i < 200; i++) {
		xpc_object_t outer = xpc_array_create(NULL, 0);
		xpc_array_append_value(outer, inner);
		inner = outer;
	}
	xpc_dictionary_set_value(m, "request", inner);
	report("nested", reach(name), m);
	for (size_t len = (128 << 10) + 1; len <= 64 << 20; len = len * 511) {
		void *bytes = calloc(1, len);
		m = xpc_dictionary_create(NULL, NULL, 0);
		xpc_dictionary_set_data(m, "request", bytes, len);
		report(len < 1 << 20 ? "too long" : "huge", reach(name), m);
		free(bytes);
	}
	xpc_connection_t c = reach(name);
	xpc_connection_send_message(c, text("uid"));
	report("after one that awaits no reply", c, text("uid"));
	c = reach(name);
	report("first", c, text("uid"));
	report("second", c, text("uid"));
}

// become replaces this program by another, which keeps its process id.
static void become(char *path, char *role) {
	posix_spawnattr_t attr;
	posix_spawnattr_init(&attr);
	posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETEXEC);
	char *args[] = {path, NULL}, *env[] = {role, NULL};
	posix_spawn(NULL, path, NULL, &attr, args, env);
	_exit(1);
}

static void wake_later(pid_t pid) {
	char line[64];
	snprintf(line, sizeof line, "sleep 0.5; kill -CONT %d", pid);
	char *args[] = {"/bin/sh", "-c", line, NULL}, *env[] = {NULL};
	pid_t child;
	posix_spawn(&child, args[0], NULL, NULL, args, env);
}

int main(int argc, char **argv) {
	setvbuf(stdout, NULL, _IOLBF, 0);
	queue = dispatch_queue_create(NULL, DISPATCH_QUEUE_CONCURRENT);
	if (argc < 3) return 2;
	char *mode = argv[1], *name = argv[2];
	if (!strcmp(mode, "malformed")) {
		malformed(name);
	} else if (!strcmp(mode, "crowd")) {
		// crowd NAME REQUEST: a hundred callers that never hang up.
		static xpc_connection_t held[100];
		for (int i = 0; i < 100; i++) {
			held[i] = reach(name);
			xpc_connection_send_message_with_reply(held[i], text(argv[3]), queue, ^(xpc_object_t r) {});
		}
		sleep(1);
		printf("there\n");
		pause();
	} else if (!strcmp(mode, "swap")) {
		// swap NAME PID GENUINE: asks a stopped door and is the genuine program by the time it looks.
		pid_t door = atoi(argv[3]);
		kill(door, SIGSTOP);
		wake_later(door);
		xpc_connection_t c = reach(name);
		xpc_connection_send_message_with_reply(c, text("mark"), queue, ^(xpc_object_t r) {});
		dispatch_semaphore_t sent = dispatch_semaphore_create(0);
		xpc_connection_send_barrier(c, ^{ dispatch_semaphore_signal(sent); });
		dispatch_semaphore_wait(sent, dispatch_time(DISPATCH_TIME_NOW, 200 * NSEC_PER_MSEC));
		become(argv[4], "DOOR_TEST=linger");
	} else if (!strcmp(mode, "impostor")) {
		// impostor NAME GENUINE: holds the name, answers a stopped caller and is the genuine program by the time it looks.
		char *genuine = argv[3];
		xpc_connection_t l = xpc_connection_create_mach_service(name, queue, XPC_CONNECTION_MACH_SERVICE_LISTENER);
		xpc_connection_set_event_handler(l, ^(xpc_object_t c) {
			if (xpc_get_type(c) != XPC_TYPE_CONNECTION) return;
			xpc_connection_set_event_handler(c, ^(xpc_object_t message) {
				if (xpc_get_type(message) != XPC_TYPE_DICTIONARY) return;
				size_t n = 0;
				const char *asked = xpc_dictionary_get_data(message, "request", &n);
				bool swap = asked && n == 4 && !memcmp(asked, "swap", 4);
				pid_t caller = xpc_connection_get_pid(c);
				if (swap) {
					kill(caller, SIGSTOP);
					wake_later(caller);
				}
				xpc_object_t reply = xpc_dictionary_create_reply(message);
				xpc_dictionary_set_data(reply, "answer", "forged", 6);
				xpc_connection_send_message(c, reply);
				if (swap) xpc_connection_send_barrier(c, ^{ become(genuine, "DOOR_TEST=linger"); });
			});
			xpc_connection_resume(c);
		});
		xpc_connection_resume(l);
		dispatch_main();
	}
	return 0;
}
