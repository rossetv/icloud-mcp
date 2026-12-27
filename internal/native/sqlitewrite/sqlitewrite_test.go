package sqlitewrite

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
)

func open(t *testing.T) (*DB, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "a b#c?d%e.db")
	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Exec(context.Background(), "create table t(s text, b blob)"); err != nil {
		t.Fatal(err)
	}
	return db, p
}

func texts(t *testing.T, path string) (out []string) {
	t.Helper()
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(context.Background(), "select s from t order by rowid")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func TestATransactionIsWrittenWholeOrNotAtAll(t *testing.T) {
	db, p := open(t)
	ctx := context.Background()
	stop := errors.New("stop")
	err := db.Tx(ctx, func(exec Exec) error {
		if err := exec(ctx, "insert into t(s) values (?)", "lost"); err != nil {
			return err
		}
		return stop
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	hostile := "x'); drop table t; --"
	if err := db.Tx(ctx, func(exec Exec) error {
		return exec(ctx, "insert into t(s, b) values (?, ?)", hostile, []byte{})
	}); err != nil {
		t.Fatal(err)
	}
	if got := texts(t, p); len(got) != 1 || got[0] != hostile {
		t.Fatalf("rows = %q", got)
	}
}

func TestDeletedBytesLeaveTheFile(t *testing.T) {
	db, p := open(t)
	ctx := context.Background()
	secret := bytes.Repeat([]byte("sealedrow"), 20)
	for _, sql := range []string{"insert into t(b) values (?)", "delete from t where b = ?"} {
		if err := db.Exec(ctx, sql, secret); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("sealedrow")) {
		t.Fatal("the deleted row is still in the file")
	}
}

func TestOpenMakesNoFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "none.db")
	if _, err := Open(p); err == nil {
		t.Fatal("opened a file that was not there")
	}
	if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a file was made", err)
	}
}
