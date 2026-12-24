package paging

import (
	"context"
	"testing"
	"time"
)

func TestScanTimeIsHalfOfWhatTheCallHasLeftUpToACeiling(t *testing.T) {
	for left, want := range map[time.Duration]time.Duration{
		0:                20 * time.Second, // no deadline
		10 * time.Second: 5 * time.Second,
		time.Minute:      20 * time.Second,
		10 * time.Minute: 20 * time.Second,
	} {
		ctx, cancel := context.Background(), context.CancelFunc(func() {})
		if left > 0 {
			ctx, cancel = context.WithTimeout(ctx, left)
		}
		sctx, stop := ScanContext(ctx)
		end, _ := sctx.Deadline()
		if got := time.Until(end); got > want || got < want-time.Second {
			t.Errorf("a call with %v left scans for %v, want %v", left, got, want)
		}
		stop()
		cancel()
	}
}
