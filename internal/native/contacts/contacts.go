// Package contacts reads and changes the signed-in person's contacts through
// Apple's Contacts framework.
package contacts

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// MaxLimit is the most contacts one search returns.
const MaxLimit = 100

// AuthStatus is CNAuthorizationStatus.
type AuthStatus int

const (
	NotDetermined AuthStatus = 0
	Restricted    AuthStatus = 1
	Denied        AuthStatus = 2
	Authorized    AuthStatus = 3
	Limited       AuthStatus = 4
)

// PermissionError means macOS has not granted Contacts access.
type PermissionError struct{}

func (*PermissionError) Error() string { return "contacts access not granted" }

// MissingPermission names the permission to grant.
func (*PermissionError) MissingPermission() string { return "Contacts" }

// Invalid is input the caller must fix. Its text is fixed words, never the caller's input.
type Invalid string

func (e Invalid) Error() string { return string(e) }

// ErrNotFound means no contact has that id.
var ErrNotFound = errors.New("contact not found")

// The bridge calls, replaced in tests so none touches the real store.
var (
	statusFn  = nativeStatus
	requestFn = nativeRequest
	callFn    = nativeCall
)

// Summary is a contact in a list.
type Summary struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Organisation string `json:"organisation,omitempty"`
	Email        string `json:"email,omitempty"`
	Phone        string `json:"phone,omitempty"`
}

// Labelled is an email, phone or url with its plain-word label.
type Labelled struct {
	Label string `json:"label,omitempty"`
	Value string `json:"value"`
}

// Address is a postal address.
type Address struct {
	Label      string `json:"label,omitempty"`
	Street     string `json:"street,omitempty"`
	City       string `json:"city,omitempty"`
	State      string `json:"state,omitempty"`
	PostalCode string `json:"postalCode,omitempty"`
	Country    string `json:"country,omitempty"`
}

// Contact is a whole contact. Birthday is YYYY-MM-DD, or MM-DD without a year.
type Contact struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	GivenName    string     `json:"givenName,omitempty"`
	FamilyName   string     `json:"familyName,omitempty"`
	MiddleName   string     `json:"middleName,omitempty"`
	Nickname     string     `json:"nickname,omitempty"`
	Organisation string     `json:"organisation,omitempty"`
	JobTitle     string     `json:"jobTitle,omitempty"`
	Department   string     `json:"department,omitempty"`
	Emails       []Labelled `json:"emails,omitempty"`
	Phones       []Labelled `json:"phones,omitempty"`
	Addresses    []Address  `json:"addresses,omitempty"`
	URLs         []Labelled `json:"urls,omitempty"`
	Birthday     string     `json:"birthday,omitempty"`
}

// ContactInput is a new contact.
type ContactInput struct {
	GivenName    string     `json:"givenName,omitempty"`
	FamilyName   string     `json:"familyName,omitempty"`
	MiddleName   string     `json:"middleName,omitempty"`
	Nickname     string     `json:"nickname,omitempty"`
	Organisation string     `json:"organisation,omitempty"`
	JobTitle     string     `json:"jobTitle,omitempty"`
	Department   string     `json:"department,omitempty"`
	Emails       []Labelled `json:"emails,omitempty"`
	Phones       []Labelled `json:"phones,omitempty"`
	Addresses    []Address  `json:"addresses,omitempty"`
	URLs         []Labelled `json:"urls,omitempty"`
	Birthday     string     `json:"birthday,omitempty"`
}

// ContactPatch changes a contact. A nil field stays as it is; a non-nil list
// replaces the whole list, and an empty one clears it. An empty Birthday clears it.
type ContactPatch struct {
	GivenName    *string    `json:"givenName,omitempty"`
	FamilyName   *string    `json:"familyName,omitempty"`
	MiddleName   *string    `json:"middleName,omitempty"`
	Nickname     *string    `json:"nickname,omitempty"`
	Organisation *string    `json:"organisation,omitempty"`
	JobTitle     *string    `json:"jobTitle,omitempty"`
	Department   *string    `json:"department,omitempty"`
	Emails       []Labelled `json:"emails"`
	Phones       []Labelled `json:"phones"`
	Addresses    []Address  `json:"addresses"`
	URLs         []Labelled `json:"urls"`
	Birthday     *string    `json:"birthday,omitempty"`
}

