package history

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
)

const (
	stayRadius = 150.0 // metres
	stayMin    = 10 * time.Minute
	GapMax     = 90 * time.Minute // three missed half-hourly requests

	accuracyBonus = 350.0  // metres; the most a point's accuracy widens a place
	vague         = 200.0  // metres; a point worse than this may be a wild one
	useless       = 1000.0 // metres; a point worse than this says nothing
)

// Timeline is where a device was over a period, and when its record begins.
type Timeline struct {
	Since time.Time
	Parts []Part
}

// Part is a stretch of a Timeline: stay, seen, moving or noRecord. Only stay
// and seen have a location.
type Part struct {
	Kind                          string
	From, To                      time.Time
	Latitude, Longitude, Accuracy float64
}

// Visit is the last time a device was near a place.
type Visit struct {
	Found, Seen, Latest           bool
	From, To, Since               time.Time
	Latitude, Longitude, Accuracy float64
}

// days calls f with the points of one day at a time, in order of time, newest
// day first if asked, until f says to stop. Only one day is held.
func (s *Store) days(ctx context.Context, db *sqlite.DB, id, from, to int64, newestFirst bool, f func([]Point) bool) error {
	sql := "SELECT day, sealed FROM point WHERE device = ? AND day BETWEEN ? AND ? ORDER BY day, id"
	if newestFirst {
		sql = "SELECT day, sealed FROM point WHERE device = ? AND day BETWEEN ? AND ? ORDER BY day DESC, id DESC"
	}
	rows, err := db.Query(ctx, sql, id, from, to)
	if err != nil {
		return err
	}
	defer rows.Close()
	var held []Point
	var current int64
	flush := func() bool {
		slices.SortFunc(held, func(a, b Point) int { return a.At.Compare(b.At) })
		return len(held) == 0 || f(held)
	}
	for rows.Next() {
		var day int64
		var blob []byte
		if err := rows.Scan(&day, &blob); err != nil {
			return err
		}
		if day != current {
			if !flush() {
				return nil
			}
			held, current = held[:0], day
		}
		plain, err := s.box.open(blob, "point", id, day)
		if err != nil {
			return err
		}
		p, err := decodePoint(plain)
		if err != nil {
			return err
		}
		held = append(held, p)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	flush()
	return nil
}

// metres is the distance between two locations over the globe.
func metres(lat1, lon1, lat2, lon2 float64) float64 {
	const radians = math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*radians/2), 2) +
		math.Cos(lat1*radians)*math.Cos(lat2*radians)*math.Pow(math.Sin((lon2-lon1)*radians/2), 2)
	return 2 * 6371000 * math.Asin(min(1, math.Sqrt(a)))
}

// middle is the mean of points, weighted to the accurate ones.
type middle struct {
	lat, lon            float64 // of the first point
	dlat, dlon, weights float64
	best                float64
}

func (m *middle) add(p Point) {
	if m.weights == 0 {
		m.lat, m.lon, m.best = p.Latitude, p.Longitude, p.Accuracy
	}
	w := 1 / math.Pow(max(p.Accuracy, 10), 2)
	m.weights += w
	m.dlat += w * (p.Latitude - m.lat)
	// The short way round, so that a place on the date line stays there.
	m.dlon += w * math.Remainder(p.Longitude-m.lon, 360)
	m.best = min(m.best, p.Accuracy)
}

func (m *middle) at() (lat, lon float64) {
	return m.lat + m.dlat/m.weights, math.Remainder(m.lon+m.dlon/m.weights, 360)
}

// builder turns points, fed in order of time, into parts. Parts with no more
// than GapMax between their points make a chain; between chains is noRecord.
type builder struct {
	// The stay that may be growing. Its points are held only until it is long
	// enough to be one.
	mid         middle
	first, last time.Time
	young       []Point
	wild        *Point // waits for the next point to say whether it is one

	open     bool      // a chain is being built
	done     time.Time // the parts reach this far
	chainEnd time.Time // the newest point placed

	parts []Part
}

