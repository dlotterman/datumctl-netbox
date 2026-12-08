// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"cmp"
	"context"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// Custom fields and the tag the plugin uses to mark what it owns.
const (
	FieldID        = "datum_id"
	FieldRef       = "datum_ref"
	FieldProject   = "datum_project"
	FieldHostnames = "datum_hostnames"
	TagSlug        = "datum-managed"
)

// Owner identifies the plugin's NetBox owner.
type Owner struct {
	ID   int
	Name string
}

// Action is what a sync does with one record.
type Action string

// Actions.
const (
	ActionCreate    Action = "create"
	ActionUpdate    Action = "update"
	ActionUnchanged Action = "unchanged"
	// ActionConflict means NetBox already holds an equal object the plugin
	// doesn't own, so creating ours would fail.
	ActionConflict Action = "conflict"
	// ActionOrphan is an owned object no longer in Datum. It is deleted only
	// with prune.
	ActionOrphan Action = "orphan"
	// ActionDelete is an orphan that prune will delete.
	ActionDelete Action = "delete"
	// ActionHold is a record that can't be created correctly in this run,
	// because a field it needs comes from a source that could not be read.
	ActionHold Action = "hold"
	// ActionWait is a record Datum hasn't finished, such as a network with
	// no prefix yet. It is created by a later run; it isn't a failure.
	ActionWait Action = "wait"
)

// Change is the planned action for one object.
type Change struct {
	Action   Action   `json:"action"`
	Kind     string   `json:"kind"`
	Label    string   `json:"label"`
	DatumID  string   `json:"datumId"`
	Name     string   `json:"name"`
	Source   string   `json:"source,omitempty"`
	NetBoxID int      `json:"netboxId,omitempty"`
	Fields   []string `json:"fields,omitempty"`
	Reason   string   `json:"reason,omitempty"`

	record *Record
	kind   Kind
}

// Plan is the set of changes a sync would make.
type Plan struct {
	Changes []Change
	// existing maps a record to its NetBox object for every owned object found.
	existing map[Ref]netbox.Object
	owner    Owner
	project  string
}

// PlanOptions configure planning.
type PlanOptions struct {
	Owner Owner
	// Project scopes orphans: only owned objects whose datum_project equals it
	// can be orphans, so syncing one project never touches another's objects.
	Project string
	// Skipped are sources this run asked for but could not read. Their
	// objects are kept: an unreadable source says nothing about what exists.
	// Everything else this project owns that the run did not produce is an
	// orphan, including objects from sources the run left out on purpose, so
	// a pruning run makes NetBox match exactly what it was asked to export.
	Skipped []string
	// Prune turns orphans into deletes.
	Prune bool
}

