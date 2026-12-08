// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// Outcome is what happened to one change when it was applied.
type Outcome string

// Outcomes.
const (
	OutcomeDone    Outcome = "done"
	OutcomeSkipped Outcome = "skipped"
	OutcomeFailed  Outcome = "failed"
	// OutcomeWaiting is a record left for a later run because Datum hasn't
	// finished it; it isn't a failure.
	OutcomeWaiting Outcome = "waiting"
)

// Result is the applied outcome of one change.
type Result struct {
	Change
	Outcome Outcome `json:"outcome"`
	Error   string  `json:"error,omitempty"`
}

// Apply makes the plan's changes. It continues past per-object failures:
// a failed object is reported, and objects that depend on it are skipped.
// Unchanged objects and orphans (without prune) are not touched.
func Apply(ctx context.Context, nb *netbox.Client, p *Plan) ([]Result, error) {
	ids := map[Ref]int{}
	for ref, obj := range p.existing {
		ids[ref] = obj.ID()
	}
	failed := map[Ref]string{}
	var results []Result
	var deferred []*Change

	for i := range p.Changes {
		c := &p.Changes[i]
		res := Result{Change: *c}
		switch c.Action {
		case ActionUnchanged, ActionOrphan:
			continue
		case ActionConflict, ActionHold:
			res.Outcome, res.Error = OutcomeSkipped, c.Reason
			failed[c.record.ref()] = c.Reason
		case ActionWait:
			res.Outcome, res.Error = OutcomeWaiting, c.Reason
			failed[c.record.ref()] = c.Reason
		case ActionCreate, ActionUpdate:
			if dep, ok := missingDependency(c.record, ids, failed); ok {
				res.Outcome, res.Error = OutcomeSkipped, "depends on "+dep
				if c.Action == ActionCreate {
					failed[c.record.ref()] = res.Error
				}
				break
			}
			body := payload(c.record, ids, p.owner, p.project, c.Action == ActionCreate)
			if c.Action == ActionUpdate {
				setTags(body, p.existing[c.record.ref()])
			}
			var obj netbox.Object
			var err error
			if c.Action == ActionCreate {
				obj, err = nb.Create(ctx, c.kind.Endpoint, body)
			} else {
				obj, err = nb.Update(ctx, c.kind.Endpoint, c.NetBoxID, body)
			}
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return results, err
				}
				res.Outcome, res.Error = OutcomeFailed, err.Error()
				// A failed update leaves the object in place, so what
				// refers to it can still be written.
				if c.Action == ActionCreate {
					failed[c.record.ref()] = c.Label + " " + c.Name
				}
				break
			}
			ids[c.record.ref()] = obj.ID()
			res.NetBoxID = obj.ID()
			res.Outcome = OutcomeDone
			if len(c.record.Deferred) > 0 {
				deferred = append(deferred, c)
			}
		case ActionDelete:
			if err := deleteOwned(ctx, nb, c, p); err != nil {
				if errors.Is(err, context.Canceled) {
					return results, err
				}
				res.Outcome, res.Error = OutcomeFailed, err.Error()
			} else {
				res.Outcome = OutcomeDone
			}
		}
		results = append(results, res)
	}

	// Second pass: references to objects written after their owner, such as a
	// VM's primary IP. Unchanged records whose deferred references changed
	// were planned as updates, so they are handled here too.
	for _, c := range deferred {
		body := map[string]any{}
		for field, ref := range c.record.Deferred {
			if id, ok := ids[ref]; ok {
				body[field] = id
			}
		}
		if len(body) == 0 {
			continue
		}
		if _, err := nb.Update(ctx, c.kind.Endpoint, ids[c.record.ref()], body); err != nil {
			results = append(results, Result{Change: *c, Outcome: OutcomeFailed, Error: "setting " + keys(body) + ": " + err.Error()})
		}
	}
	return results, nil
}

