package sqlite

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fixture(t *testing.T, script string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a b#c?d%e.db")
	cmd := exec.Command("/usr/bin/sqlite3", p)
	cmd.Stdin = strings.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("sqlite3: %v %s", err, out)
	}
	return p
}

func open(t *testing.T, p string) *DB {
	t.Helper()
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestReadsEveryType(t *testing.T) {
	db := open(t, fixture(t, `create table t(i integer, f real, s text, b blob, n text);
insert into t values (42, 1.5, 'héllo', x'00ff10', null);`))
	rows, err := db.Query(context.Background(), "select i,f,s,b,n,n,i,s from t")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("no row", rows.Err())
	}
	var i int64
	var f float64
	var s string
	var b []byte
	var n any
	var ns NullString
	var ni NullInt64
	var ns2 NullString
	if err := rows.Scan(&i, &f, &s, &b, &n, &ns, &ni, &ns2); err != nil {
		t.Fatal(err)
	}
	if i != 42 || f != 1.5 || s != "héllo" || string(b) != "\x00\xff\x10" || n != nil || ns.Valid || !ni.Valid || ni.Int64 != 42 || !ns2.Valid {
		t.Fatalf("got %v %v %q %v %v %v %v %v", i, f, s, b, n, ns, ni, ns2)
	}
	if rows.Columns() != 8 || rows.ColumnName(0) != "i" {
		t.Fatal("columns")
	}
	if rows.Next() {
		t.Fatal("extra row")
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
}

func TestBindsHostileValuesAsData(t *testing.T) {
	db := open(t, fixture(t, `create table t(s text, b blob); insert into t values ('x', x'01');`))
	evil := "x'; drop table t; --"
	for _, arg := range []any{evil, "", "a\x00b", []byte{}, []byte{1}} {
		rows, err := db.Query(context.Background(), "select ?1 = s, ?1 from t", arg)
		if err != nil {
			t.Fatal(err)
		}
		if !rows.Next() {
			t.Fatal("no row", rows.Err())
		}
		var eq int64
		var got any
		if err := rows.Scan(&eq, &got); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		switch v := arg.(type) {
		case string:
			if got != v {
				t.Fatalf("round trip %q got %q", v, got)
			}
		case []byte:
			if len(got.([]byte)) != len(v) {
				t.Fatalf("blob round trip %v got %v", v, got)
			}
		}
	}
	rows, err := db.Query(context.Background(), "select count(*) from t where s = ? and ? and ?", evil, true, 3)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	rows.Next()
	var n int64
	_ = rows.Scan(&n)
	if n != 0 {
		t.Fatal(n)
	}
}

func TestArgumentCountMismatchFails(t *testing.T) {
	db := open(t, fixture(t, `create table t(s text);`))
	if _, err := db.Query(context.Background(), "select ? from t"); err == nil {
		t.Fatal("expected error")
	}
}

func TestWriteIsRefused(t *testing.T) {
	p := fixture(t, `create table t(s text); insert into t values ('a');`)
	db := open(t, p)
	rows, err := db.Query(context.Background(), "insert into t values ('b')")
	if err == nil {
		rows.Next()
		err = rows.Err()
		rows.Close()
	}
	if err == nil {
		t.Fatal("write succeeded")
	}
	rows, _ = db.Query(context.Background(), "select count(*) from t")
	defer rows.Close()
	rows.Next()
	var n int64
	_ = rows.Scan(&n)
	if n != 1 {
		t.Fatalf("rows = %d", n)
	}
}

func TestReadsWALDatabaseWithOpenWriter(t *testing.T) {
	p := filepath.Join(t.TempDir(), "wal.db")
	w := exec.Command("/usr/bin/sqlite3", p)
	in, _ := w.StdinPipe()
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = w.Wait() })
	_, _ = in.Write([]byte("pragma journal_mode=wal; create table t(x); insert into t values (1),(2);\n"))
	deadline := time.Now().Add(5 * time.Second)
	for {
		db, err := Open(p)
		if err == nil {
			n, qerr := count(db)
			_ = db.Close()
			if qerr == nil && n == 2 {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("never read the writer's rows: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func count(db *DB) (n int64, err error) {
	rows, err := db.Query(context.Background(), "select count(*) from t")
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	rows.Next()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return n, rows.Scan(&n)
}

func TestContextCancelInterruptsQuery(t *testing.T) {
	db := open(t, fixture(t, `create table t(x);`))
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	rows, err := db.Query(ctx, "with recursive c(x) as (select 1 union all select x+1 from c) select count(*) from c")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	start := time.Now()
	if rows.Next() {
		t.Fatal("row from infinite query")
	}
	if !errors.Is(rows.Err(), context.DeadlineExceeded) {
		t.Fatalf("err = %v", rows.Err())
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("not interrupted promptly")
	}
}

func TestConcurrentQueries(t *testing.T) {
	db := open(t, fixture(t, `create table t(x); insert into t values (1),(2),(3);`))
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				rows, err := db.Query(context.Background(), "select sum(x) from t")
				if err != nil {
					t.Error(err)
					return
				}
				var n int64
				if !rows.Next() || rows.Scan(&n) != nil || n != 6 {
					t.Error("bad result", n)
				}
				rows.Close()
			}
		}()
	}
	wg.Wait()
}

func TestMissingFileIsPlainError(t *testing.T) {
	_, err := Open(filepath.Join(t.TempDir(), "none.db"))
	var se *Error
	if !errors.As(err, &se) || se.MissingPermission() != "" {
		t.Fatalf("err = %v", err)
	}
}

func TestPermissionErrorNamesFullDiskAccess(t *testing.T) {
	e := newError(23, nil)
	if e.MissingPermission() != "Full Disk Access" {
		t.Fatal("auth error should name Full Disk Access")
	}
	if newError(5, nil).Kind != KindBusy {
		t.Fatal("busy kind")
	}
}

func TestCancelOneQueryLeavesOthersRunning(t *testing.T) {
	db := open(t, fixture(t, `create table t(x); insert into t values (1),(2),(3);`))
	openedBefore, closedBefore := connOpened.Load(), connClosed.Load()

	ctx, cancel := context.WithCancel(context.Background())
	slow, err := db.Query(ctx, "with recursive c(x) as (select 1 union all select x+1 from c) select count(*) from c")
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.Query(context.Background(), "with recursive c(x) as (select 1 union all select x+1 from c limit 2000000) select count(*) from c")
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	if slow.Next() || !errors.Is(slow.Err(), context.Canceled) {
		t.Fatalf("slow err = %v", slow.Err())
	}
	var n int64
	if !other.Next() || other.Scan(&n) != nil || n != 2000000 {
		t.Fatalf("other query failed: %v", other.Err())
	}
	slow.Close()
	slow.Close()
	other.Close()

	if _, err := db.Query(context.Background(), "select ?", 1, 2); err == nil {
		t.Fatal("want argument error")
	}
	if _, err := db.Query(context.Background(), "selec nope"); err == nil {
		t.Fatal("want prepare error")
	}
	if got, want := connOpened.Load()-openedBefore, connClosed.Load()-closedBefore; got != want || got != 4 {
		t.Fatalf("opened %d, closed %d", got, want)
	}
}
