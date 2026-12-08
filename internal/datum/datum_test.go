// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package datum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-cmp/cmp"
)

func TestClientListFollowsContinue(t *testing.T) {
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if r.URL.Path != "/apis/networking.datumapis.com/v1alpha/networks" {
			http.NotFound(w, r)
			return
		}
		switch r.URL.Query().Get("continue") {
		case "":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"a"}}],"metadata":{"continue":"next"}}`)
		case "next":
			fmt.Fprint(w, `{"items":[{"metadata":{"name":"b"}}],"metadata":{}}`)
		}
	}))
	defer srv.Close()

	tokens := 0
	c, err := NewClient(ClientConfig{BaseURL: srv.URL, Token: func(context.Context) (string, error) {
		tokens++
		return fmt.Sprintf("tok%d", tokens), nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	items, err := c.List(context.Background(), Networks)
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	var names []string
	for _, it := range items {
		var o struct{ Metadata ObjectMeta }
		if err := json.Unmarshal(it, &o); err != nil {
			t.Fatal(err)
		}
		names = append(names, o.Metadata.Name)
	}
	if diff := cmp.Diff([]string{"a", "b"}, names); diff != "" {
		t.Errorf("List() names mismatch (-want +got):\n%s", diff)
	}
	// A fresh token is fetched for every request.
	if diff := cmp.Diff([]string{"Bearer tok1", "Bearer tok2"}, auth); diff != "" {
		t.Errorf("Authorization headers mismatch (-want +got):\n%s", diff)
	}
}

func TestClientErrors(t *testing.T) {
	tests := []struct {
		code int
		want error
	}{
		{http.StatusUnauthorized, ErrUnauthorized},
		{http.StatusForbidden, ErrForbidden},
		{http.StatusNotFound, ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.code), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tt.code)
				fmt.Fprint(w, `{"kind":"Status","message":"nope"}`)
			}))
			defer srv.Close()
			c, err := NewClient(ClientConfig{BaseURL: srv.URL, Token: func(context.Context) (string, error) { return "t", nil }})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.List(context.Background(), Instances)
			if !errors.Is(err, tt.want) {
				t.Errorf("List() error = %v, want errors.Is(%v)", err, tt.want)
			}
		})
	}
}

// forbidGroup forbids every resource in one API group.
type forbidGroup struct {
	Lister
	group string
}

func (f forbidGroup) List(ctx context.Context, r Resource) ([]json.RawMessage, error) {
	if r.Group == f.group {
		return nil, &APIError{StatusCode: http.StatusForbidden, Message: "forbidden"}
	}
	return f.Lister.List(ctx, r)
}

func TestReadSkipsForbiddenSources(t *testing.T) {
	l := forbidGroup{Lister: FixtureLister{Dir: "../../testdata/project"}, group: "connect.datumapis.com"}
	snap, err := Read(context.Background(), l, DefaultSources)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	want := []SourceStatus{
		{Source: SourceNetworks, State: StateRead},
		{Source: SourceCompute, State: StateRead},
		{Source: SourceNLB, State: StateRead},
		{Source: SourceALB, State: StateRead},
		{Source: SourceConnect, State: StateSkipped, Reason: "not permitted to read connectnetworkbindings.connect.datumapis.com"},
	}
	if diff := cmp.Diff(want, snap.Sources); diff != "" {
		t.Errorf("Read() sources mismatch (-want +got):\n%s", diff)
	}
	if snap.Complete() {
		t.Error("Complete() = true with a skipped source, want false")
	}
	if len(snap.Instances) == 0 || len(snap.NetworkServices) == 0 {
		t.Errorf("Read() read %d instances and %d services, want some of each", len(snap.Instances), len(snap.NetworkServices))
	}
}

func TestParseSources(t *testing.T) {
	tests := []struct {
		in      string
		want    []Source
		wantErr bool
	}{
		{in: "", want: DefaultSources},
		{in: "metal, networks,metal", want: []Source{SourceMetal, SourceNetworks}},
		{in: "dns", wantErr: true},
	}
	for _, tt := range tests {
		got, err := ParseSources(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseSources(%q) error = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if diff := cmp.Diff(tt.want, got); diff != "" {
			t.Errorf("ParseSources(%q) mismatch (-want +got):\n%s", tt.in, diff)
		}
	}
}
