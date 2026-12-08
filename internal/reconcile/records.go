// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Package reconcile turns an inventory into the NetBox objects that should
// exist, compares them with what NetBox holds, and applies the difference.
//
// Every object it writes carries the plugin's owner, the datum-managed tag
// and a unique datum_id custom field. It only ever reads back, changes or
// deletes objects with that owner, so objects people made are never touched.
package reconcile

// Kind is a NetBox object type the plugin writes.
type Kind struct {
	// Name is NetBox's object type, such as "ipam.vrf".
	Name string
	// Endpoint is the REST collection, such as "ipam/vrfs".
	Endpoint string
	// Label is shown in plans.
	Label string
	// Shared kinds (sites, clusters, catalog entries) serve every project and
	// are never pruned.
	Shared bool
}

// Kinds in the order they are written. A record may refer only to records of
// an earlier kind, or through a Deferred reference.
var (
	KindTenant       = Kind{Name: "tenancy.tenant", Endpoint: "tenancy/tenants", Label: "Tenant"}
	KindSiteGroup    = Kind{Name: "dcim.sitegroup", Endpoint: "dcim/site-groups", Label: "Site group", Shared: true}
	KindSite         = Kind{Name: "dcim.site", Endpoint: "dcim/sites", Label: "Site", Shared: true}
	KindClusterType  = Kind{Name: "virtualization.clustertype", Endpoint: "virtualization/cluster-types", Label: "Cluster type", Shared: true}
	KindCluster      = Kind{Name: "virtualization.cluster", Endpoint: "virtualization/clusters", Label: "Cluster", Shared: true}
	KindPlatform     = Kind{Name: "dcim.platform", Endpoint: "dcim/platforms", Label: "Platform", Shared: true}
	KindRole         = Kind{Name: "dcim.devicerole", Endpoint: "dcim/device-roles", Label: "Role", Shared: true}
	KindManufacturer = Kind{Name: "dcim.manufacturer", Endpoint: "dcim/manufacturers", Label: "Manufacturer", Shared: true}
	KindDeviceType   = Kind{Name: "dcim.devicetype", Endpoint: "dcim/device-types", Label: "Device type", Shared: true}
	KindVRF          = Kind{Name: "ipam.vrf", Endpoint: "ipam/vrfs", Label: "VRF"}
	KindPrefix       = Kind{Name: "ipam.prefix", Endpoint: "ipam/prefixes", Label: "Prefix"}
	KindVM           = Kind{Name: "virtualization.virtualmachine", Endpoint: "virtualization/virtual-machines", Label: "VM"}
	KindDevice       = Kind{Name: "dcim.device", Endpoint: "dcim/devices", Label: "Device"}
	KindVMInterface  = Kind{Name: "virtualization.vminterface", Endpoint: "virtualization/interfaces", Label: "VM interface"}
	KindInterface    = Kind{Name: "dcim.interface", Endpoint: "dcim/interfaces", Label: "Interface"}
	KindMAC          = Kind{Name: "dcim.macaddress", Endpoint: "dcim/mac-addresses", Label: "MAC address"}
	KindIP           = Kind{Name: "ipam.ipaddress", Endpoint: "ipam/ip-addresses", Label: "IP address"}
	KindService      = Kind{Name: "ipam.service", Endpoint: "ipam/services", Label: "Service"}
)

// AllKinds lists the kinds in write order.
var AllKinds = []Kind{
	KindTenant, KindSiteGroup, KindSite, KindClusterType, KindCluster, KindPlatform,
	KindRole, KindManufacturer, KindDeviceType, KindVRF, KindPrefix, KindVM, KindDevice,
	KindVMInterface, KindInterface, KindMAC, KindIP, KindService,
}

// Ref points at another record by kind and datum_id.
type Ref struct {
	Kind Kind
	ID   string
}

// Record is one NetBox object the plugin wants to exist.
type Record struct {
	Kind Kind
	// ID is the record's datum_id: the Datum object's UID, plus a suffix for
	// records derived from the same object (such as "<uid>/iface/eth0").
	ID string
	// Name identifies the object in plans, such as a prefix or a VM name.
	Name string
	// Source is the Datum object it came from, such as "Network default/demo".
	Source string
	// Origin identifies the source; unreadable sources are protected from prune.
	Origin string
	// Fields are the owned scalar fields, compared and written as they are.
	Fields map[string]any
	// CustomFields are owned custom fields besides the plugin's own markers.
	CustomFields map[string]any
	// Refs are owned fields that hold another record's NetBox ID.
	Refs map[string]Ref
	// RefLists are owned fields that hold a list of NetBox IDs.
	RefLists map[string][]Ref
	// Deferred are references to records written later, such as a VM's
	// primary IP; they are set in a second pass.
	Deferred map[string]Ref
	// Keep names fields whose value comes from a source this run could not
	// read. They are neither compared nor written, so NetBox keeps what an
	// earlier run set. Custom fields are named "custom_fields.<name>".
	Keep map[string]bool
	// Hold, when set, says why the record must not be created in this run:
	// a field it can't do without comes from a source that could not be read.
	Hold string
	// Waiting marks a Hold that waits on Datum (a value it hasn't assigned
	// yet) rather than on an unreadable source; it isn't a failure.
	Waiting bool
}

func (r *Record) keep(field string) {
	if r.Keep == nil {
		r.Keep = map[string]bool{}
	}
	r.Keep[field] = true
}

func (r *Record) ref() Ref { return Ref{Kind: r.Kind, ID: r.ID} }
