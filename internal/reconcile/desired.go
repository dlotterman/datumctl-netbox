// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package reconcile

import (
	"cmp"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strings"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// portMappingsVersion is the NetBox release that replaced a service's
// protocol and ports fields with port_mappings.
var portMappingsVersion = netbox.Version{Major: 4, Minor: 7}

// Desired returns the records that should exist in NetBox for inv, in write
// order. version selects payload shapes that changed between releases.
func Desired(inv *inventory.Inventory, version netbox.Version) []Record {
	d := &desired{inv: inv, version: version, seen: map[Ref]bool{}, unread: map[string]bool{}}
	for _, s := range inv.Sources {
		if s.State != datum.StateRead {
			d.unread[string(s.Source)] = true
		}
	}
	d.build()
	slices.SortStableFunc(d.records, func(a, b Record) int {
		return cmp.Compare(slices.Index(AllKinds, a.Kind), slices.Index(AllKinds, b.Kind))
	})
	return d.records
}

type desired struct {
	inv     *inventory.Inventory
	version netbox.Version
	records []Record
	seen    map[Ref]bool
	// unread are sources the run asked for but could not read. Fields that
	// come from them are kept as they are in NetBox.
	unread map[string]bool
	// origin is set while each source's records are built.
	origin string
	// lookups filled while building
	sites    map[string]Ref // location name -> site
	clusters map[string]Ref // location name -> cluster
	vrfs     map[string]Ref // namespace/network -> VRF
	vms      map[string][]vmRef
	lbIPs    map[string][]Ref // namespace/load balancer -> its IPs
}

type vmRef struct {
	ref     Ref
	network string
}

func (d *desired) add(r Record) Ref {
	if r.Origin == "" && !r.Kind.Shared && r.Kind != KindTenant {
		r.Origin = d.origin
	}
	ref := r.ref()
	if d.seen[ref] {
		return ref
	}
	d.seen[ref] = true
	d.records = append(d.records, r)
	return ref
}

func (d *desired) build() {
	d.sites, d.clusters, d.vrfs = map[string]Ref{}, map[string]Ref{}, map[string]Ref{}
	d.vms, d.lbIPs = map[string][]vmRef{}, map[string][]Ref{}
	tenant := d.tenant()
	d.locations()
	d.origin = "networks"
	d.networks(tenant)
	d.origin = "compute"
	d.instances(tenant)
	d.origin = "nlb"
	d.loadBalancers(tenant)
	d.origin = "compute" // services hang off compute instances
	d.services()
	d.origin = "connect"
	d.remoteMembers(tenant)
	d.origin = "metal"
	d.machines(tenant)
}

func (d *desired) tenant() Ref {
	p := d.inv.Project
	return d.add(Record{
		Kind: KindTenant, ID: "project/" + cmp.Or(p.UID, p.Name), Name: "Datum " + p.Name,
		Source: tenantSource(p.Org, p.Name),
		Fields: map[string]any{
			"name": "Datum " + p.Name, "slug": slugify("datum-" + p.Name),
			"description": strings.TrimSpace("Datum Cloud project " + p.Name + " " + paren(p.Org)),
		},
	})
}

func (d *desired) locations() {
	if len(d.inv.Locations) == 0 {
		return
	}
	group := d.add(Record{
		Kind: KindSiteGroup, ID: "site-group/datum-cloud", Name: "Datum Cloud", Source: "Datum Cloud",
		Fields: map[string]any{"name": "Datum Cloud", "slug": "datum-cloud", "description": "Datum Cloud locations"},
	})
	ctype := d.add(Record{
		Kind: KindClusterType, ID: "cluster-type/datum-compute", Name: "Datum Compute", Source: "Datum Compute",
		Fields: map[string]any{"name": "Datum Compute", "slug": "datum-compute"},
	})
	for _, l := range d.inv.Locations {
		fields := map[string]any{
			"name": "Datum " + l.Name, "slug": slugify("datum-" + l.Name), "status": "active",
			"time_zone": nilIfEmpty(l.TimeZone), "description": strings.Trim(l.City+", "+l.Country, ", "),
			"latitude": round6(l.Latitude), "longitude": round6(l.Longitude),
		}
		site := d.add(Record{
			Kind: KindSite, ID: "location/" + l.ID, Name: "Datum " + l.Name, Source: "Location " + l.Name,
			Fields: fields, Refs: map[string]Ref{"group": group},
		})
		d.sites[l.Name] = site
		d.clusters[l.Name] = d.add(Record{
			Kind: KindCluster, ID: "cluster/" + l.ID, Name: "datum-" + l.Name, Source: "Location " + l.Name,
			Fields: map[string]any{"name": "datum-" + l.Name, "status": "active", "scope_type": "dcim.site"},
			Refs:   map[string]Ref{"type": ctype, "scope_id": site},
		})
	}
}

func (d *desired) networks(tenant Ref) {
	for _, n := range d.inv.Networks {
		src := fmt.Sprintf("Network %s/%s", n.Namespace, n.Name)
		vrf := d.add(Record{
			Kind: KindVRF, ID: n.ID, Name: fmt.Sprintf("datum/%s/%s", d.inv.Project.Name, n.Name), Source: src,
			Fields: map[string]any{
				"name":           fmt.Sprintf("datum/%s/%s", d.inv.Project.Name, n.Name),
				"enforce_unique": true, "description": "Datum Galactic VPC network " + n.Name,
			},
			Refs: map[string]Ref{"tenant": tenant},
		})
		d.vrfs[n.Namespace+"/"+n.Name] = vrf
		r := Record{
			Kind: KindPrefix, ID: n.ID + "/prefix", Name: n.Prefix.String(), Source: src,
			Fields: map[string]any{"prefix": n.Prefix.String(), "status": "container", "description": "Datum network " + n.Name},
			Refs:   map[string]Ref{"vrf": vrf, "tenant": tenant},
		}
		holdUnknownPrefix(&r, n.Prefix, "the network has no address space yet")
		d.add(r)
	}
	for _, s := range d.inv.Subnets {
		vrf, ok := d.vrfFor(s.Network)
		if !ok {
			continue
		}
		r := Record{
			Kind: KindPrefix, ID: s.ID, Name: s.Prefix.String(), Source: "Subnet " + s.Name,
			Fields: map[string]any{"prefix": s.Prefix.String(), "status": "active", "description": "Datum subnet " + s.Name},
			Refs:   map[string]Ref{"vrf": vrf, "tenant": tenant},
		}
		d.scope(&r, s.Location)
		holdUnknownPrefix(&r, s.Prefix, "the subnet has no range yet")
		d.add(r)
	}
}

// holdUnknownPrefix keeps the prefix NetBox has while Datum reports none,
// and holds the record if NetBox has none either.
func holdUnknownPrefix(r *Record, p netip.Prefix, why string) {
	if p.IsValid() {
		return
	}
	delete(r.Fields, "prefix")
	r.keep("prefix")
	r.Name = "(no prefix yet)"
	r.Hold, r.Waiting = why, true
}

// vrfFor finds a network's VRF. Networks are namespaced, but subnets and
// interfaces name them without one, so a name is matched in any namespace.
func (d *desired) vrfFor(network string) (Ref, bool) {
	for key, ref := range d.vrfs {
		if strings.HasSuffix(key, "/"+network) {
			return ref, true
		}
	}
	return Ref{}, false
}

func (d *desired) scope(r *Record, location string) {
	if site, ok := d.sites[location]; ok {
		r.Fields["scope_type"] = "dcim.site"
		r.Refs["scope_id"] = site
	}
}

func (d *desired) instances(tenant Ref) {
	if len(d.inv.Instances) == 0 {
		return
	}
	role := d.add(Record{
		Kind: KindRole, ID: "role/datum-instance", Name: "Datum instance", Source: "Datum Compute",
		Fields: map[string]any{"name": "Datum instance", "slug": "datum-instance", "vm_role": true, "color": "0f766e"},
	})
	for _, in := range d.inv.Instances {
		cluster, ok := d.clusters[in.Location]
		if !ok {
			continue
		}
		platform := d.add(Record{
			Kind: KindPlatform, ID: "platform/" + in.Runtime, Name: "Datum " + in.Runtime, Source: "Runtime class " + in.Runtime,
			Fields: map[string]any{"name": "Datum " + in.Runtime, "slug": slugify("datum-" + in.Runtime)},
		})
		src := fmt.Sprintf("Instance %s/%s", in.Namespace, in.Name)
		desc := "Datum " + in.Runtime + " instance"
		if in.Workload != "" {
			desc += " of workload " + in.Workload
		}
		vm := Record{
			Kind: KindVM, ID: in.ID, Name: in.Name, Source: src,
			Fields: map[string]any{
				"name": in.Name, "status": instanceStatus(in), "description": desc,
				"vcpus": nilIfZero(in.VCPUs), "memory": nilIfZero(float64(in.MemoryMB)),
			},
			Refs:     map[string]Ref{"cluster": cluster, "tenant": tenant, "role": role, "platform": platform},
			Deferred: map[string]Ref{},
		}
		for _, ifc := range in.Interfaces {
			iface := d.add(Record{
				Kind: KindVMInterface, ID: in.ID + "/iface/" + ifc.Name, Name: in.Name + " " + ifc.Name, Source: src,
				Fields: map[string]any{"name": ifc.Name, "mtu": nilIfZero(float64(ifc.MTU)), "enabled": true},
				Refs:   map[string]Ref{"virtual_machine": vm.ref()},
			})
			vrf, hasVRF := d.vrfFor(ifc.Network)
			for i, a := range ifc.Addresses {
				ip := d.address(a, addressRecord{
					id: fmt.Sprintf("%s/addr/%s/%d", in.ID, ifc.Name, i), blockID: fmt.Sprintf("%s/block/%s/%d", in.ID, ifc.Name, i),
					src: src, desc: "Datum instance " + in.Name, dns: ifc.DNSName,
					vrf: vrf, hasVRF: hasVRF, inNetwork: ifc.Network != "", tenant: tenant, location: in.Location,
					assignType: "virtualization.vminterface", assignTo: iface,
				})
				if a.Primary || i == 0 {
					vm.Deferred[primaryField(a.Host)] = ip
				}
			}
			d.vms[in.Namespace+"/"+in.Workload] = append(d.vms[in.Namespace+"/"+in.Workload], vmRef{ref: vm.ref(), network: ifc.Network})
		}
		d.add(vm)
	}
}

type addressRecord struct {
	id, blockID, src, desc, dns string
	vrf                         Ref
	hasVRF                      bool
	// inNetwork is set for addresses inside a Datum network, whose VRF comes
	// from the networks source.
	inNetwork  bool
	tenant     Ref
	location   string
	role       string
	assignType string
	assignTo   Ref
}

// address adds an IP record and, when the address was carved from an
// allocation block, a pool prefix for the block. NetBox refuses a block's
// network ID as an interface address, which is why they are separate.
func (d *desired) address(a inventory.Address, o addressRecord) Ref {
	vrfRefs := map[string]Ref{"tenant": o.tenant}
	if o.hasVRF {
		vrfRefs["vrf"] = o.vrf
	}
	// Without the networks source the VRF is unknown, not the global table:
	// keep the one NetBox has, and don't create the address until it's known.
	vrfUnknown := o.inNetwork && d.unread[string(datum.SourceNetworks)]
	hold := func(r *Record) {
		if vrfUnknown {
			r.keep("vrf")
			r.Hold = "its VRF comes from the networks source, which could not be read"
		}
	}
	if a.Block.IsValid() {
		block := Record{
			Kind: KindPrefix, ID: o.blockID, Name: a.Block.String(), Source: o.src,
			Fields: map[string]any{"prefix": a.Block.String(), "status": "active", "is_pool": true, "description": o.desc + " address block"},
			Refs:   copyRefs(vrfRefs),
		}
		d.scope(&block, o.location)
		hold(&block)
		d.add(block)
	}
	fields := map[string]any{
		"address": a.CIDR().String(), "status": "active", "description": o.desc,
		"dns_name": o.dns, "role": nilIfEmpty(o.role),
	}
	refs := copyRefs(vrfRefs)
	if !o.hasVRF && !vrfUnknown {
		fields["vrf"] = nil // the global table
	}
	if o.assignType != "" {
		fields["assigned_object_type"] = o.assignType
		refs["assigned_object_id"] = o.assignTo
	}
	ip := Record{Kind: KindIP, ID: o.id, Name: a.CIDR().String(), Source: o.src, Fields: fields, Refs: refs}
	hold(&ip)
	return d.add(ip)
}

func (d *desired) loadBalancers(tenant Ref) {
	for _, lb := range d.inv.LoadBalancers {
		src := fmt.Sprintf("NLB %s/%s", lb.Namespace, lb.Name)
		for _, a := range lb.Addresses {
			ip := d.address(a.Address, addressRecord{
				id: a.ID, src: src, desc: fmt.Sprintf("Datum NLB %s (%s)", lb.Name, a.Location),
				dns: a.Hostname, tenant: tenant, role: "vip",
			})
			d.lbIPs[lb.Namespace+"/"+lb.Name] = append(d.lbIPs[lb.Namespace+"/"+lb.Name], ip)
		}
	}
}

// services adds one NetBox service per NetworkService and backing VM: a
// NetBox service must belong to a device or VM. Its addresses are the public
// addresses of the NLBs that route to it, and its ALB hostnames go in a
// custom field because an ALB has no addresses of its own.
func (d *desired) services() {
	for _, s := range d.inv.Services {
		var ips []Ref
		for _, lb := range s.LoadBalancers {
			ips = append(ips, d.lbIPs[s.Namespace+"/"+lb]...)
		}
		mappings := make([]string, 0, len(s.Ports))
		for _, p := range s.Ports {
			mappings = append(mappings, fmt.Sprintf("%s/%d", p.Protocol, p.Port))
		}
		slices.Sort(mappings)
		for _, vm := range d.vms[s.Namespace+"/"+s.Workload] {
			r := Record{
				Kind: KindService, ID: s.ID + "/vm/" + vm.ref.ID, Name: s.Name, Source: fmt.Sprintf("Network service %s/%s", s.Namespace, s.Name),
				Fields: map[string]any{
					"name": s.Name, "parent_object_type": "virtualization.virtualmachine",
					"description": "Datum network service " + s.Name,
				},
				CustomFields: map[string]any{"datum_hostnames": nilIfEmpty(strings.Join(s.Hostnames, ", "))},
				Refs:         map[string]Ref{"parent_object_id": vm.ref},
				RefLists:     map[string][]Ref{"ipaddresses": ips},
			}
			d.setPorts(&r, s.Ports, mappings)
			// Addresses come from NLBs and hostnames from ALBs; an unread
			// source leaves what an earlier run set.
			if d.unread[string(datum.SourceNLB)] {
				r.keep("ipaddresses")
			}
			if d.unread[string(datum.SourceALB)] {
				r.keep("custom_fields." + FieldHostnames)
			}
			d.add(r)
		}
	}
}

// setPorts writes port_mappings on NetBox 4.7 and later, and the older
// protocol and ports fields before that. Before 4.7 a service has a single
// protocol, so only the first protocol's ports are kept.
func (d *desired) setPorts(r *Record, ports []inventory.Port, mappings []string) {
	if d.version.AtLeast(portMappingsVersion) {
		r.Fields["port_mappings"] = mappings
		return
	}
	if len(ports) == 0 {
		return
	}
	proto := ports[0].Protocol
	var nums []any
	for _, p := range ports {
		if p.Protocol == proto {
			nums = append(nums, float64(p.Port))
		}
	}
	r.Fields["protocol"] = proto
	r.Fields["ports"] = nums
}

func (d *desired) remoteMembers(tenant Ref) {
	for _, m := range d.inv.RemoteMembers {
		vrf, hasVRF := d.vrfFor(m.Network)
		dns := ""
		d.address(m.Address, addressRecord{
			id: m.ID + "/addr", blockID: m.ID + "/block", src: fmt.Sprintf("Connect binding %s/%s", m.Namespace, m.Name),
			desc: "Datum Connect connector " + m.Connector, dns: dns,
			vrf: vrf, hasVRF: hasVRF, inNetwork: m.Network != "", tenant: tenant, location: m.Location,
		})
	}
}

func (d *desired) machines(tenant Ref) {
	if len(d.inv.Machines) == 0 {
		return
	}
	role := d.add(Record{
		Kind: KindRole, ID: "role/datum-bare-metal", Name: "Datum bare metal", Source: "Datum Metal",
		Fields: map[string]any{"name": "Datum bare metal", "slug": "datum-bare-metal", "vm_role": false, "color": "1d4ed8"},
	})
	for _, m := range d.inv.Machines {
		site, ok := d.sites[m.Location]
		if !ok {
			continue
		}
		// Until Metal reports hardware identity, the profile stands in for the
		// model under a generic manufacturer.
		mfr, model := cmp.Or(m.Manufacturer, "Datum Bare Metal"), cmp.Or(m.Model, "Datum "+m.Profile)
		mref := d.add(Record{
			Kind: KindManufacturer, ID: "manufacturer/" + slugify(mfr), Name: mfr, Source: "Datum Metal",
			Fields: map[string]any{"name": mfr, "slug": slugify(mfr)},
		})
		dtSlug := slugify(mfr + "-" + model)
		dtype := d.add(Record{
			Kind: KindDeviceType, ID: "device-type/" + dtSlug, Name: model, Source: "Datum Metal",
			Fields: map[string]any{"model": model, "slug": dtSlug, "u_height": 0},
			Refs:   map[string]Ref{"manufacturer": mref},
		})
		src := fmt.Sprintf("Machine %s/%s", m.Namespace, m.Name)
		dev := Record{
			Kind: KindDevice, ID: m.ID, Name: m.Name, Source: src,
			Fields: map[string]any{
				"name": m.Name, "status": machineStatus(m), "serial": m.Serial, "asset_tag": nilIfEmpty(m.AssetTag),
				"description": strings.TrimSpace("Datum bare-metal machine " + paren(m.Profile)),
			},
			Refs:     map[string]Ref{"device_type": dtype, "role": role, "site": site, "tenant": tenant},
			Deferred: map[string]Ref{},
		}
		for _, ifc := range m.Interfaces {
			iface := Record{
				Kind: KindInterface, ID: m.ID + "/iface/" + ifc.Name, Name: m.Name + " " + ifc.Name, Source: src,
				Fields:   map[string]any{"name": ifc.Name, "type": "other", "mtu": nilIfZero(float64(ifc.MTU)), "enabled": true},
				Refs:     map[string]Ref{"device": dev.ref()},
				Deferred: map[string]Ref{},
			}
			if ifc.MAC != "" {
				mac := d.add(Record{
					Kind: KindMAC, ID: m.ID + "/mac/" + ifc.Name, Name: ifc.MAC, Source: src,
					Fields: map[string]any{"mac_address": strings.ToUpper(ifc.MAC), "assigned_object_type": "dcim.interface"},
					Refs:   map[string]Ref{"assigned_object_id": iface.ref()},
				})
				iface.Deferred["primary_mac_address"] = mac
			}
			d.add(iface)
			vrf, hasVRF := d.vrfFor(ifc.Network)
			for i, a := range ifc.Addresses {
				ip := d.address(a, addressRecord{
					id: fmt.Sprintf("%s/addr/%s/%d", m.ID, ifc.Name, i), blockID: fmt.Sprintf("%s/block/%s/%d", m.ID, ifc.Name, i),
					src: src, desc: "Datum machine " + m.Name, vrf: vrf, hasVRF: hasVRF, inNetwork: ifc.Network != "", tenant: tenant, location: m.Location,
					assignType: "dcim.interface", assignTo: iface.ref(),
				})
				if a.Primary || i == 0 {
					dev.Deferred[primaryField(a.Host)] = ip
				}
			}
		}
		d.add(dev)
	}
}

func instanceStatus(in inventory.Instance) string {
	switch {
	case in.Deleting:
		return "decommissioning"
	case in.Ready:
		return "active"
	}
	return "offline"
}

func machineStatus(m inventory.Machine) string {
	switch m.Phase {
	case "Ready", "Running":
		return "active"
	case "Pending", "Provisioning", "Installing":
		return "staged"
	case "Failed":
		return "failed"
	}
	return "offline"
}

func primaryField(a netip.Addr) string {
	if a.Is4() {
		return "primary_ip4"
	}
	return "primary_ip6"
}

func copyRefs(m map[string]Ref) map[string]Ref {
	out := make(map[string]Ref, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// slugify makes a NetBox slug: lower-case letters, digits, hyphens and
// underscores, at most 100 characters.
func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > 100 {
		out = strings.TrimRight(out[:100], "-")
	}
	return out
}

func paren(s string) string {
	if s == "" {
		return ""
	}
	return "(" + s + ")"
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nilIfZero(f float64) any {
	if f == 0 {
		return nil
	}
	return f
}

// round6 rounds a coordinate to the six decimal places NetBox stores.
func round6(f *float64) any {
	if f == nil {
		return nil
	}
	return math.Round(*f*1e6) / 1e6
}

// tenantSource is a project tenant's datum_ref, "Project <org>/<project>".
// The org lets an --all-projects run find tenants of projects that are gone
// from its own organization without touching another organization's.
func tenantSource(org, project string) string {
	if org == "" {
		return "Project " + project
	}
	return "Project " + org + "/" + project
}
