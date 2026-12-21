// Package readlimit reads a bounded amount from a reader without growing a
// buffer when the size is known up front.
package readlimit

import (
	"errors"
	"io"
)

// ReadUpTo reads r to its end, or to limit+1 bytes, into a buffer sized from
// hint so a file of the hinted size is read without the buffer growing. A wrong
// hint only costs growth: the read stays bounded by limit+1.
func ReadUpTo(r io.Reader, limit, hint int64) ([]byte, error) {
	lr := io.LimitReader(r, limit+1)
	buf := make([]byte, min(max(hint, 0), limit)+1)
	n, err := io.ReadFull(lr, buf)
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return buf[:n], nil
	}
	if err != nil {
		return buf[:n], err
	}
	rest, err := io.ReadAll(lr)
	return append(buf, rest...), err
}
