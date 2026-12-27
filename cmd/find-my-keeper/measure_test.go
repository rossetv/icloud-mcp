package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
	"unsafe"

	"github.com/rossetv/icloud-mcp/internal/findmy"
	"github.com/rossetv/icloud-mcp/internal/keeper/state"
	"github.com/rossetv/icloud-mcp/internal/native/confine"
)

// With ICLOUD_MCP_MEASURE=1 the cost of a start is measured, each in a process
// of its own: a check of thirty invented devices, against a fake Apple.

// With this in the environment the test binary is one such start.
const measuredIn = "FIND_MY_KEEPER_MEASURE"

type cost struct {
	Footprint, Written uint64
	CPU, Up            time.Duration
}

func measureStart(root string) {
	m := &mac{dir: root, apple: &fakeApple{devices: 30}, on: true}
	s := m.serving()
	began := time.Now()
	if _, err := confineSelf(confine.Self, slog.New(slog.DiscardHandler), root, m.requests(), m.requests(), nil); err != nil {
		panic(err)
	}
	s.settings = func() (findmy.Settings, error) { return findmy.Settings{On: true}, nil }
	if err := serve(context.Background(), s); err != nil {
		panic(err)
	}
	// What the system counts for a process: proc_pid_rusage, whose fourth
	// version has these words after a 16-byte id.
	var usage [2 + 40]uint64
	const procInfo, pidRusage, fourth = 336, 9, 4
	if _, _, errno := syscall.Syscall6(procInfo, pidRusage, uintptr(os.Getpid()), fourth, 0, uintptr(unsafe.Pointer(&usage[0])), 0); errno != 0 {
		panic(errno)
	}
	var r syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &r); err != nil {
		panic(err)
	}
	_ = json.NewEncoder(os.Stdout).Encode(cost{
		Footprint: usage[2+28], Written: usage[2+17],
		CPU: time.Duration(r.Utime.Nano() + r.Stime.Nano()), Up: time.Since(began),
	})
}

func TestMeasureAStart(t *testing.T) {
	if os.Getenv("ICLOUD_MCP_MEASURE") != "1" {
		t.Skip("set ICLOUD_MCP_MEASURE=1 to measure what a start costs")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		m := newMac(t)
		m.dir = root
		if err := os.Chmod(root, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(m.requests(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		m.signIn()
	})
	const starts = 20
	var all []cost
	for range starts {
		// The last check is long ago by the real clock, so each start makes one.
		cmd := exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), measuredIn+"="+root)
		out, err := cmd.Output()
		var c cost
		if err != nil || json.Unmarshal(out, &c) != nil {
			t.Fatalf("%v: %s", err, out)
		}
		all = append(all, c)
		due(t, root)
	}
	report := func(what string, of func(cost) float64, unit string) {
		values := make([]float64, 0, len(all))
		var sum float64
		for _, c := range all {
			values = append(values, of(c))
			sum += of(c)
		}
		slices.Sort(values)
		day := ""
		if unit != "MiB" { // memory is not used up
			day = fmt.Sprintf("; a day of 288: %.0f %s", sum/float64(len(all))*288, unit)
		}
		t.Logf("%s: median %.1f, highest %.1f %s%s", what, values[len(values)/2], values[len(values)-1], unit, day)
	}
	report("highest memory", func(c cost) float64 { return float64(c.Footprint) / (1 << 20) }, "MiB")
	report("processor time", func(c cost) float64 { return float64(c.CPU) / float64(time.Millisecond) }, "ms")
	report("time up", func(c cost) float64 { return c.Up.Seconds() }, "s")
	report("written to disk", func(c cost) float64 { return float64(c.Written) / 1024 }, "KiB")
}

// due forgets when the last check was, so that the next start makes one.
func due(t *testing.T, root string) {
	t.Helper()
	keys, err := state.OpenKeys(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := state.Open(root, keys.State)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *state.State) error { s.LastCheck = time.Time{}; return nil }); err != nil {
		t.Fatal(err)
	}
}
