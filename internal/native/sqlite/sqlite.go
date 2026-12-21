// Package sqlite reads SQLite databases strictly read-only through the system
// libsqlite3. Nothing here can write: the connection is opened read-only and
// query_only is on.
package sqlite

/*
#cgo LDFLAGS: -lsqlite3
#include <sqlite3.h>
#include <stdlib.h>

static int bindText(sqlite3_stmt *s, int i, const char *p, int n) {
	if (n == 0) p = "";
	return sqlite3_bind_text(s, i, p, n, SQLITE_TRANSIENT);
}
static int bindBlob(sqlite3_stmt *s, int i, const void *p, int n) {
	if (n == 0) return sqlite3_bind_zeroblob(s, i, 0);
	return sqlite3_bind_blob(s, i, p, n, SQLITE_TRANSIENT);
}
static int openRO(const char *uri, sqlite3 **db) {
	return sqlite3_open_v2(uri, db, SQLITE_OPEN_READONLY | SQLITE_OPEN_URI | SQLITE_OPEN_FULLMUTEX, NULL);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"unsafe"
)

// Kind classifies an Error.
type Kind int

const (
	KindOther Kind = iota
	KindPermission
	KindBusy
)

// Error is a failure from SQLite.
type Error struct {
	Kind Kind
	Code int
	Msg  string
}

func (e *Error) Error() string {
	if p := e.MissingPermission(); p != "" {
		return "missing permission: " + p
	}
	if e.Kind == KindBusy {
		return "database busy"
	}
	return fmt.Sprintf("sqlite error %d: %s", e.Code, e.Msg)
}

// MissingPermission names the macOS permission to grant, or "" when the error is not about one.
func (e *Error) MissingPermission() string {
	if e.Kind == KindPermission {
		return "Full Disk Access"
	}
	return ""
}

func newError(rc C.int, db *C.sqlite3) *Error {
	e := &Error{Code: int(rc & 0xff)}
	if db != nil {
		e.Msg = C.GoString(C.sqlite3_errmsg(db))
	} else {
		e.Msg = C.GoString(C.sqlite3_errstr(rc))
	}
	switch {
	case e.Code == C.SQLITE_AUTH,
		e.Code == C.SQLITE_PERM,
		e.Code == C.SQLITE_CANTOPEN && (strings.Contains(e.Msg, "not permitted") || strings.Contains(e.Msg, "authorization denied")):
		e.Kind = KindPermission
	case e.Code == C.SQLITE_BUSY, e.Code == C.SQLITE_LOCKED:
		e.Kind = KindBusy
	}
	return e
}

// DB is a read-only database. Each query uses its own connection, so
// cancelling one query cannot interrupt another. Safe for concurrent use.
type DB struct {
	uri string

	mu     sync.Mutex // guards closed
	closed bool
}

// connOpened and connClosed count connections, for tests to check for leaks.
var connOpened, connClosed atomic.Int64

// connect opens one read-only, query_only connection.
func connect(uri string) (*C.sqlite3, error) {
	curi := C.CString(uri)
	defer C.free(unsafe.Pointer(curi))
	var h *C.sqlite3
	if rc := C.openRO(curi, &h); rc != C.SQLITE_OK {
		err := newError(rc, h)
		if h != nil {
			C.sqlite3_close_v2(h)
		}
		return nil, err
	}
	connOpened.Add(1)
	C.sqlite3_busy_timeout(h, 2000)
	cp := C.CString("PRAGMA query_only=1")
	defer C.free(unsafe.Pointer(cp))
	if rc := C.sqlite3_exec(h, cp, nil, nil, nil); rc != C.SQLITE_OK {
		err := newError(rc, h)
		disconnect(h)
		return nil, err
	}
	return h, nil
}

func disconnect(h *C.sqlite3) {
	C.sqlite3_close_v2(h)
	connClosed.Add(1)
}

// Open opens the database at path read-only, failing now if it cannot be read.
func Open(path string) (*DB, error) {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	h, err := connect(u.String())
	if err != nil {
		return nil, err
	}
	disconnect(h)
	return &DB{uri: u.String()}, nil
}

// Close stops new queries; queries already open finish and close their own connections.
func (d *DB) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	return nil
}

// Rows is a result set. Call Close when done.
type Rows struct {
	db      *C.sqlite3
	stmt    *C.sqlite3_stmt
	err     error
	ctx     context.Context
	stop    chan struct{}
	stopped sync.WaitGroup
	closed  bool
}

// Query runs one statement with args bound by position. The sql must be a
// constant written by the caller, never built from outside input; values go
// in args (nil, bool, ints, floats, string, []byte).
func (d *DB) Query(ctx context.Context, sql string, args ...any) (*Rows, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return nil, errors.New("database closed")
	}
	h, err := connect(d.uri)
	if err != nil {
		return nil, err
	}
	csql := C.CString(sql)
	defer C.free(unsafe.Pointer(csql))
	var st *C.sqlite3_stmt
	if rc := C.sqlite3_prepare_v2(h, csql, -1, &st, nil); rc != C.SQLITE_OK {
		err := newError(rc, h)
		disconnect(h)
		return nil, err
	}
	if st == nil {
		disconnect(h)
		return nil, errors.New("empty statement")
	}
	if int(C.sqlite3_bind_parameter_count(st)) != len(args) {
		C.sqlite3_finalize(st) //nolint:misspell // C name
		disconnect(h)
		return nil, errors.New("wrong number of query arguments")
	}
	for i, a := range args {
		if err := bind(st, C.int(i+1), a); err != nil {
			C.sqlite3_finalize(st) //nolint:misspell // C name
			disconnect(h)
			return nil, err
		}
	}
	r := &Rows{db: h, stmt: st, ctx: ctx, stop: make(chan struct{})}
	r.stopped.Add(1)
	go func() {
		defer r.stopped.Done()
		select {
		case <-ctx.Done():
			C.sqlite3_interrupt(r.db)
		case <-r.stop:
		}
	}()
	return r, nil
}

func bind(st *C.sqlite3_stmt, i C.int, a any) error {
	var rc C.int
	switch v := a.(type) {
	case nil:
		rc = C.sqlite3_bind_null(st, i)
	case bool:
		n := C.sqlite3_int64(0)
		if v {
			n = 1
		}
		rc = C.sqlite3_bind_int64(st, i, n)
	case int:
		rc = C.sqlite3_bind_int64(st, i, C.sqlite3_int64(v))
	case int64:
		rc = C.sqlite3_bind_int64(st, i, C.sqlite3_int64(v))
	case float64:
		rc = C.sqlite3_bind_double(st, i, C.double(v))
	case string:
		rc = C.bindText(st, i, (*C.char)(unsafe.Pointer(unsafe.StringData(v))), C.int(len(v)))
	case []byte:
		rc = C.bindBlob(st, i, unsafe.Pointer(unsafe.SliceData(v)), C.int(len(v)))
	default:
		return fmt.Errorf("unsupported argument type %T", a)
	}
	if rc != C.SQLITE_OK {
		return newError(rc, nil)
	}
	return nil
}

// Next advances to the next row; false means done or failed (see Err).
func (r *Rows) Next() bool {
	if r.closed || r.err != nil {
		return false
	}
	switch rc := C.sqlite3_step(r.stmt); rc {
	case C.SQLITE_ROW:
		return true
	case C.SQLITE_DONE:
		return false
	default:
		if rc&0xff == C.SQLITE_INTERRUPT && r.ctx.Err() != nil {
			r.err = r.ctx.Err()
		} else {
			r.err = newError(rc, r.db)
		}
		return false
	}
}

// Err is the error that ended iteration, if any.
func (r *Rows) Err() error { return r.err }

// Columns is the number of result columns.
func (r *Rows) Columns() int { return int(C.sqlite3_column_count(r.stmt)) }

// ColumnName is the name of column i.
func (r *Rows) ColumnName(i int) string { return C.GoString(C.sqlite3_column_name(r.stmt, C.int(i))) }

// NullString is a text column that may be NULL.
type NullString struct {
	String string
	Valid  bool
}

// NullInt64 is an integer column that may be NULL.
type NullInt64 struct {
	Int64 int64
	Valid bool
}

// Scan copies the current row into dest, one per column. *int64, *float64,
// *string and *[]byte read NULL as the zero value; use *NullString,
// *NullInt64 or *any to tell NULL apart.
func (r *Rows) Scan(dest ...any) error {
	if len(dest) != r.Columns() {
		return fmt.Errorf("scan: %d destinations for %d columns", len(dest), r.Columns())
	}
	for i, d := range dest {
		c := C.int(i)
		null := C.sqlite3_column_type(r.stmt, c) == C.SQLITE_NULL
		switch p := d.(type) {
		case *int64:
			*p = int64(C.sqlite3_column_int64(r.stmt, c))
		case *float64:
			*p = float64(C.sqlite3_column_double(r.stmt, c))
		case *string:
			*p = r.text(c)
		case *[]byte:
			*p = r.blob(c)
		case *NullString:
			*p = NullString{String: r.text(c), Valid: !null}
		case *NullInt64:
			*p = NullInt64{Int64: int64(C.sqlite3_column_int64(r.stmt, c)), Valid: !null}
		case *any:
			switch C.sqlite3_column_type(r.stmt, c) {
			case C.SQLITE_INTEGER:
				*p = int64(C.sqlite3_column_int64(r.stmt, c))
			case C.SQLITE_FLOAT:
				*p = float64(C.sqlite3_column_double(r.stmt, c))
			case C.SQLITE_TEXT:
				*p = r.text(c)
			case C.SQLITE_BLOB:
				*p = r.blob(c)
			default:
				*p = nil
			}
		default:
			return fmt.Errorf("scan: unsupported destination %T", d)
		}
	}
	return nil
}

func (r *Rows) text(c C.int) string {
	p := C.sqlite3_column_text(r.stmt, c)
	if p == nil {
		return ""
	}
	return C.GoStringN((*C.char)(unsafe.Pointer(p)), C.sqlite3_column_bytes(r.stmt, c))
}

func (r *Rows) blob(c C.int) []byte {
	p := C.sqlite3_column_blob(r.stmt, c)
	if p == nil {
		return []byte{}
	}
	return C.GoBytes(p, C.sqlite3_column_bytes(r.stmt, c))
}

// Close releases the statement. It is safe to call twice.
func (r *Rows) Close() {
	if r.closed {
		return
	}
	r.closed = true
	close(r.stop)
	r.stopped.Wait()
	C.sqlite3_finalize(r.stmt) //nolint:misspell // C name
	disconnect(r.db)
}
