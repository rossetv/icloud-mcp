// icloud-mcp: tests of the decoded-byte budget, which upstream does not have.

package pdf

import (
	"bytes"
	"compress/zlib"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// A stream read again and again is charged every time, so re-reading cannot
// get round the budget.
func TestDecodedBudgetCountsEveryRead(t *testing.T) {
	const size = 1 << 20
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	_, _ = zw.Write(make([]byte, size))
	_ = zw.Close()
	data := fmt.Sprintf("%%PDF-1.5\n1 0 obj\n<< /Length %d /Filter /FlateDecode >>\nstream\n%s\nendstream\nendobj\n", z.Len(), z.Bytes())
	r := &Reader{f: bytes.NewReader([]byte(data)), end: int64(len(data))}
	r.xref = newXrefTable(2)
	r.xref.put(1, xref{ptr: objptr{1, 0}, offset: int64(len("%PDF-1.5\n"))})
	strm := r.resolve(objptr{}, objptr{1, 0})
	for i := 0; ; i++ {
		n, err := io.Copy(io.Discard, strm.Reader())
		if err == errDecodedTooLarge && i > 0 {
			break
		}
		if err != nil || n != size {
			t.Fatalf("read %d: %d bytes, %v", i, n, err)
		}
		if i >= maxDecoded/size {
			t.Fatal("read past the budget")
		}
	}
}

// Flate can expand to gigabytes of whitespace that ASCII85 then drops, so the
// bytes passed between filters are charged as well as the stream's output.
func TestDecodedBudgetCountsBytesBetweenFilters(t *testing.T) {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	spaces := bytes.Repeat([]byte(" "), 1<<20)
	for range 2 * maxDecoded >> 20 {
		_, _ = zw.Write(spaces)
	}
	_, _ = zw.Write([]byte("~>"))
	_ = zw.Close()
	data := fmt.Sprintf("%%PDF-1.5\n1 0 obj\n<< /Length %d /Filter [/FlateDecode /ASCII85Decode] >>\nstream\n%s\nendstream\nendobj\n", z.Len(), z.Bytes())
	r := &Reader{f: bytes.NewReader([]byte(data)), end: int64(len(data))}
	r.xref = newXrefTable(2)
	r.xref.put(1, xref{ptr: objptr{1, 0}, offset: int64(len("%PDF-1.5\n"))})
	if _, err := io.Copy(io.Discard, r.resolve(objptr{}, objptr{1, 0}).Reader()); err != errDecodedTooLarge {
		t.Fatalf("got %v", err)
	}
}

// testReader is a Reader over objs, numbered from 1, each written as is.
func testReader(objs ...string) *Reader {
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	r := &Reader{end: 0}
	r.xref = newXrefTable(int64(len(objs) + 1))
	for i, o := range objs {
		r.xref.put(uint32(i+1), xref{ptr: objptr{uint32(i + 1), 0}, offset: int64(b.Len())})
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	r.f, r.end = bytes.NewReader(b.Bytes()), int64(b.Len())
	return r
}

// A page's contents can name one stream many thousands of times; each is
// opened only once it is reached.
func TestContentsStreamsOpenWhenReached(t *testing.T) {
	r := testReader("<< /Length 2 >>\nstream\nx\n\nendstream", "["+strings.Repeat("1 0 R ", 1000)+"]")
	var charged int64
	Interpret(r.resolve(objptr{}, objptr{2, 0}), func(stk *Stack, op string) {
		if charged == 0 {
			charged = r.decoded.Load()
		}
	})
	if charged > 2*streamOpenCost {
		t.Fatalf("%d bytes charged before the first operator", charged)
	}
}

func TestReaderStopsWhenItsContextEnds(t *testing.T) {
	r := testReader("<< /Length 2 >>\nstream\nx\n\nendstream")
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	strm := r.resolve(objptr{}, objptr{1, 0})
	cancel()
	if _, err := io.Copy(io.Discard, strm.Reader()); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}