// MakePlan compares records with the objects the plugin owns in NetBox.
func MakePlan(ctx context.Context, nb *netbox.Client, records []Record, opts PlanOptions) (*Plan, error) {
	p := &Plan{existing: map[Ref]netbox.Object{}, owner: opts.Owner, project: opts.Project}
	ids := map[Ref]int{}
	// unmarked are this project's owned objects that lost their datum_id, so
	// a pruning run recovers uniquely matched records and removes other orphans.
	var unmarked []Change
	unmarkedObjects := map[Ref]netbox.Object{}
	// duplicates are extra objects sharing a datum_id, which overlapping runs
	// can create; the oldest is kept and the rest are orphans.
	var duplicates []Change
	for _, k := range AllKinds {
		objs, err := nb.List(ctx, k.Endpoint, url.Values{"owner_id": {strconv.Itoa(opts.Owner.ID)}})
		if err != nil {
			return nil, fmt.Errorf("reading %s: %w", k.Label, err)
		}
		for _, o := range objs {
			// NetBox ignores filters it doesn't know, so check ownership here
			// rather than trusting the query.
			id, ok := ownedID(o, opts.Owner.ID)
			if !ok {
				if !k.Shared && refID(o["owner"]) == float64(opts.Owner.ID) && customField(o, FieldProject) == opts.Project && opts.Project != "" {
					unmarkedObjects[Ref{Kind: k, ID: strconv.Itoa(o.ID())}] = o
					unmarked = append(unmarked, Change{Action: ActionOrphan, Kind: k.Name, Label: k.Label, Name: displayName(o),
						NetBoxID: o.ID(), Reason: "owned by this project but has no datum_id", kind: k})
				}
				continue
			}
			ref := Ref{Kind: k, ID: id}
			if first, ok := p.existing[ref]; ok {
				keep, extra := first, o
				if o.ID() < first.ID() {
					keep, extra = o, first
				}
				p.existing[ref], ids[ref] = keep, keep.ID()
				if customField(extra, FieldProject) == opts.Project && !slices.Contains(opts.Skipped, originOf(extra)) {
					duplicates = append(duplicates, Change{Action: ActionOrphan, Kind: k.Name, Label: k.Label, DatumID: id,
						Name: displayName(extra), Source: customField(extra, FieldRef), NetBoxID: extra.ID(),
						Reason: fmt.Sprintf("duplicate of #%d, which has the same datum_id", keep.ID()), kind: k})
				}
				continue
			}
			p.existing[ref] = o
			ids[ref] = o.ID()
		}
	}

	// Recover a missing identity in place before resolving dependencies. Require
	// a unique match in both directions; a source can emit several same-kind records.
	if opts.Prune {
		remaining := unmarked[:0]
		for _, c := range unmarked {
			o := unmarkedObjects[Ref{Kind: c.kind, ID: strconv.Itoa(c.NetBoxID)}]
			var matches []*Record
			for i := range records {
				r := &records[i]
				if r.Kind == c.kind && recoveryNameMatches(r, o) && customField(o, FieldRef) != "" && markerFields(r, opts.Project)[FieldRef] == customField(o, FieldRef) {
					matches = append(matches, r)
				}
			}
			if len(matches) == 1 {
				r := matches[0]
				count := 0
				for key, other := range unmarkedObjects {
					if key.Kind == r.Kind && recoveryNameMatches(r, other) && customField(other, FieldRef) == customField(o, FieldRef) {
						count++
					}
				}
				if _, exists := p.existing[r.ref()]; !exists && count == 1 {
					p.existing[r.ref()], ids[r.ref()] = o, o.ID()
					continue
				}
			}
			if !slices.Contains(opts.Skipped, originOf(o)) {
				remaining = append(remaining, c)
			}
		}
		unmarked = remaining
	}
	// A takeover only updates, so it runs with or without prune; otherwise a
	// recreated resource would fail on NetBox's uniqueness rules every run.
	adoptReplaced(p, ids, records, opts)
	// held are records that won't be written this run; references to them,
	// such as a VM's primary IP, wait too rather than show as changes.
	held := map[Ref]bool{}
	for i := range records {
		if r := &records[i]; r.Hold != "" {
			if _, ok := p.existing[r.ref()]; !ok {
				held[r.ref()] = true
			}
		}
	}
	// With prune, duplicates go first: NetBox checks unique custom fields on
	// every save, so updating the kept object fails while a copy remains.
	if opts.Prune {
		for i := len(AllKinds) - 1; i >= 0; i-- {
			var dups []Change
			for _, c := range duplicates {
				if c.kind == AllKinds[i] {
					c.Action = ActionDelete
					dups = append(dups, c)
				}
			}
			sort.Slice(dups, func(a, b int) bool { return dups[a].NetBoxID > dups[b].NetBoxID })
			p.Changes = append(p.Changes, dups...)
		}
		duplicates = nil
	}
	want := map[Ref]bool{}
	for i := range records {
		r := &records[i]
		want[r.ref()] = true
		c := Change{Kind: r.Kind.Name, Label: r.Kind.Label, DatumID: r.ID, Name: r.Name, Source: r.Source, record: r, kind: r.Kind}
		if obj, ok := p.existing[r.ref()]; ok {
			c.NetBoxID = obj.ID()
			c.Fields = diff(r, obj, ids, held, opts.Owner, opts.Project)
			c.Action = ActionUnchanged
			if len(c.Fields) > 0 {
				c.Action = ActionUpdate
			}
		} else if r.Hold != "" && r.Waiting {
			c.Action, c.Reason = ActionWait, "not created yet: "+r.Hold
		} else if r.Hold != "" {
			c.Action, c.Reason = ActionHold, "not created: "+r.Hold
		} else {
			c.Action = ActionCreate
			if reason, err := conflict(ctx, nb, r, opts); err != nil {
				return nil, err
			} else if reason != "" {
				c.Action, c.Reason = ActionConflict, reason
			}
		}
		p.Changes = append(p.Changes, c)
	}

	// Orphans, in reverse write order so dependents are deleted first.
	for i := len(AllKinds) - 1; i >= 0; i-- {
		k := AllKinds[i]
		if k.Shared {
			continue
		}
		var orphans []Change
		for ref, obj := range p.existing {
			if ref.Kind != k || want[ref] || customField(obj, FieldProject) != opts.Project {
				continue
			}
			if slices.Contains(opts.Skipped, originOf(obj)) {
				continue // its source could not be read in this run
			}
			c := Change{Action: ActionOrphan, Kind: k.Name, Label: k.Label, DatumID: ref.ID, Name: displayName(obj),
				Source: customField(obj, FieldRef), NetBoxID: obj.ID(), Reason: "not exported by this run", kind: k}
			orphans = append(orphans, c)
		}
		for _, c := range slices.Concat(unmarked, duplicates) {
			if c.kind == k {
				orphans = append(orphans, c)
			}
		}
		sort.Slice(orphans, func(a, b int) bool { return orphans[a].NetBoxID > orphans[b].NetBoxID })
		if opts.Prune {
			for i := range orphans {
				orphans[i].Action = ActionDelete
			}
		}
		p.Changes = append(p.Changes, orphans...)
	}
	return p, nil
}

