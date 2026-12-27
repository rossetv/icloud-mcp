package places

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"time"
)

// Spot is what Apple Maps says is at a location. Any part may be empty.
type Spot struct {
	Name   string
	Number string
	Street string
	Town   string
	Areas  []string // areas of interest, such as a park or a station
}

// Words says where a spot is, as a person would, or nothing when there is nothing to say.
func (s Spot) Words() string {
	said := s.Name
	switch {
	case len(s.Areas) > 0:
		said = s.Areas[0]
	case s.Street != "":
		said = strings.TrimSpace(s.Number + " " + s.Street)
	}
	switch {
	case said == "":
		return s.Town
	case s.Town == "" || slices.Equal(words(said), words(s.Town)):
		return said
	}
	return said + ", " + s.Town
}

// Reverse returns what is at a location. The spot is empty when Apple Maps has nothing there.
func Reverse(ctx context.Context, latitude, longitude float64) (Spot, error) {
	return reverse(ctx, latitude, longitude, maxWait)
}

func reverse(ctx context.Context, latitude, longitude float64, limit time.Duration) (Spot, error) {
	raw, err := wait(ctx, func() string { return nativeReverse(latitude, longitude, limit) })
	if err != nil {
		return Spot{}, err
	}
	return decodeSpot(raw)
}

// lastSpot is when Apple Maps last answered what is at a location.
var lastSpot atomic.Pointer[time.Time]

func decodeSpot(raw string) (Spot, error) {
	var r struct {
		Spot  *Spot
		Error string
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Spot == nil {
		// Apple gives one error for too many lookups and for no network.
		if last := lastSpot.Load(); r.Error == "network" && last != nil && time.Since(*last) < time.Minute {
			return Spot{}, ErrBusy
		}
		return Spot{}, ErrUnreachable
	}
	now := time.Now()
	lastSpot.Store(&now)
	return *r.Spot, nil
}
