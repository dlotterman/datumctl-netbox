// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// forbidding is a Lister that refuses some resources, as Datum does when the
// caller lacks a role.
type forbidding struct {
	datum.Lister
	deny map[datum.Resource]bool
}

func (f forbidding) List(ctx context.Context, r datum.Resource) ([]json.RawMessage, error) {
	if f.deny[r] {
		return nil, datum.ErrForbidden
	}
	return f.Lister.List(ctx, r)
}

// inventoryDenying reads the fixture project with some resources forbidden,
// and returns the inventory with the sources that were skipped.
func inventoryDenying(t *testing.T, deny ...datum.Resource) (*inventory.Inventory, []string) {
	t.Helper()
	l := forbidding{Lister: datum.FixtureLister{Dir: "../../testdata/project"}, deny: map[datum.Resource]bool{}}
	for _, r := range deny {
		l.deny[r] = true
	}
	snap, err := datum.Read(context.Background(), l, datum.AllSources)
	if err != nil {
		t.Fatal(err)
	}
	inv := inventory.Build(snap, inventory.Project{Org: "example-org", Name: "example-project", UID: testProject})
	var skipped []string
	for _, s := range inv.Sources {
		if s.State != datum.StateRead {
			skipped = append(skipped, string(s.Source))
		}
	}
	if len(skipped) == 0 {
		t.Fatal("no source was skipped")
	}
	return inv, skipped
}

// An unreadable source says nothing about what exists, so a pruning run
// must leave everything an earlier full run wrote exactly as it is: not just
// the source's own objects, but the fields other objects take from it.
func TestUnreadableSourceChangesNothing(t *testing.T) {
	tests := []struct {
		name string
		deny []datum.Resource
	}{
		{"networks", []datum.Resource{datum.Networks}},
		{"compute partly read", []datum.Resource{datum.InstanceTypes}},
		{"nlb", []datum.Resource{datum.NetworkLoadBalancers}},
		{"nlb routes", []datum.Resource{datum.NetworkLoadBalancerRoutes}},
		{"alb", []datum.Resource{datum.HTTPProxies}},
		{"connect", []datum.Resource{datum.ConnectNetworkBindings}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv, nb, owner := setup(t)
			v := netbox.Version{Major: 4, Minor: 7}
			apply(t, nb, plan(t, nb, owner, Desired(fixtureInventory(t), v), nil, true))
			writes := srv.Writes()

			inv, skipped := inventoryDenying(t, tc.deny...)
			p := plan(t, nb, owner, Desired(inv, v), skipped, true)
			for _, c := range p.Changes {
				if c.Action != ActionUnchanged {
					t.Errorf("%s %s %s %v %s", c.Action, c.Label, c.Name, c.Fields, c.Reason)
				}
			}
			apply(t, nb, p)
			if srv.Writes() != writes {
				t.Errorf("run with %s unreadable wrote %d times, want 0", skipped, srv.Writes()-writes)
			}
		})
	}
}

// A new address can't be placed while its VRF is unknown: it is held, not
// created in the global table, and its VM doesn't churn waiting for it.
func TestNewAddressHeldWhileNetworksUnreadable(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	full := Desired(fixtureInventory(t), v)
	var withoutIPs []Record
	for _, r := range full {
		if r.Kind != KindIP && !(r.Kind == KindPrefix && r.Origin == "compute") {
			withoutIPs = append(withoutIPs, r)
		}
	}
	// The first run wrote everything but the instances' addresses (as if
	// they were assigned afterwards).
	p := plan(t, nb, owner, withoutIPs, nil, false)
	if _, err := Apply(context.Background(), nb, p); err != nil {
		t.Fatal(err)
	}
	ipsBefore := len(srv.All(KindIP.Endpoint))

	inv, skipped := inventoryDenying(t, datum.Networks)
	p = plan(t, nb, owner, Desired(inv, v), skipped, true)
	held := 0
	for _, c := range p.Changes {
		switch {
		case c.Action == ActionHold:
			held++
		case c.Action == ActionCreate && (c.Kind == KindIP.Name || c.Kind == KindPrefix.Name) && !strings.HasPrefix(c.Source, "NLB "):
			t.Errorf("created %s %s while its VRF is unknown", c.Label, c.Name)
		case c.Action == ActionUpdate && c.Kind == KindVM.Name:
			t.Errorf("VM %s updated (%v) while its address is held", c.Name, c.Fields)
		}
	}
	if held == 0 {
		t.Fatal("no address was held")
	}
	res, err := Apply(context.Background(), nb, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.Action == ActionHold && r.Outcome != OutcomeSkipped {
			t.Errorf("held %s %s: outcome %s", r.Label, r.Name, r.Outcome)
		}
	}
	for _, ip := range srv.All(KindIP.Endpoint)[ipsBefore:] {
		if ip["vrf"] == nil && ip["role"] == nil {
			t.Errorf("instance address %v written to the global table", ip["address"])
		}
	}
}

// A network or subnet whose status is briefly empty is still in Datum, so a
// pruning run must keep its prefix rather than delete it.
func TestEmptyNetworkStatusKeepsPrefixes(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	apply(t, nb, plan(t, nb, owner, Desired(fixtureInventory(t), v), nil, true))
	writes := srv.Writes()

	snap, err := datum.Read(context.Background(), datum.FixtureLister{Dir: "../../testdata/project"}, datum.AllSources)
	if err != nil {
		t.Fatal(err)
	}
	snap.Networks[0].Status.IPAM = nil
	snap.Subnets[0].Status.StartAddress = ""
	inv := inventory.Build(snap, inventory.Project{Org: "example-org", Name: "example-project", UID: testProject})
	p := plan(t, nb, owner, Desired(inv, v), nil, true)
	for _, c := range p.Changes {
		if c.Action != ActionUnchanged {
			t.Errorf("%s %s %s %v %s", c.Action, c.Label, c.Name, c.Fields, c.Reason)
		}
	}
	apply(t, nb, p)
	if srv.Writes() != writes {
		t.Errorf("wrote %d times, want 0", srv.Writes()-writes)
	}
}

// A new network without address space yet gets its VRF; its prefix waits.
func TestNewNetworkWithoutPrefixIsHeld(t *testing.T) {
	_, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	snap, err := datum.Read(context.Background(), datum.FixtureLister{Dir: "../../testdata/project"}, datum.AllSources)
	if err != nil {
		t.Fatal(err)
	}
	snap.Networks[0].Status.IPAM = nil
	inv := inventory.Build(snap, inventory.Project{Org: "example-org", Name: "example-project", UID: testProject})
	p := plan(t, nb, owner, Desired(inv, v), nil, false)
	var vrf, held bool
	for _, c := range p.Changes {
		vrf = vrf || (c.Kind == KindVRF.Name && c.Action == ActionCreate)
		held = held || (c.Kind == KindPrefix.Name && c.Action == ActionWait)
	}
	if !vrf || !held {
		t.Errorf("VRF created = %t, prefix held = %t; want both", vrf, held)
	}
}
