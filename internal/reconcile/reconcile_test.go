// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"context"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
	"github.com/dlotterman/datumctl-netbox/internal/netbox/netboxtest"
)

const testProject = "project-uid-1"

func fixtureInventory(t *testing.T) *inventory.Inventory {
	t.Helper()
	snap, err := datum.Read(context.Background(), datum.FixtureLister{Dir: "../../testdata/project"}, datum.AllSources)
	if err != nil {
		t.Fatal(err)
	}
	return inventory.Build(snap, inventory.Project{Org: "example-org", Name: "example-project", UID: testProject})
}

// setup starts a fake NetBox with the plugin's owner in place.
func setup(t *testing.T) (*netboxtest.Server, *netbox.Client, Owner) {
	t.Helper()
	srv := netboxtest.New()
	t.Cleanup(srv.Close)
	nb, err := netbox.New(netbox.Config{URL: srv.URL, Token: "nbt_test.token", AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	id := srv.Put("users/owners", map[string]any{"name": OwnerName})
	return srv, nb, Owner{ID: id, Name: OwnerName}
}

func plan(t *testing.T, nb *netbox.Client, owner Owner, records []Record, skipped []string, prune bool) *Plan {
	t.Helper()
	p, err := MakePlan(context.Background(), nb, records, PlanOptions{Owner: owner, Project: testProject, Skipped: skipped, Prune: prune})
	if err != nil {
		t.Fatalf("MakePlan() error = %v", err)
	}
	return p
}

func apply(t *testing.T, nb *netbox.Client, p *Plan) []Result {
	t.Helper()
	res, err := Apply(context.Background(), nb, p)
	if err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	for _, r := range res {
		if r.Outcome != OutcomeDone {
			t.Errorf("Apply() %s %s %s: %s %s", r.Action, r.Label, r.Name, r.Outcome, r.Error)
		}
	}
	return res
}

func TestSyncIsIdempotent(t *testing.T) {
	srv, nb, owner := setup(t)
	records := Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 7})

	first := plan(t, nb, owner, records, nil, false)
	if got, want := first.Summary()[ActionCreate], len(records); got != want {
		t.Fatalf("first plan creates %d, want %d", got, want)
	}
	apply(t, nb, first)

	writes := srv.Writes()
	second := plan(t, nb, owner, records, nil, false)
	if diff := cmp.Diff(map[Action]int{ActionUnchanged: len(records)}, second.Summary()); diff != "" {
		for _, c := range second.Changes {
			if c.Action != ActionUnchanged {
				t.Logf("%s %s %s %v", c.Action, c.Label, c.Name, c.Fields)
			}
		}
		t.Fatalf("second plan mismatch (-want +got):\n%s", diff)
	}
	apply(t, nb, second)
	if srv.Writes() != writes {
		t.Errorf("an unchanged sync wrote %d times, want 0", srv.Writes()-writes)
	}

	// Every object is owned, tagged and marked.
	for _, k := range AllKinds {
		for _, o := range srv.All(k.Endpoint) {
			if !hasTag(o, TagSlug) || refID(o["owner"]) != float64(owner.ID) || customField(o, FieldID) == "" {
				t.Errorf("%s %v is not owned, tagged and marked", k.Label, o["id"])
			}
		}
	}
}

func TestDeferredPrimaryIP(t *testing.T) {
	srv, nb, owner := setup(t)
	records := Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 7})
	apply(t, nb, plan(t, nb, owner, records, nil, false))
	for _, vm := range srv.All(KindVM.Endpoint) {
		if vm["primary_ip6"] == nil {
			t.Errorf("VM %v has no primary_ip6", vm["name"])
		}
	}
	for _, dev := range srv.All(KindDevice.Endpoint) {
		if dev["primary_ip6"] == nil {
			t.Errorf("device %v has no primary_ip6", dev["name"])
		}
	}
}

