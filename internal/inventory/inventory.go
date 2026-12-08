// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Package inventory turns what was read from Datum into a normalized,
// NetBox-independent model of the addresses and networks a project uses.
//
// The model is also the plugin's export format, so its JSON shape is a
// contract: add fields freely, but rename or remove them only with a new
// SchemaVersion.
package inventory

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
)

// SchemaVersion identifies the JSON shape of Inventory.
const SchemaVersion = "netbox.datumctl.datum.net/v1alpha1"

// microVMController is the RuntimeClass controller behind MicroVM runtime
// classes. Instances are classified through it rather than by class name,
// because several class names (microvm, unikernel) share it.
const microVMController = "compute.datumapis.com/unikraft-provider"

// workloadLabel names the workload that owns an instance or interface.
const workloadLabel = "compute.datumapis.com/workload-name"

// Inventory is everything a project uses, normalized.
type Inventory struct {
	SchemaVersion string               `json:"schemaVersion"`
	Project       Project              `json:"project"`
	Sources       []datum.SourceStatus `json:"sources"`
	Locations     []Location           `json:"locations"`
	Networks      []Network            `json:"networks"`
	Subnets       []Subnet             `json:"subnets"`
	Instances     []Instance           `json:"instances"`
	Services      []Service            `json:"services"`
	LoadBalancers []LoadBalancer       `json:"loadBalancers"`
	RemoteMembers []RemoteMember       `json:"remoteMembers"`
	Machines      []Machine            `json:"machines"`
	// Notes are things the build could not map, one sentence each.
	Notes []string `json:"notes,omitempty"`
}

// Project identifies the Datum project the inventory came from.
type Project struct {
	Org  string `json:"org,omitempty"`
	Name string `json:"name"`
	UID  string `json:"uid,omitempty"`
}

// Location is a Datum location in use by the project.
type Location struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	City        string   `json:"city,omitempty"`
	Country     string   `json:"country,omitempty"`
	CountryCode string   `json:"countryCode,omitempty"`
	Region      string   `json:"region,omitempty"`
	TimeZone    string   `json:"timeZone,omitempty"`
	Latitude    *float64 `json:"latitude,omitempty"`
	Longitude   *float64 `json:"longitude,omitempty"`
}

// Network is a Galactic VPC network and its address space.
type Network struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Namespace string       `json:"namespace"`
	Prefix    netip.Prefix `json:"prefix"`
	MTU       int32        `json:"mtu,omitempty"`
}

// Subnet is a network's range in one location.
type Subnet struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Network  string       `json:"network"`
	Location string       `json:"location"`
	Prefix   netip.Prefix `json:"prefix"`
	Class    string       `json:"class,omitempty"`
}

// Address is one IP address in use, as NetBox should record it.
type Address struct {
	// Host is the address itself.
	Host netip.Addr `json:"host"`
	// Bits is the prefix length to record with Host: 128 (or 32) for an
	// address carved from an allocation block, the subnet's length otherwise.
	Bits int `json:"bits"`
	// Block is the allocation the address was carved from, such as the /96
	// a compute instance holds. It is the zero Prefix when there is none.
	Block   netip.Prefix `json:"block,omitzero"`
	Gateway netip.Addr   `json:"gateway,omitzero"`
	Primary bool         `json:"primary,omitempty"`
}

// CIDR returns Host/Bits.
func (a Address) CIDR() netip.Prefix { return netip.PrefixFrom(a.Host, a.Bits) }

// Interface is a network interface with its addresses.
type Interface struct {
	Name      string    `json:"name"`
	Network   string    `json:"network,omitempty"`
	MTU       int32     `json:"mtu,omitempty"`
	MAC       string    `json:"mac,omitempty"`
	DNSName   string    `json:"dnsName,omitempty"`
	Addresses []Address `json:"addresses"`
}

// Instance is a compute instance.
type Instance struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Namespace    string      `json:"namespace"`
	Workload     string      `json:"workload,omitempty"`
	Location     string      `json:"location"`
	Runtime      string      `json:"runtime"`
	MicroVM      bool        `json:"microVM"`
	InstanceType string      `json:"instanceType,omitempty"`
	VCPUs        float64     `json:"vcpus,omitempty"`
	MemoryMB     int         `json:"memoryMB,omitempty"`
	Ready        bool        `json:"ready"`
	Deleting     bool        `json:"deleting,omitempty"`
	Interfaces   []Interface `json:"interfaces"`
}

