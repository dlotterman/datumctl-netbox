// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package netbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
)

func newTestClient(t *testing.T, h http.HandlerFunc, cfg Config) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	cfg.URL = srv.URL
	cfg.AllowHTTP = true
	if cfg.Token == "" {
		cfg.Token = "nbt_key.secret"
	}
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewValidates(t *testing.T) {
	tests := []struct {
		name string
		cfg  Config
	}{
		{"plain http", Config{URL: "http://netbox.example", Token: "nbt_a.b"}},
		{"credentials in URL", Config{URL: "https://u:p@netbox.example", Token: "nbt_a.b"}},
		{"no token", Config{URL: "https://netbox.example"}},
		{"token with spaces", Config{URL: "https://netbox.example", Token: "a b"}},
	}
	for _, tt := range tests {
		if _, err := New(tt.cfg); err == nil {
			t.Errorf("New(%s) succeeded, want an error", tt.name)
		}
	}
}

func TestAuthScheme(t *testing.T) {
	for token, want := range map[string]string{
		"nbt_abc.def":   "Bearer nbt_abc.def",
		"0123456789abc": "Token 0123456789abc",
	} {
		var got string
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			got = r.Header.Get("Authorization")
			fmt.Fprint(w, `{"netbox-version":"4.7.6"}`)
		}, Config{Token: token})
		if _, err := c.Status(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
	}
}

func TestListPagesByID(t *testing.T) {
	var all []string
	for id := 1; id <= pageSize+2; id++ {
		all = append(all, fmt.Sprintf(`{"id":%d}`, id))
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("ordering") != "id" || q.Get("tag") != "x" {
			t.Errorf("query = %v, want ordering=id and the caller's filter", q)
		}
		after, _ := strconv.Atoi(q.Get("id__gt"))
		page := all[min(after, len(all)):min(after+pageSize, len(all))]
		fmt.Fprintf(w, `{"next":null,"results":[%s]}`, strings.Join(page, ","))
	}, Config{})
	got, err := c.List(context.Background(), "ipam/prefixes", map[string][]string{"tag": {"x"}})
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(got) != len(all) || got[len(got)-1].ID() != len(all) {
		t.Errorf("List() returned %d objects, want %d", len(got), len(all))
	}
}

func TestListRefusesIgnoredIDFilter(t *testing.T) {
	var all []string
	for id := 1; id <= pageSize; id++ {
		all = append(all, fmt.Sprintf(`{"id":%d}`, id))
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(all, ",")) // id__gt ignored
	}, Config{})
	if _, err := c.List(context.Background(), "ipam/prefixes", nil); err == nil {
		t.Error("List() succeeded although NetBox ignored id__gt")
	}
}

