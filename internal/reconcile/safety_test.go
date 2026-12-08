// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// Deleting a VM in NetBox deletes its interfaces and their addresses too.
// Pruning must not take an address someone added to a Datum VM with it.
func TestPruneKeepsObjectsPeopleAddedToAVM(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	inv := fixtureInventory(t)
	apply(t, nb, plan(t, nb, owner, Desired(inv, v), nil, true))

	gone := inv.Instances[0]
	var vmID, ifaceID int
	for _, o := range srv.All(KindVM.Endpoint) {
		if o["name"] == gone.Name {
			vmID = int(o["id"].(float64))
		}
	}
	for _, o := range srv.All(KindVMInterface.Endpoint) {
		if refID(o["virtual_machine"]) == float64(vmID) {
			ifaceID = int(o["id"].(float64))
		}
	}
	if vmID == 0 || ifaceID == 0 {
		t.Fatal("fixture VM or its interface not found")
	}
	theirs := srv.Put(KindIP.Endpoint, map[string]any{
		"address": "192.0.2.10/32", "assigned_object_type": KindVMInterface.Name, "assigned_object_id": float64(ifaceID),
	})

	inv.Instances = inv.Instances[1:]
	p := plan(t, nb, owner, Desired(inv, v), nil, true)
	res, err := Apply(context.Background(), nb, p)
	if err != nil {
		t.Fatal(err)
	}
	refused := map[string]bool{}
	for _, r := range res {
		if r.Action == ActionDelete && r.Outcome == OutcomeFailed {
			if !strings.Contains(r.Error, "192.0.2.10/32") {
				t.Errorf("%s %s refused for the wrong reason: %s", r.Label, r.Name, r.Error)
			}
			refused[r.Kind] = true
		}
	}
	if !refused[KindVM.Name] || !refused[KindVMInterface.Name] {
		t.Errorf("refused deletes = %v, want the VM and its interface", refused)
	}
	if srv.Get(KindIP.Endpoint, theirs) == nil {
		t.Error("an address people made was in the cascade")
	}
	// The plugin's own address on that interface is still pruned.
	for _, o := range srv.All(KindIP.Endpoint) {
		if refID(o["owner"]) == float64(owner.ID) && o["assigned_object_id"] == float64(ifaceID) {
			t.Errorf("owned address %v on the departed VM was kept", o["address"])
		}
	}
}

// NetBox replaces an object's whole tag list on update, so an update must
// not drop tags people added.
func TestUpdateKeepsTagsPeopleAdded(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	inv := fixtureInventory(t)
	apply(t, nb, plan(t, nb, owner, Desired(inv, v), nil, false))

	var vmID int
	for _, o := range srv.All(KindVM.Endpoint) {
		if o["name"] == inv.Instances[0].Name {
			vmID = int(o["id"].(float64))
		}
	}
	srv.Patch(KindVM.Endpoint, vmID, map[string]any{"tags": []any{
		map[string]any{"slug": TagSlug}, map[string]any{"slug": "monitored"},
	}})
	inv.Instances[0].Workload = "renamed" // changes the description
	p := plan(t, nb, owner, Desired(inv, v), nil, false)
	if got := p.Summary()[ActionUpdate]; got == 0 {
		t.Fatal("no update planned")
	}
	apply(t, nb, p)
	tags, _ := srv.Get(KindVM.Endpoint, vmID)["tags"].([]any)
	var slugs []string
	for _, tag := range tags {
		slugs = append(slugs, tag.(map[string]any)["slug"].(string))
	}
	if len(slugs) != 2 {
		t.Errorf("tags after update = %v, want %s and monitored", slugs, TagSlug)
	}
}

// Two overlapping runs can both create an object before either sees the
// other's. The extra copy must surface as an orphan, and prune removes it.
func TestDuplicateDatumIDIsAnOrphan(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	records := Desired(fixtureInventory(t), v)
	apply(t, nb, plan(t, nb, owner, records, nil, false))
	svc := srv.All(KindService.Endpoint)[0]
	keep := int(svc["id"].(float64))
	delete(svc, "id")
	extra := srv.Put(KindService.Endpoint, svc) // as a racing run would

	p := plan(t, nb, owner, records, nil, false)
	var found bool
	for _, c := range p.Changes {
		if c.Action == ActionOrphan && c.NetBoxID == extra {
			found = true
		} else if c.Action != ActionUnchanged {
			t.Errorf("%s %s %s %v", c.Action, c.Label, c.Name, c.Fields)
		}
	}
	if !found {
		t.Fatal("the duplicate is not reported")
	}
	apply(t, nb, plan(t, nb, owner, records, nil, true))
	if srv.Get(KindService.Endpoint, extra) != nil || srv.Get(KindService.Endpoint, keep) == nil {
		t.Error("prune did not remove the newer duplicate and keep the original")
	}
}