// adoptReplaced reuses, in place, an owned object whose Datum resource was
// replaced by one with the same name and source but a new UID, such as a
// recreated instance. Creating the new object first would fail on NetBox's
// uniqueness rules (VM names, addresses in a VRF), so instead the old object
// takes the new datum_id. Like identity recovery, it needs a unique match in
// both directions. Objects from unreadable sources are never taken over.
func adoptReplaced(p *Plan, ids map[Ref]int, records []Record, opts PlanOptions) {
	wanted := map[Ref]bool{}
	for i := range records {
		wanted[records[i].ref()] = true
	}
	var stale []Ref
	for ref, o := range p.existing {
		if !wanted[ref] && !ref.Kind.Shared && customField(o, FieldProject) == opts.Project &&
			!slices.Contains(opts.Skipped, originOf(o)) && customField(o, FieldRef) != "" {
			stale = append(stale, ref)
		}
	}
	sort.Slice(stale, func(a, b int) bool { return stale[a].ID < stale[b].ID })
	matchesOf := func(o netbox.Object, r *Record) bool {
		return recoveryNameMatches(r, o) && markerFields(r, opts.Project)[FieldRef] == customField(o, FieldRef)
	}
	for _, ref := range stale {
		o := p.existing[ref]
		var match *Record
		n := 0
		for i := range records {
			r := &records[i]
			if r.Kind != ref.Kind || !matchesOf(o, r) {
				continue
			}
			if _, exists := p.existing[r.ref()]; exists {
				continue
			}
			match, n = r, n+1
		}
		if n != 1 {
			continue
		}
		others := 0
		for _, other := range stale {
			if other.Kind == ref.Kind && matchesOf(p.existing[other], match) {
				others++
			}
		}
		if others != 1 {
			continue
		}
		delete(p.existing, ref)
		delete(ids, ref)
		p.existing[match.ref()], ids[match.ref()] = o, o.ID()
	}
}

// recoveryNameMatches uses the stored field, not NetBox's formatted display.
func recoveryNameMatches(r *Record, o netbox.Object) bool {
	for _, field := range []string{"name", "address", "prefix", "mac_address"} {
		if value, ok := r.Fields[field].(string); ok && value != "" {
			return o[field] == value
		}
	}
	return false
}

// Summary counts changes by action.
func (p *Plan) Summary() map[Action]int {
	s := map[Action]int{}
	for _, c := range p.Changes {
		s[c.Action]++
	}
	return s
}

// ownedID returns an object's datum_id if it carries one and has owner id.
func ownedID(o netbox.Object, owner int) (string, bool) {
	if refID(o["owner"]) != float64(owner) {
		return "", false
	}
	id := customField(o, FieldID)
	return id, id != ""
}

func customField(o netbox.Object, name string) string {
	cf, _ := o["custom_fields"].(map[string]any)
	s, _ := cf[name].(string)
	return s
}

// originOf returns the origin recorded in an object's datum_ref.
func originOf(o netbox.Object) string {
	origin, _, ok := strings.Cut(customField(o, FieldRef), ": ")
	if !ok {
		return ""
	}
	return origin
}

