package contacts

import (
	"context"
	"os"
	"testing"
)

// Reads only; it never creates, changes or deletes a contact.
func TestLiveSearch(t *testing.T) {
	if os.Getenv("ICLOUD_MCP_LIVE") != "1" {
		t.Skip("set ICLOUD_MCP_LIVE=1 to search the real contacts")
	}
	if !authorized(Status()) {
		t.Skip("Contacts access is not granted to this test binary")
	}
	if _, err := Search(context.Background(), "a", 5); err != nil {
		t.Fatal(err)
	}
}
