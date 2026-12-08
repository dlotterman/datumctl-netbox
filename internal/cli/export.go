// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"io"
	"net/netip"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
)

func (a *App) exportCommand() *cobra.Command {
	var f sourceFlags
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Print the addresses and networks the project uses, without touching NetBox",
		Long: `Print the addresses and networks the project uses, without touching NetBox.

The table is a summary. -o json or -o yaml prints the full inventory, a
stable, versioned document (see schemaVersion) that you can feed to your own
tooling.

A source whose API you can't read, or that isn't enabled in the project, is
skipped and reported on stderr.`,
		Example: `  # What would be exported from the current project
  datumctl netbox export

  # The full inventory for your own tooling
  datumctl netbox export -o json > inventory.json

  # Include bare-metal machines
  datumctl netbox export --include networks,compute,nlb,alb,connect,metal

  # Every project in the organization
  datumctl netbox export --all-projects -o json`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := outputFormat(cmd, "table", "wide", "json", "yaml")
			if err != nil {
				return err
			}
			projects, err := a.projects(cmd, &f)
			if err != nil {
				return err
			}
			org, _ := project(cmd)
			var invs []*inventory.Inventory
			partial := false
			for _, proj := range projects {
				prefix := ""
				if f.allProjects {
					prefix = "Project " + proj + ": "
				}
				inv, err := a.readInventory(cmd, &f, org, proj, false)
				if err != nil {
					if !f.allProjects {
						return err
					}
					fmt.Fprintf(cmd.ErrOrStderr(), "%sError: %s\n", prefix, classify(err).Msg)
					partial = true
					continue
				}
				invs = append(invs, inv)
				if format == "table" || format == "wide" {
					if f.allProjects {
						fmt.Fprintf(cmd.OutOrStdout(), "\nProject %s\n", proj)
					}
					if err := printInventoryTable(cmd.OutOrStdout(), inv, format == "wide"); err != nil {
						return err
					}
				}
				if reportSources(cmd, inv, f.include != "", prefix) != nil {
					partial = true
				}
			}
			if err := printDocs(cmd, format, invs, f.allProjects); err != nil {
				return err
			}
			if partial {
				return &Error{Code: ExitPartial}
			}
			return nil
		},
	}
	f.register(cmd)
	return cmd
}

func printInventoryTable(w io.Writer, inv *inventory.Inventory, wide bool) error {
	headers := []string{"KIND", "NAME", "LOCATION", "ADDRESS"}
	if wide {
		headers = append(headers, "NETWORK", "DETAIL")
	}
	t := newTable(w, headers...)
	add := func(kind, name, loc, addr, network, detail string) {
		cells := []string{kind, name, loc, addr}
		if wide {
			cells = append(cells, network, detail)
		}
		t.row(cells...)
	}
	for _, n := range inv.Networks {
		add("Network", n.Name, "", prefixOrDash(n.Prefix), n.Name, fmt.Sprintf("mtu %d", n.MTU))
	}
	for _, s := range inv.Subnets {
		add("Subnet", s.Name, s.Location, prefixOrDash(s.Prefix), s.Network, s.Class)
	}
	for _, in := range inv.Instances {
		runtime := in.Runtime
		if in.MicroVM {
			runtime += " (MicroVM)"
		}
		for _, ifc := range in.Interfaces {
			for _, ad := range ifc.Addresses {
				add("Instance", in.Name, in.Location, ad.CIDR().String(), ifc.Network, runtime)
			}
		}
		if len(in.Interfaces) == 0 {
			add("Instance", in.Name, in.Location, "", "", runtime)
		}
	}
	for _, lb := range inv.LoadBalancers {
		for _, ad := range lb.Addresses {
			add("NLB", lb.Name, ad.Location, ad.Address.CIDR().String(), lb.Network, ad.Hostname)
		}
	}
	for _, s := range inv.Services {
		var ports []string
		for _, p := range s.Ports {
			ports = append(ports, fmt.Sprintf("%s/%d", p.Protocol, p.Port))
		}
		detail := strings.Join(ports, ",")
		if len(s.Hostnames) > 0 {
			detail += " " + strings.Join(s.Hostnames, ",")
		}
		add("Service", s.Name, "", "", "", detail)
	}
	for _, m := range inv.RemoteMembers {
		add("Connect", m.Name, m.Location, m.Address.CIDR().String(), m.Network, "connector "+m.Connector)
	}
	for _, m := range inv.Machines {
		addr := ""
		for _, ifc := range m.Interfaces {
			for _, ad := range ifc.Addresses {
				addr = ad.CIDR().String()
				break
			}
		}
		add("Machine", m.Name, m.Location, addr, "", strings.TrimSpace(m.Manufacturer+" "+m.Model+" "+m.Serial))
	}
	return t.flush()
}

// reportSources prints skipped sources and notes to stderr. A skipped source
// the user asked for by name makes the command exit NETBOX_PARTIAL; a default
// source that isn't available (such as Connect without access) is only noted.
func reportSources(cmd *cobra.Command, inv *inventory.Inventory, explicit bool, prefix string) error {
	w := cmd.ErrOrStderr()
	partial := false
	for _, s := range inv.Sources {
		if s.State == datum.StateSkipped {
			// A default source that's unavailable is expected; quiet hides it.
			if explicit || !quiet(cmd) {
				fmt.Fprintf(w, "%sSkipped %s: %s\n", prefix, s.Source, s.Reason)
			}
			partial = partial || explicit
		}
	}
	if !quiet(cmd) {
		for _, n := range inv.Notes {
			fmt.Fprintf(w, "%sNote: %s\n", prefix, n)
		}
	}
	if partial {
		return &Error{Code: ExitPartial}
	}
	return nil
}

// prefixOrDash prints a prefix, or a dash for one Datum hasn't assigned yet.
func prefixOrDash(p netip.Prefix) string {
	if !p.IsValid() {
		return "—"
	}
	return p.String()
}
