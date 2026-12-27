package history

import (
	"testing"
	"time"
)

// Two places about 11 km apart.
const home, away = 10.0, 10.1

func TestAnEveningStayHasItsTimes(t *testing.T) {
	s := track(t,
		fix(at(19, 40), home, 20), fix(at(20, 10), home, 20), fix(at(20, 40), home+0.0002, 20),
		fix(at(21, 10), home, 20), fix(at(22, 40), home, 20), fix(at(23, 15), home, 20))
	tl := timeline(t, s, at(18, 0), at(23, 59).Add(2*time.Hour))
	wantShape(t, tl, "noRecord 18:00-19:40, stay 19:40-23:15, noRecord 23:15-01:59")
	stay := tl.Parts[1]
	if stay.Latitude < home || stay.Latitude > home+0.0001 || stay.Longitude != 20 || stay.Accuracy != 20 {
		t.Fatalf("%+v", stay)
	}
	if !tl.Since.Equal(noon.AddDate(0, 0, -2)) {
		t.Fatal(tl.Since)
	}
}

func TestTwoStaysAndAJourney(t *testing.T) {
	s := track(t,
		fix(at(9, 0), home, 20), fix(at(9, 30), home, 20), fix(at(10, 0), home, 20),
		fix(at(10, 10), home+0.01, 20), fix(at(10, 20), home+0.03, 20), fix(at(10, 30), home+0.05, 20),
		fix(at(10, 40), home+0.07, 20), fix(at(10, 50), home+0.09, 20),
		fix(at(11, 0), away, 20), fix(at(11, 30), away, 20))
	wantShape(t, timeline(t, s, at(9, 0), at(11, 30)), "stay 09:00-10:00, moving 10:00-11:00, stay 11:00-11:30")
}

func TestAPointWithNoOtherNearInTimeIsSeenAmidTheMoves(t *testing.T) {
	s := track(t,
		fix(at(19, 0), home, 20), fix(at(19, 30), home, 20), fix(at(20, 0), home, 20),
		fix(at(20, 30), home+0.05, 20),
		fix(at(21, 0), away, 20), fix(at(21, 30), away, 20),
		fix(at(22, 0), home+0.05, 20))
	tl := timeline(t, s, at(19, 0), at(22, 0))
	wantShape(t, tl, "stay 19:00-20:00, moving 20:00-20:30, seen 20:30-20:30, moving 20:30-21:00, "+
		"stay 21:00-21:30, moving 21:30-22:00, seen 22:00-22:00")
	if tl.Parts[2].Latitude != home+0.05 {
		t.Fatal(tl.Parts[2])
	}
}

func TestAStayBeginsAmongPointsTooShortToBeOne(t *testing.T) {
	// The first point is on the way, near enough to the second to have been grouped with it.
	s := track(t, fix(at(9, 0), home, 20), fix(at(9, 5), home+0.0012, 20), fix(at(9, 9), home+0.0024, 20), fix(at(9, 30), home+0.0024, 20))
	wantShape(t, timeline(t, s, at(9, 0), at(9, 30)), "moving 09:00-09:05, stay 09:05-09:30")
}

func TestAWildPointDoesNotCutAStay(t *testing.T) {
	wild := func(minute int, accuracy float64) *Point {
		p := fix(at(9, minute), away, 20)
		p.Accuracy = accuracy
		return p
	}
	s := track(t, fix(at(9, 0), home, 20), fix(at(9, 10), home, 20), wild(20, 500), fix(at(9, 30), home, 20), wild(40, 1500), fix(at(9, 50), home, 20))
	wantShape(t, timeline(t, s, at(9, 0), at(9, 50)), "stay 09:00-09:50")
}

func TestAVaguePointThatDoesNotComeBackIsAJourney(t *testing.T) {
	p := fix(at(9, 30), away, 20)
	p.Accuracy = 500
	s := track(t, fix(at(9, 0), home, 20), fix(at(9, 20), home, 20), p)
	wantShape(t, timeline(t, s, at(9, 0), at(9, 30)), "stay 09:00-09:20, moving 09:20-09:30")
}

func TestAGapInTheMiddleAndAtEachEndIsSaid(t *testing.T) {
	s := track(t,
		fix(at(10, 0), home, 20), fix(at(10, 20), home, 20),
		fix(at(14, 0), home, 20), fix(at(14, 20), home, 20))
	wantShape(t, timeline(t, s, at(8, 0), at(18, 0)),
		"noRecord 08:00-10:00, stay 10:00-10:20, noRecord 10:20-14:00, stay 14:00-14:20, noRecord 14:20-18:00")
	// Nearer than a gap at each end: the period ends at the last point.
	wantShape(t, timeline(t, s, at(14, 5), at(15, 0)), "stay 14:05-14:20")
}

func TestAStayIsSeenWholeAcrossMidnightAndCutToThePeriod(t *testing.T) {
	next := func(h, m int) time.Time { return at(h, m).AddDate(0, 0, 1) }
	s := track(t, fix(at(23, 0), home, 20), fix(at(23, 30), home, 20), fix(next(0, 0), home, 20), fix(next(0, 30), home, 20))
	wantShape(t, timeline(t, s, at(23, 45), next(3, 0)), "stay 23:45-00:30, noRecord 00:30-03:00")
}

func TestALonePointIsSeen(t *testing.T) {
	s := track(t, fix(at(12, 0), home, 20))
	tl := timeline(t, s, at(8, 0), at(16, 0))
	wantShape(t, tl, "noRecord 08:00-12:00, seen 12:00-12:00, noRecord 12:00-16:00")
	if tl.Parts[1].Latitude != home {
		t.Fatal(tl.Parts[1])
	}
}

