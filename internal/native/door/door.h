// What door.go and door.m agree on.
#ifndef DOOR_H
#define DOOR_H

#include <stddef.h>
#include <stdbool.h>
#include <stdint.h>

// A message holds one data value under one of these, and nothing else.
#define DOOR_KEY_REQUEST "request"
#define DOOR_KEY_ANSWER "answer"

// A sealed login is the longest request, a week of locations the longest answer.
#define DOOR_MAX_REQUEST (128 << 10)
#define DOOR_MAX_ANSWER (1 << 20)

// How many callers a door holds. When it is full, one that asks nothing makes room.
#define DOOR_CALLERS 32

// How long a closing door waits for a caller to send its request, or to hang up
// once it has its answer.
#define DOOR_LAST_WAIT_MS 1000

enum { DOOR_ANSWERED, DOOR_NOT_THERE, DOOR_REFUSED, DOOR_CUT };

// door_listen opens a door, or returns NULL when the requirement does not parse.
void *door_listen(const char *name, const char *requirement, uintptr_t listener);
// door_close shuts it and lets go of it. doorClosed is called when no caller is left.
void door_close(void *door);
// door_answer answers a request, or hangs up when there is no answer, and lets
// go of the caller. doorLeft is not called for the request after it returns.
void door_answer(void *caller, const void *answer, size_t len);

// door_call sends a request, or returns NULL when the requirement does not
// parse. doorAnswered is called once for each request sent.
void *door_call(const char *name, const char *requirement, bool privileged, const void *request,
                size_t len, uintptr_t call);
// door_hang_up ends a call, answered or not, and lets go of it.
void door_hang_up(void *call);

#endif
