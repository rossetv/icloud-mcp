package places

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	house   = Place{Name: "10 High Street", Address: "10 High Street, Oxford, OX1 1AA, England", Radius: 71, Number: "10", Town: "Oxford", PostalCode: "OX1 1AA", Regions: []string{"Oxfordshire", "England", "United Kingdom", "GB"}}
	street  = Place{Name: "High Street", Address: "High Street, Oxford, England", Radius: 71, Town: "Oxford", Regions: []string{"England", "United Kingdom", "GB"}}
	town    = Place{Name: "Springfield", Address: "Springfield, MA, United States", Radius: 8290, Town: "Springfield", Regions: []string{"MA", "United States", "US"}}
	tower   = Place{Name: "Example Tower", Address: "5 Station Road, 75007 Paris, France", Radius: 141, Interest: true, Number: "5", Town: "Paris", PostalCode: "75007", Regions: []string{"France", "FR"}}
	cafe    = Place{Name: "Café Example", Address: "1 Rue du Bac, Paris, France", Radius: 141, Interest: true, Town: "Paris", Regions: []string{"France", "FR"}}
	park    = Place{Name: "Example Park", Address: "Park Road, New York, NY 10024, United States", Radius: 2434, Interest: true, Town: "New York", PostalCode: "10024", Regions: []string{"NY", "United States", "US"}}
	airport = Place{Name: "Dublin Airport", Address: "Swords Road, Swords, Co. Dublin, Ireland", Radius: 259, Interest: true, Town: "Swords", Regions: []string{"Co. Dublin", "Ireland", "IE"}}
	terrace = Place{Name: "30 Example Park", Address: "30 Example Park, Leeds, England", Radius: 71, Interest: true, Number: "30", Town: "Leeds", Regions: []string{"West Yorkshire", "England", "United Kingdom", "GB"}}
	faraway = Place{Name: "High Cres", Address: "High Cres, Oxford ON, Canada", Radius: 71, Town: "Oxford", Regions: []string{"ON", "Canada", "CA"}}
)

var londonRoad = Place{Name: "10 London Road", Address: "10 London Road, London, SE1 6JZ, England", Radius: 71, Number: "10", Town: "London", PostalCode: "SE1 6JZ", Regions: []string{"London", "England", "United Kingdom", "GB"}}

func TestOnlyAMatchWithoutDoubtIsSure(t *testing.T) {
	for _, c := range []struct {
		query string
		found []Place
		want  bool
	}{
		{"10 High Street, Oxford", []Place{house}, true},
		{"10 high st, OX1 1AA, UK", []Place{house}, true},
		{"the Example Tower in Paris", []Place{tower}, true},
		{"Example Tower, 75007", []Place{tower}, true},
		{"cafe example, paris", []Place{cafe}, true},
		{"Example Park, New York", []Place{park}, true},
		{"Example Park, NY", []Place{park}, true}, // big enough to be known by its state
		{"Example Park, USA", []Place{park}, true},
		{"Dublin Airport", []Place{airport}, true},
		{"10 High Street", []Place{house}, false},             // in which town?
		{"Example Tower", []Place{tower}, false},              // nor does a name say it
		{"Example Tower, France", []Place{tower}, false},      // too small for a country
		{"Example Park, York", []Place{park}, false},          // not New York
		{"example park ny", []Place{park}, false},             // ny may be a word
		{"Example Park, Leeds", []Place{terrace}, false},      // a house of that name, number 30
		{"High Street, Oxford", []Place{house}, false},        // number 10 was not asked for
		{"10b High Street, Oxford", []Place{house}, false},    // another door
		{"High Street, Oxford", []Place{street}, false},       // a whole street
		{"9999 High Street, Oxford", []Place{faraway}, false}, // the best guess, in Canada
		{"Example Shop, High Street", []Place{street}, false}, // the shop was not found
		{"York Museum, Leeds", []Place{{Name: "Museum", Address: "1 Mill Lane, Leeds", Interest: true, Town: "Leeds", Regions: []string{"West Yorkshire"}}}, false}, // York is not Yorkshire
		{"Reading Museum, Leeds", []Place{{Name: "Museum", Address: "1 Mill Rd, Leeds", Interest: true, Town: "Leeds"}}, false},                                     // nor is Reading a road
		{"10 London Road", []Place{londonRoad}, false}, // the road is not the town
		{"10 London Rd", []Place{londonRoad}, false},
		{"10 London Road, London", []Place{londonRoad}, true},
		{"Springfield", []Place{town}, false},                  // a whole town
		{"Example Tower, Paris", []Place{tower, tower}, false}, // two of them
		{"Example Tower, Paris", nil, false},
		{" , ", []Place{tower}, false},
	} {
		if p, ok := Sure(c.query, c.found); ok != c.want || ok && p.Name != c.found[0].Name {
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
	if p.Name != "Eiffel Tower" || p.Latitude != 48.8583 || p.Longitude != 2.2945 || !p.Interest || p.Town != "Paris" || p.PostalCode != "75007" || !slices.Contains(p.Regions, "France") ||
		!strings.Contains(p.Address, "Anatole France") || !strings.Contains(p.Address, "Paris") {
		t.Errorf("%+v", p)
	}
}

// No main loop runs in this test, so the search never starts and nothing is sent.
func TestALookupGivesUpInTime(t *testing.T) {
	if live() {
		t.Skip("the main loop runs, so the search would be sent")
	}
	if _, err := find(t.Context(), "Eiffel Tower", time.Millisecond); !errors.Is(err, ErrUnreachable) {
		t.Errorf("err = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := find(ctx, "Eiffel Tower", time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}
