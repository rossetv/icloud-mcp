package contacts

import "strings"

// Raw CNLabel values and the plain words they stand for.
var labelWords = map[string]string{
	"_$!<Home>!$_":     "home",
	"_$!<Work>!$_":     "work",
	"_$!<Other>!$_":    "other",
	"_$!<Mobile>!$_":   "mobile",
	"iPhone":           "iphone",
	"_$!<Main>!$_":     "main",
	"_$!<HomeFAX>!$_":  "home fax",
	"_$!<WorkFAX>!$_":  "work fax",
	"_$!<OtherFAX>!$_": "other fax",
	"_$!<Pager>!$_":    "pager",
	"_$!<HomePage>!$_": "homepage",
}

var wordLabels = func() map[string]string {
	m := make(map[string]string, len(labelWords))
	for raw, w := range labelWords {
		m[w] = raw
	}
	return m
}()

// labelWord turns a raw label into a plain word; a custom label stays as written.
func labelWord(raw string) string {
	if w, ok := labelWords[raw]; ok {
		return w
	}
	return raw
}

// rawLabel turns a plain word into the raw label; an unknown word becomes a custom label.
func rawLabel(word string) string {
	if raw, ok := wordLabels[strings.ToLower(strings.TrimSpace(word))]; ok {
		return raw
	}
	return word
}

func toRaw(in []Labelled) []Labelled {
	if in == nil {
		return nil
	}
	out := make([]Labelled, len(in))
	for i, l := range in {
		out[i] = Labelled{Label: rawLabel(l.Label), Value: l.Value}
	}
	return out
}

func fromRaw(in []Labelled) []Labelled {
	for i := range in {
		in[i].Label = labelWord(in[i].Label)
	}
	return in
}

func addrToRaw(in []Address) []Address {
	if in == nil {
		return nil
	}
	out := make([]Address, len(in))
	for i, a := range in {
		a.Label = rawLabel(a.Label)
		out[i] = a
	}
	return out
}