func (b *builder) near(p Point) bool {
	lat, lon := b.mid.at()
	return metres(lat, lon, p.Latitude, p.Longitude) <= min(stayRadius+p.Accuracy, accuracyBonus)
}

func (b *builder) joins(p Point) bool { return p.At.Sub(b.last) <= GapMax && b.near(p) }

func (b *builder) add(p Point) {
	if p.Accuracy > useless {
		return
	}
	if w := b.wild; w != nil {
		b.wild = nil
		if !b.joins(p) {
			b.feed(*w)
		}
	}
	if p.Accuracy > vague && b.mid.weights > 0 && !b.near(p) {
		b.wild = &p
		return
	}
	b.feed(p)
}

func (b *builder) feed(p Point) {
	for b.mid.weights > 0 && !b.joins(p) {
		b.close(&p)
	}
	if b.mid.weights == 0 {
		b.first = p.At
	}
	b.mid.add(p)
	b.last = p.At
	if b.last.Sub(b.first) >= stayMin {
		b.young = nil
		return
	}
	b.young = append(b.young, p)
}

// close ends the growing stay. One too short to be a stay gives up its first
// point, and the others are tried again: a stay may begin among them. next is
// the point that ended it, if one did.
func (b *builder) close(next *Point) {
	mid, young, first, last := b.mid, b.young, b.first, b.last
	b.mid, b.young = middle{}, nil
	if last.Sub(first) >= stayMin {
		lat, lon := mid.at()
		b.link(first)
		b.place(Part{Kind: "stay", From: first, To: last, Latitude: lat, Longitude: lon, Accuracy: mid.best})
		return
	}
	p := young[0]
	// With no other point near it in time, this one is all that is known of
	// where it was: it is listed, not taken into a move.
	alone := !b.open || p.At.Sub(b.chainEnd) > stayMin
	if len(young) > 1 {
		next = &young[1]
	}
	alone = alone && (next == nil || next.At.Sub(p.At) > stayMin)
	b.link(p.At)
	b.chainEnd = p.At
	if alone {
		b.place(Part{Kind: "seen", From: p.At, To: p.At, Latitude: p.Latitude, Longitude: p.Longitude, Accuracy: p.Accuracy})
	}
	for _, p := range young[1:] {
		b.feed(p)
	}
}

// place adds a part that has a location, after a move if it begins later than
// the parts reach.
func (b *builder) place(p Part) {
	if p.From.After(b.done) {
		b.parts = append(b.parts, Part{Kind: "moving", From: b.done, To: p.From})
	}
	b.parts = append(b.parts, p)
	b.done, b.chainEnd = p.To, p.To
}

// link starts a new chain when at is too long after the last one.
func (b *builder) link(at time.Time) {
	if b.open && at.Sub(b.chainEnd) <= GapMax {
		return
	}
	if b.open {
		b.endChain()
		b.parts = append(b.parts, Part{Kind: "noRecord", From: b.chainEnd, To: at})
	}
	b.open, b.done, b.chainEnd = true, at, at
}

func (b *builder) endChain() {
	if b.chainEnd.After(b.done) {
		b.parts = append(b.parts, Part{Kind: "moving", From: b.done, To: b.chainEnd})
	}
}

// finish gives the parts that cover from to to.
func (b *builder) finish(from, to, now time.Time) []Part {
	if b.wild != nil {
		w := *b.wild
		b.wild = nil
		b.feed(w)
	}
	for b.mid.weights > 0 {
		b.close(nil)
	}
	if !b.open {
		return []Part{{Kind: "noRecord", From: from, To: to}}
	}
	b.endChain()
	parts := b.parts
	// The points loaded begin a day before from, so nothing says where the
	// device was before the first of them.
	if start := parts[0].From; start.After(from) {
		parts = slices.Insert(parts, 0, Part{Kind: "noRecord", From: from, To: start})
	}
	// A period that reaches less than GapMax past a newest point that recent may
	// still be recording: it ends there.
	if end := b.chainEnd; end.Before(from) || to.Sub(end) >= GapMax || to.Sub(end) > stayMin && now.Sub(end) >= GapMax {
		parts = append(parts, Part{Kind: "noRecord", From: end, To: to})
	}
	var cut []Part
	for _, p := range parts {
		if p.From.Before(from) {
			p.From = from
		}
		if p.To.After(to) {
			p.To = to
		}
		if p.To.After(p.From) || p.Kind == "seen" && p.To.Equal(p.From) {
			cut = append(cut, p)
		}
	}
	return cut
}

