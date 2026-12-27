package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/drive"
	"github.com/rossetv/icloud-mcp/internal/mailapp"
	"github.com/rossetv/icloud-mcp/internal/native/contacts"
	"github.com/rossetv/icloud-mcp/internal/native/eventkit"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
	"github.com/rossetv/icloud-mcp/internal/notes"
	"github.com/rossetv/icloud-mcp/internal/upload"
)

const maxErrorRunes = 800

// Problem is an error whose text Claude sees as is: short plain words it can act on.
type Problem string

func (p Problem) Error() string { return string(p) }

// Choice is a refusal that lists what to choose from, so it is not cut short.
type Choice string

func (c Choice) Error() string { return string(c) }

// permissionError is any error that names a macOS permission the owner must grant.
type permissionError interface {
	MissingPermission() string
}

// errPanic stands for a tool that panicked; its value never reaches Claude.
var errPanic = errors.New("internal error")

// plainError says in plain words what an error of a domain package means to Claude.
type plainError struct {
	err  error
	text string
}

// knownErrors is every condition the tools report to Claude in plain words.
var knownErrors = slices.Concat(mailErrors, uploadErrors, noteErrors, driveErrors, messageErrors, calendarErrors, contactErrors, findMyErrors)

// AppleScript error numbers for an item that does not exist: no such object, and
// no such index, which a "first … whose" lookup gives when nothing matches.
const (
	osaNotFound   = -1728
	osaNoSuchItem = -1719
)

// problemOf finds the plain words for err: a Problem it already is, or a known
// condition. Anything else may hold the owner's data and has no words.
func problemOf(err error) (Problem, bool) {
	var p Problem
	if errors.As(err, &p) {
		return p, true
	}
	for _, k := range knownErrors {
		if errors.Is(err, k.err) {
			return Problem(k.text), true
		}
	}
	var ch Choice
	var ev eventkit.Invalid
	var guests eventkit.Guests
	var from eventkit.FromWhen
	var cv contacts.Invalid
	var oe *osa.Error
	switch {
	case errors.As(err, &ch):
		return Problem(ch), true
	case errors.As(err, &ev):
		return Problem(ev), true
	case errors.As(err, &from):
		return fromProblem(from), true
	case errors.As(err, &guests):
		return guestsProblem(guests), true
	case errors.As(err, &cv):
		return Problem(cv), true
	case errors.As(err, &oe) && oe.Kind == osa.KindUnavailable:
		return Problem(oe.App + " is not available: open it and set it up, then try again"), true
	case errors.As(err, &oe) && (oe.Number == osaNotFound || oe.Number == osaNoSuchItem):
		return "that item no longer exists; list or search again", true
	}
	return "", false
}

// message turns err into the short plain text Claude sees. Only text written
// for the purpose reaches Claude, never an error's own. A change that failed
// or timed out may still have happened, so it is not simply retried.
func message(err error, changes bool) string {
	var ch Choice
	if errors.As(err, &ch) {
		return string(ch)
	}
	if p, ok := problemOf(err); ok {
		return clip(string(p))
	}
	var perm permissionError
	if errors.As(err, &perm) && perm.MissingPermission() != "" {
		return "missing permission: grant " + perm.MissingPermission() +
			" to icloud-mcp in System Settings, Privacy & Security, then try again"
	}
	var oe *osa.Error
	switch {
	case errors.Is(err, osa.ErrNotStarted):
		return "nothing was done; try again"
	case errors.As(err, &oe) && oe.Kind == osa.KindTimeout && changes:
		return "timed out; macOS may be waiting for permission on the Mac; check whether it was done before trying again"
	case errors.As(err, &oe) && oe.Kind == osa.KindTimeout:
		return "timed out; macOS may be waiting for permission on the Mac; try again"
	case errors.Is(err, context.DeadlineExceeded) && changes:
		return "timed out; check whether it was done before trying again"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out; try again"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	case changes:
		return "failed; check whether it was done before trying again"
	}
	return "failed; try again"
}

// maxErrorTypes caps how much of an error's chain is logged.
const maxErrorTypes = 8

// errorAttrs names an error for the log by its Go types and kind codes, never
// its text, which may hold the owner's data.
func errorAttrs(err error) []any {
	var types []string
	var walk func(error)
	walk = func(err error) {
		if err == nil || len(types) >= maxErrorTypes {
			return
		}
		types = append(types, fmt.Sprintf("%T", err))
		switch u := err.(type) { //nolint:errorlint // walks each link of the chain itself
		case interface{ Unwrap() error }:
			walk(u.Unwrap())
		case interface{ Unwrap() []error }:
			for _, e := range u.Unwrap() {
				walk(e)
			}
		}
	}
	walk(err)
	attrs := []any{"error_types", strings.Join(types, ",")}
	var oe *osa.Error
	if errors.As(err, &oe) {
		attrs = append(attrs, "osa_kind", string(oe.Kind), "osa_number", oe.Number)
	}
	var no syscall.Errno
	if errors.As(err, &no) {
		attrs = append(attrs, "errno", no.Error())
	}
	var se *sqlite.Error
	if errors.As(err, &se) {
		attrs = append(attrs, "sqlite_kind", int(se.Kind), "sqlite_code", se.Code)
	}
	return attrs
}

// oldFileTrashed reports whether a call failed after it had moved the old file to the Trash.
func oldFileTrashed(err error) bool {
	return errors.Is(err, drive.ErrTaken) || errors.Is(err, drive.ErrNotPlaced)
}

// outcome is the audit outcome for a call's error.
func outcome(err error) string {
	_, plain := problemOf(err)
	var perm permissionError
	var unknown *upload.Unknown
	switch {
	case err == nil:
		return audit.OutcomeOK
	case errors.Is(err, mailapp.ErrSendUnknown), errors.Is(err, mailapp.ErrSendFailed), errors.As(err, &unknown), oldFileTrashed(err),
		errors.Is(err, notes.ErrCopyMade), errors.Is(err, notes.ErrUnfinished):
		return audit.OutcomeError
	case plain, errors.As(err, &perm) && perm.MissingPermission() != "":
		return audit.OutcomeRefused
	}
	return audit.OutcomeError
}

// clip keeps the first line and caps its length.
func clip(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if r := []rune(s); len(r) > maxErrorRunes {
		s = string(r[:maxErrorRunes])
	}
	if s = strings.TrimSpace(s); s == "" {
		return "failed"
	}
	return s
}