func TestDriftRevertsOwnedFieldsOnly(t *testing.T) {
	srv, nb, owner := setup(t)
	records := Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 7})
	apply(t, nb, plan(t, nb, owner, records, nil, false))

	vrf := srv.All(KindVRF.Endpoint)[0]
	id := int(vrf["id"].(float64))
	srv.Patch(KindVRF.Endpoint, id, map[string]any{"description": "edited by a person", "comments": "keep me"})

	p := plan(t, nb, owner, records, nil, false)
	var updates []Change
	for _, c := range p.Changes {
		if c.Action == ActionUpdate {
			updates = append(updates, c)
		}
	}
	if len(updates) != 1 || !cmp.Equal(updates[0].Fields, []string{"description"}) {
		t.Fatalf("plan after drift = %+v, want one VRF update of description", updates)
	}
	apply(t, nb, p)
	got := srv.Get(KindVRF.Endpoint, id)
	if got["comments"] != "keep me" || strings.Contains(got["description"].(string), "person") {
		t.Errorf("after sync: description %q comments %q; want the owned description restored and comments kept", got["description"], got["comments"])
	}
}

func TestConflictWithUnownedGlobalAddress(t *testing.T) {
	srv, nb, owner := setup(t)
	// A person already recorded one of the NLB addresses.
	srv.Put(KindIP.Endpoint, map[string]any{"address": "2001:db8:c::1/128", "vrf": nil, "description": "ours"})
	records := Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 7})
	p := plan(t, nb, owner, records, nil, false)
	var conflicts []string
	for _, c := range p.Changes {
		if c.Action == ActionConflict {
			conflicts = append(conflicts, c.Name)
		}
	}
	if diff := cmp.Diff([]string{"2001:db8:c::1/128"}, conflicts); diff != "" {
		t.Fatalf("conflicts mismatch (-want +got):\n%s", diff)
	}
	res, err := Apply(context.Background(), nb, p)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if r.Outcome == OutcomeFailed {
			t.Errorf("a conflict must be skipped, not fail the run: %s %s: %s", r.Label, r.Name, r.Error)
		}
	}
	// The person's object is untouched.
	for _, o := range srv.All(KindIP.Endpoint) {
		if o["description"] == "ours" && o["owner"] != nil {
			t.Error("the unowned address was taken over")
		}
	}
}

func deletes(p *Plan) map[string]int {
	out := map[string]int{}
	for _, c := range p.Changes {
		if c.Action == ActionDelete {
			out[c.Label]++
		}
	}
	return out
}

