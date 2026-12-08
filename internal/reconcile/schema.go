// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"

	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// Names of the objects init creates.
const (
	OwnerName      = "datumctl-netbox"
	OwnerGroupName = "Datum Cloud"
)

// ErrNoOwner means init has not been run against this NetBox.
var ErrNoOwner = errors.New("the datumctl-netbox owner does not exist in NetBox")

// SchemaItem is one object init manages, and whether it is in place.
type SchemaItem struct {
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	State   string `json:"state"` // present, missing or outdated
	Detail  string `json:"detail,omitempty"`
	payload map[string]any
	id      int
	path    string
}

func objectTypes() []string {
	out := make([]string, 0, len(AllKinds))
	for _, k := range AllKinds {
		out = append(out, k.Name)
	}
	return out
}

type fieldDef struct {
	name, label, description string
	types                    []string
	unique                   bool
}

func customFields() []fieldDef {
	all := objectTypes()
	return []fieldDef{
		{FieldID, "Datum ID", "Identifies the Datum object this was exported from. Set by datumctl-netbox.", all, true},
		{FieldRef, "Datum object", "The Datum object this was exported from.", all, false},
		{FieldProject, "Datum project", "The Datum project this was exported from.", all, false},
		{FieldHostnames, "Datum hostnames", "Application Load Balancer hostnames that route to this service.", []string{KindService.Name}, false},
	}
}

// Schema reports which of the plugin's custom fields, tag, owner group and
// owner exist in NetBox.
func Schema(ctx context.Context, nb *netbox.Client) ([]SchemaItem, error) {
	var items []SchemaItem
	for _, f := range customFields() {
		it := SchemaItem{Kind: "Custom field", Name: f.name, path: "extras/custom-fields", payload: map[string]any{
			"name": f.name, "label": f.label, "description": f.description, "type": "text",
			"object_types": f.types, "unique": f.unique, "required": false, "filter_logic": "exact",
			"ui_editable": "no", "ui_visible": "if-set", "group_name": "Datum Cloud",
		}}
		objs, err := nb.List(ctx, it.path, url.Values{"name": {f.name}})
		if err != nil {
			return nil, err
		}
		existing := byField(objs, "name", f.name)
		switch {
		case existing == nil:
			it.State = "missing"
		default:
			it.id = existing.ID()
			have := stringList(existing["object_types"])
			missing := diffStrings(f.types, have)
			if len(missing) > 0 {
				it.State, it.Detail = "outdated", fmt.Sprintf("not enabled for %v", missing)
				it.payload = map[string]any{"object_types": union(have, f.types)}
			} else {
				it.State = "present"
			}
		}
		items = append(items, it)
	}

	tag := SchemaItem{Kind: "Tag", Name: TagSlug, path: "extras/tags", payload: map[string]any{
		"name": TagSlug, "slug": TagSlug, "color": "0f766e",
		"description": "Managed by datumctl-netbox from Datum Cloud. Changes to its fields are overwritten.",
	}}
	if err := present(ctx, nb, &tag, "slug", TagSlug); err != nil {
		return nil, err
	}
	group := SchemaItem{Kind: "Owner group", Name: OwnerGroupName, path: "users/owner-groups", payload: map[string]any{"name": OwnerGroupName}}
	if err := present(ctx, nb, &group, "name", OwnerGroupName); err != nil {
		return nil, err
	}
	owner := SchemaItem{Kind: "Owner", Name: OwnerName, path: "users/owners", payload: map[string]any{
		"name": OwnerName, "description": "Objects exported from Datum Cloud by datumctl-netbox",
	}}
	if err := present(ctx, nb, &owner, "name", OwnerName); err != nil {
		return nil, err
	}
	return append(items, tag, group, owner), nil
}

func present(ctx context.Context, nb *netbox.Client, it *SchemaItem, field, value string) error {
	objs, err := nb.List(ctx, it.path, url.Values{field: {value}})
	if err != nil {
		return err
	}
	if o := byField(objs, field, value); o != nil {
		it.State, it.id = "present", o.ID()
	} else {
		it.State = "missing"
	}
	return nil
}

// ApplySchema creates or updates the items that are not in place. An owner
// needs a group (the REST API requires one), so the group comes first.
func ApplySchema(ctx context.Context, nb *netbox.Client, items []SchemaItem) error {
	groupID := 0
	for i := range items {
		it := &items[i]
		if it.Kind == "Owner" {
			it.payload["group"] = groupID
		}
		switch it.State {
		case "missing":
			obj, err := nb.Create(ctx, it.path, it.payload)
			if err != nil {
				return fmt.Errorf("creating %s %s: %w", it.Kind, it.Name, err)
			}
			it.id, it.State = obj.ID(), "created"
		case "outdated":
			if _, err := nb.Update(ctx, it.path, it.id, it.payload); err != nil {
				return fmt.Errorf("updating %s %s: %w", it.Kind, it.Name, err)
			}
			it.State = "updated"
		}
		if it.Kind == "Owner group" {
			groupID = it.id
		}
	}
	return nil
}

// FindOwner returns the plugin's owner, or ErrNoOwner.
func FindOwner(ctx context.Context, nb *netbox.Client) (Owner, error) {
	objs, err := nb.List(ctx, "users/owners", url.Values{"name": {OwnerName}})
	if err != nil {
		return Owner{}, err
	}
	if o := byField(objs, "name", OwnerName); o != nil {
		return Owner{ID: o.ID(), Name: OwnerName}, nil
	}
	return Owner{}, ErrNoOwner
}

// Permission is one NetBox object permission the sync user needs.
type Permission struct {
	Name        string         `json:"name"`
	ObjectTypes []string       `json:"object_types"`
	Actions     []string       `json:"actions"`
	Constraints map[string]any `json:"constraints,omitempty"`
}

// dependentTypes are the object types NetBox deletes along with a VM, device
// or interface, beyond those the plugin writes. Prune reads them before such
// a delete (see dependents), so the sync user needs to view them.
var dependentTypes = []string{
	"virtualization.virtualdisk",
	"dcim.consoleport", "dcim.consoleserverport", "dcim.powerport", "dcim.poweroutlet",
	"dcim.frontport", "dcim.rearport", "dcim.devicebay", "dcim.modulebay", "dcim.module", "dcim.inventoryitem",
}

// Permissions returns the permissions to grant the NetBox user whose token
// runs sync. Writes are limited to objects owned by the plugin's owner, so
// NetBox itself refuses any change to objects people made.
func Permissions() []Permission {
	types := objectTypes()
	return []Permission{
		{
			Name:        "datumctl-netbox read",
			ObjectTypes: slices.Concat(types, dependentTypes, []string{"users.owner", "extras.tag", "extras.customfield"}),
			Actions:     []string{"view"},
		},
		{
			Name:        "datumctl-netbox write owned",
			ObjectTypes: types,
			Actions:     []string{"add", "change", "delete"},
			Constraints: map[string]any{"owner__name": OwnerName},
		},
	}
}

func byField(objs []netbox.Object, field, value string) netbox.Object {
	for _, o := range objs {
		if v, _ := o[field].(string); v == value {
			return o
		}
	}
	return nil
}

func stringList(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func diffStrings(want, have []string) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(have, w) {
			out = append(out, w)
		}
	}
	return out
}

func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, x := range b {
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	sort.Strings(out)
	return out
}
