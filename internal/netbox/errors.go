// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package netbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Errors returned (wrapped) by the client. Test them with errors.Is.
var (
	ErrUnauthorized = errors.New("unauthorized")
	ErrForbidden    = errors.New("forbidden")
	ErrNotFound     = errors.New("not found")
	// ErrDuplicate means NetBox refused an object because an equal one
	// already exists, such as an IP address in the same table.
	ErrDuplicate = errors.New("duplicate")
	// ErrInvalid means NetBox rejected the request body.
	ErrInvalid = errors.New("invalid")
	// ErrUnavailable means NetBox is overloaded, down or behind a failing
	// proxy (HTTP 429 or 5xx); the request may succeed later.
	ErrUnavailable = errors.New("unavailable")
)

// APIError is a non-2xx response from NetBox.
type APIError struct {
	StatusCode int
	Method     string
	Path       string
	// Detail is NetBox's top-level message, if any.
	Detail string
	// Fields maps a field name (or "__all__") to its validation messages.
	Fields map[string][]string
	// Location is where a refused redirect pointed.
	Location string
}

func newAPIError(method, path string, code int, body []byte) *APIError {
	e := &APIError{StatusCode: code, Method: method, Path: path}
	var raw map[string]any
	if json.Unmarshal(body, &raw) != nil {
		e.Detail = http.StatusText(code)
		return e
	}
	for k, v := range raw {
		switch {
		case k == "detail":
			e.Detail = fmt.Sprint(v)
		default:
			if e.Fields == nil {
				e.Fields = map[string][]string{}
			}
			e.Fields[k] = messages(v)
		}
	}
	return e
}

func messages(v any) []string {
	switch t := v.(type) {
	case []any:
		var out []string
		for _, x := range t {
			out = append(out, messages(x)...)
		}
		return out
	case map[string]any:
		var out []string
		for k, x := range t {
			for _, m := range messages(x) {
				out = append(out, k+": "+m)
			}
		}
		return out
	}
	return []string{fmt.Sprint(v)}
}

func (e *APIError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s: HTTP %d", e.Method, e.Path, e.StatusCode)
	if e.Detail != "" {
		b.WriteString(": " + e.Detail)
	}
	if e.Location != "" {
		b.WriteString(": redirected to " + e.Location)
	}
	keys := make([]string, 0, len(e.Fields))
	for k := range e.Fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&b, "; %s: %s", k, strings.Join(e.Fields[k], " "))
	}
	return b.String()
}

// Unwrap maps the response to one of the package's sentinel errors.
func (e *APIError) Unwrap() error {
	switch e.StatusCode {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusBadRequest:
		if e.duplicate() {
			return ErrDuplicate
		}
		return ErrInvalid
	case http.StatusTooManyRequests:
		return ErrUnavailable
	}
	if e.StatusCode >= 500 {
		return ErrUnavailable
	}
	return nil
}

// duplicate reports whether a 400 is NetBox's uniqueness check. NetBox has no
// error code for it, so this matches its messages, kept here in one place.
func (e *APIError) duplicate() bool {
	for _, msgs := range e.Fields {
		if slices.ContainsFunc(msgs, func(m string) bool {
			return strings.Contains(m, "Duplicate") || strings.Contains(m, "already exists")
		}) {
			return true
		}
	}
	return false
}

// Version is a NetBox release version.
type Version struct {
	Major, Minor, Patch int
}

// ParseVersion parses versions such as "4.7.6" or "4.7.6-Docker-3.4.1".
func ParseVersion(s string) (Version, error) {
	core, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimSpace(s), "v"), "-")
	parts := strings.Split(core, ".")
	if len(parts) < 2 {
		return Version{}, fmt.Errorf("unrecognized NetBox version %q", s)
	}
	var v Version
	var err error
	if v.Major, err = strconv.Atoi(parts[0]); err != nil {
		return Version{}, fmt.Errorf("unrecognized NetBox version %q", s)
	}
	if v.Minor, err = strconv.Atoi(parts[1]); err != nil {
		return Version{}, fmt.Errorf("unrecognized NetBox version %q", s)
	}
	if len(parts) > 2 {
		v.Patch, _ = strconv.Atoi(parts[2])
	}
	return v, nil
}

// AtLeast reports whether v is the same as or newer than o.
func (v Version) AtLeast(o Version) bool {
	if v.Major != o.Major {
		return v.Major > o.Major
	}
	if v.Minor != o.Minor {
		return v.Minor > o.Minor
	}
	return v.Patch >= o.Patch
}

func (v Version) String() string { return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch) }
