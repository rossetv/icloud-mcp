package places

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/osa"
)

// Only the live test runs the main loop, without which no lookup is sent.
func TestMain(m *testing.M) {
	if !live() {
		os.Exit(m.Run())
	}
	var code int
	osa.RunMain(func() { code = m.Run() })
	os.Exit(code)
}

func live() bool { return os.Getenv("ICLOUD_MCP_LIVE") == "1" }

func TestWordsNameASpot(t *testing.T) {
	for want, s := range map[string]Spot{
		"Central Station, Springfield":   {Name: "1 Station Road", Number: "1", Street: "Station Road", Town: "Springfield", Areas: []string{"Central Station", "Example Park"}},
		"12 Example Street, Springfield": {Name: "12 Example Street", Number: "12", Street: "Example Street", Town: "Springfield"},
		"Example Street, Springfield":    {Name: "Springfield", Street: "Example Street", Town: "Springfield"},
		"Example Lake, Springfield":      {Name: "Example Lake", Town: "Springfield"},
		"Springfield":                    {Name: "Springfield", Town: "Springfield"},
		"12 Example Street":              {Number: "12", Street: "Example Street"},
		"":                               {},
	} {
		if got := s.Words(); got != want {
			t.Errorf("%+v: %q, want %q", s, got, want)
		}
	}
}

func TestAPlacemarkFromCoreLocationIsRead(t *testing.T) {
	s, err := decodeSpot(nativeReverseExample(-1))
	if err != nil || !strings.Contains(s.Words(), "12 Example Street") || s.Town != "Springfield" {
		t.Errorf("%+v, %v", s, err)
	}
}

// The codes of CLError.
const (
	clNetwork  = 2
	clNoResult = 8
	clCanceled = 10
)

func TestEachFailedReverseLookupHasItsError(t *testing.T) {
	t.Cleanup(func() { lastSpot.Store(nil) })
	for _, c := range []struct {
		name   string
		worked time.Duration // how long ago a lookup worked, 0 never
		raw    string
		want   error
	}{
		{"no network", 0, nativeReverseExample(clNetwork), ErrUnreachable},
		{"throttled", time.Second, nativeReverseExample(clNetwork), ErrBusy},
		{"no network any more", 2 * time.Minute, nativeReverseExample(clNetwork), ErrUnreachable},
		{"nothing there", 0, nativeReverseExample(clNoResult), nil},
		{"another error", time.Second, nativeReverseExample(clCanceled), ErrUnreachable},
		{"late", time.Second, `{"error":"late"}`, ErrUnreachable},
		{"nonsense", time.Second, `nonsense`, ErrUnreachable},
	} {
		lastSpot.Store(nil)
		if c.worked != 0 {
			at := time.Now().Add(-c.worked)
			lastSpot.Store(&at)
		}
		s, err := decodeSpot(c.raw)
		if !errors.Is(err, c.want) || s.Words() != "" {
			t.Errorf("%s: %+v, %v", c.name, s, err)
		}
	}
}

func TestAReverseLookupGivesUpInTime(t *testing.T) {
	if live() {
		t.Skip("the main loop runs, so the lookup would be sent")
	}
	if _, err := reverse(t.Context(), 10, 20, time.Millisecond); !errors.Is(err, ErrUnreachable) {
		t.Errorf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reverse(ctx, 10, 20, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestLiveWordsForAPublicLandmark(t *testing.T) {
	if !live() {
		t.Skip("set ICLOUD_MCP_LIVE=1 to ask Apple Maps")
	}
	s, err := Reverse(t.Context(), 48.8583, 2.2945) // the Eiffel Tower
	if err != nil || s.Town != "Paris" || s.Words() == "" {
		t.Errorf("%+v, %v", s, err)
	}
	t.Logf("%q from %+v", s.Words(), s)
}
