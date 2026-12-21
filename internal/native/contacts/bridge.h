#ifndef CONTACTS_BRIDGE_H
#define CONTACTS_BRIDGE_H

// cn_status returns CNAuthorizationStatus for contacts.
int cn_status(void);

// cn_request asks for access and blocks until the person answers; returns 1 if granted.
int cn_request(void);

// cn_call runs one operation with a JSON request and returns a JSON reply, which the caller frees.
char *cn_call(const char *op, const char *req);

#endif
