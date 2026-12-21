#ifndef OSA_H
#define OSA_H

void osaRunLoop(void);
void osaStopLoop(void);
void *osaCompile(const char *source, char **errMsg);
// Returns 0 on success (*out is JSON) or 1 on failure (*errNum, *errMsg set).
int osaCall(void *script, const char *handler, const char *argsJSON, char **out, int *errNum, char **errMsg);

#endif
