// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"fmt"
	"runtime"

	"github.com/spf13/cobra"

	"github.com/dlotterman/datumctl-netbox/internal/inventory"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

type versionInfo struct {
	Version          string `json:"version"`
	ExportSchema     string `json:"exportSchema"`
	MinNetBoxVersion string `json:"minNetBoxVersion"`
	PluginAPI        int    `json:"pluginApiVersion"`
	GoVersion        string `json:"goVersion"`
	Platform         string `json:"platform"`
}

func (a *App) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the plugin version",
		Long: "Print the plugin version.\n\n" +
			"Runs offline: no credentials, no API calls and no project needed.",
		Example: "  datumctl netbox version\n  datumctl netbox version -o json",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := outputFormat(cmd, "table", "wide", "json", "yaml")
			if err != nil {
				return err
			}
			info := versionInfo{
				Version:          a.Version,
				ExportSchema:     inventory.SchemaVersion,
				MinNetBoxVersion: netbox.MinVersion.String(),
				PluginAPI:        1,
				GoVersion:        runtime.Version(),
				Platform:         runtime.GOOS + "/" + runtime.GOARCH,
			}
			switch format {
			case "json":
				return printJSON(cmd.OutOrStdout(), info)
			case "yaml":
				return printYAML(cmd.OutOrStdout(), info)
			}
			w := cmd.OutOrStdout()
			fmt.Fprintf(w, "Version:         %s\n", info.Version)
			fmt.Fprintf(w, "Export schema:   %s\n", info.ExportSchema)
			fmt.Fprintf(w, "Minimum NetBox:  %s\n", info.MinNetBoxVersion)
			fmt.Fprintf(w, "Plugin API:      %d\n", info.PluginAPI)
			fmt.Fprintf(w, "Go:              %s\n", info.GoVersion)
			fmt.Fprintf(w, "Platform:        %s\n", info.Platform)
			return nil
		},
	}
}