// Port is a named service port.
type Port struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Port     int32  `json:"port"`
}

// Service is a NetworkService: named ports on a workload's instances, and
// the load balancers that front it.
type Service struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
	Workload  string `json:"workload,omitempty"`
	Ports     []Port `json:"ports"`
	// Hostnames are the ALB hostnames that route to this service.
	Hostnames []string `json:"hostnames,omitempty"`
	// LoadBalancers are the NLBs that route to this service.
	LoadBalancers []string `json:"loadBalancers,omitempty"`
}

// LoadBalancer is a Network Load Balancer and its public addresses.
type LoadBalancer struct {
	ID        string       `json:"id"`
	Name      string       `json:"name"`
	Namespace string       `json:"namespace"`
	Network   string       `json:"network"`
	Listeners []Port       `json:"listeners"`
	Addresses []LBAddress  `json:"addresses"`
	Services  []ServiceRef `json:"services,omitempty"`
}

// ServiceRef names a NetworkService port.
type ServiceRef struct {
	Name string `json:"name"`
	Port string `json:"port"`
}

// LBAddress is one public address of a load balancer in one location.
type LBAddress struct {
	// ID is the UID of the IP claim holding the address.
	ID       string  `json:"id"`
	Location string  `json:"location"`
	Hostname string  `json:"hostname,omitempty"`
	Address  Address `json:"address"`
}

// RemoteMember is a device outside Datum joined to a network through Connect.
type RemoteMember struct {
	ID         string  `json:"id"`
	Name       string  `json:"name"`
	Namespace  string  `json:"namespace"`
	Connector  string  `json:"connector"`
	Gateway    string  `json:"gateway,omitempty"`
	Network    string  `json:"network,omitempty"`
	Location   string  `json:"location,omitempty"`
	EndpointID string  `json:"endpointID,omitempty"`
	Address    Address `json:"address"`
}

// Machine is a bare-metal machine.
type Machine struct {
	ID           string      `json:"id"`
	Name         string      `json:"name"`
	Namespace    string      `json:"namespace"`
	Location     string      `json:"location"`
	Class        string      `json:"class,omitempty"`
	Profile      string      `json:"profile,omitempty"`
	Phase        string      `json:"phase,omitempty"`
	Power        string      `json:"power,omitempty"`
	Manufacturer string      `json:"manufacturer,omitempty"`
	Model        string      `json:"model,omitempty"`
	Serial       string      `json:"serial,omitempty"`
	AssetTag     string      `json:"assetTag,omitempty"`
	Interfaces   []Interface `json:"interfaces"`
}

// Build normalizes a snapshot. Objects that can't be mapped are left out and
// described in Notes; Build itself does not fail on bad data.
func Build(s *datum.Snapshot, p Project) *Inventory {
	b := &builder{inv: &Inventory{
		SchemaVersion: SchemaVersion,
		Project:       p,
		Sources:       s.Sources,
		Locations:     []Location{},
		Networks:      []Network{},
		Subnets:       []Subnet{},
		Instances:     []Instance{},
		Services:      []Service{},
		LoadBalancers: []LoadBalancer{},
		RemoteMembers: []RemoteMember{},
		Machines:      []Machine{},
	}}
	b.networks(s)
	b.instances(s)
	b.services(s)
	b.loadBalancers(s)
	b.remoteMembers(s)
	b.machines(s)
	b.locations(s) // last: keeps only locations something uses
	b.sort()
	return b.inv
}

type builder struct {
	inv *Inventory
}

func (b *builder) notef(format string, args ...any) {
	b.inv.Notes = append(b.inv.Notes, fmt.Sprintf(format, args...))
}

