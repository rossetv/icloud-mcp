// Package places finds the coordinates of an address or of a place by its name,
// with Apple Maps. The text looked up goes to Apple.
package places

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// maxWait bounds one lookup, which mostly takes under a second.
const maxWait = 10 * time.Second

// The ways a lookup fails.
var (
	ErrBusy        = errors.New("too many lookups in a short time")
	ErrUnreachable = errors.New("apple maps did not answer")
)

// Place is one match.
type Place struct {
	Name      string  `json:"name"`
	Address   string  `json:"address"`
	Latitude  float64 `json:"latitude"`
	Longitude float64 `json:"longitude"`
	Radius    float64 `json:"radius"` // metres from the middle to the edge
	// What tells an exact match from a vague one.
	Interest   bool   `json:"interest"` // a shop, a park or the like, not an address or a town
	Number     string `json:"number"`
	Town       string `json:"town"`
	PostalCode string `json:"postalCode"`
	Region     string `json:"region"`
}

// Find returns what Apple Maps has for an address or a name, the best first.
func Find(ctx context.Context, query string) ([]Place, error) {
	return find(ctx, query, maxWait)
}

func find(ctx context.Context, query string, limit time.Duration) ([]Place, error) {
	answer := make(chan string, 1)
	go func() { answer <- nativeFind(strings.Join(strings.Fields(query), " "), limit) }()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case raw := <-answer:
		return decode(raw)
	}
}

func decode(raw string) ([]Place, error) {
	var r struct {
		Places []Place
		Error  string
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil || r.Error != "" {
		if r.Error == "busy" {
			return nil, ErrBusy
		}
		return nil, ErrUnreachable
	}
	return r.Places, nil
}

// Sure returns the place meant by query when there is no doubt: the only match,
// a building or a place with a name and not a street or a town, that has every
// word of the query. Apple Maps answers nearly anything with its best guess.
func Sure(query string, found []Place) (Place, bool) {
	if len(found) != 1 {
		return Place{}, false
	}
	p, asked := found[0], words(query)
	has := words(strings.Join([]string{p.Name, p.Address, p.Region}, " "))
	for _, w := range asked {
		if !slices.Contains(small, w) && !slices.ContainsFunc(has, func(h string) bool { return same(w, h) }) {
			return Place{}, false
		}
	}
	// The same street and number are in many towns, so an address has to name its own.
	named := func(place string) bool {
		return slices.ContainsFunc(words(place), func(w string) bool { return len(w) > 2 && slices.Contains(asked, w) })
	}
	return p, len(asked) > 0 && (p.Interest || p.Number != "" && (named(p.Town) || named(p.PostalCode)))
}

// small words say nothing about a place.
var small = []string{"the", "a", "of", "in", "at", "on", "and"}

// words splits text into lower-case words without accents. The initials of a
// country of several words count too, as people write UK and USA.
func words(s string) []string {
	s = strings.NewReplacer("United Kingdom", "United Kingdom UK", "United States", "United States USA").Replace(s)
	plain := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
	return strings.FieldsFunc(plain, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

// same reports whether two words are one, or one shortens the other, as rd does
// road. A number has no short form.
func same(a, b string) bool {
	if a == b {
		return true
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(a) < 2 || strings.ContainsFunc(a+b, unicode.IsDigit) || a[0] != b[0] {
		return false
	}
	rest := []rune(b)
	for _, r := range a {
		i := slices.Index(rest, r)
		if i < 0 {
			return false
		}
		rest = rest[i+1:]
	}
	return true
}
