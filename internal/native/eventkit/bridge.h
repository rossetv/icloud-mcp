#ifndef EVENTKIT_BRIDGE_H
#define EVENTKIT_BRIDGE_H

// ek_invoke runs one JSON request ({"op":..., "args":{...}}) and returns a
// malloc'd JSON reply ({"result":...} or {"error":...}); the caller frees it.
char *ek_invoke(const char *request);

#endif
