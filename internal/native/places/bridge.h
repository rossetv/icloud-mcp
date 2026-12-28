#ifndef PLACES_BRIDGE_H
#define PLACES_BRIDGE_H

// places_find asks Apple Maps for a query and waits at most the given seconds. It returns
// a malloc'd JSON reply ({"places":[...]} or {"error":...}), which the caller frees.
char *places_find(const char *query, double seconds);

// places_reverse asks Apple Maps what is at a location, in the same way. It returns
// {"spot":{...}}, empty when there is nothing to say, or {"error":...}.
char *places_reverse(double latitude, double longitude, double seconds);

// places_reverse_example is for the tests: the reply for a placemark made here when code
// is negative, else for the CoreLocation error of that code.
char *places_reverse_example(int code);

// places_example is for the tests: the reply for a place made here, without asking Apple Maps.
char *places_example(void);

#endif
