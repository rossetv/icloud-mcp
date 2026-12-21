package mcp

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/rossetv/icloud-mcp/internal/audit"
	"github.com/rossetv/icloud-mcp/internal/native/osa"
	"github.com/rossetv/icloud-mcp/internal/native/sqlite"
)

const maxErrorRunes = 300

// Problem is an error whose text Claude sees as is: short plain words it can act on.
type Problem string

func (p Problem) Error() string { return string(p) }

// permissionError is any error that names a macOS permission the owner must grant.
type permissionError interface {
	MissingPermission() string
}

// errPanic stands for a tool that panicked; its value never reaches Claude.
var errPanic = errors.New("internal error")

// message turns err into the short plain text Claude sees. A change that timed
// out may still have happened, so it is not simply retried.
func message(err error, changes bool) string {
	var p Problem
	if errors.As(err, &p) {
		return clip(string(p))
	}
	var perm permissionError
	if errors.As(err, &perm) && perm.MissingPermission() != "" {
		return "missing permission: grant " + perm.MissingPermission() +
			" to icloud-mcp in System Settings, Privacy & Security, then try again"
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded) && changes:
		return "timed out; check whether it was done before trying again"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out; try again"
	case errors.Is(err, context.Canceled):
		return "cancelled"
	}
	return clip(err.Error())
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
	var se *sqlite.Error
	if errors.As(err, &se) {
		attrs = append(attrs, "sqlite_kind", int(se.Kind), "sqlite_code", se.Code)
	}
	return attrs
}

// outcome is the audit outcome for a call's error.
func outcome(err error) string {
	var p Problem
	var perm permissionError
	switch {
	case err == nil:
		return audit.OutcomeOK
	case errors.As(err, &p), errors.As(err, &perm) && perm.MissingPermission() != "":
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