func displayName(o netbox.Object) string {
	for _, k := range []string{"display", "name", "address", "prefix"} {
		if s, ok := o[k].(string); ok && s != "" {
			return s
		}
	}
	return "#" + strconv.Itoa(o.ID())
}

// conflict looks for an object the plugin doesn't own that would make
// creating r fail. Only addresses in the global table can collide with
// objects people made; everything else lives in the plugin's own VRFs or has
// names under its own prefix, and a collision there is reported when the
// create fails.
func conflict(ctx context.Context, nb *netbox.Client, r *Record, opts PlanOptions) (string, error) {
	if r.Kind != KindIP {
		return "", nil
	}
	if v, ok := r.Fields["vrf"]; !ok || v != nil {
		return "", nil
	}
	addr, _ := r.Fields["address"].(string)
	host, _, _ := strings.Cut(addr, "/")
	objs, err := nb.List(ctx, KindIP.Endpoint, url.Values{"address": {host}, "vrf_id": {"null"}})
	if err != nil {
		return "", fmt.Errorf("checking %s: %w", addr, err)
	}
	for _, o := range objs {
		if a, _ := o["address"].(string); !sameAddress(a, addr) || o["vrf"] != nil {
			continue // the filter was ignored or matched loosely
		}
		if refID(o["owner"]) == float64(opts.Owner.ID) {
			what := cmp.Or(customField(o, FieldRef), "another Datum object")
			if customField(o, FieldProject) != opts.Project {
				return fmt.Sprintf("NetBox already has %s (id %d) in the global table for %s of another project (%s)",
					addr, o.ID(), what, customField(o, FieldProject)), nil
			}
			if slices.Contains(opts.Skipped, originOf(o)) {
				return fmt.Sprintf("NetBox already has %s (id %d) in the global table for %s, whose source could not be read",
					addr, o.ID(), what), nil
			}
			return fmt.Sprintf("NetBox already has %s (id %d) in the global table for %s; --prune replaces it",
				addr, o.ID(), what), nil
		}
		return fmt.Sprintf("NetBox already has %s (id %d) in the global table, not owned by this plugin", addr, o.ID()), nil
	}
	return "", nil
}

func sameAddress(a, b string) bool {
	pa, errA := netip.ParsePrefix(a)
	pb, errB := netip.ParsePrefix(b)
	if errA != nil || errB != nil {
		return a == b
	}
	return pa.Addr() == pb.Addr()
}

// diff returns the owned fields of r that differ from obj, sorted.
// Fields in r.Keep are skipped, and so are deferred references to held
// records, which can't be set until those exist.
func diff(r *Record, obj netbox.Object, ids map[Ref]int, held map[Ref]bool, owner Owner, project string) []string {
	var changed []string
	for k, v := range r.Fields {
		if !r.Keep[k] && !equal(v, obj[k]) {
			changed = append(changed, k)
		}
	}
	for k, ref := range r.Refs {
		if r.Keep[k] {
			continue
		}
		id, ok := ids[ref]
		if !ok || refID(obj[k]) != float64(id) {
			changed = append(changed, k)
		}
	}
	for k, refs := range r.RefLists {
		if r.Keep[k] {
			continue
		}
		var want []float64
		for _, ref := range refs {
			id, ok := ids[ref]
			if !ok {
				want = append(want, -1) // not created yet, so it differs
				continue
			}
			want = append(want, float64(id))
		}
		if !sameIDs(want, obj[k]) {
			changed = append(changed, k)
		}
	}
	for k, ref := range r.Deferred {
		if held[ref] {
			continue
		}
		id, ok := ids[ref]
		if !ok || refID(obj[k]) != float64(id) {
			changed = append(changed, k)
		}
	}
	wantCF := markerFields(r, project)
	for k, v := range r.CustomFields {
		wantCF[k] = v
	}
	cf, _ := obj["custom_fields"].(map[string]any)
	for k, v := range wantCF {
		if !r.Keep["custom_fields."+k] && !equal(v, cf[k]) {
			changed = append(changed, "custom_fields."+k)
		}
	}
	if !hasTag(obj, TagSlug) {
		changed = append(changed, "tags")
	}
	sort.Strings(changed)
	return changed
}