func (b *builder) networks(s *datum.Snapshot) {
	for _, n := range s.Networks {
		// A network without a usable prefix is still exported, with no
		// Prefix: its status can be briefly empty, and leaving it out would
		// make a pruning run delete what earlier runs wrote for it.
		var pfx netip.Prefix
		switch {
		case n.Status.IPAM == nil || n.Status.IPAM.IPv6Prefix == "":
			b.notef("network %s/%s has no address space yet", n.Metadata.Namespace, n.Metadata.Name)
		default:
			p, err := netip.ParsePrefix(n.Status.IPAM.IPv6Prefix)
			if err != nil {
				b.notef("network %s/%s: bad prefix %q", n.Metadata.Namespace, n.Metadata.Name, n.Status.IPAM.IPv6Prefix)
			} else {
				pfx = p.Masked()
			}
		}
		b.inv.Networks = append(b.inv.Networks, Network{
			ID: n.Metadata.UID, Name: n.Metadata.Name, Namespace: n.Metadata.Namespace,
			Prefix: pfx, MTU: n.Spec.MTU,
		})
	}
	for _, sn := range s.Subnets {
		// As with networks, a subnet without a range yet is kept, with no Prefix.
		var pfx netip.Prefix
		addr, err := netip.ParseAddr(sn.Status.StartAddress)
		if err != nil || sn.Status.PrefixLength == 0 {
			b.notef("subnet %s/%s has no range yet", sn.Metadata.Namespace, sn.Metadata.Name)
		} else {
			pfx = netip.PrefixFrom(addr, sn.Status.PrefixLength).Masked()
		}
		b.inv.Subnets = append(b.inv.Subnets, Subnet{
			ID: sn.Metadata.UID, Name: sn.Metadata.Name,
			Network:  sn.Metadata.Labels["networking.datumapis.com/network"],
			Location: sn.Spec.Location.Name,
			Prefix:   pfx,
			Class:    sn.Spec.SubnetClass,
		})
	}
}

func (b *builder) instances(s *datum.Snapshot) {
	types := map[string]datum.InstanceType{}
	for _, t := range s.InstanceTypes {
		types[t.Metadata.Name] = t
	}
	controllers := map[string]string{}
	for _, rc := range s.RuntimeClasses {
		controllers[rc.Metadata.Name] = rc.Spec.ControllerName
	}
	for _, in := range s.Instances {
		inst := Instance{
			ID: in.Metadata.UID, Name: in.Metadata.Name, Namespace: in.Metadata.Namespace,
			Workload:     in.Metadata.Labels[workloadLabel],
			Runtime:      in.Spec.Runtime.Class,
			MicroVM:      controllers[in.Spec.Runtime.Class] == microVMController,
			InstanceType: in.Spec.Runtime.Resources.InstanceType,
			Ready:        conditionTrue(in.Status.Conditions, "Ready"),
			Deleting:     in.Metadata.DeletionTimestamp != "",
			Interfaces:   []Interface{},
		}
		if in.Spec.Location != nil {
			inst.Location = in.Spec.Location.Name
		}
		if t, ok := types[inst.InstanceType]; ok {
			inst.VCPUs = parseCPU(t.Spec.Resources.CPU)
			inst.MemoryMB = parseMemoryMB(t.Spec.Resources.Memory)
		}
		var dnsName string
		if len(in.Status.DNS) > 0 && len(in.Status.DNS[0].Hostnames) > 0 {
			dnsName = in.Status.DNS[0].Hostnames[0]
		}
		// Status interfaces carry no name; they line up with the spec's list.
		for i, st := range in.Status.NetworkInterfaces {
			iface := Interface{Name: fmt.Sprintf("eth%d", i), DNSName: dnsName, Addresses: []Address{}}
			if i < len(in.Spec.NetworkInterfaces) {
				iface.Name = in.Spec.NetworkInterfaces[i].Name
				iface.Network = in.Spec.NetworkInterfaces[i].Network.Name
			}
			for _, a := range st.Addresses {
				addr, ok := blockHost(a, 0)
				if !ok {
					b.notef("instance %s/%s: bad address %q", inst.Namespace, inst.Name, a.Address)
					continue
				}
				iface.Addresses = append(iface.Addresses, addr)
			}
			inst.Interfaces = append(inst.Interfaces, iface)
		}
		b.inv.Instances = append(b.inv.Instances, inst)
	}
}

