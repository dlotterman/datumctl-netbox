// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Command fakenetbox serves the in-memory NetBox used by the tests, for trying
// the plugin without a NetBox. It prints its URL and serves until killed.
package main

import (
	"fmt"
	"os"
	"os/signal"

	"github.com/dlotterman/datumctl-netbox/internal/netbox/netboxtest"
)

func main() {
	srv := netboxtest.New()
	defer srv.Close()
	fmt.Println(srv.URL)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	<-sig
}
