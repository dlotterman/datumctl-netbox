// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// Exit codes. They are a contract, documented in the README, and match the
// codes the alb and ipam plugins use; 7 is this plugin's own.
const (
	ExitOK          = 0
	ExitError       = 1
	ExitUsage       = 2
	ExitForbidden   = 3
	ExitNotFound    = 4
	ExitConflict    = 5
	ExitInvalid     = 6
	ExitPartial     = 7 // finished, but skipped sources or objects
	ExitUnavailable = 8
	ExitAborted     = 9
)

var exitNames = map[int]string{
	ExitOK:          "NETBOX_OK",
	ExitError:       "NETBOX_ERROR",
	ExitUsage:       "NETBOX_USAGE",
	ExitForbidden:   "NETBOX_FORBIDDEN",
	ExitNotFound:    "NETBOX_NOT_FOUND",
	ExitConflict:    "NETBOX_CONFLICT",
	ExitInvalid:     "NETBOX_INVALID",
	ExitPartial:     "NETBOX_PARTIAL",
	ExitUnavailable: "NETBOX_UNAVAILABLE",
	ExitAborted:     "NETBOX_ABORTED",
}

// ExitName returns the symbolic name of an exit code.
func ExitName(code int) string {
	if n, ok := exitNames[code]; ok {
		return n
	}
	return exitNames[ExitError]
}

// Error is an error with an exit code and an optional suggested fix.
type Error struct {
	Code  int
	Msg   string
	Fix   string
	Cause error
}

func (e *Error) Error() string { return e.Msg }
func (e *Error) Unwrap() error { return e.Cause }

func newError(code int, msg string) *Error { return &Error{Code: code, Msg: msg} }

func usageErrorf(format string, args ...any) *Error {
	return newError(ExitUsage, fmt.Sprintf(format, args...))
}

func (e *Error) withFix(fix string) *Error { e.Fix = fix; return e }

func (e *Error) withCause(err error) *Error { e.Cause = err; return e }

// classify maps any error to an Error with an exit code and, where useful, a
// fix the user can act on.
func classify(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		if err.Error() != e.Msg { // wrapped with more context
			return &Error{Code: e.Code, Msg: err.Error(), Fix: e.Fix, Cause: e.Cause}
		}
		return e
	}
	switch {
	case errors.Is(err, context.Canceled):
		return newError(ExitAborted, "cancelled").withCause(err)
	case errors.Is(err, datum.ErrUnauthorized):
		return newError(ExitForbidden, err.Error()).withCause(err).
			withFix("your Datum session has expired; run `datumctl login`.")
	case errors.Is(err, datum.ErrForbidden):
		return newError(ExitForbidden, err.Error()).withCause(err).
			withFix("check the project (`datumctl whoami`, or --project) and that this account has a role on it; Viewer is enough.")
	case errors.Is(err, netbox.ErrUnauthorized):
		return newError(ExitForbidden, err.Error()).withCause(err).
			withFix("check the NetBox token: it must be enabled, unexpired and allowed from this address.")
	case errors.Is(err, netbox.ErrForbidden):
		return newError(ExitForbidden, err.Error()).withCause(err).
			withFix("the NetBox token's user lacks a permission; run `datumctl netbox init --print` for the permissions it needs.")
	case errors.Is(err, netbox.ErrNotFound), errors.Is(err, datum.ErrNotFound):
		return newError(ExitNotFound, err.Error()).withCause(err)
	case errors.Is(err, netbox.ErrDuplicate):
		return newError(ExitConflict, err.Error()).withCause(err)
	case errors.Is(err, netbox.ErrInvalid):
		return newError(ExitInvalid, err.Error()).withCause(err)
	case errors.Is(err, netbox.ErrUnavailable):
		return newError(ExitUnavailable, err.Error()).withCause(err).
			withFix("NetBox is overloaded or down; the next run retries.")
	case isTransport(err):
		return newError(ExitUnavailable, err.Error()).withCause(err).
			withFix("check the URL and network connectivity, then retry.")
	}
	return newError(ExitError, err.Error()).withCause(err)
}

func isTransport(err error) bool {
	var ue *url.Error
	var ne net.Error
	return errors.As(err, &ue) || errors.As(err, &ne)
}

// RenderExit prints err to w in the shared plugin format and returns the
// exit code. It prints nothing for a nil error.
func RenderExit(w io.Writer, err error, verbose bool) int {
	if err == nil {
		return ExitOK
	}
	e := classify(err)
	if e.Msg != "" {
		fmt.Fprintf(w, "Error: %s\n", e.Msg)
	}
	if e.Fix != "" {
		fmt.Fprintf(w, "Fix:   %s\n", e.Fix)
	}
	if verbose && e.Cause != nil && e.Cause.Error() != e.Msg {
		fmt.Fprintf(w, "Cause: %v\n", e.Cause)
	}
	fmt.Fprintf(w, "exit status %d   # %s\n", e.Code, ExitName(e.Code))
	return e.Code
}
