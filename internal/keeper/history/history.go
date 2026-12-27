// Package history is the sealed record of where devices were.
//
// In clear the file shows only how many devices there are and how many points
// each has on a day. Every row is sealed and bound to its place, so that one
// cannot be changed or moved to another device or day.
package history

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"sync"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
	"github.com/rossetv/icloud-mcp/internal/native/sqlitewrite"
)

var (
	ErrNoDevice = errors.New("no device with that id is recorded")
	ErrNone     = errors.New("there is no history")
	ErrOtherKey = errors.New("the history was sealed with another key")
	ErrNewer    = errors.New("the history was written by a newer version")
	ErrDamaged  = errors.New("the history file is damaged")
)

// schemaVersion is the file's user_version.
const schemaVersion = 1

// ahead is how far in front of the clock a location's time may be.
const ahead = 5 * time.Minute

// Device is a recorded device.
type Device struct {
	Ref, Name, Model, Kind, Owner string
	Family                        bool
	Since                         time.Time
}

// Point is one location.
type Point struct {
	At                            time.Time
	Latitude, Longitude, Accuracy float64
}

// Sighting is a device as Apple listed it, with its location if it had one.
type Sighting struct {
	AppleID, Name, Model, Kind, Owner string
	Family                            bool
	Point                             *Point
}

// about is what is sealed for a device.
type about struct {
	Name   string    `json:"name"`
	Model  string    `json:"model"`
	Kind   string    `json:"kind"`
	Owner  string    `json:"owner"`
	Family bool      `json:"family"`
	Since  time.Time `json:"since"`
}

// Store is the history in one file. A connection is made for each operation and
// closed after it.
type Store struct {
	path string
	box  box
}

// writing keeps a deletion from falling between what a write read and what it
// writes; one process at a time uses the file.
var writing sync.Mutex

// Open opens the history, making the file when there is none. ErrOtherKey,
// ErrNewer and ErrDamaged are returned before anything is written.
func Open(path string, key [32]byte) (*Store, error) {
	s, err := newStore(path, key)
	if err != nil {
		return nil, err
	}
	writing.Lock()
	defer writing.Unlock()
	if err := s.ensure(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// Inspect says whether the history can be read, and ErrNone when there is none.
// It changes nothing, beyond taking back what a killed writer left half done.
func Inspect(path string, key [32]byte) error {
	s, err := newStore(path, key)
	if err != nil {
		return err
	}
	has, err := s.check(context.Background())
	if err == nil && !has {
		return ErrNone
	}
	return err
}

// DeleteFile removes all history, whatever key sealed it.
func DeleteFile(path string) error {
	writing.Lock()
	defer writing.Unlock()
	// The journal first: left beside a new file it could be replayed into it.
	for _, p := range []string{path + "-journal", path} {
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.New("the history file could not be removed")
		}
	}
	return nil
}

func newStore(path string, key [32]byte) (*Store, error) {
	b, err := newBox(key)
	if err != nil {
		return nil, err
	}
	return &Store{path: path, box: b}, nil
}

// ensure makes the file and its tables where there are none, and else checks
// that it is one this key and version may write.
func (s *Store) ensure(ctx context.Context) error {
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return errors.New("the history file could not be made")
	}
	_ = f.Close()
	has, err := s.check(ctx)
	if err != nil || has {
		return err
	}
	return s.write(ctx, func(exec sqlitewrite.Exec) error {
		for _, sql := range []string{
			"CREATE TABLE meta(name TEXT PRIMARY KEY, value BLOB)",
			"CREATE TABLE device(id INTEGER PRIMARY KEY AUTOINCREMENT, about BLOB)",
			"CREATE TABLE alias(tag BLOB PRIMARY KEY, device INTEGER)",
			"CREATE TABLE point(id INTEGER PRIMARY KEY, device INTEGER, day INTEGER, sealed BLOB)",
			"CREATE INDEX point_day ON point(device, day)",
			"PRAGMA user_version=1",
		} {
			if err := exec(ctx, sql); err != nil {
				return err
			}
		}
		return exec(ctx, "INSERT INTO meta(name, value) VALUES ('check', ?)", s.box.seal([]byte(checkSentence), "check", 0, 0))
	})
}

