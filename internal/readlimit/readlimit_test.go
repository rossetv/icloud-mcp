package readlimit

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func allocated(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func TestReadUpToPresizesTheBufferAndStaysBounded(t *testing.T) {
	const size = 12<<20 + 12345
	path := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(fn func(f *os.File) ([]byte, error)) ([]byte, uint64) {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = f.Close() }()
		var b []byte
		a := allocated(func() { b, err = fn(f) })
		if err != nil {
			t.Fatal(err)
		}
		return b, a
	}
	b, old := read(func(f *os.File) ([]byte, error) { return io.ReadAll(io.LimitReader(f, 30<<20)) })
	b2, now := read(func(f *os.File) ([]byte, error) { return ReadUpTo(f, 30<<20, size) })
	t.Logf("io.ReadAll %d MB, ReadUpTo %d MB for a %d MB file", old>>20, now>>20, size>>20)
	if len(b) != size || len(b2) != size {
		t.Fatalf("read %d and %d of %d", len(b), len(b2), size)
	}
	if now > size+size/10 {
		t.Errorf("allocated %d bytes for a %d byte file", now, size)
	}

	// A hint too small, too large, or negative still reads everything up to the limit.
	for _, hint := range []int64{0, 5, size * 4, -1} {
		for _, limit := range []int64{size / 2, size, size * 2} {
			got, err := ReadUpTo(bytes.NewReader(b), limit, hint)
			want := min(limit+1, size)
			if err != nil || int64(len(got)) != want {
				t.Fatalf("hint %d limit %d: %d bytes, %v; want %d", hint, limit, len(got), err, want)
			}
		}
	}
}