func (b *builder) services(s *datum.Snapshot) {
	byName := map[string]int{}
	for _, ns := range s.NetworkServices {
		svc := Service{
			ID: ns.Metadata.UID, Name: ns.Metadata.Name, Namespace: ns.Metadata.Namespace,
			Workload: ns.Spec.NetworkInterfaces.Selector.MatchLabels[workloadLabel],
			Ports:    []Port{},
		}
		for _, p := range ns.Spec.Ports {
			svc.Ports = append(svc.Ports, Port{Name: p.Name, Protocol: strings.ToLower(cmp.Or(p.Protocol, "TCP")), Port: p.Port})
		}
		byName[svc.Namespace+"/"+svc.Name] = len(b.inv.Services)
		b.inv.Services = append(b.inv.Services, svc)
	}
	for _, hp := range s.HTTPProxies {
		hosts := slices.Clone(hp.Status.Hostnames)
		if hp.Status.CanonicalHostname != "" && !slices.Contains(hosts, hp.Status.CanonicalHostname) {
			hosts = append(hosts, hp.Status.CanonicalHostname)
		}
		for _, rule := range hp.Spec.Rules {
			for _, be := range rule.Backends {
				if be.NetworkService == nil {
					continue // an external origin: nothing in Datum to attach to
				}
				i, ok := byName[hp.Metadata.Namespace+"/"+be.NetworkService.Name]
				if !ok {
					continue
				}
				for _, h := range hosts {
					if !slices.Contains(b.inv.Services[i].Hostnames, h) {
						b.inv.Services[i].Hostnames = append(b.inv.Services[i].Hostnames, h)
					}
				}
			}
		}
	}
	for _, r := range s.NetworkLoadBalancerRoutes {
		for _, be := range r.Spec.Backends {
			i, ok := byName[r.Metadata.Namespace+"/"+be.NetworkService.Name]
			if !ok {
				continue
			}
			for _, parent := range r.Spec.ParentRefs {
				if !slices.Contains(b.inv.Services[i].LoadBalancers, parent.Name) {
					b.inv.Services[i].LoadBalancers = append(b.inv.Services[i].LoadBalancers, parent.Name)
				}
			}
		}
	}
}

func (b *builder) loadBalancers(s *datum.Snapshot) {
	routes := map[string][]ServiceRef{}
	for _, r := range s.NetworkLoadBalancerRoutes {
		for _, parent := range r.Spec.ParentRefs {
			key := r.Metadata.Namespace + "/" + parent.Name
			for _, be := range r.Spec.Backends {
				routes[key] = append(routes[key], ServiceRef{Name: be.NetworkService.Name, Port: be.NetworkService.Port})
			}
		}
	}
	for _, n := range s.NetworkLoadBalancers {
		lb := LoadBalancer{
			ID: n.Metadata.UID, Name: n.Metadata.Name, Namespace: n.Metadata.Namespace,
			Network: n.Spec.NetworkRef.Name, Listeners: []Port{}, Addresses: []LBAddress{},
			Services: routes[n.Metadata.Namespace+"/"+n.Metadata.Name],
		}
		for _, l := range n.Spec.Listeners {
			lb.Listeners = append(lb.Listeners, Port{Name: l.Name, Protocol: strings.ToLower(l.Protocol), Port: l.Port})
		}
		for _, ep := range n.Status.Endpoints {
			for _, a := range ep.Addresses {
				if a.Value == "" || a.ClaimRef == nil {
					continue // pending allocation
				}
				host, err := netip.ParseAddr(a.Value)
				if err != nil {
					b.notef("load balancer %s/%s: bad address %q", lb.Namespace, lb.Name, a.Value)
					continue
				}
				lb.Addresses = append(lb.Addresses, LBAddress{
					ID: cmp.Or(a.ClaimRef.UID, a.ClaimRef.Name), Location: ep.Location, Hostname: ep.CanonicalHostname,
					Address: Address{Host: host, Bits: host.BitLen()},
				})
			}
		}
		b.inv.LoadBalancers = append(b.inv.LoadBalancers, lb)
	}
}

