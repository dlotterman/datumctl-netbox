// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package inventory

import (
	"context"
	"encoding/json"
	"flag"
	"net/netip"
	"os"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
)

var update = flag.Bool("update", false, "rewrite golden files")

func TestBuildGolden(t *testing.T) {
	snap, err := datum.Read(context.Background(), datum.FixtureLister{Dir: "../../testdata/project"}, datum.AllSources)
	if err != nil {
		t.Fatalf("Read() error = %v", err)
	}
	inv := Build(snap, Project{Org: "example-org", Name: "example-project"})
	got, err := json.MarshalIndent(inv, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	const golden = "../../testdata/golden/inventory.json"
	if *update {
		if err := os.WriteFile(golden, append(got, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("reading golden file (run with -update to create it): %v", err)
	}
	if diff := cmp.Diff(string(want), string(got)+"\n"); diff != "" {
		t.Errorf("Build() mismatch (-want +got):\n%s", diff)
	}
}

func TestBlockHost(t *testing.T) {
	tests := []struct {
		name   string
		in     datum.Address
		offset int
		want   Address
	}{
		{
			name: "instance block uses its first address",
			in:   datum.Address{Address: "fd20:0:77::1:0:0/96", Gateway: "fd20:0:77::1", Primary: true},
			want: Address{
				Host: netip.MustParseAddr("fd20:0:77::1:0:0"), Bits: 128,
				Block:   netip.MustParsePrefix("fd20:0:77::1:0:0/96"),
				Gateway: netip.MustParseAddr("fd20:0:77::1"), Primary: true,
			},
		},
		{
			name:   "connector block uses the next address",
			in:     datum.Address{Address: "fd20:0:77:1:0:9::/96"},
			offset: 1,
			want: Address{
				Host: netip.MustParseAddr("fd20:0:77:1:0:9:0:1"), Bits: 128,
				Block: netip.MustParsePrefix("fd20:0:77:1:0:9::/96"),
			},
		},
		{
			name: "interface address in a subnet is kept as reported",
			in:   datum.Address{Address: "fd20:0:77:1::20/64"},
			want: Address{Host: netip.MustParseAddr("fd20:0:77:1::20"), Bits: 64},
		},
		{
			name: "bare address",
			in:   datum.Address{Address: "2001:db8::7"},
			want: Address{Host: netip.MustParseAddr("2001:db8::7"), Bits: 128},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := blockHost(tt.in, tt.offset)
			if !ok {
				t.Fatalf("blockHost(%q) failed", tt.in.Address)
			}
			if diff := cmp.Diff(tt.want, got, cmp.Comparer(func(a, b netip.Addr) bool { return a == b }),
				cmp.Comparer(func(a, b netip.Prefix) bool { return a == b })); diff != "" {
				t.Errorf("blockHost(%q) mismatch (-want +got):\n%s", tt.in.Address, diff)
			}
		})
	}
}

func TestQuantities(t *testing.T) {
	cpu := map[string]float64{"250m": 0.25, "1000m": 1, "2": 2, "": 0}
	for in, want := range cpu {
		if got := parseCPU(in); got != want {
			t.Errorf("parseCPU(%q) = %v, want %v", in, got, want)
		}
	}
	mem := map[string]int{"512Mi": 512, "2048Mi": 2048, "2Gi": 2048, "1048576": 1, "bogus": 0}
	for in, want := range mem {
		if got := parseMemoryMB(in); got != want {
			t.Errorf("parseMemoryMB(%q) = %v, want %v", in, got, want)
		}
	}
}
