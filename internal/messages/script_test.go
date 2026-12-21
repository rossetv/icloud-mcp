package messages

import (
	"regexp"
	"strings"
	"testing"
)

// A handler argument named like a Messages scripting term is read as the app's
// property inside a tell block, not as the argument.
func TestHandlerParametersAvoidMessagesTerms(t *testing.T) {
	terms := map[string]bool{}
	for _, w := range strings.Fields("handle name id service account participant chat file text") {
		terms[w] = true
	}
	handlers := regexp.MustCompile(`(?m)^on \w+\(([^)]*)\)`).FindAllStringSubmatch(sendScript, -1)
	if len(handlers) == 0 {
		t.Fatal("no handlers found in the script")
	}
	for _, h := range handlers {
		for _, p := range strings.Split(h[1], ",") {
			p = strings.TrimSpace(p)
			if terms[strings.ToLower(p)] {
				t.Errorf("parameter %q clashes with a Messages term", p)
			}
		}
	}
}