func TestWritesCarryChangelogAndBranch(t *testing.T) {
	var body map[string]any
	var branch string
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		branch = r.Header.Get("X-NetBox-Branch")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"id":7}`)
	}, Config{ChangelogMessage: "datumctl-netbox sync r1", Branch: "abc123"})
	obj, err := c.Create(context.Background(), "ipam/vrfs", map[string]any{"name": "v"})
	if err != nil {
		t.Fatal(err)
	}
	if obj.ID() != 7 {
		t.Errorf("Create() ID = %d, want 7", obj.ID())
	}
	want := map[string]any{"name": "v", "changelog_message": "datumctl-netbox sync r1"}
	if diff := cmp.Diff(want, body); diff != "" {
		t.Errorf("request body mismatch (-want +got):\n%s", diff)
	}
	if branch != "abc123" {
		t.Errorf("X-NetBox-Branch = %q, want abc123", branch)
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		name string
		code int
		body string
		want error
	}{
		{"duplicate IP", 400, `{"address":["Duplicate IP address found in global table: 2001:db8::1/128"]}`, ErrDuplicate},
		{"validation", 400, `{"status":["bogus is not a valid choice."]}`, ErrInvalid},
		{"forbidden", 403, `{"detail":"You do not have permission to perform this action."}`, ErrForbidden},
		{"not found", 404, `{"detail":"No Prefix matches the given query."}`, ErrNotFound},
		{"bad token", 401, `{"detail":"Invalid v2 token"}`, ErrUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
				fmt.Fprint(w, tt.body)
			}, Config{})
			_, err := c.Create(context.Background(), "ipam/ip-addresses", map[string]any{})
			if !errors.Is(err, tt.want) {
				t.Errorf("Create() error = %v, want errors.Is(%v)", err, tt.want)
			}
			var ae *APIError
			if !errors.As(err, &ae) || !strings.Contains(err.Error(), "/api/ipam/ip-addresses/") {
				t.Errorf("Create() error = %v, want an *APIError naming the path", err)
			}
		})
	}
}

func TestVersion(t *testing.T) {
	tests := []struct {
		in      string
		want    Version
		atLeast bool
	}{
		{"4.7.6", Version{4, 7, 6}, true},
		{"4.5.0-Docker-3.4.0", Version{4, 5, 0}, true},
		{"v4.4.10", Version{4, 4, 10}, false},
		{"5.0", Version{5, 0, 0}, true},
	}
	for _, tt := range tests {
		got, err := ParseVersion(tt.in)
		if err != nil {
			t.Errorf("ParseVersion(%q) error = %v", tt.in, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseVersion(%q) = %v, want %v", tt.in, got, tt.want)
		}
		if got.AtLeast(MinVersion) != tt.atLeast {
			t.Errorf("%v.AtLeast(%v) = %v, want %v", got, MinVersion, !tt.atLeast, tt.atLeast)
		}
	}
	if _, err := ParseVersion("latest"); err == nil {
		t.Error(`ParseVersion("latest") succeeded, want an error`)
	}
}

func TestRetries(t *testing.T) {
	tests := []struct {
		name     string
		method   string
		codes    []int // responses in order; the last repeats
		wantErr  error
		wantHits int
	}{
		{"read recovers", http.MethodGet, []int{503, 502, 200}, nil, 3},
		{"read gives up", http.MethodGet, []int{504}, ErrUnavailable, maxAttempts},
		{"rate limited create", http.MethodPost, []int{429, 201}, nil, 2},
		{"create not retried after 502", http.MethodPost, []int{502}, ErrUnavailable, 1},
		{"create not retried after 503", http.MethodPost, []int{503}, ErrUnavailable, 1},
		{"client error not retried", http.MethodPatch, []int{400}, ErrInvalid, 1},
		{"500 not retried", http.MethodGet, []int{500}, ErrUnavailable, 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hits := 0
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				code := tc.codes[min(hits, len(tc.codes)-1)]
				hits++
				w.WriteHeader(code)
				fmt.Fprint(w, `{"results": [], "id": 1}`)
			}, Config{})
			var waits []time.Duration
			c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }

			var err error
			switch tc.method {
			case http.MethodGet:
				_, err = c.List(context.Background(), "ipam/vrfs", nil)
			case http.MethodPost:
				_, err = c.Create(context.Background(), "ipam/vrfs", map[string]any{"name": "a"})
			case http.MethodPatch:
				_, err = c.Update(context.Background(), "ipam/vrfs", 1, map[string]any{"name": "a"})
			}
			if !errors.Is(err, tc.wantErr) && !(err == nil && tc.wantErr == nil) {
				t.Errorf("error = %v, want %v", err, tc.wantErr)
			}
			if hits != tc.wantHits {
				t.Errorf("requests = %d, want %d (waits %v)", hits, tc.wantHits, waits)
			}
		})
	}
}

func TestRetryAfterAndGivingUp(t *testing.T) {
	hits := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	}, Config{})
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	if _, err := c.List(context.Background(), "ipam/vrfs", nil); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("error = %v, want ErrUnavailable", err)
	}
	if want := []time.Duration{7 * time.Second, 7 * time.Second, 7 * time.Second}; !cmp.Equal(waits, want) {
		t.Errorf("waits = %v, want %v", waits, want)
	}
	// Once NetBox is down, later requests in the run fail without waiting.
	before := hits
	if _, err := c.Update(context.Background(), "ipam/vrfs", 1, nil); !errors.Is(err, ErrUnavailable) {
		t.Errorf("later request error = %v, want ErrUnavailable", err)
	}
	if hits != before {
		t.Errorf("a later request reached NetBox after it was marked down")
	}
}

func TestRedirectRefused(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization") != ""
	}))
	t.Cleanup(other.Close)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusMovedPermanently)
	}, Config{})
	_, err := c.List(context.Background(), "ipam/vrfs", nil)
	if err == nil || !strings.Contains(err.Error(), "redirected to "+other.URL) {
		t.Errorf("error = %v, want the redirect reported", err)
	}
	if leaked {
		t.Error("the token followed the redirect")
	}
}

func TestRetryAfterHeader(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	tests := map[string]time.Duration{
		"":                              0,
		"7":                             7 * time.Second,
		"0":                             0,
		"3600":                          maxRetryWait,
		"Tue, 08 Dec 2026 12:00:30 GMT": 30 * time.Second,
		"Tue, 08 Dec 2026 11:00:00 GMT": 0,
		"soon":                          0,
	}
	for in, want := range tests {
		if got := retryAfterHeader(in, now); got != want {
			t.Errorf("retryAfterHeader(%q) = %v, want %v", in, got, want)
		}
	}
}

// NetBox caps limit at MAX_PAGE_SIZE, which an admin can set below what the
// client asks for; every object must still be read.
func TestListWithCappedPageSize(t *testing.T) {
	const total, capped = 300, 100
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.Atoi(r.URL.Query().Get("id__gt"))
		var page []string
		for id := after + 1; id <= total && len(page) < capped; id++ {
			page = append(page, fmt.Sprintf(`{"id":%d}`, id))
		}
		fmt.Fprintf(w, `{"count":%d,"results":[%s]}`, total-after, strings.Join(page, ","))
	}, Config{})
	got, err := c.List(context.Background(), "ipam/prefixes", nil)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(got) != total {
		t.Errorf("List() returned %d objects, want %d", len(got), total)
	}
}