func (b *builder) remoteMembers(s *datum.Snapshot) {
	gateways := map[string]datum.ConnectGateway{}
	for _, g := range s.ConnectGateways {
		gateways[g.Metadata.Namespace+"/"+g.Metadata.Name] = g
	}
	for _, bind := range s.ConnectNetworkBindings {
		if bind.Status.AssignedAddress == "" {
			continue // not assigned yet
		}
		// A connector uses the address after its block's first one.
		addr, ok := blockHost(datum.Address{Address: bind.Status.AssignedAddress}, 1)
		if !ok {
			b.notef("connect binding %s/%s: bad address %q", bind.Metadata.Namespace, bind.Metadata.Name, bind.Status.AssignedAddress)
			continue
		}
		m := RemoteMember{
			ID: bind.Metadata.UID, Name: bind.Metadata.Name, Namespace: bind.Metadata.Namespace,
			Connector: bind.Spec.ConnectorRef.Name, Gateway: bind.Spec.GatewayRef.Name,
			EndpointID: bind.Status.EndpointID, Address: addr,
		}
		if g, ok := gateways[bind.Metadata.Namespace+"/"+bind.Spec.GatewayRef.Name]; ok {
			m.Network = g.Spec.NetworkRef.Name
			m.Location = g.Spec.LocationRef.Name
		}
		b.inv.RemoteMembers = append(b.inv.RemoteMembers, m)
	}
}

func (b *builder) machines(s *datum.Snapshot) {
	for _, mc := range s.Machines {
		m := Machine{
			ID: mc.Metadata.UID, Name: mc.Metadata.Name, Namespace: mc.Metadata.Namespace,
			Location: mc.Spec.LocationRef.Name, Class: mc.Spec.MachineClassRef.Name,
			Profile: mc.Spec.MachineProfileRef.Name, Phase: mc.Status.Phase, Interfaces: []Interface{},
		}
		if mc.Status.Placement != nil && mc.Status.Placement.LocationRef.Name != "" {
			m.Location = mc.Status.Placement.LocationRef.Name
		}
		if mc.Status.Power != nil {
			m.Power = mc.Status.Power.State
		}
		if a := mc.Status.Asset; a != nil {
			m.Manufacturer, m.Model, m.Serial, m.AssetTag = a.Manufacturer, a.Model, a.Serial, a.AssetTag
		}
		if mc.Status.Network != nil {
			for _, ni := range mc.Status.Network.Interfaces {
				iface := Interface{Name: ni.Name, Network: ni.Network.Name, MTU: ni.MTU, MAC: strings.ToLower(ni.MACAddress), Addresses: []Address{}}
				for _, a := range ni.Addresses {
					addr, ok := blockHost(a, 0)
					if !ok {
						b.notef("machine %s/%s: bad address %q", m.Namespace, m.Name, a.Address)
						continue
					}
					iface.Addresses = append(iface.Addresses, addr)
				}
				m.Interfaces = append(m.Interfaces, iface)
			}
		}
		b.inv.Machines = append(b.inv.Machines, m)
	}
}

func (b *builder) locations(s *datum.Snapshot) {
	used := map[string]bool{}
	for _, sn := range b.inv.Subnets {
		used[sn.Location] = true
	}
	for _, in := range b.inv.Instances {
		used[in.Location] = true
	}
	for _, lb := range b.inv.LoadBalancers {
		for _, a := range lb.Addresses {
			used[a.Location] = true
		}
	}
	for _, m := range b.inv.RemoteMembers {
		used[m.Location] = true
	}
	for _, m := range b.inv.Machines {
		used[m.Location] = true
	}
	for _, l := range s.Locations {
		if !used[l.Metadata.Name] {
			continue
		}
		t := l.Spec.Topology
		loc := Location{
			ID: l.Metadata.UID, Name: l.Metadata.Name,
			City: t["topology.datum.net/city"], Country: t["topology.datum.net/country"],
			CountryCode: t["topology.datum.net/country-code"], Region: t["topology.datum.net/region"],
			TimeZone: t["topology.datum.net/timezone"],
		}
		if c := l.Spec.Coordinates; c != nil {
			loc.Latitude, loc.Longitude = parseFloat(c.Latitude), parseFloat(c.Longitude)
		}
		b.inv.Locations = append(b.inv.Locations, loc)
	}
}

