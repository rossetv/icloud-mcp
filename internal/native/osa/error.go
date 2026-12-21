package osa

import "errors"

// Kind classifies a failed call.
type Kind string

const (
	KindPermission  Kind = "missing permission"
	KindUnavailable Kind = "app not available"
	KindTimeout     Kind = "timeout"
	KindScript      Kind = "script error"
)

// Error is a failed AppleScript call. Error() holds plain words only: the
// AppleScript message may contain user data, so it is reachable only through Unwrap.
type Error struct {
	Kind   Kind
	App    string
	Number int
	detail string
}

func newError(app string, number int, detail string) *Error {
	e := &Error{Kind: KindScript, App: app, Number: number, detail: detail}
	switch number {
	case -1743:
		e.Kind = KindPermission
	case -600, -609:
		e.Kind = KindUnavailable
	case -1712:
		e.Kind = KindTimeout
	}
	return e
}

func (e *Error) Error() string {
	if e.Kind == KindPermission {
		return "missing permission: " + e.MissingPermission()
	}
	if e.App == "" {
		return string(e.Kind)
	}
	return string(e.Kind) + " for " + e.App
}

// MissingPermission names the macOS permission to grant, or is empty.
func (e *Error) MissingPermission() string {
	if e.Kind != KindPermission {
		return ""
	}
	return "Automation for " + e.App
}

// Unwrap returns the AppleScript message; never show it to a user.
func (e *Error) Unwrap() error {
	if e.detail == "" {
		return nil
	}
	return errors.New(e.detail)
}
