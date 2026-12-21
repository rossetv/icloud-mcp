package server

import (
	"net/http"
	"testing"
)

func TestHeldKeepsWhatItIsGiven(t *testing.T) {
	h := &held{header: http.Header{}, limit: 8 << 20}
	chunk := make([]byte, 32<<10)
	for range 256 {
		if _, err := h.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.body) != 8<<20 || h.over {
		t.Fatalf("%d bytes, over %v", len(h.body), h.over)
	}
	if cap(h.body) > 8<<20+8<<20/2 {
		t.Fatalf("capacity %d for %d bytes", cap(h.body), len(h.body))
	}
}
