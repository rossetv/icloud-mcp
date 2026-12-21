package osa

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

var echo *Script

func TestMain(m *testing.M) {
	code := 0
	RunMain(func() {
		var err error
		echo, err = Compile("Example", `on echo(x)
	return x
end echo
on fail(n)
	error "boom secret" number n
end fail
on slow()
	delay 1
	return 1
end slow
on home()
	return POSIX file "/tmp" as alias
end home`)
		if err != nil {
			println("compile:", err.Error())
			code = 1
			return
		}
		code = m.Run()
	})
	os.Exit(code)
}

func call(t *testing.T, h string, args ...any) any {
	t.Helper()
	v, err := echo.Call(context.Background(), h, args...)
	if err != nil {
		t.Fatalf("%s: %v", h, err)
	}
	return v
}

func TestEchoRoundTripsEveryType(t *testing.T) {
	when := time.Unix(1_700_000_000, 0)
	cases := map[string]struct{ in, want any }{
		"string":   {"héllo 日本 😀", "héllo 日本 😀"},
		"int":      {42, int64(42)},
		"big int":  {int64(1) << 40, float64(1 << 40)},
		"negative": {int64(-7), int64(-7)},
		"real":     {2.5, 2.5},
		"true":     {true, true},
		"false":    {false, false},
		"date":     {when, when},
		"nil":      {nil, nil},
		"strings":  {[]string{"a", "b"}, []any{"a", "b"}},
		"nested":   {[]any{"a", []any{int64(1), []any{}}, nil}, []any{"a", []any{int64(1), []any{}}, nil}},
		"record": {
			map[string]any{"name": "x", "n": 3, "inner": map[string]any{"ok": true}, "list": []any{1.5}},
			map[string]any{"name": "x", "n": int64(3), "inner": map[string]any{"ok": true}, "list": []any{1.5}},
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got := call(t, "echo", c.in)
			if gt, ok := got.(time.Time); ok {
				got = gt.Truncate(time.Second)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %#v, want %#v", got, c.want)
			}
		})
	}
}

func TestHandlerNameIsCaseInsensitive(t *testing.T) {
	if got := call(t, "Echo", "x"); got != "x" {
		t.Fatalf("got %v", got)
	}
}

func TestStringsCannotInjectSource(t *testing.T) {
	for _, s := range []string{`" & (do shell script "x") & "`, `\"\\`, "line\nbreak\ttab", "end echo\non x()"} {
		if got := call(t, "echo", s); got != s {
			t.Fatalf("got %q, want %q", got, s)
		}
	}
}

func TestAliasComesBackAsPath(t *testing.T) {
	got, _ := call(t, "home").(string)
	if !strings.HasSuffix(strings.TrimSuffix(got, "/"), "/tmp") {
		t.Fatalf("got %q", got)
	}
}

func TestErrorMapping(t *testing.T) {
	cases := []struct {
		number int
		kind   Kind
	}{{1234, KindScript}, {-1743, KindPermission}, {-600, KindUnavailable}, {-609, KindUnavailable}, {-1712, KindTimeout}}
	for _, c := range cases {
		_, err := echo.Call(context.Background(), "fail", c.number)
		var e *Error
		if !errors.As(err, &e) {
			t.Fatalf("%d: got %v", c.number, err)
		}
		if e.Kind != c.kind || e.Number != c.number || e.App != "Example" {
			t.Fatalf("%d: got %+v", c.number, e)
		}
		if strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "secret") {
			t.Fatalf("message leaks script text: %q", err)
		}
		if (c.kind == KindPermission) != (e.MissingPermission() == "Automation for Example") {
			t.Fatalf("%d: permission %q", c.number, e.MissingPermission())
		}
	}
	_, err := echo.Call(context.Background(), "fail", 1234)
	if u := errors.Unwrap(err); u == nil || !strings.Contains(u.Error(), "boom secret") {
		t.Fatalf("detail not kept: %v", u)
	}
}

func TestUnknownHandlerAndBadArgument(t *testing.T) {
	if _, err := echo.Call(context.Background(), "nosuch"); err == nil {
		t.Fatal("want error for unknown handler")
	}
	if _, err := echo.Call(context.Background(), "echo", struct{}{}); err == nil {
		t.Fatal("want error for unsupported type")
	}
}

func TestCompileRejectsBadSource(t *testing.T) {
	if _, err := Compile("Example", "on ("); err == nil {
		t.Fatal("want compile error")
	}
}

func TestContextDeadlineEndsCall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := echo.Call(ctx, "slow"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}

func TestCallWaitingForTheSlotEndsAsNotStarted(t *testing.T) {
	slot <- struct{}{}
	defer func() { <-slot }()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	before := inCgo.Load()
	_, err := echo.Call(ctx, "echo", 1)
	if !errors.Is(err, ErrNotStarted) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	if inCgo.Load() != before {
		t.Error("the script started")
	}
}

func TestConcurrentCallsKeepTheirOwnResults(t *testing.T) {
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := echo.Call(context.Background(), "echo", i)
			if err != nil || got != int64(i) {
				t.Errorf("call %d: got %v, %v", i, got, err)
			}
		}()
	}
	wg.Wait()
}

func TestStuckCallsHoldAtMostOneCgoThread(t *testing.T) {
	var wg sync.WaitGroup
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			if _, err := echo.Call(ctx, "slow"); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("got %v", err)
			}
			if n := inCgo.Load(); n > 1 {
				t.Errorf("%d calls in cgo", n)
			}
		}()
	}
	wg.Wait()
	time.Sleep(1200 * time.Millisecond) // lets the last slow handler finish
}
