package eventkit

import (
	"slices"
	"strconv"
	"strings"
	"time"
)

// Recurrence repeats an event or a reminder: daily, weekly, monthly or yearly, every
// Interval, ending after Count times, at Until or with LastDay. Weekdays are words
// such as "monday" or, by month or year, "last friday"; the numbers count from the
// end when negative. WeeksOfYear is only read: EventKit finds no next time for it.
type Recurrence struct {
	Frequency    string     `json:"frequency"`
	Interval     int        `json:"interval"`
	Count        int        `json:"count,omitempty"`
	Until        *time.Time `json:"until,omitempty"`
	Weekdays     []string   `json:"weekdays,omitempty"`
	MonthDays    []int      `json:"monthDays,omitempty"`
	Months       []int      `json:"months,omitempty"`
	WeeksOfYear  []int      `json:"weeksOfYear,omitempty"`
	DaysOfYear   []int      `json:"daysOfYear,omitempty"`
	SetPositions []int      `json:"setPositions,omitempty"`
	LastDay      When       `json:"-"` // on the clock of what repeats; not with Until or Count
}

// wireDay is a weekday, 1 for Sunday, and which one of the month or year; 0 is every one.
type wireDay struct {
	Day  int `json:"day"`
	Week int `json:"week"`
}

type wireRecurrence struct {
	Recurrence
	Days    []wireDay `json:"days,omitempty"`
	LastDay When      `json:"lastDay,omitempty"`
}

var ordinals = []string{"every", "first", "second", "third", "fourth", "fifth"}

func parseWeekday(s string) (wireDay, bool) {
	words := strings.Fields(strings.ToLower(s))
	var d wireDay
	if len(words) == 0 || len(words) > 2 {
		return d, false
	}
	name := words[len(words)-1]
	for day := time.Sunday; day <= time.Saturday; day++ {
		if full := strings.ToLower(day.String()); len(name) >= 3 && strings.HasPrefix(full, name) {
			d.Day = int(day) + 1
		}
	}
	if len(words) == 1 {
		return d, d.Day != 0
	}
	if words[0] == "last" {
		d.Week = -1
	} else if i := slices.Index(ordinals, words[0]); i > 0 {
		d.Week = i
	} else {
		d.Week, _ = strconv.Atoi(strings.TrimRight(words[0], "stndrh"))
	}
	return d, d.Day != 0 && d.Week != 0
}

func (d wireDay) String() string {
	name := strings.ToLower(time.Weekday(d.Day - 1).String())
	switch {
	case d.Week == 0:
		return name
	case d.Week == -1:
		return "last " + name
	case d.Week > 0 && d.Week < len(ordinals):
		return ordinals[d.Week] + " " + name
	}
	return strconv.Itoa(d.Week) + " " + name
}

// within reports whether every number is 1 to limit, or -limit to -1 when they may count from the end.
func within(ns []int, limit int, fromEnd bool) bool {
	return !slices.ContainsFunc(ns, func(n int) bool {
		if fromEnd && n < 0 {
			n = -n
		}
		return n < 1 || n > limit
	})
}

// wire checks what EventKit would ignore without a word, or raise an exception for.
func (r *Recurrence) wire() (*wireRecurrence, error) {
	if r == nil {
		return nil, nil
	}
	out := &wireRecurrence{Recurrence: *r}
	out.Weekdays, out.Frequency = nil, strings.ToLower(r.Frequency)
	every := out.Frequency
	switch {
	case !slices.Contains([]string{"daily", "weekly", "monthly", "yearly"}, every):
		return nil, Invalid("recurrence must be daily, weekly, monthly or yearly")
	case r.Interval < 0 || r.Interval > maxInterval:
		return nil, Invalid("recurrence interval must be 1 to 999")
	case r.Count > maxCount:
		return nil, Invalid("recurrence count must be at most 1000")
	case r.Count < 0 || r.Count > 0 && r.Until != nil:
		return nil, Invalid("recurrence takes a count or an end date, not both")
	}
	out.Interval = max(r.Interval, 1)
	if r.Until != nil {
		out.Until = ptr(r.Until.UTC().Truncate(time.Second))
	}
	if r.LastDay != "" {
		var err error
		if out.LastDay, err = r.LastDay.wire("until", ""); err != nil || !out.LastDay.AllDay() || r.Count > 0 || r.Until != nil {
			return nil, Invalid("until must be a day like 2026-12-31 or a time with a zone, and not with count")
		}
	}
	for _, s := range r.Weekdays {
		d, ok := parseWeekday(s)
		week := max(d.Week, -d.Week)
		switch {
		case !ok:
			return nil, Invalid(`weekdays must be days like "monday" or, by month or year, "last friday" or "second tuesday"`)
		case every == "weekly" && week != 0:
			return nil, Invalid(`a weekday with a position, like "last friday", needs monthly or yearly`)
		case week > 5:
			return nil, Invalid("a month has at most 5 of a weekday")
		}
		out.Days = append(out.Days, d)
	}
	switch {
	case every == "daily" && len(r.Weekdays) > 0:
		return nil, Invalid("weekdays do not go with daily: for chosen days of the week use weekly")
	case every != "monthly" && len(r.MonthDays) > 0:
		return nil, Invalid("monthDays goes with monthly only; a yearly repeat falls on the date it starts")
	case len(r.WeeksOfYear) > 0:
		return nil, Invalid("macOS never brings back a repeat by the week of the year: use months with weekdays, or daysOfYear")
	case every != "yearly" && len(r.Months)+len(r.DaysOfYear) > 0:
		return nil, Invalid("months and daysOfYear go with yearly only")
	case every == "yearly" && len(r.Weekdays) > 0 && len(r.Months) == 0:
		return nil, Invalid(`yearly weekdays need months, like "last friday" with months [3]`)
	case len(r.DaysOfYear) > 0 && len(r.Weekdays)+len(r.Months) > 0:
		return nil, Invalid("daysOfYear does not go with weekdays or months")
	case !within(r.MonthDays, 31, true):
		return nil, Invalid("monthDays must be 1 to 31, or -1 to -31 from the end")
	case !within(r.Months, 12, false):
		return nil, Invalid("months must be 1 to 12")
	case !within(r.DaysOfYear, 366, true), !within(r.SetPositions, 366, true):
		return nil, Invalid("daysOfYear and setPositions must be 1 to 366, or -1 to -366 from the end")
	case len(r.SetPositions) > 0 && len(r.Weekdays)+len(r.MonthDays)+len(r.Months)+len(r.DaysOfYear) == 0:
		return nil, Invalid("setPositions picks from the other days given, so it needs some, like weekdays")
	}
	return out, nil
}

func (w wireRecurrence) recurrence(zone *time.Location) Recurrence {
	r := w.Recurrence
	if r.Until != nil {
		r.Until = ptr(r.Until.In(zone))
	}
	for _, d := range w.Days {
		r.Weekdays = append(r.Weekdays, d.String())
	}
	return r
}
