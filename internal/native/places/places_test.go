package places

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

var (
	home    = Place{Name: "10 High Street", Address: "10 High Street, Oxford, OX1 1AA, England", Number: "10", Town: "Oxford", PostalCode: "OX1 1AA", Region: "Oxfordshire England United Kingdom GB"}
	street  = Place{Name: "High Street", Address: "High Street, Oxford, England", Town: "Oxford", Region: "England United Kingdom GB"}
	town    = Place{Name: "Springfield", Address: "Springfield, MA, United States", Town: "Springfield", Region: "MA United States US"}
	tower   = Place{Name: "Eiffel Tower", Address: "5 Avenue Anatole France, 75007 Paris, France", Number: "5", Town: "Paris", Interest: true, Region: "France FR"}
	cafe    = Place{Name: "Café Example", Address: "1 Rue du Bac, Paris, France", Town: "Paris", Interest: true, Region: "France FR"}
	faraway = Place{Name: "High Cres", Address: "High Cres, Oxford ON, Canada", Town: "Oxford", Region: "ON Canada CA"}
)

func TestOnlyAMatchWithoutDoubtIsSure(t *testing.T) {
	for _, c := range []struct {
		query string
		found []Place
		want  bool
	}{
		{"10 High Street, Oxford", []Place{home}, true},
		{"10 high st, OX1 1AA, UK", []Place{home}, true},
		{"the Eiffel Tower in Paris", []Place{tower}, true},
		{"cafe example", []Place{cafe}, true},
		{"10 High Street", []Place{home}, false},              // in which town?
		{"10b High Street, Oxford", []Place{home}, false},     // another door
		{"High Street, Oxford", []Place{street}, false},       // a whole street
		{"9999 High Street, Oxford", []Place{faraway}, false}, // the best guess, in Canada
		{"Example Shop, High Street", []Place{street}, false}, // the shop was not found
		{"Springfield", []Place{town}, false},                 // a whole town
		{"qzxv wplk", []Place{tower}, false},                  // nothing in common
		{"Eiffel Tower", []Place{tower, tower}, false},        // two of them
		{"Eiffel Tower", nil, false},
		{" , ", []Place{tower}, false},
	} {
		if p, ok := Sure(c.query, c.found); ok != c.want || ok && p != c.found[0] {
			t.Errorf("%q with %d found: %+v, %v", c.query, len(c.found), p, ok)
		}
	}
}

func TestAFailedLookupIsAnErrorAndNoMatchIsNone(t *testing.T) {
	for raw, want := range map[string]error{`{"error":"busy"}`: ErrBusy, `{"error":"late"}`: ErrUnreachable, `nonsense`: ErrUnreachable, `{"places":[]}`: nil} {
		if found, err := decode(raw); !errors.Is(err, want) || len(found) != 0 {
			t.Errorf("%s: %v, %v", raw, found, err)
		}
	}
}

func TestAMatchFromMapKitIsReadInFull(t *testing.T) {
	found, err := decode(nativeExample())
	if err != nil || len(found) != 1 {
		t.Fatalf("%+v, %v", found, err)
	}
	p := found[0]
	if p.Name != "Eiffel Tower" || p.Latitude != 48.8583 || p.Longitude != 2.2945 || !p.Interest || p.Town != "Paris" || p.PostalCode != "75007" ||
		!strings.Contains(p.Address, "Anatole France") || !strings.Contains(p.Address, "Paris") {
		t.Errorf("%+v", p)
	}
}

// No main loop runs in this test, so the search never starts and nothing is sent.
func TestALookupGivesUpInTime(t *testing.T) {
	if _, err := find(t.Context(), "Eiffel Tower", time.Millisecond); !errors.Is(err, ErrUnreachable) {
		t.Errorf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := find(ctx, "Eiffel Tower", time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}
