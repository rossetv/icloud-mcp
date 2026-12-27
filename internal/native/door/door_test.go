package door

import (
	"context"
	"errors"
	"testing"
	"time"
)

const nobody = "test.icloud-mcp.door.nobody"

// An empty or cut-off requirement would let everybody in.
func TestADoorNeedsARequirementItCanRead(t *testing.T) {
	serve := func(context.Context, uint32, []byte) []byte { return nil }
	for _, requirement := range []string{"", " \n", "identifier", `identifier "a" and`, "always\x00 and never", "\xff"} {
		l, err := Listen(nobody, requirement, func(uint32) bool { return true }, serve)
		if err == nil {
			l.Close(context.Background())
			t.Errorf("a door with the requirement %q", requirement)
		}
		if _, err := Call(context.Background(), nobody, requirement, []byte("x")); !errors.Is(err, errRequirement) {
			t.Errorf("a call with the requirement %q: %v", requirement, err)
		}
	}
}

func TestACallToNobodySaysSo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := Call(ctx, nobody, "never", []byte("x")); !errors.Is(err, ErrNotThere) {
		t.Error(err)
	}
}

func TestACallSendsNothingThatNoDoorTakes(t *testing.T) {
	for _, n := range []int{0, 128<<10 + 1} {
		if _, err := Call(context.Background(), nobody, "never", make([]byte, n)); !errors.Is(err, errLength) {
			t.Errorf("%d bytes: %v", n, err)
		}
	}
	if _, err := Call(context.Background(), "", "never", []byte("x")); !errors.Is(err, errName) {
		t.Error(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Call(ctx, nobody, "never", []byte("x")); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

// launchd holds no such name for this process, so the door never opens; it still has to close.
func TestADoorThatNeverOpenedCloses(t *testing.T) {
	l, err := Listen(nobody, "never", func(uint32) bool { return true }, func(context.Context, uint32, []byte) []byte { return nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() { l.Close(ctx); l.Close(ctx); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("Close never returned")
	}
}
