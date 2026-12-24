package contacts

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func book(t *testing.T, region string) {
	t.Helper()
	install(t, &fakeBridge{status: Authorized, reply: func(string, map[string]any) string {
		return `{"region":"` + region + `","people":[
 {"name":"Ann National","phones":["087 000 0001"],"emails":["Ann@Example.com"]},
 {"name":"Bob Zero","phones":["00353 (0)87 000 0002"]},
 {"name":"Cy Plus","phones":["+353 (0)87 000-0003","087 000 0003"]},
 {"name":"Di Twin","phones":["+353870000004"],"emails":["shared@example.com"]},
 {"name":"Ed Twin","phones":["087 000 0004"],"emails":["shared@example.com"]},
 {"name":"Flo Elsewhere","phones":["+44 7000 000005"]},
 {"name":"Gus Extension","phones":["+353870000006,12"]},
 {"name":"Hal Local","phones":["7000 0007"]}]}`
	}})
}

func nameFor(t *testing.T, handle string) (string, []string, error) {
	t.Helper()
	of, err := Names(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return of(handle)
}

func TestNameForMatchesOnlyTheExactNumberOrAddress(t *testing.T) {
	book(t, "ie")
	for handle, want := range map[string]string{
		"+353870000001":      "Ann National",
		"+353870000002":      "Bob Zero",
		"+353870000003":      "Cy Plus", // one contact holding it twice is one holder
		"ann@example.com":    "Ann National",
		"087 000 0001":       "Ann National",
		"+353870000005":      "", // ends as a British number does
		"+447000000001":      "", // ends as a national number does
		"+353870000006":      "",
		"+35370000007":       "",
		"870000001":          "",
		"nobody@example.com": "",
		"Ann National":       "",
		"":                   "",
	} {
		got, _, err := nameFor(t, handle)
		if err != nil || got != want {
			t.Errorf("nameFor(%q) = %q, %v; want %q", handle, got, err, want)
		}
	}
}

func TestNameForGivesEveryFormTheHolderHas(t *testing.T) {
	book(t, "ie")
	for handle, want := range map[string][]string{
		"+353870000003":   {"+353 (0)87 000-0003", "087 000 0003"},
		"ann@example.com": {"Ann@Example.com"},
	} {
		if _, as, err := nameFor(t, handle); err != nil || !slices.Equal(as, want) {
			t.Errorf("nameFor(%q) as %q, %v; want %q", handle, as, err, want)
		}
	}
}

func TestNameForLeavesNationalNumbersUnmatchedWhenTheCountryIsUnknown(t *testing.T) {
	book(t, "")
	if got, _, err := nameFor(t, "+353870000001"); err != nil || got != "" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestNameForTellsSeveralHoldersFromNone(t *testing.T) {
	book(t, "ie")
	for handle, want := range map[string][]string{
		"+353870000004":      {"+353870000004", "087 000 0004"},
		"shared@example.com": {"shared@example.com", "shared@example.com"},
	} {
		name, as, err := nameFor(t, handle)
		if !errors.Is(err, ErrSeveral) || name != "" || !slices.Equal(as, want) {
			t.Errorf("nameFor(%q) = %q, %q, %v", handle, name, as, err)
		}
	}
}
