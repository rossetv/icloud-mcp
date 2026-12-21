package messages

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// A handler argument named like a Messages scripting term is read as the app's
// property inside a tell block, not as the argument.
func TestHandlerParametersAvoidMessagesTerms(t *testing.T) {
	sdef, err := os.ReadFile("/System/Applications/Messages.app/Contents/Resources/Messages.sdef")
	if err != nil {
		t.Skip("Messages' dictionary is not here")
	}
	terms := map[string]bool{}
	for _, m := range regexp.MustCompile(` name="([^"]+)"`).FindAllSubmatch(sdef, -1) {
		terms[strings.ToLower(string(m[1]))] = true
	}
	handlers := regexp.MustCompile(`(?m)^on \w+\(([^)]*)\)`).FindAllStringSubmatch(sendScript, -1)
	if len(handlers) == 0 {
		t.Fatal("no handlers found in the script")
	}
	for _, h := range handlers {
		for _, p := range strings.Split(h[1], ",") {
			if p = strings.ToLower(strings.TrimSpace(p)); terms[p] {
				t.Errorf("parameter %q is a Messages term", p)
			}
		}
	}
}
