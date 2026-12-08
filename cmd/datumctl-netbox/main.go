// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Command datumctl-netbox is the datumctl netbox plugin: it exports the IP
// addresses and networks a Datum Cloud project uses into NetBox.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"go.datum.net/datumctl/plugin"

	"github.com/dlotterman/datumctl-netbox/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=v1.2.3".
var version = "dev"

func main() {
	// Answer --plugin-manifest before Cobra parses anything.
	plugin.ServeManifest(plugin.Manifest{
		Name:        "netbox",
		Version:     version,
		Description: "Export the IP addresses your Datum Cloud project uses to NetBox",
		// v0.15.0 added plugins, `plugin install owner/repo` and `plugin
		// trust`; the plugin contract (env vars, get-token) is unchanged since.
		MinDatumctlVersion: "v0.15.0",
		APIVersion:         1,
		MinAPIVersion:      1,
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	app := cli.NewApp(version)
	root := app.Command()
	err := root.ExecuteContext(ctx)
	stop()
	os.Exit(cli.RenderExit(os.Stderr, err, cli.Verbose(root)))
}