// missingDependency reports a reference whose target failed or doesn't exist.
func missingDependency(r *Record, ids map[Ref]int, failed map[Ref]string) (string, bool) {
	check := func(ref Ref) (string, bool) {
		if why, ok := failed[ref]; ok {
			return ref.Kind.Label + " " + ref.ID + " (" + why + ")", true
		}
		if _, ok := ids[ref]; !ok {
			return ref.Kind.Label + " " + ref.ID + " (not written)", true
		}
		return "", false
	}
	for _, ref := range r.Refs {
		if dep, bad := check(ref); bad {
			return dep, true
		}
	}
	return "", false
}

// payload builds the request body for r. On update only owned fields are
// sent, so fields people set (comments, contacts, their own custom fields)
// are left alone.
func payload(r *Record, ids map[Ref]int, owner Owner, project string, create bool) map[string]any {
	body := make(map[string]any, len(r.Fields)+len(r.Refs)+4)
	for k, v := range r.Fields {
		body[k] = v
	}
	for k, ref := range r.Refs {
		body[k] = ids[ref]
	}
	for k, refs := range r.RefLists {
		if r.Keep[k] {
			continue
		}
		list := make([]int, 0, len(refs))
		for _, ref := range refs {
			if id, ok := ids[ref]; ok {
				list = append(list, id)
			}
		}
		body[k] = list
	}
	if !create {
		for k, ref := range r.Deferred {
			if id, ok := ids[ref]; ok {
				body[k] = id
			}
		}
	}
	cf := markerFields(r, project)
	for k, v := range r.CustomFields {
		cf[k] = v
	}
	for k := range r.Keep {
		name, isCF := strings.CutPrefix(k, "custom_fields.")
		if isCF {
			delete(cf, name)
		} else {
			delete(body, k)
		}
	}
	body["custom_fields"] = cf
	body["owner"] = owner.ID
	body["tags"] = []map[string]any{{"slug": TagSlug}}
	return body
}

// setTags adjusts an update's tags: NetBox replaces the whole list, so tags
// people added are sent back with the plugin's, and when the plugin's tag is
// already there, tags aren't sent at all.
func setTags(body map[string]any, existing netbox.Object) {
	if hasTag(existing, TagSlug) {
		delete(body, "tags")
		return
	}
	tags := []map[string]any{{"slug": TagSlug}}
	list, _ := existing["tags"].([]any)
	for _, t := range list {
		if m, ok := t.(map[string]any); ok {
			if slug, ok := m["slug"].(string); ok && slug != "" {
				tags = append(tags, map[string]any{"slug": slug})
			}
		}
	}
	body["tags"] = tags
}

// deleteOwned deletes an orphan after re-reading it, so an object that
// changed hands since planning is never deleted.
func deleteOwned(ctx context.Context, nb *netbox.Client, c *Change, p *Plan) error {
	objs, err := nb.List(ctx, c.kind.Endpoint, map[string][]string{"id": {fmt.Sprint(c.NetBoxID)}})
	if err != nil {
		return err
	}
	for _, o := range objs {
		if o.ID() != c.NetBoxID {
			continue // id filter ignored
		}
		if refID(o["owner"]) != float64(p.owner.ID) || customField(o, FieldProject) != p.project || customField(o, FieldID) != c.DatumID {
			return fmt.Errorf("not deleted: %s %s is no longer owned by this project", c.Label, c.Name)
		}
		if why, err := foreignDependent(ctx, nb, c.kind, c.NetBoxID, p); err != nil {
			return err
		} else if why != "" {
			return fmt.Errorf("not deleted: %s %s has %s, which NetBox would delete with it", c.Label, c.Name, why)
		}
		return nb.Delete(ctx, c.kind.Endpoint, c.NetBoxID)
	}
	return nil // already gone
}