// Status reports the Contacts permission.
func Status() AuthStatus { return statusFn() }

// RequestAccess asks macOS for Contacts access; it returns a permission error if refused.
func RequestAccess(ctx context.Context) error {
	if authorized(statusFn()) {
		return nil
	}
	return requestFn(ctx)
}

func authorized(s AuthStatus) bool { return s == Authorized || s == Limited }

// Search finds contacts by name, and by email or phone when the query looks like one.
func Search(ctx context.Context, query string, limit int) ([]Summary, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, Invalid("empty search")
	}
	if limit <= 0 || limit > MaxLimit {
		limit = MaxLimit
	}
	kinds := []string{"name"}
	switch classify(query) {
	case kindEmail:
		kinds = append(kinds, "email")
	case kindPhone:
		kinds = append(kinds, "phone")
	}
	out := []Summary{}
	seen := map[string]bool{}
	for _, k := range kinds {
		var r struct {
			Contacts []Summary `json:"contacts"`
		}
		if err := call(ctx, "search", map[string]any{"kind": k, "query": query, "limit": limit}, &r); err != nil {
			return nil, err
		}
		for _, s := range r.Contacts {
			if !seen[s.ID] && len(out) < limit {
				seen[s.ID] = true
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// Get returns one contact.
func Get(ctx context.Context, id string) (Contact, error) {
	if id == "" {
		return Contact{}, Invalid("missing id")
	}
	return one(ctx, "get", map[string]any{"id": id})
}

// Create adds a contact to the default account.
func Create(ctx context.Context, in ContactInput) (Contact, error) {
	if err := validateInput(in); err != nil {
		return Contact{}, err
	}
	in.Emails, in.Phones, in.URLs = toRaw(in.Emails), toRaw(in.Phones), toRaw(in.URLs)
	in.Addresses = addrToRaw(in.Addresses)
	return one(ctx, "create", in)
}

// Update changes the given fields of a contact.
func Update(ctx context.Context, id string, p ContactPatch) (Contact, error) {
	if id == "" {
		return Contact{}, Invalid("missing id")
	}
	if err := validatePatch(p); err != nil {
		return Contact{}, err
	}
	p.Emails, p.Phones, p.URLs = toRaw(p.Emails), toRaw(p.Phones), toRaw(p.URLs)
	p.Addresses = addrToRaw(p.Addresses)
	raw, err := json.Marshal(p)
	if err != nil {
		return Contact{}, err
	}
	req := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &req); err != nil {
		return Contact{}, err
	}
	req["id"], _ = json.Marshal(id)
	return one(ctx, "update", req)
}

// Delete removes a contact for good and returns what was removed.
func Delete(ctx context.Context, id string) (Summary, error) {
	if id == "" {
		return Summary{}, Invalid("missing id")
	}
	var r struct {
		Contact Summary `json:"contact"`
	}
	err := call(ctx, "delete", map[string]any{"id": id}, &r)
	return r.Contact, err
}

func one(ctx context.Context, op string, req any) (Contact, error) {
	var r struct {
		Contact Contact `json:"contact"`
	}
	if err := call(ctx, op, req, &r); err != nil {
		return Contact{}, err
	}
	c := &r.Contact
	c.Emails, c.Phones, c.URLs = fromRaw(c.Emails), fromRaw(c.Phones), fromRaw(c.URLs)
	for i := range c.Addresses {
		c.Addresses[i].Label = labelWord(c.Addresses[i].Label)
	}
	return *c, nil
}

// bridgeSlot lets one call into the contact store at a time, so a call abandoned
// when its context ended cannot overlap the next one. A caller waiting for the
// slot gives up when its own context ends.
var bridgeSlot = make(chan struct{}, 1)

// callSerial waits for the slot, runs the bridge call off this goroutine and stops waiting when ctx ends.
func callSerial(ctx context.Context, op string, body []byte) ([]byte, error) {
	select {
	case bridgeSlot <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil { // select picks at random when both are ready
		<-bridgeSlot
		return nil, err
	}
	type result struct {
		raw []byte
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() { <-bridgeSlot }()
		raw, err := callFn(op, body)
		done <- result{raw, err}
	}()
	select {
	case r := <-done:
		return r.raw, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// call checks the permission, runs one bridge operation and decodes its reply into out.
func call(ctx context.Context, op string, req, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !authorized(statusFn()) {
		return &PermissionError{}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return err
	}
	raw, err := callSerial(ctx, op, body)
	if err != nil {
		return err
	}
	var reply struct {
		Error  string `json:"error"`
		Denied bool   `json:"denied"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return errors.New("contacts gave an unreadable reply")
	}
	if reply.Denied {
		return &PermissionError{}
	}
	if reply.Error == "contact not found" {
		return ErrNotFound
	}
	if reply.Error != "" {
		return errors.New(reply.Error)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return errors.New("contacts gave an unreadable reply")
	}
	return nil
}

var (
	emailRe = regexp.MustCompile(`^[^@\s]+@[^@\s.]+(\.[^@\s.]+)+$`)
	phoneRe = regexp.MustCompile(`^\+?[0-9 ().-]+$`)
)

func validEmail(s string) bool { return emailRe.MatchString(s) }

func validPhone(s string) bool {
	if !phoneRe.MatchString(s) {
		return false
	}
	n := 0
	for _, r := range s {
		if r >= '0' && r <= '9' {
			n++
		}
	}
	return n >= 3 && n <= 15
}

var birthdayRe = regexp.MustCompile(`^(\d{4}-)?(0[1-9]|1[0-2])-(0[1-9]|[12]\d|3[01])$`)

// validBirthday accepts YYYY-MM-DD or MM-DD naming a real date. MM-DD is
// checked in a leap year so 02-29 stays valid; year 0000 is refused.
func validBirthday(s string) bool {
	if s == "" {
		return true
	}
	if !birthdayRe.MatchString(s) {
		return false
	}
	if len(s) == 5 {
		s = "2000-" + s
	} else if strings.HasPrefix(s, "0000-") {
		return false
	}
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

func validateInput(in ContactInput) error {
	if in.GivenName == "" && in.FamilyName == "" && in.MiddleName == "" && in.Nickname == "" &&
		in.Organisation == "" && len(in.Emails) == 0 && len(in.Phones) == 0 {
		return Invalid("give a name, organisation, email or phone")
	}
	return validateLists(in.Emails, in.Phones, in.URLs, in.Birthday)
}

func validatePatch(p ContactPatch) error {
	bday := ""
	if p.Birthday != nil {
		bday = *p.Birthday
	}
	return validateLists(p.Emails, p.Phones, p.URLs, bday)
}

func validateLists(emails, phones, urls []Labelled, birthday string) error {
	for _, e := range emails {
		if !validEmail(e.Value) {
			return Invalid("not an email address")
		}
	}
	for _, p := range phones {
		if !validPhone(p.Value) {
			return Invalid("not a phone number")
		}
	}
	for _, u := range urls {
		if strings.TrimSpace(u.Value) == "" {
			return Invalid("empty url")
		}
	}
	if !validBirthday(birthday) {
		return Invalid("birthday must be YYYY-MM-DD or MM-DD")
	}
	return nil
}

type queryKind int

const (
	kindName queryKind = iota
	kindEmail
	kindPhone
)

// classify decides whether a query could also be an email or a phone number.
func classify(q string) queryKind {
	switch {
	case validEmail(q):
		return kindEmail
	case validPhone(q):
		return kindPhone
	}
	return kindName
}