// A MAC address is identified by its address, not a name, and is recovered
// in place like any other object that lost its datum_id.
func TestPruneRecoversMACIdentity(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	records := Desired(fixtureInventory(t), v)
	apply(t, nb, plan(t, nb, owner, records, nil, true))
	macs := srv.All(KindMAC.Endpoint)
	if len(macs) == 0 {
		t.Fatal("the fixture has no MAC addresses")
	}
	id := int(macs[0]["id"].(float64))
	cf := macs[0]["custom_fields"].(map[string]any)
	cf[FieldID] = ""
	srv.Patch(KindMAC.Endpoint, id, map[string]any{"custom_fields": cf})

	p := plan(t, nb, owner, records, nil, true)
	for _, c := range p.Changes {
		if c.Kind == KindMAC.Name && (c.Action == ActionCreate || c.Action == ActionDelete) {
			t.Errorf("%s MAC address %s, want it recovered in place", c.Action, c.Name)
		}
	}
	apply(t, nb, p)
	if got := srv.Get(KindMAC.Endpoint, id)["custom_fields"].(map[string]any)[FieldID]; got == "" {
		t.Error("datum_id not restored")
	}
}

// NetBox validates unique custom fields on every save, so with prune the
// duplicate must be deleted before the kept object is updated.
func TestPruneDeletesDuplicatesBeforeUpdating(t *testing.T) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	inv := fixtureInventory(t)
	apply(t, nb, plan(t, nb, owner, Desired(inv, v), nil, false))
	svc := srv.All(KindService.Endpoint)[0]
	delete(svc, "id")
	extra := srv.Put(KindService.Endpoint, svc)
	srv.Patch(KindService.Endpoint, int(srv.All(KindService.Endpoint)[0]["id"].(float64)), map[string]any{"description": "stale"})

	p := plan(t, nb, owner, Desired(inv, v), nil, true)
	del, upd := -1, -1
	for i, c := range p.Changes {
		if c.NetBoxID == extra && c.Action == ActionDelete {
			del = i
		}
		if c.Kind == KindService.Name && c.Action == ActionUpdate {
			upd = i
		}
	}
	if del < 0 || upd < 0 || del > upd {
		t.Errorf("duplicate delete at %d, service update at %d; want the delete first", del, upd)
	}
}

// A duplicate from a source that could not be read is kept, like the
// source's other objects.
func TestPruneKeepsDuplicateFromUnreadableSource(t *testing.T) {
	srv, nb, owner := setup(t)
	records := Desired(fixtureInventory(t), netbox.Version{Major: 4, Minor: 7})
	apply(t, nb, plan(t, nb, owner, records, nil, false))
	svc := srv.All(KindService.Endpoint)[0]
	delete(svc, "id")
	extra := srv.Put(KindService.Endpoint, svc)
	p := plan(t, nb, owner, nil, []string{"compute", "networks", "nlb", "alb", "metal", "connect"}, true)
	for _, c := range p.Changes {
		if c.NetBoxID == extra && c.kind == KindService && c.Action == ActionDelete {
			t.Fatal("duplicate from unreadable compute source scheduled for deletion")
		}
	}
}

// An instance recreated under the same name gets a new UID. NetBox refuses a
// second VM of that name and a second copy of its addresses, so a run, with
// or without prune, takes over the old objects in place and settles in one.
func TestAdoptsReplacedInstance(t *testing.T) {
	for _, prune := range []bool{false, true} {
		t.Run(fmt.Sprintf("prune=%t", prune), func(t *testing.T) { testAdoptsReplacedInstance(t, prune) })
	}
}

func testAdoptsReplacedInstance(t *testing.T, prune bool) {
	srv, nb, owner := setup(t)
	v := netbox.Version{Major: 4, Minor: 7}
	inv := fixtureInventory(t)
	apply(t, nb, plan(t, nb, owner, Desired(inv, v), nil, true))
	vms := len(srv.All(KindVM.Endpoint))

	inv = fixtureInventory(t)
	inv.Instances[0].ID = "replacement-uid"
	records := Desired(inv, v)
	p := plan(t, nb, owner, records, nil, prune)
	for _, c := range p.Changes {
		if c.Action == ActionCreate || c.Action == ActionDelete {
			t.Errorf("%s %s %s, want the old object taken over", c.Action, c.Label, c.Name)
		}
	}
	apply(t, nb, p)
	if got := len(srv.All(KindVM.Endpoint)); got != vms {
		t.Errorf("VMs = %d, want %d", got, vms)
	}
	if again := plan(t, nb, owner, records, nil, prune); again.Summary()[ActionUnchanged] != len(again.Changes) {
		t.Errorf("not settled after one run: %v", again.Summary())
	}
}

// Prune lists every dependent kind before deleting its parent, so the sync
// user's view permission must cover each one, or the list is refused (403)
// and the parent can never be pruned.
func TestReadPermissionCoversDependents(t *testing.T) {
	view := map[string]bool{}
	for _, p := range Permissions() {
		if slices.Contains(p.Actions, "view") && p.Constraints == nil {
			for _, ot := range p.ObjectTypes {
				view[ot] = true
			}
		}
	}
	for _, k := range []Kind{KindVM, KindDevice, KindVMInterface, KindInterface} {
		for _, d := range dependents(k) {
			if !view[d.ctype] {
				t.Errorf("no view permission for %s, which prune reads before deleting a %s", d.ctype, k.Label)
			}
		}
	}
}
