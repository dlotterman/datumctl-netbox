// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package datum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Resource types this plugin reads.
var (
	Locations                 = Resource{Group: "locations.miloapis.com", Version: "v1alpha1", Plural: "locations"}
	Networks                  = Resource{Group: "networking.datumapis.com", Version: "v1alpha", Plural: "networks", Namespaced: true}
	Subnets                   = Resource{Group: "networking.datumapis.com", Version: "v1alpha", Plural: "subnets", Namespaced: true}
	NetworkServices           = Resource{Group: "networking.datumapis.com", Version: "v1alpha", Plural: "networkservices", Namespaced: true}
	NetworkLoadBalancers      = Resource{Group: "networking.datumapis.com", Version: "v1alpha", Plural: "networkloadbalancers", Namespaced: true}
	NetworkLoadBalancerRoutes = Resource{Group: "networking.datumapis.com", Version: "v1alpha", Plural: "networkloadbalancerroutes", Namespaced: true}
	HTTPProxies               = Resource{Group: "networking.datumapis.com", Version: "v1alpha", Plural: "httpproxies", Namespaced: true}
	Instances                 = Resource{Group: "compute.datumapis.com", Version: "v1alpha", Plural: "instances", Namespaced: true}
	InstanceTypes             = Resource{Group: "compute.datumapis.com", Version: "v1alpha", Plural: "instancetypes"}
	RuntimeClasses            = Resource{Group: "compute.datumapis.com", Version: "v1alpha", Plural: "runtimeclasses"}
	ConnectNetworkBindings    = Resource{Group: "connect.datumapis.com", Version: "v1alpha1", Plural: "connectnetworkbindings", Namespaced: true}
	ConnectGateways           = Resource{Group: "connect.datumapis.com", Version: "v1alpha1", Plural: "connectgateways", Namespaced: true}
	Machines                  = Resource{Group: "metal.datumapis.com", Version: "v1alpha1", Plural: "machines", Namespaced: true}
	// Projects are listed from an organization's control plane.
	Projects = Resource{Group: "resourcemanager.miloapis.com", Version: "v1alpha1", Plural: "projects"}
)

// ProjectNames lists the projects in an organization, skipping any being
// deleted, sorted by name. l must list from the organization's control plane.
func ProjectNames(ctx context.Context, l Lister) ([]string, error) {
	var projects []struct {
		Metadata ObjectMeta `json:"metadata"`
	}
	if err := list(ctx, l, Projects, &projects); err != nil {
		return nil, err
	}
	var names []string
	for _, p := range projects {
		if p.Metadata.DeletionTimestamp == "" {
			names = append(names, p.Metadata.Name)
		}
	}
	slices.Sort(names)
	return names, nil
}

// Source is a user-facing group of resources that can be included in a run.
type Source string

// Sources, in the order they are read.
const (
	SourceNetworks Source = "networks"
	SourceCompute  Source = "compute"
	SourceNLB      Source = "nlb"
	SourceALB      Source = "alb"
	SourceConnect  Source = "connect"
	SourceMetal    Source = "metal"
)

// AllSources lists every source in read order.
var AllSources = []Source{SourceNetworks, SourceCompute, SourceNLB, SourceALB, SourceConnect, SourceMetal}

// DefaultSources are the sources read when none are requested: everything
// that consumes a Datum-assigned IP address. Metal is opt-in.
var DefaultSources = []Source{SourceNetworks, SourceCompute, SourceNLB, SourceALB, SourceConnect}

// ParseSources parses a comma-separated list of source names.
func ParseSources(s string) ([]Source, error) {
	if strings.TrimSpace(s) == "" {
		return slices.Clone(DefaultSources), nil
	}
	var out []Source
	for _, name := range strings.Split(s, ",") {
		src := Source(strings.TrimSpace(name))
		if !slices.Contains(AllSources, src) {
			return nil, fmt.Errorf("unknown source %q (want one of %s)", src, joinSources(AllSources))
		}
		if !slices.Contains(out, src) {
			out = append(out, src)
		}
	}
	return out, nil
}

func joinSources(srcs []Source) string {
	names := make([]string, len(srcs))
	for i, s := range srcs {
		names[i] = string(s)
	}
	return strings.Join(names, ", ")
}

// SourceState says how a source fared in a read.
type SourceState string

// Source states.
const (
	StateRead    SourceState = "read"
	StateSkipped SourceState = "skipped"
)

// SourceStatus reports one source's outcome.
type SourceStatus struct {
	Source Source      `json:"source"`
	State  SourceState `json:"state"`
	Reason string      `json:"reason,omitempty"`
}

// Snapshot holds everything read in one run.
type Snapshot struct {
	Locations                 []Location
	Networks                  []Network
	Subnets                   []Subnet
	Instances                 []Instance
	InstanceTypes             []InstanceType
	RuntimeClasses            []RuntimeClass
	NetworkServices           []NetworkService
	NetworkLoadBalancers      []NetworkLoadBalancer
	NetworkLoadBalancerRoutes []NetworkLoadBalancerRoute
	HTTPProxies               []HTTPProxy
	ConnectNetworkBindings    []ConnectNetworkBinding
	ConnectGateways           []ConnectGateway
	Machines                  []Machine
	Sources                   []SourceStatus
}