func TestPruneEnforcesTheRun(t *testing.T) {
	srv, nb, owner := setup(t)
	inv := fixtureInventory(t)
	apply(t, nb, plan(t, nb, owner, Desired(inv, netbox.Version{Major: 4, Minor: 7}), nil, false))

	// An owned object from another project must never be touched.
	srv.Put(KindVRF.Endpoint, map[string]any{
		"name": "other", "owner": map[string]any{"id": float64(owner.ID)}, "tags": []any{map[string]any{"slug": TagSlug}},
		"custom_fields": map[string]any{FieldID: "other-vrf", FieldProject: "another-project", FieldRef: "networks: Network x"},
	})

	t.Run("removed load balancer", func(t *testing.T) {
		gone := *inv
		gone.LoadBalancers = nil
		records := Desired(&gone, netbox.Version{Major: 4, Minor: 7})
		// While nlb can't be read, its addresses are kept.
		if got := deletes(plan(t, nb, owner, records, []string{"nlb"}, true)); len(got) != 0 {
			t.Errorf("deletes with nlb unreadable = %v, want none", got)
		}
		if diff := cmp.Diff(map[string]int{"IP address": 2}, deletes(plan(t, nb, owner, records, nil, true))); diff != "" {
			t.Errorf("deletes mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("skip instances", func(t *testing.T) {
		noInstances := *inv
		noInstances.Instances, noInstances.Services = nil, nil
		got := deletes(plan(t, nb, owner, Desired(&noInstances, netbox.Version{Major: 4, Minor: 7}), nil, true))
		want := map[string]int{"VM": 5, "VM interface": 5, "IP address": 5, "Prefix": 5, "Service": 5}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("deletes mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("object that lost its datum_id", func(t *testing.T) {
		vrf := srv.All(KindVRF.Endpoint)[0]
		srv.Patch(KindVRF.Endpoint, int(vrf["id"].(float64)), map[string]any{
			"custom_fields": map[string]any{FieldID: "", FieldProject: testProject, FieldRef: vrf["custom_fields"].(map[string]any)[FieldRef]},
		})
		p := plan(t, nb, owner, Desired(inv, netbox.Version{Major: 4, Minor: 7}), nil, true)
		if got := deletes(p)["VRF"]; got != 0 {
			t.Fatalf("VRF deletes = %d", got)
		}
		if got := p.Summary()[ActionCreate]; got != 0 {
			t.Fatalf("creates = %d", got)
		}
		apply(t, nb, p)
		if got := plan(t, nb, owner, Desired(inv, netbox.Version{Major: 4, Minor: 7}), nil, true); got.Summary()[ActionUnchanged] != len(got.Changes) {
			t.Fatal("repair did not converge in one run")
		}

	})

	t.Run("unmarked unreadable source", func(t *testing.T) {
		srv.Put(KindIP.Endpoint, map[string]any{
			"address": "2001:db8::99/128", "owner": map[string]any{"id": float64(owner.ID)},
			"custom_fields": map[string]any{FieldID: "", FieldProject: testProject, FieldRef: "connect: Binding unavailable"},
		})
		p := plan(t, nb, owner, Desired(inv, netbox.Version{Major: 4, Minor: 7}), []string{"connect"}, true)
		if len(deletes(p)) != 0 {
			t.Fatal("unreadable source scheduled for deletion")
		}
	})

	t.Run("apply", func(t *testing.T) {
		gone := *inv
		gone.LoadBalancers = nil
		apply(t, nb, plan(t, nb, owner, Desired(&gone, netbox.Version{Major: 4, Minor: 7}), nil, true))
		for _, o := range srv.All(KindVRF.Endpoint) {
			if customField(o, FieldProject) == "another-project" {
				return
			}
		}
		t.Error("another project's VRF was deleted")
	})
}

func TestServicesBeforePortMappings(t *testing.T) {
	records := Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 6})
	for _, r := range records {
		if r.Kind != KindService {
			continue
		}
		if _, ok := r.Fields["port_mappings"]; ok {
			t.Fatalf("service %s uses port_mappings on NetBox 4.6", r.Name)
		}
		if r.Fields["protocol"] != "tcp" || r.Fields["ports"] == nil {
			t.Errorf("service %s: protocol %v ports %v, want tcp and its ports", r.Name, r.Fields["protocol"], r.Fields["ports"])
		}
	}
}

func TestSlugify(t *testing.T) {
	tests := map[string]string{
		"datum-us-central-1":       "datum-us-central-1",
		"Datum Bare Metal":         "datum-bare-metal",
		"ExampleVendor-EX-2U-GPU!": "examplevendor-ex-2u-gpu",
		"--a__b--":                 "a__b",
	}
	for in, want := range tests {
		if got := slugify(in); got != want {
			t.Errorf("slugify(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDesiredCoversEverySource(t *testing.T) {
	counts := map[string]int{}
	for _, r := range Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 7}) {
		counts[r.Kind.Label]++
	}
	// From testdata/project: 1 network, 2 subnets, 5 instances, 2 NLB
	// addresses, 3 services, 1 Connect binding and 2 machines.
	want := map[string]int{
		"Tenant": 1, "Site group": 1, "Site": 2, "Cluster type": 1, "Cluster": 2, "Platform": 2, "Role": 2,
		"Manufacturer": 2, "Device type": 2, "VRF": 1, "Prefix": 1 + 2 + 5 + 1 + 1, "VM": 5, "Device": 2,
		"VM interface": 5, "Interface": 2, "MAC address": 1, "IP address": 5 + 2 + 1 + 2, "Service": 5,
	}
	if diff := cmp.Diff(want, counts); diff != "" {
		t.Errorf("Desired() record counts mismatch (-want +got):\n%s", diff)
	}
}
