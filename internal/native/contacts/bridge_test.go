package contacts

import "testing"

// Only calls that return before the contact store is opened, so nothing prompts.
func TestNativeBridgeAnswersWithoutTouchingTheStore(t *testing.T) {
	out, err := nativeCall("bogus", []byte(`{}`))
	if err != nil || string(out) != `{"error":"unknown operation"}` {
		t.Fatalf("got %s, %v", out, err)
	}
	out, _ = nativeCall("get", []byte(`not json`))
	if string(out) != `{"error":"bad request"}` {
		t.Fatalf("got %s", out)
	}
	if s := nativeStatus(); s < NotDetermined || s > Limited {
		t.Fatalf("status %d", s)
	}
}