// check reports whether there is a history at the path, and why it may not be
// used if it may not. No file, and a file with nothing in it, are no history.
func (s *Store) check(ctx context.Context) (has bool, err error) {
	if _, err := os.Stat(s.path); errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	err = s.read(ctx, func(db *sqlite.DB) error {
		has = false
		var version int64
		if err := one(ctx, db, []any{&version}, "PRAGMA user_version"); err != nil {
			return err
		}
		switch {
		case version > schemaVersion:
			return ErrNewer
		case version == 0:
			var tables int64
			if err := one(ctx, db, []any{&tables}, "SELECT count(*) FROM sqlite_master"); err != nil {
				return err
			}
			if tables != 0 {
				return ErrDamaged
			}
			return nil
		case version != schemaVersion:
			return ErrDamaged
		}
		var blob []byte
		if err := one(ctx, db, []any{&blob}, "SELECT value FROM meta WHERE name = 'check'"); err != nil {
			return err
		}
		plain, err := s.box.open(blob, "check", 0, 0)
		switch {
		case errors.Is(err, ErrNewer):
			return ErrNewer
		case err != nil && len(blob) > 0:
			return ErrOtherKey
		case err != nil || string(plain) != checkSentence:
			return ErrDamaged
		}
		has = true
		return nil
	})
	return has, err
}

// read runs f over a read-only connection. A killed writer leaves a journal
// that such a connection cannot take back, so then the writer is opened once,
// which does, and f is run again.
func (s *Store) read(ctx context.Context, f func(*sqlite.DB) error) error {
	try := func() error {
		db, err := sqlite.Open(s.path)
		if err != nil {
			return err
		}
		defer func() { _ = db.Close() }()
		return f(db)
	}
	err := try()
	// Only SQLite's own failures: a refusal of ours must not lead to a write.
	var se *sqlite.Error
	if errors.As(err, &se) && ctx.Err() == nil {
		if _, serr := os.Stat(s.path + "-journal"); serr == nil && s.recover(ctx) == nil {
			err = try()
		}
	}
	return translate(err)
}

func (s *Store) recover(ctx context.Context) error {
	w, err := sqlitewrite.Open(s.path)
	if err != nil {
		return err
	}
	defer func() { _ = w.Close() }()
	return w.Exec(ctx, "SELECT count(*) FROM sqlite_master")
}

// write runs f in one transaction on a connection of its own.
func (s *Store) write(ctx context.Context, f func(sqlitewrite.Exec) error) error {
	w, err := sqlitewrite.Open(s.path)
	if err != nil {
		return translate(err)
	}
	defer func() { _ = w.Close() }()
	return translate(w.Tx(ctx, f))
}

// translate keeps SQLite's words out of what is passed on.
func translate(err error) error {
	var se *sqlite.Error
	if !errors.As(err, &se) {
		return err
	}
	switch se.Code {
	case 1, 11, 26: // no such table or column, corrupt, not a database
		return ErrDamaged
	}
	return fmt.Errorf("the history could not be read or written (SQLite error %d)", se.Code)
}

