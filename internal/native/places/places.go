// Package places finds the coordinates of an address or of a place by its name,
// and the words for a location, with Apple Maps. What is looked up goes to Apple.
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
	Interest   bool     `json:"interest"` // a shop, a park or the like, not an address or a town
	Number     string   `json:"number"`
	Town       string   `json:"town"`
	PostalCode string   `json:"postalCode"`
	Regions    []string `json:"regions"` // from the part of a town up to the country
}

// Find returns what Apple Maps has for an address or a name, the best first.
func Find(ctx context.Context, query string) ([]Place, error) {
	return find(ctx, query, maxWait)
}

func find(ctx context.Context, query string, limit time.Duration) ([]Place, error) {
	raw, err := wait(ctx, func() string { return nativeFind(strings.Join(strings.Fields(query), " "), limit) })
	if err != nil {
		return nil, err
	}
	return decode(raw)
}

// wait returns what lookup returns, unless ctx ends first.
func wait(ctx context.Context, lookup func() string) (string, error) {
	answer := make(chan string, 1)
	go func() { answer <- lookup() }()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case raw := <-answer:
		return raw, nil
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

// bigRadius is the size in metres from which a place, such as a park or an
// airport, is known by its region or country, and not only by its town.
const bigRadius = 200

// Sure returns the place meant by query when there is no doubt, since Apple Maps
// answers nearly anything with its best guess: the only match, a building or a
// place with a name, that has every word of the query. The query has to say where
// it is too, as there is a Hyde Park and a 10 High Street in many towns.
func Sure(query string, found []Place) (Place, bool) {
	if len(found) != 1 {
		return Place{}, false
	}
	p, asked := found[0], words(query)
	has := words(strings.Join(append([]string{p.Name, p.Address, p.Town}, p.Regions...), " "))
	for _, r := range p.Regions {
		has = append(has, words(countries[r])...)
	}
	for _, w := range asked {
		if !slices.Contains(small, w) && !slices.ContainsFunc(has, func(h string) bool { return same(w, h) }) {
			return Place{}, false
		}
	}
	exact := p.Name
	if !p.Interest {
		exact += " " + p.Number
	}
	for _, w := range words(exact) {
		if hasDigit(w) && !slices.Contains(asked, w) { // a house nobody gave the number of
			return Place{}, false
		}
	}
	if !p.Interest { // London Road does not say that it is in London
		query = without(query, words(p.Name))
	}
	where := says(query, p.Town, true) || says(query, p.PostalCode, false) ||
		p.Radius >= bigRadius && slices.ContainsFunc(p.Regions, func(r string) bool { return says(query, r, true) })
	return p, where && (p.Interest || p.Number != "")
}

// without takes each of the given words out of query once.
func without(query string, gone []string) string {
	rest := strings.FieldsFunc(norm.NFC.String(query), notWord)
	for _, g := range gone {
		if i := slices.IndexFunc(rest, func(w string) bool { return same(strings.Join(words(w), ""), g) }); i >= 0 {
			rest = slices.Delete(rest, i, i+1)
		}
	}
	return strings.Join(rest, " ")
}

// says reports whether query names a town, a region or a postal code. A short code
// such as NY has to be in capitals, since in small letters it may be a word.
func says(query, part string, name bool) bool {
	if short := countries[part]; short != "" && says(query, short, name) {
		return true
	}
	if len(part) <= 3 && part == strings.ToUpper(part) {
		return part != "" && slices.Contains(strings.FieldsFunc(query, notWord), part)
	}
	asked, said := words(query), false
	for _, w := range words(part) {
		if name && (hasDigit(w) || slices.Contains(small, w) || w == "co" || w == "county") { // Dublin 2, Co. Dublin
			continue
		}
		if !slices.Contains(asked, w) {
			return false
		}
		said = true
	}
	return said
}

// small words say nothing about a place.
var small = []string{"the", "a", "of", "in", "at", "on", "and"}

// short holds the words that people and maps write short.
var short = map[string][]string{
	"st": {"street", "saint"}, "rd": {"road"}, "ave": {"avenue"}, "av": {"avenue"}, "blvd": {"boulevard"}, "dr": {"drive"},
	"ln": {"lane"}, "sq": {"square"}, "pl": {"place"}, "ct": {"court"}, "cres": {"crescent"}, "ter": {"terrace"},
	"hwy": {"highway"}, "pkwy": {"parkway"}, "mt": {"mount"}, "co": {"county"},
}

// countries holds those that people write by their initials.
var countries = map[string]string{"United Kingdom": "UK", "United States": "USA"}

func notWord(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }

func hasDigit(w string) bool { return strings.ContainsFunc(w, unicode.IsDigit) }

// words splits text into lower-case words without accents.
func words(s string) []string {
	plain := strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Mn, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, norm.NFD.String(s))
	return strings.FieldsFunc(plain, notWord)
}

func same(a, b string) bool {
	return a == b || slices.Contains(short[a], b) || slices.Contains(short[b], a)
}
