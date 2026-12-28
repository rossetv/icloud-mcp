// Package sqlitewrite writes SQLite databases through the system libsqlite3.
// Reading is for internal/native/sqlite, which cannot write.
package sqlitewrite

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
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"unsafe"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
)

// Exec runs one statement with args bound by position. The sql must be a
// constant written by the caller; values go in args (nil, int, int64, string,
// []byte).
type Exec func(ctx context.Context, sql string, args ...any) error

// DB is one read-write connection, for one goroutine. Close it after the write.
type DB struct{ h *C.sqlite3 }

// Open opens the database at path, which must exist: a file made here would not
// have the mode its owner wants.
func Open(path string) (*DB, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var h *C.sqlite3
	if rc := C.sqlite3_open_v2(cpath, &h, C.SQLITE_OPEN_READWRITE|C.SQLITE_OPEN_FULLMUTEX, nil); rc != C.SQLITE_OK {
		C.sqlite3_close_v2(h)
		return nil, newError(rc)
	}
	d := &DB{h}
	C.sqlite3_busy_timeout(h, 2000)
	// temp_store keeps temporary files from being made outside the database's folder.
	for _, pragma := range []string{
		"PRAGMA journal_mode=DELETE", "PRAGMA secure_delete=ON",
		"PRAGMA cache_size=-256", "PRAGMA temp_store=MEMORY",
		// Apple's SQLite otherwise holds 20000 changed pages, whatever cache_size says.
		"PRAGMA cache_spill=1",
	} {
		if err := d.Exec(context.Background(), pragma); err != nil {
			_ = d.Close()
			return nil, err
		}
	}
	return d, nil
}

// Close closes the connection. It is safe to call twice.
func (d *DB) Close() error {
	if d.h == nil {
		return nil
	}
	rc := C.sqlite3_close_v2(d.h)
	d.h = nil
	if rc != C.SQLITE_OK {
		return newError(rc)
	}
	return nil
}

// Exec runs one statement; rows it returns are passed over.
func (d *DB) Exec(ctx context.Context, sql string, args ...any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.h == nil {
		return errors.New("database closed")
	}
	csql := C.CString(sql)
	defer C.free(unsafe.Pointer(csql))
	var st *C.sqlite3_stmt
	if rc := C.sqlite3_prepare_v2(d.h, csql, -1, &st, nil); rc != C.SQLITE_OK {
		return newError(rc)
	}
	if st == nil {
		return errors.New("empty statement")
	}
	defer C.sqlite3_finalize(st) //nolint:misspell // C name
	if int(C.sqlite3_bind_parameter_count(st)) != len(args) {
		return errors.New("wrong number of query arguments")
	}
	for i, a := range args {
		if err := bind(st, C.int(i+1), a); err != nil {
			return err
		}
	}
	for {
		switch rc := C.sqlite3_step(st); rc {
		case C.SQLITE_ROW:
		case C.SQLITE_DONE:
			return nil
		default:
			return newError(rc)
		}
	}
}

// Tx runs f in one transaction, which an error from f, or from a statement,
// takes back.
func (d *DB) Tx(ctx context.Context, f func(Exec) error) (err error) {
	if err := d.Exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	done := false
	defer func() {
		if !done {
			_ = d.Exec(context.Background(), "ROLLBACK")
		}
	}()
	if err := f(d.Exec); err != nil {
		return err
	}
	if err := d.Exec(ctx, "COMMIT"); err != nil {
		return err
	}
	done = true
	return nil
}

func bind(st *C.sqlite3_stmt, i C.int, a any) error {
	var rc C.int
	switch v := a.(type) {
	case nil:
		rc = C.sqlite3_bind_null(st, i)
	case int:
		rc = C.sqlite3_bind_int64(st, i, C.sqlite3_int64(v))
	case int64:
		rc = C.sqlite3_bind_int64(st, i, C.sqlite3_int64(v))
	case string:
		rc = C.bindText(st, i, (*C.char)(unsafe.Pointer(unsafe.StringData(v))), C.int(len(v)))
	case []byte:
		rc = C.bindBlob(st, i, unsafe.Pointer(unsafe.SliceData(v)), C.int(len(v)))
	default:
		return fmt.Errorf("unsupported argument type %T", a)
	}
	if rc != C.SQLITE_OK {
		return newError(rc)
	}
	return nil
}

// newError carries SQLite's code and its fixed words for it, never the
// connection's message, which can quote what was stored.
func newError(rc C.int) *sqlite.Error {
	e := &sqlite.Error{Code: int(rc & 0xff), Msg: C.GoString(C.sqlite3_errstr(rc))}
	if e.Code == C.SQLITE_BUSY || e.Code == C.SQLITE_LOCKED {
		e.Kind = sqlite.KindBusy
	}
	return e
}
