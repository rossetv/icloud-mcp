// icloud-mcp: tests of the decoded-byte budget, which upstream does not have.

package pdf

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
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
	for i := range maxDecoded / size {
		if n, err := io.Copy(io.Discard, strm.Reader()); err != nil || n != size {
			t.Fatalf("read %d: %d bytes, %v", i, n, err)
		}
	}
	if _, err := io.Copy(io.Discard, strm.Reader()); err == nil {
		t.Fatal("read past the budget")
	}
}
