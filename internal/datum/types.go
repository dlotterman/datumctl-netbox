// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package datum

// The types below decode only the fields this plugin reads. Field names follow
// the Datum APIs; everything else in an object is ignored.

// ObjectMeta is the subset of object metadata the plugin uses.
type ObjectMeta struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace,omitempty"`
	UID       string            `json:"uid"`
	Labels    map[string]string `json:"labels,omitempty"`
	// DeletionTimestamp is set while an object is being deleted.
	DeletionTimestamp string `json:"deletionTimestamp,omitempty"`
}

// Condition is a status condition.
type Condition struct {
	Type   string `json:"type"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// LocalRef names an object in the same namespace (or a cluster-scoped one).
type LocalRef struct {
	Name string `json:"name"`
}

// Location is a locations.miloapis.com Location.
type Location struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		Topology    map[string]string `json:"topology"`
		Coordinates *struct {
			Latitude  string `json:"latitude"`
			Longitude string `json:"longitude"`
		} `json:"coordinates,omitempty"`
	} `json:"spec"`
}

// Network is a networking.datumapis.com Network (a Galactic VPC).
type Network struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		MTU  int32 `json:"mtu"`
		IPAM struct {
			Mode string `json:"mode"`
		} `json:"ipam"`
	} `json:"spec"`
	Status struct {
		IPAM *struct {
			IPv6Prefix string `json:"ipv6Prefix"`
		} `json:"ipam,omitempty"`
		Conditions []Condition `json:"conditions,omitempty"`
	} `json:"status"`
}

// Subnet is a networking.datumapis.com Subnet: a network's range in one
// location.
type Subnet struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		SubnetClass    string   `json:"subnetClass"`
		NetworkContext LocalRef `json:"networkContext"`
		Location       LocalRef `json:"location"`
		IPFamily       string   `json:"ipFamily"`
	} `json:"spec"`
	Status struct {
		StartAddress string `json:"startAddress"`
		PrefixLength int    `json:"prefixLength"`
	} `json:"status"`
}

// Address is an address assignment as networking reports it.
type Address struct {
	Address string `json:"address"`
	Family  string `json:"family"`
	Gateway string `json:"gateway,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// Instance is a compute.datumapis.com Instance.
type Instance struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		Location          *LocalRef `json:"location,omitempty"`
		NetworkInterfaces []struct {
			Name    string   `json:"name"`
			Network LocalRef `json:"network"`
		} `json:"networkInterfaces"`
		Runtime struct {
			Class     string `json:"class"`
			Resources struct {
				InstanceType string `json:"instanceType"`
			} `json:"resources"`
		} `json:"runtime"`
	} `json:"spec"`
	Status struct {
		NetworkInterfaces []struct {
			Addresses         []Address `json:"addresses,omitempty"`
			ExternalAddresses []Address `json:"externalAddresses,omitempty"`
		} `json:"networkInterfaces,omitempty"`
		DNS []struct {
			Hostnames []string `json:"hostnames"`
		} `json:"dns,omitempty"`
		Conditions []Condition `json:"conditions,omitempty"`
	} `json:"status"`
}

// InstanceType is a compute.datumapis.com InstanceType.
type InstanceType struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		DisplayName string `json:"displayName"`
		Resources   struct {
			CPU    string `json:"cpu"`
			Memory string `json:"memory"`
		} `json:"resources"`
	} `json:"spec"`
}

// RuntimeClass is a compute.datumapis.com RuntimeClass.
type RuntimeClass struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		ControllerName string `json:"controllerName"`
	} `json:"spec"`
}

// ServicePort is a named port of a NetworkService.
type ServicePort struct {
	Name     string `json:"name"`
	Port     int32  `json:"port"`
	Protocol string `json:"protocol"`
}

// NetworkService is a networking.datumapis.com NetworkService: a stable name
// and named ports for a set of instances.
type NetworkService struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		NetworkInterfaces struct {
			Selector struct {
				MatchLabels map[string]string `json:"matchLabels"`
			} `json:"selector"`
		} `json:"networkInterfaces"`
		Ports []ServicePort `json:"ports"`
	} `json:"spec"`
}