// markerFields are the custom fields that mark a record as the plugin's.
// datum_ref reads "<origin>: <Datum object>", such as
// "compute: Instance default/web-0"; the origin part scopes orphans.
func markerFields(r *Record, project string) map[string]any {
	ref := r.Source
	if r.Origin != "" {
		ref = r.Origin + ": " + r.Source
	}
	cf := map[string]any{FieldID: r.ID, FieldRef: nilIfEmpty(ref)}
	if !r.Kind.Shared {
		cf[FieldProject] = project
	}
	return cf
}

func hasTag(obj netbox.Object, slug string) bool {
	tags, _ := obj["tags"].([]any)
	for _, t := range tags {
		if m, ok := t.(map[string]any); ok && m["slug"] == slug {
			return true
		}
	}
	return false
}

// refID returns the NetBox ID of a reference field, which NetBox returns as
// a nested object; -1 when unset.
func refID(v any) float64 {
	switch t := v.(type) {
	case map[string]any:
		return refID(t["id"])
	case float64:
		return t
	}
	return -1
}

func sameIDs(want []float64, got any) bool {
	list, _ := got.([]any)
	have := make([]float64, 0, len(list))
	for _, x := range list {
		have = append(have, refID(x))
	}
	slices.Sort(want)
	slices.Sort(have)
	return slices.Equal(want, have)
}

// equal compares a desired value with what NetBox returned, normalizing the
// ways NetBox represents values: choices as {value,label}, numbers that may
// come back as strings ("1.00"), addresses in canonical form, and lists in
// any order.
func equal(want, got any) bool {
	if m, ok := got.(map[string]any); ok {
		if v, ok := m["value"]; ok {
			got = v
		}
	}
	switch w := want.(type) {
	case nil:
		return got == nil || got == ""
	case string:
		if w == "" {
			return got == nil || got == ""
		}
		g, ok := got.(string)
		if !ok {
			return false
		}
		if pw, err := netip.ParsePrefix(w); err == nil {
			if pg, err := netip.ParsePrefix(g); err == nil {
				return pw == pg
			}
		}
		return w == g
	case bool:
		g, ok := got.(bool)
		return ok && w == g
	case int:
		return equal(float64(w), got)
	case float64:
		switch g := got.(type) {
		case float64:
			return w == g
		case string:
			f, err := strconv.ParseFloat(g, 64)
			return err == nil && f == w
		}
		return false
	case []string:
		list, _ := got.([]any)
		have := make([]string, 0, len(list))
		for _, x := range list {
			have = append(have, fmt.Sprint(x))
		}
		want := slices.Clone(w)
		slices.Sort(want)
		slices.Sort(have)
		return slices.Equal(want, have)
	case []any:
		list, _ := got.([]any)
		if len(list) != len(w) {
			return false
		}
		for i := range w {
			if !equal(w[i], list[i]) {
				return false
			}
		}
		return true
	}
	return fmt.Sprint(want) == fmt.Sprint(got)
}

// GoneProject is a project this plugin synced into NetBox that is no longer
// in its organization.
type GoneProject struct {
	// Key is the project's datum_project value.
	Key  string
	Name string
}

// GoneProjects lists the projects of org whose tenants the plugin owns but
// whose keys are not in active. Only tenants recorded with org count, so
// projects synced from another organization into the same NetBox are never
// listed.
func GoneProjects(ctx context.Context, nb *netbox.Client, owner Owner, org string, active map[string]bool) ([]GoneProject, error) {
	if org == "" {
		return nil, nil
	}
	objs, err := nb.List(ctx, KindTenant.Endpoint, url.Values{"owner_id": {strconv.Itoa(owner.ID)}})
	if err != nil {
		return nil, fmt.Errorf("reading tenants: %w", err)
	}
	prefix := tenantSource(org, "")
	var gone []GoneProject
	for _, o := range objs {
		if refID(o["owner"]) != float64(owner.ID) {
			continue // the filter was ignored
		}
		name, ok := strings.CutPrefix(customField(o, FieldRef), prefix)
		key := customField(o, FieldProject)
		if !ok || name == "" || key == "" || active[key] {
			continue
		}
		gone = append(gone, GoneProject{Key: key, Name: name})
	}
	sort.Slice(gone, func(a, b int) bool { return gone[a].Name < gone[b].Name })
	return gone, nil
}