// Timeline says where the device was between from and to. The parts cover the
// period in order without overlap. now tells a period that has just ended from a past one.
func (s *Store) Timeline(ctx context.Context, ref string, from, to, now time.Time) (Timeline, error) {
	using.Lock()
	defer using.Unlock()
	var t Timeline
	has, err := s.check(ctx)
	if err != nil {
		return t, err
	}
	if !has {
		return t, ErrNoDevice
	}
	err = s.read(ctx, func(db *sqlite.DB) error {
		id, a, err := s.find(ctx, db, ref)
		if err != nil {
			return err
		}
		t = Timeline{Since: a.Since}
		if !to.After(from) {
			return nil
		}
		var b builder
		// A day either side, so that a stay is seen whole.
		err = s.days(ctx, db, id, dayOf(from.Add(-24*time.Hour)), dayOf(to.Add(24*time.Hour)), false, func(day []Point) bool {
			for _, p := range day {
				if !p.At.Before(from.Add(-24*time.Hour)) && !p.At.After(to.Add(24*time.Hour)) {
					b.add(p)
				}
			}
			return true
		})
		if err != nil {
			return err
		}
		t.Parts = b.finish(from, to, now)
		return nil
	})
	if err != nil {
		return Timeline{}, err
	}
	return t, nil
}

// LastVisit finds the newest run of points within radius metres of the place.
func (s *Store) LastVisit(ctx context.Context, ref string, lat, lon, radius float64) (Visit, error) {
	using.Lock()
	defer using.Unlock()
	var v Visit
	has, err := s.check(ctx)
	if err != nil {
		return v, err
	}
	if !has {
		return v, ErrNoDevice
	}
	radius = max(radius, stayRadius)
	err = s.read(ctx, func(db *sqlite.DB) error {
		id, a, err := s.find(ctx, db, ref)
		if err != nil {
			return err
		}
		v = Visit{Since: a.Since}
		var mid middle
		points, elsewhere := 0, false
		// One vague point with no other in its run does not make a visit: it is
		// forgotten, and the search goes on.
		lone := func() bool { return points == 1 && mid.best > vague }
		forget := func() { v, mid, points = Visit{Since: a.Since}, middle{}, 0 }
		err = s.days(ctx, db, id, 0, math.MaxInt32, true, func(day []Point) bool {
			for _, p := range slices.Backward(day) {
				if p.Accuracy > useless {
					continue
				}
				if v.Found && v.From.Sub(p.At) > GapMax {
					if !lone() {
						return false
					}
					forget()
				}
				if metres(lat, lon, p.Latitude, p.Longitude) > radius+min(p.Accuracy, accuracyBonus) {
					// A vague point amid the visit may be a wild one.
					if v.Found && p.Accuracy <= vague {
						if !lone() {
							return false
						}
						forget()
					}
					elsewhere = elsewhere || !v.Found
					continue
				}
				if !v.Found {
					v.Found, v.Latest, v.To = true, !elsewhere, p.At
				}
				v.From = p.At
				mid.add(p)
				points++
			}
			return true
		})
		if err != nil {
			return err
		}
		if lone() {
			forget()
		}
		if v.Found {
			v.Seen = points == 1
			v.Latitude, v.Longitude = mid.at()
			v.Accuracy = mid.best
		}
		return nil
	})
	if err != nil {
		return Visit{}, err
	}
	return v, nil
}