func TestAPeriodBeforeTheRecordBeganIsNoRecord(t *testing.T) {
	s := track(t)
	tl := timeline(t, s, at(8, 0).AddDate(-1, 0, 0), at(9, 0).AddDate(-1, 0, 0))
	wantShape(t, tl, "noRecord 08:00-09:00")
	if !tl.Since.Equal(noon.AddDate(0, 0, -2)) {
		t.Fatal(tl.Since)
	}
}

func TestLastVisitIsTheNewestRunNearThePlace(t *testing.T) {
	s := track(t,
		fix(at(8, 0), home, 20), fix(at(8, 30), home, 20), // an earlier visit
		fix(at(9, 0), away, 20),
		fix(at(10, 0), home, 20), fix(at(10, 30), home+0.001, 20), fix(at(11, 0), home, 20),
		fix(at(12, 0), away, 20))
	v, err := s.LastVisit(ctx, samRef, home, 20, 50)
	if err != nil || !v.Found || v.Seen || v.Latest || !v.From.Equal(at(10, 0)) || !v.To.Equal(at(11, 0)) || v.Since.IsZero() {
		t.Fatalf("%+v %v", v, err)
	}
	v, err = s.LastVisit(ctx, samRef, away, 20, 50)
	if err != nil || !v.Found || !v.Seen || !v.Latest || !v.From.Equal(at(12, 0)) || v.Latitude != away {
		t.Fatalf("%+v %v", v, err)
	}
	v, err = s.LastVisit(ctx, samRef, 50, 60, 500)
	if err != nil || v.Found || v.Since.IsZero() {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestLastVisitEndsARunAtAGapAndAcrossDays(t *testing.T) {
	yesterday := func(h, m int) time.Time { return at(h, m).AddDate(0, 0, -1) }
	s := track(t, fix(yesterday(22, 0), home, 20), fix(yesterday(23, 30), home, 20), fix(at(0, 30), home, 20), fix(at(9, 0), away, 20))
	v, err := s.LastVisit(ctx, samRef, home, 20, 150)
	if err != nil || !v.From.Equal(yesterday(22, 0)) || !v.To.Equal(at(0, 30)) {
		t.Fatalf("%+v %v", v, err)
	}
	s = track(t, fix(at(8, 0), home, 20), fix(at(11, 0), home, 20))
	v, err = s.LastVisit(ctx, samRef, home, 20, 150)
	if err != nil || !v.Seen || !v.From.Equal(at(11, 0)) {
		t.Fatalf("%+v %v", v, err)
	}
}

func TestAStayIsNotStretchedBackOverAStretchWithNoPoint(t *testing.T) {
	s := track(t, fix(at(13, 0).AddDate(0, 0, -2), away, 20), fix(at(10, 0), home, 20), fix(at(10, 30), home, 20))
	wantShape(t, timeline(t, s, at(9, 0), at(9, 30)), "noRecord 09:00-09:30")
	wantShape(t, timeline(t, s, at(9, 0), at(10, 30)), "noRecord 09:00-10:00, stay 10:00-10:30")
}

func TestAPeriodAfterTheNewestPointIsNoRecord(t *testing.T) {
	s := track(t, fix(at(8, 0), home, 20), fix(at(8, 30), home, 20))
	wantShape(t, timeline(t, s, at(9, 0), at(9, 30)), "noRecord 09:00-09:30")
}

func TestAPastPeriodSaysThatNothingWasRecordedAfterTheLastPoint(t *testing.T) {
	s := track(t, fix(at(21, 0), home, 20), fix(at(22, 0), home, 20))
	tl, err := s.Timeline(ctx, samRef, at(21, 0), at(23, 25), at(23, 25).AddDate(0, 0, 1))
	if err != nil {
		t.Fatal(err)
	}
	wantShape(t, tl, "stay 21:00-22:00, noRecord 22:00-23:25")
	// Asked while the recording may still be going on, the period ends at the last point.
	wantShape(t, timeline(t, s, at(21, 0), at(22, 45)), "stay 21:00-22:00")
}

func TestOneVaguePointNearThePlaceIsNotTheLastVisit(t *testing.T) {
	vaguely := func(p *Point) *Point { p.Accuracy = 800; return p }
	s := track(t,
		fix(at(8, 0), home, 20), fix(at(8, 30), home, 20),
		fix(at(9, 0), away, 20),
		vaguely(fix(at(11, 0), home+0.003, 20)),
		fix(at(14, 0), away, 20))
	v, err := s.LastVisit(ctx, samRef, home, 20, 150)
	if err != nil || !v.Found || v.Latest || !v.From.Equal(at(8, 0)) || !v.To.Equal(at(8, 30)) {
		t.Fatalf("the earlier visit: %+v %v", v, err)
	}
	s = track(t, vaguely(fix(at(11, 0), home, 20)))
	if v, err = s.LastVisit(ctx, samRef, home, 20, 150); err != nil || v.Found || !v.To.IsZero() || v.Since.IsZero() {
		t.Fatalf("alone: %+v %v", v, err)
	}
	s = track(t, fix(at(10, 30), home, 20), vaguely(fix(at(11, 0), home, 20)))
	if v, err = s.LastVisit(ctx, samRef, home, 20, 150); err != nil || !v.Latest || !v.From.Equal(at(10, 30)) || !v.To.Equal(at(11, 0)) {
		t.Fatalf("with an accurate one: %+v %v", v, err)
	}
}