// each calls f for every row of a query.
func each(ctx context.Context, db *sqlite.DB, f func(*sqlite.Rows) error, sql string, args ...any) error {
	rows, err := db.Query(ctx, sql, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := f(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// one reads a single row; none is a damaged file.
func one(ctx context.Context, db *sqlite.DB, dest []any, sql string, args ...any) error {
	found := false
	err := each(ctx, db, func(r *sqlite.Rows) error {
		found = true
		return r.Scan(dest...)
	}, sql, args...)
	if err == nil && !found {
		return ErrDamaged
	}
	return err
}

// devices reads every device's sealed row, by row id.
func (s *Store) devices(ctx context.Context, db *sqlite.DB) (ids []int64, all map[int64]about, err error) {
	all = map[int64]about{}
	err = each(ctx, db, func(r *sqlite.Rows) error {
		var id int64
		var blob []byte
		if err := r.Scan(&id, &blob); err != nil {
			return err
		}
		a, err := s.openAbout(id, blob)
		if err != nil {
			return err
		}
		ids, all[id] = append(ids, id), a
		return nil
	}, "SELECT id, about FROM device ORDER BY id")
	return ids, all, err
}

func (s *Store) openAbout(id int64, blob []byte) (about, error) {
	var a about
	plain, err := s.box.open(blob, "about", id, 0)
	if err != nil {
		return a, err
	}
	if json.Unmarshal(plain, &a) != nil {
		return a, ErrDamaged
	}
	return a, nil
}

func (s *Store) sealAbout(id int64, a about) []byte {
	plain, _ := json.Marshal(a) // strings, a bool and a time of this century
	return s.box.seal(plain, "about", id, 0)
}

// Record stores what a check saw, in one transaction, and writes nothing when
// nothing is new. A location is kept only if its time is after the device was
// first seen, after the last one kept, and not ahead of now.
func (s *Store) Record(ctx context.Context, now time.Time, seen []Sighting) (added int, err error) {
	writing.Lock()
	defer writing.Unlock()
	if err := s.ensure(ctx); err != nil {
		return 0, err
	}
	now = now.UTC().Truncate(time.Millisecond)

	type stmt struct {
		sql  string
		args []any
	}
	var plan []stmt
	err = s.read(ctx, func(db *sqlite.DB) error {
		plan, added = nil, 0
		_, known, err := s.devices(ctx, db)
		if err != nil {
			return err
		}
		tags := map[string]int64{}
		err = each(ctx, db, func(r *sqlite.Rows) error {
			var tag []byte
			var id int64
			if err := r.Scan(&tag, &id); err != nil {
				return err
			}
			tags[string(tag)] = id
			return nil
		}, "SELECT tag, device FROM alias")
		if err != nil {
			return err
		}
		var next int64
		if err := one(ctx, db, []any{&next}, "SELECT coalesce(max(seq), 0) FROM sqlite_sequence WHERE name = 'device'"); err != nil {
			return err
		}
		last := map[int64]time.Time{}
		for _, v := range seen {
			// Without an id of its own a device would share another's history.
			if v.AppleID == "" {
				continue
			}
			tag := s.box.tag(v.AppleID)
			id, ok := tags[string(tag)]
			a := about{Name: v.Name, Model: v.Model, Kind: v.Kind, Owner: v.Owner, Family: v.Family}
			if !ok {
				next++
				id, a.Since = next, now
				tags[string(tag)], known[id], last[id] = id, a, time.Time{}
				plan = append(plan,
					stmt{"INSERT INTO device(id, about) VALUES (?, ?)", []any{id, s.sealAbout(id, a)}},
					stmt{"INSERT INTO alias(tag, device) VALUES (?, ?)", []any{tag, id}})
			} else {
				old, found := known[id]
				if !found {
					return ErrDamaged
				}
				if a.Since = old.Since; a != old {
					known[id] = a
					plan = append(plan, stmt{"UPDATE device SET about = ? WHERE id = ?", []any{s.sealAbout(id, a), id}})
				}
			}
			if v.Point == nil || !usable(*v.Point) {
				continue
			}
			p := *v.Point
			p.At = p.At.UTC().Truncate(time.Millisecond)
			if !p.At.After(known[id].Since) || p.At.After(now.Add(ahead)) {
				continue
			}
			before, ok := last[id]
			if !ok {
				err := s.days(ctx, db, id, 0, math.MaxInt32, true, func(day []Point) bool {
					before = day[len(day)-1].At
					return false
				})
				if err != nil {
					return err
				}
				last[id] = before
			}
			if !p.At.After(before) {
				continue
			}
			last[id] = p.At
			d := dayOf(p.At)
			plan = append(plan, stmt{"INSERT INTO point(device, day, sealed) VALUES (?, ?, ?)",
				[]any{id, d, s.box.seal(encodePoint(p), "point", id, d)}})
			added++
		}
		return nil
	})
	if err != nil || len(plan) == 0 {
		return 0, err
	}
	err = s.write(ctx, func(exec sqlitewrite.Exec) error {
		for _, st := range plan {
			if err := exec(ctx, st.sql, st.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return added, nil
}

// Prune removes the points of family devices from before the day of
// familyBefore, and a family device first seen before it that has none left.
// One's own devices are never touched.
func (s *Store) Prune(ctx context.Context, familyBefore time.Time) (removed int, err error) {
	writing.Lock()
	defer writing.Unlock()
	if has, err := s.check(ctx); err != nil || !has {
		return 0, err
	}
	day := dayOf(familyBefore)
	var points, gone []int64 // device ids
	err = s.read(ctx, func(db *sqlite.DB) error {
		points, gone, removed = nil, nil, 0
		ids, all, err := s.devices(ctx, db)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !all[id].Family {
				continue
			}
			var old, total int64
			if err := one(ctx, db, []any{&old, &total}, "SELECT count(CASE WHEN day < ? THEN 1 END), count(*) FROM point WHERE device = ?", day, id); err != nil {
				return err
			}
			if old > 0 {
				points = append(points, id)
				removed += int(old)
			}
			if old == total && all[id].Since.Before(familyBefore) {
				gone = append(gone, id)
			}
		}
		return nil
	})
	if err != nil || len(points)+len(gone) == 0 {
		return 0, err
	}
	err = s.write(ctx, func(exec sqlitewrite.Exec) error {
		for _, id := range points {
			if err := exec(ctx, "DELETE FROM point WHERE device = ? AND day < ?", id, day); err != nil {
				return err
			}
		}
		for _, id := range gone {
			if err := remove(ctx, exec, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

func remove(ctx context.Context, exec sqlitewrite.Exec, id int64) error {
	for _, sql := range []string{
		"DELETE FROM point WHERE device = ?",
		"DELETE FROM alias WHERE device = ?",
		"DELETE FROM device WHERE id = ?",
	} {
		if err := exec(ctx, sql, id); err != nil {
			return err
		}
	}
	return nil
}

// Devices lists the recorded devices, each under the ref of its newest alias.
func (s *Store) Devices(ctx context.Context) ([]Device, error) {
	if has, err := s.check(ctx); err != nil || !has {
		return nil, err
	}
	var out []Device
	err := s.read(ctx, func(db *sqlite.DB) error {
		out = nil
		ids, all, err := s.devices(ctx, db)
		if err != nil {
			return err
		}
		for _, id := range ids {
			var tag []byte
			if err := one(ctx, db, []any{&tag}, "SELECT tag FROM alias WHERE device = ? ORDER BY rowid DESC LIMIT 1", id); err != nil {
				return err
			}
			a := all[id]
			out = append(out, Device{Ref: refOf(tag), Name: a.Name, Model: a.Model, Kind: a.Kind, Owner: a.Owner, Family: a.Family, Since: a.Since})
		}
		return nil
	})
	return out, err
}

// find resolves a ref to the device's row id and what is known of it.
func (s *Store) find(ctx context.Context, db *sqlite.DB, ref string) (id int64, a about, err error) {
	prefix, err := hex.DecodeString(ref)
	if err != nil || len(prefix) != refBytes {
		return 0, a, ErrNoDevice
	}
	var blob []byte
	found := false
	err = each(ctx, db, func(r *sqlite.Rows) error {
		found = true
		return r.Scan(&id, &blob)
	}, "SELECT d.id, d.about FROM alias a JOIN device d ON d.id = a.device WHERE substr(a.tag, 1, 6) = ? LIMIT 1", prefix)
	if err != nil {
		return 0, a, err
	}
	if !found {
		return 0, a, ErrNoDevice
	}
	a, err = s.openAbout(id, blob)
	return id, a, err
}

// Delete removes one device and all that is recorded of it.
func (s *Store) Delete(ctx context.Context, ref string) error {
	writing.Lock()
	defer writing.Unlock()
	has, err := s.check(ctx)
	if err != nil {
		return err
	}
	if !has {
		return ErrNoDevice
	}
	var id int64
	err = s.read(ctx, func(db *sqlite.DB) error {
		id, _, err = s.find(ctx, db, ref)
		return err
	})
	if err != nil {
		return err
	}
	return s.write(ctx, func(exec sqlitewrite.Exec) error { return remove(ctx, exec, id) })
}

// DeleteAll removes every device and gives the space back.
func (s *Store) DeleteAll(ctx context.Context) error {
	writing.Lock()
	defer writing.Unlock()
	if has, err := s.check(ctx); err != nil || !has {
		return err
	}
	// The sequence stays, so that no row id is ever used again.
	err := s.write(ctx, func(exec sqlitewrite.Exec) error {
		for _, sql := range []string{"DELETE FROM point", "DELETE FROM alias", "DELETE FROM device"} {
			if err := exec(ctx, sql); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	w, err := sqlitewrite.Open(s.path)
	if err != nil {
		return translate(err)
	}
	defer func() { _ = w.Close() }()
	return translate(w.Exec(ctx, "VACUUM"))
}
