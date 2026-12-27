// A library to force into another program with DYLD_INSERT_LIBRARIES. If it is
// loaded, its constructor runs and leaves a mark at the path in FIND_MY_ATTACK_MARKER.
// The app is built with the hardened runtime and library validation, which should
// refuse to load a library signed by anyone else, so the mark should never appear.
#include <stdio.h>
#include <stdlib.h>

__attribute__((constructor)) static void loaded(void) {
	const char *marker = getenv("FIND_MY_ATTACK_MARKER");
	if (!marker) {
		return;
	}
	FILE *f = fopen(marker, "w");
	if (f) {
		fputs("injected\n", f);
		fclose(f);
	}
}