// dependent is a kind of object NetBox deletes along with its parent.
type dependent struct {
	label    string
	endpoint string
	filter   string // the list filter on the parent's ID
	// field holds the parent reference; with objType set it is a generic
	// reference, and objType+"_type" must name the parent's type.
	field   string
	objType string
	kind    *Kind // set when the dependent has dependents of its own
	// ctype is the dependent's object type, which the sync user must be
	// allowed to view.
	ctype string
}

// dependents lists what NetBox cascades to when an object of kind k is
// deleted. The owner-constrained permissions check only the object deleted,
// not the cascade, so the plugin checks it itself.
func dependents(k Kind) []dependent {
	switch k.Name {
	case KindVM.Name:
		return []dependent{
			{"VM interface", "virtualization/interfaces", "virtual_machine_id", "virtual_machine", "", &KindVMInterface, KindVMInterface.Name},
			{"virtual disk", "virtualization/virtual-disks", "virtual_machine_id", "virtual_machine", "", nil, "virtualization.virtualdisk"},
			{"service", "ipam/services", "virtual_machine_id", "parent_object", KindVM.Name, nil, KindService.Name},
		}
	case KindDevice.Name:
		deps := []dependent{
			{"interface", "dcim/interfaces", "device_id", "device", "", &KindInterface, KindInterface.Name},
			{"service", "ipam/services", "device_id", "parent_object", KindDevice.Name, nil, KindService.Name},
		}
		for _, c := range []string{"console-ports", "console-server-ports", "power-ports", "power-outlets",
			"front-ports", "rear-ports", "device-bays", "module-bays", "modules", "inventory-items"} {
			model := strings.TrimSuffix(strings.ReplaceAll(c, "-", ""), "s")
			deps = append(deps, dependent{strings.TrimSuffix(strings.ReplaceAll(c, "-", " "), "s"), "dcim/" + c, "device_id", "device", "", nil, "dcim." + model})
		}
		return deps
	case KindVMInterface.Name:
		return []dependent{
			{"IP address", "ipam/ip-addresses", "vminterface_id", "assigned_object", KindVMInterface.Name, nil, KindIP.Name},
			{"MAC address", "dcim/mac-addresses", "vminterface_id", "assigned_object", KindVMInterface.Name, nil, KindMAC.Name},
		}
	case KindInterface.Name:
		return []dependent{
			{"IP address", "ipam/ip-addresses", "interface_id", "assigned_object", KindInterface.Name, nil, KindIP.Name},
			{"MAC address", "dcim/mac-addresses", "interface_id", "assigned_object", KindInterface.Name, nil, KindMAC.Name},
		}
	}
	return nil
}

// foreignDependent describes the first object that deleting kind k's object
// id would cascade to and that this project doesn't own, or "" if none.
func foreignDependent(ctx context.Context, nb *netbox.Client, k Kind, id int, p *Plan) (string, error) {
	for _, d := range dependents(k) {
		objs, err := nb.List(ctx, d.endpoint, map[string][]string{d.filter: {fmt.Sprint(id)}})
		if err != nil {
			return "", fmt.Errorf("checking %ss of %s %d: %w", d.label, k.Label, id, err)
		}
		for _, o := range objs {
			if !d.belongs(o, id) {
				continue // the filter was ignored
			}
			if refID(o["owner"]) != float64(p.owner.ID) || customField(o, FieldProject) != p.project {
				return fmt.Sprintf("%s %s (id %d), not owned by this plugin", d.label, displayName(o), o.ID()), nil
			}
			if d.kind != nil {
				if why, err := foreignDependent(ctx, nb, *d.kind, o.ID(), p); err != nil || why != "" {
					return why, err
				}
			}
		}
	}
	return "", nil
}

func (d dependent) belongs(o netbox.Object, parent int) bool {
	if d.objType == "" {
		return refID(o[d.field]) == float64(parent)
	}
	t, _ := o[d.field+"_type"].(string)
	return t == d.objType && refID(o[d.field+"_id"]) == float64(parent)
}

func keys(m map[string]any) string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return strings.Join(out, ", ")
}
