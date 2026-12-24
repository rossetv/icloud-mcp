package contacts

import (
	"context"
	"errors"
	"strings"
)

// ErrSeveral means more than one contact has the number or address.
var ErrSeveral = errors.New("more than one contact has it")

// Names reads the person's address book once. What it returns gives the name the
// book has for the holder of a handle, an exact phone number or email address. It
// is empty when no contact has it, and with ErrSeveral when more than one does. as
// is the number or address as those who have it hold it, once for each form.
func Names(ctx context.Context) (func(handle string) (name string, as []string, err error), error) {
	var r addressBook
	if err := call(ctx, "all", map[string]any{}, &r); err != nil {
		return nil, err
	}
	return r.nameFor, nil
}

type addressBook struct {
	Region string `json:"region"`
	People []struct {
		Name   string   `json:"name"`
		Phones []string `json:"phones"`
		Emails []string `json:"emails"`
	} `json:"people"`
}

func (r addressBook) nameFor(handle string) (name string, as []string, err error) {
	handle = strings.TrimSpace(handle)
	region := strings.ToUpper(r.Region)
	isEmail := validEmail(handle)
	number := international(handle, region)
	if !isEmail && number == "" {
		return "", nil, nil
	}
	holders := 0
	for _, p := range r.People {
		values, same := p.Phones, func(v string) bool { return international(v, region) == number }
		if isEmail {
			values, same = p.Emails, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), handle) }
		}
		var held []string
		for _, v := range values {
			if same(v) {
				held = append(held, v)
			}
		}
		if held != nil {
			name, as, holders = p.Name, append(as, held...), holders+1
		}
	}
	if holders > 1 {
		return "", as, ErrSeveral
	}
	return name, as, nil
}

// Calling codes of the regions whose national numbers are a 0 and then the number.
var trunkZeroCodes = map[string]string{
	"AT": "43", "AU": "61", "BE": "32", "CH": "41", "DE": "49", "FI": "358", "FR": "33",
	"GB": "44", "IE": "353", "NL": "31", "NZ": "64", "SE": "46", "ZA": "27",
}

var punctuation = strings.NewReplacer(" ", "", "\u00a0", "", "-", "", ".", "", "(", "", ")", "")

// international gives a number as country code and digits, or "" when the
// country cannot be told: a shortened or guessed match could name the wrong person.
func international(number, region string) string {
	number = strings.TrimSpace(number)
	if !phoneRe.MatchString(strings.ReplaceAll(number, "\u00a0", " ")) {
		return ""
	}
	abroad := strings.HasPrefix(number, "+") || strings.HasPrefix(number, "00")
	if abroad {
		number = strings.Replace(number, "(0)", "", 1) // the 0 dialled only at home
	}
	d := punctuation.Replace(number)
	code := trunkZeroCodes[region]
	northAmerica := region == "US" || region == "CA"
	switch {
	case strings.HasPrefix(d, "+"):
		d = d[1:]
	case strings.HasPrefix(d, "00"):
		d = d[2:]
	case code != "" && strings.HasPrefix(d, "0"):
		d = code + d[1:]
	case northAmerica && len(d) == 10 && d[0] >= '2':
		d = "1" + d
	case northAmerica && len(d) == 11 && d[0] == '1':
	default:
		return ""
	}
	if len(d) < 7 || len(d) > 15 || d[0] == '0' {
		return ""
	}
	return d
}
