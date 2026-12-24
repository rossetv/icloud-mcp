#ifndef PLACES_BRIDGE_H
#define PLACES_BRIDGE_H

// places_find asks Apple Maps for a query and waits at most the given seconds. It returns
// a malloc'd JSON reply ({"places":[...]} or {"error":...}), which the caller frees.
char *places_find(const char *query, double seconds);

// places_example is for the tests: the reply for a place made here, without asking Apple Maps.
char *places_example(void);

#endif