// Complete reports whether every requested source was read, which is the
// precondition for deleting anything that is missing.
func (s *Snapshot) Complete() bool {
	for _, st := range s.Sources {
		if st.State != StateRead {
			return false
		}
	}
	return true
}

// systemNamespace holds platform objects, not the customer's.
const systemNamespace = "milo-system"

// Read reads the given sources. A source whose API is forbidden or not served
// is recorded as skipped with a reason; any other error fails the read.
// Locations are always read because every other source refers to them.
func Read(ctx context.Context, l Lister, sources []Source) (*Snapshot, error) {
	s := &Snapshot{}
	if err := list(ctx, l, Locations, &s.Locations); err != nil {
		return nil, err
	}
	for _, src := range AllSources {
		if !slices.Contains(sources, src) {
			continue
		}
		err := readSource(ctx, l, src, s)
		switch {
		case err == nil:
			s.Sources = append(s.Sources, SourceStatus{Source: src, State: StateRead})
		case errors.Is(err, ErrForbidden):
			s.clear(src)
			s.Sources = append(s.Sources, SourceStatus{Source: src, State: StateSkipped,
				Reason: "not permitted to read " + skippedResource(err)})
		case errors.Is(err, ErrNotFound):
			s.clear(src)
			s.Sources = append(s.Sources, SourceStatus{Source: src, State: StateSkipped,
				Reason: "not available in this project"})
		default:
			return nil, fmt.Errorf("reading %s: %w", src, err)
		}
	}
	return s, nil
}

// clear drops what a skipped source read before it failed, so a partial
// read (instances, but not their instance types) is never mistaken for the
// whole truth. NetworkServices are shared with other sources and kept.
func (s *Snapshot) clear(src Source) {
	switch src {
	case SourceNetworks:
		s.Networks, s.Subnets = nil, nil
	case SourceCompute:
		s.Instances, s.InstanceTypes, s.RuntimeClasses = nil, nil, nil
	case SourceNLB:
		s.NetworkLoadBalancers, s.NetworkLoadBalancerRoutes = nil, nil
	case SourceALB:
		s.HTTPProxies = nil
	case SourceConnect:
		s.ConnectNetworkBindings, s.ConnectGateways = nil, nil
	case SourceMetal:
		s.Machines = nil
	}
}

func readSource(ctx context.Context, l Lister, src Source, s *Snapshot) error {
	switch src {
	case SourceNetworks:
		return firstErr(
			list(ctx, l, Networks, &s.Networks),
			list(ctx, l, Subnets, &s.Subnets))
	case SourceCompute:
		return firstErr(
			list(ctx, l, Instances, &s.Instances),
			list(ctx, l, InstanceTypes, &s.InstanceTypes),
			list(ctx, l, RuntimeClasses, &s.RuntimeClasses),
			listServices(ctx, l, s))
	case SourceNLB:
		return firstErr(
			list(ctx, l, NetworkLoadBalancers, &s.NetworkLoadBalancers),
			list(ctx, l, NetworkLoadBalancerRoutes, &s.NetworkLoadBalancerRoutes),
			listServices(ctx, l, s))
	case SourceALB:
		return firstErr(
			list(ctx, l, HTTPProxies, &s.HTTPProxies),
			listServices(ctx, l, s))
	case SourceConnect:
		return firstErr(
			list(ctx, l, ConnectNetworkBindings, &s.ConnectNetworkBindings),
			list(ctx, l, ConnectGateways, &s.ConnectGateways))
	case SourceMetal:
		return list(ctx, l, Machines, &s.Machines)
	}
	return fmt.Errorf("unknown source %q", src)
}

// listServices reads NetworkServices once, for whichever source needs them first.
func listServices(ctx context.Context, l Lister, s *Snapshot) error {
	if s.NetworkServices != nil {
		return nil
	}
	if err := list(ctx, l, NetworkServices, &s.NetworkServices); err != nil {
		return err
	}
	if s.NetworkServices == nil {
		s.NetworkServices = []NetworkService{}
	}
	return nil
}

// firstErr returns the first non-nil error. Every call has already run.
func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// resourceError records which resource a sentinel error came from.
type resourceError struct {
	resource Resource
	err      error
}

func (e *resourceError) Error() string { return e.err.Error() }
func (e *resourceError) Unwrap() error { return e.err }

func skippedResource(err error) string {
	var re *resourceError
	if errors.As(err, &re) {
		return re.resource.String()
	}
	return "its resources"
}

// list lists r and decodes every object into out, dropping objects in the
// platform's system namespace.
func list[T any](ctx context.Context, l Lister, r Resource, out *[]T) error {
	raw, err := l.List(ctx, r)
	if err != nil {
		return &resourceError{resource: r, err: err}
	}
	for _, item := range raw {
		var meta struct {
			Metadata ObjectMeta `json:"metadata"`
		}
		if err := json.Unmarshal(item, &meta); err != nil {
			return fmt.Errorf("decoding %s: %w", r, err)
		}
		if meta.Metadata.Namespace == systemNamespace {
			continue
		}
		var obj T
		if err := json.Unmarshal(item, &obj); err != nil {
			return fmt.Errorf("decoding %s %q: %w", r, meta.Metadata.Name, err)
		}
		*out = append(*out, obj)
	}
	return nil
}