// NetworkLoadBalancer is a networking.datumapis.com NetworkLoadBalancer.
type NetworkLoadBalancer struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		NetworkRef LocalRef `json:"networkRef"`
		Listeners  []struct {
			Name        string   `json:"name"`
			Protocol    string   `json:"protocol"`
			Port        int32    `json:"port,omitempty"`
			AddressRefs []string `json:"addressRefs"`
		} `json:"listeners"`
	} `json:"spec"`
	Status struct {
		Endpoints []struct {
			RequestName       string `json:"requestName"`
			Location          string `json:"location"`
			CanonicalHostname string `json:"canonicalHostname,omitempty"`
			Addresses         []struct {
				Family   string `json:"family"`
				Value    string `json:"value,omitempty"`
				ClaimRef *struct {
					Name string `json:"name"`
					UID  string `json:"uid,omitempty"`
				} `json:"claimRef,omitempty"`
			} `json:"addresses,omitempty"`
		} `json:"endpoints,omitempty"`
	} `json:"status"`
}

// NetworkLoadBalancerRoute attaches NetworkService backends to NLB listeners.
type NetworkLoadBalancerRoute struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		ParentRefs []struct {
			Name     string `json:"name"`
			Listener string `json:"listener,omitempty"`
		} `json:"parentRefs"`
		Backends []struct {
			NetworkService struct {
				Name string `json:"name"`
				Port string `json:"port"`
			} `json:"networkService"`
		} `json:"backends"`
	} `json:"spec"`
}

// HTTPProxy is a networking.datumapis.com HTTPProxy: an Application Load
// Balancer. It has hostnames, not addresses of its own.
type HTTPProxy struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		Rules []struct {
			Backends []struct {
				NetworkService *struct {
					Name string `json:"name"`
					Port string `json:"port"`
				} `json:"networkService,omitempty"`
				Endpoint string `json:"endpoint,omitempty"`
			} `json:"backends,omitempty"`
		} `json:"rules"`
	} `json:"spec"`
	Status struct {
		CanonicalHostname string   `json:"canonicalHostname,omitempty"`
		Hostnames         []string `json:"hostnames,omitempty"`
	} `json:"status"`
}

// ConnectNetworkBinding joins a Connector to a network through a gateway.
//
// The shape is taken from design notes, not from a readable API: the
// connect.datumapis.com group was not readable when this was written.
type ConnectNetworkBinding struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		ConnectorRef LocalRef `json:"connectorRef"`
		GatewayRef   LocalRef `json:"gatewayRef"`
	} `json:"spec"`
	Status struct {
		// AssignedAddress is the block the connector was given, such as a /96.
		AssignedAddress string   `json:"assignedAddress,omitempty"`
		Routes          []string `json:"routes,omitempty"`
		PeerAddress     string   `json:"peerAddress,omitempty"`
		EndpointID      string   `json:"endpointID,omitempty"`
	} `json:"status"`
}

// ConnectGateway is a network's Connect gateway in one location. Same caveat
// as ConnectNetworkBinding.
type ConnectGateway struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		NetworkRef  LocalRef `json:"networkRef"`
		LocationRef LocalRef `json:"locationRef"`
	} `json:"spec"`
}

// Machine is a metal.datumapis.com Machine. Asset is a proposed field that the
// API does not serve yet; it is decoded when present so the mapping is ready.
type Machine struct {
	Metadata ObjectMeta `json:"metadata"`
	Spec     struct {
		MachineClassRef   LocalRef `json:"machineClassRef"`
		MachineProfileRef LocalRef `json:"machineProfileRef"`
		LocationRef       LocalRef `json:"locationRef"`
	} `json:"spec"`
	Status struct {
		Phase     string `json:"phase,omitempty"`
		Placement *struct {
			LocationRef LocalRef `json:"locationRef"`
		} `json:"placement,omitempty"`
		Asset *struct {
			Manufacturer string `json:"manufacturer,omitempty"`
			Model        string `json:"model,omitempty"`
			Serial       string `json:"serial,omitempty"`
			AssetTag     string `json:"assetTag,omitempty"`
		} `json:"asset,omitempty"`
		Network *struct {
			Interfaces []struct {
				Name       string    `json:"name"`
				Network    LocalRef  `json:"network"`
				MACAddress string    `json:"macAddress,omitempty"`
				MTU        int32     `json:"mtu,omitempty"`
				Addresses  []Address `json:"addresses,omitempty"`
			} `json:"interfaces,omitempty"`
		} `json:"network,omitempty"`
		Power *struct {
			State string `json:"state"`
		} `json:"power,omitempty"`
		Conditions []Condition `json:"conditions,omitempty"`
	} `json:"status"`
}