func (b *builder) sort() {
	byNSName := func(ns1, n1, ns2, n2 string) int { return cmp.Or(cmp.Compare(ns1, ns2), cmp.Compare(n1, n2)) }
	inv := b.inv
	slices.SortFunc(inv.Locations, func(a, b Location) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(inv.Networks, func(a, b Network) int { return byNSName(a.Namespace, a.Name, b.Namespace, b.Name) })
	slices.SortFunc(inv.Subnets, func(a, b Subnet) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(inv.Instances, func(a, b Instance) int { return byNSName(a.Namespace, a.Name, b.Namespace, b.Name) })
	slices.SortFunc(inv.Services, func(a, b Service) int { return byNSName(a.Namespace, a.Name, b.Namespace, b.Name) })
	slices.SortFunc(inv.LoadBalancers, func(a, b LoadBalancer) int { return byNSName(a.Namespace, a.Name, b.Namespace, b.Name) })
	slices.SortFunc(inv.RemoteMembers, func(a, b RemoteMember) int { return byNSName(a.Namespace, a.Name, b.Namespace, b.Name) })
	slices.SortFunc(inv.Machines, func(a, b Machine) int { return byNSName(a.Namespace, a.Name, b.Namespace, b.Name) })
	for i := range inv.Services {
		slices.Sort(inv.Services[i].Hostnames)
		slices.Sort(inv.Services[i].LoadBalancers)
	}
	for i := range inv.LoadBalancers {
		slices.SortFunc(inv.LoadBalancers[i].Addresses, func(a, b LBAddress) int {
			return cmp.Or(cmp.Compare(a.Location, b.Location), a.Address.Host.Compare(b.Address.Host))
		})
	}
}

// blockHost interprets an address as networking reports it. When the address
// is the network ID of its own prefix (as in fd20:0:77::1:0:0/96), it is an
// allocation block: the host is the block's address advanced by offset and is
// recorded as a single address. Otherwise it is an ordinary interface address
// in a subnet and is recorded as reported.
func blockHost(a datum.Address, offset int) (Address, bool) {
	out := Address{Primary: a.Primary}
	if gw, err := netip.ParseAddr(a.Gateway); err == nil {
		out.Gateway = gw
	}
	pfx, err := netip.ParsePrefix(a.Address)
	if err != nil {
		host, err := netip.ParseAddr(a.Address)
		if err != nil {
			return Address{}, false
		}
		out.Host, out.Bits = host, host.BitLen()
		return out, true
	}
	if pfx.Bits() < pfx.Addr().BitLen() && pfx.Addr() == pfx.Masked().Addr() {
		host := pfx.Addr()
		for range offset {
			host = host.Next()
		}
		out.Block, out.Host, out.Bits = pfx, host, host.BitLen()
		return out, true
	}
	out.Host, out.Bits = pfx.Addr(), pfx.Bits()
	return out, true
}

func conditionTrue(conds []datum.Condition, typ string) bool {
	for _, c := range conds {
		if c.Type == typ {
			return c.Status == "True"
		}
	}
	return false
}

// parseCPU parses a CPU quantity such as "250m" or "2" into vCPUs.
func parseCPU(q string) float64 {
	if m, ok := strings.CutSuffix(q, "m"); ok {
		n, err := strconv.ParseFloat(m, 64)
		if err != nil {
			return 0
		}
		return n / 1000
	}
	n, _ := strconv.ParseFloat(q, 64)
	return n
}

// parseMemoryMB parses a memory quantity such as "512Mi" or "2Gi" into MiB,
// the unit NetBox's memory fields use.
func parseMemoryMB(q string) int {
	units := []struct {
		suffix string
		mib    float64
	}{{"Ti", 1 << 20}, {"Gi", 1 << 10}, {"Mi", 1}, {"Ki", 1.0 / 1024}}
	for _, u := range units {
		if v, ok := strings.CutSuffix(q, u.suffix); ok {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return 0
			}
			return int(n * u.mib)
		}
	}
	n, err := strconv.ParseFloat(q, 64)
	if err != nil {
		return 0
	}
	return int(n / (1 << 20))
}

func parseFloat(s string) *float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil
	}
	return &f
}
