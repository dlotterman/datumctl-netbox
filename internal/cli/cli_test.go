// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"go.datum.net/datumctl/plugin"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
	"github.com/dlotterman/datumctl-netbox/internal/netbox/netboxtest"
	"github.com/dlotterman/datumctl-netbox/internal/reconcile"
)

var update = flag.Bool("update", false, "rewrite golden files")

// testApp returns an App with no Datum session and captured output.
func testApp() (*App, *bytes.Buffer, *bytes.Buffer) {
	var out, errOut bytes.Buffer
	a := &App{
		Version: "test",
		In:      strings.NewReader(""),
		Out:     &out,
		Err:     &errOut,
		Getenv:  func(string) string { return "" },
		Context: func() plugin.PluginContext {
			return plugin.PluginContext{Org: "example-org", Project: "example-project", APIHost: "api.example.invalid"}
		},
		Token: func() (string, error) { return "", errors.New("no session in tests") },
	}
	return a, &out, &errOut
}

// run executes the plugin with args and returns stdout, stderr and the exit code.
func run(t *testing.T, args ...string) (string, string, int) {
	t.Helper()
	a, out, errOut := testApp()
	root := a.Command()
	root.SetArgs(args)
	err := root.ExecuteContext(context.Background())
	code := RenderExit(errOut, err, false)
	return out.String(), errOut.String(), code
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	path := "../../testdata/golden/" + name
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden file (run with -update to create it): %v", err)
	}
	if diff := cmp.Diff(string(want), got); diff != "" {
		t.Errorf("%s mismatch (-want +got):\n%s", name, diff)
	}
}

func TestExportTable(t *testing.T) {
	out, errOut, code := run(t, "export", "-o", "wide", "--source-fixtures", "../../testdata/project",
		"--include", "networks,compute,nlb,alb,connect,metal")
	if code != ExitOK {
		t.Fatalf("exit code = %d, want %d; stderr:\n%s", code, ExitOK, errOut)
	}
	golden(t, "export-wide.txt", out)
}

func TestExportDefaultSkipsMetal(t *testing.T) {
	out, _, code := run(t, "export", "--source-fixtures", "../../testdata/project")
	if code != ExitOK {
		t.Fatalf("exit code = %d, want %d", code, ExitOK)
	}
	if strings.Contains(out, "Machine") {
		t.Errorf("default export lists machines; metal must be opt-in:\n%s", out)
	}
	if !strings.Contains(out, "Connect") {
		t.Errorf("default export misses Connect members:\n%s", out)
	}
}

func TestExitCodes(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want int
	}{
		{"unknown command", []string{"frobnicate"}, ExitUsage},
		{"unknown flag", []string{"export", "--nope"}, ExitUsage},
		{"unknown source", []string{"export", "--include", "dns", "--source-fixtures", "../../testdata/project"}, ExitUsage},
		{"bad output", []string{"version", "-o", "xml"}, ExitUsage},
		{"no NetBox URL", []string{"check", "--source-fixtures", "../../testdata/project"}, ExitPartial},
		{"version works offline", []string{"version", "-o", "json"}, ExitOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, errOut, code := run(t, tt.args...)
			if code != tt.want {
				t.Errorf("exit code = %d (%s), want %d (%s); stderr:\n%s", code, ExitName(code), tt.want, ExitName(tt.want), errOut)
			}
		})
	}
}

func TestRenderExit(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{
			name: "usage with fix",
			err:  usageErrorf("no NetBox URL").withFix("pass --netbox-url or set NETBOX_URL."),
			want: "Error: no NetBox URL\nFix:   pass --netbox-url or set NETBOX_URL.\nexit status 2   # NETBOX_USAGE\n",
		},
		{
			name: "partial has no error line",
			err:  &Error{Code: ExitPartial},
			want: "exit status 7   # NETBOX_PARTIAL\n",
		},
		{
			name: "NetBox duplicate is a conflict",
			err:  fmt.Errorf("creating IP: %w", &netbox.APIError{StatusCode: 400, Method: "POST", Path: "/api/ipam/ip-addresses/", Fields: map[string][]string{"address": {"Duplicate IP address found in global table"}}}),
			want: "Error: creating IP: POST /api/ipam/ip-addresses/: HTTP 400; address: Duplicate IP address found in global table\nexit status 5   # NETBOX_CONFLICT\n",
		},
		{
			name: "Datum forbidden suggests checking the project",
			err:  fmt.Errorf("listing: %w", &datum.APIError{StatusCode: 403, Message: "forbidden"}),
			want: "Error: listing: HTTP 403: forbidden\nFix:   check the project (`datumctl whoami`, or --project) and that this account has a role on it; Viewer is enough.\nexit status 3   # NETBOX_FORBIDDEN\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b bytes.Buffer
			RenderExit(&b, tt.err, false)
			if diff := cmp.Diff(tt.want, b.String()); diff != "" {
				t.Errorf("RenderExit() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestInitPlanSync(t *testing.T) {
	srv := netboxtest.New()
	defer srv.Close()
	env := map[string]string{"NETBOX_URL": srv.URL, "NETBOX_TOKEN": "nbt_test.token"}
	runEnv := func(args ...string) (string, string, int) {
		t.Helper()
		a, out, errOut := testApp()
		a.Getenv = func(k string) string { return env[k] }
		root := a.Command()
		root.SetArgs(append(args, "--netbox-insecure-http"))
		err := root.ExecuteContext(context.Background())
		code := RenderExit(errOut, err, false)
		return out.String(), errOut.String(), code
	}
	fixtures := []string{"--source-fixtures", "../../testdata/project"}

	if _, errOut, code := runEnv(append([]string{"plan"}, fixtures...)...); code != ExitNotFound || !strings.Contains(errOut, "init --apply") {
		t.Fatalf("plan before init: exit %d, stderr %q; want NETBOX_NOT_FOUND pointing at init", code, errOut)
	}
	if out, _, code := runEnv("init"); code != ExitOK || !strings.Contains(out, `"owner__name": "datumctl-netbox"`) {
		t.Fatalf("init: exit %d, want 0 and the owner-constrained permission in:\n%s", code, out)
	}
	if _, errOut, code := runEnv("init", "--apply"); code != ExitOK {
		t.Fatalf("init --apply: exit %d\n%s", code, errOut)
	}
	if _, errOut, code := runEnv(append([]string{"sync"}, fixtures...)...); code != ExitOK {
		t.Fatalf("sync: exit %d\n%s", code, errOut)
	}
	out, _, code := runEnv(append([]string{"plan"}, fixtures...)...)
	if code != ExitOK || !strings.Contains(out, "No changes") {
		t.Errorf("plan after sync: exit %d, want 0 and no changes:\n%s", code, out)
	}

	// Remove an owned object's source data by pruning against a narrower
	// fixture set: with no terminal and no --yes, deletes are refused.
	srv.Put("ipam/ip-addresses", map[string]any{
		"address": "2001:db8:ff::1/128", "vrf": nil,
		"owner": map[string]any{"id": float64(ownerID(t, srv))}, "tags": []any{map[string]any{"slug": "datum-managed"}},
		"custom_fields": map[string]any{"datum_id": "gone", "datum_project": "example-project", "datum_ref": "nlb: NLB default/gone"},
	})
	if _, errOut, code := runEnv(append([]string{"sync", "--prune"}, fixtures...)...); code != ExitAborted {
		t.Errorf("sync --prune without a terminal: exit %d, want NETBOX_ABORTED\n%s", code, errOut)
	}
	if _, errOut, code := runEnv(append([]string{"sync", "--prune", "--yes"}, fixtures...)...); code != ExitOK {
		t.Errorf("sync --prune --yes: exit %d\n%s", code, errOut)
	}
	for _, o := range srv.All("ipam/ip-addresses") {
		if o["address"] == "2001:db8:ff::1/128" {
			t.Error("the orphaned address was not pruned")
		}
	}
}

func ownerID(t *testing.T, srv *netboxtest.Server) int {
	t.Helper()
	for _, o := range srv.All("users/owners") {
		if o["name"] == "datumctl-netbox" {
			return int(o["id"].(float64))
		}
	}
	t.Fatal("no owner")
	return 0
}

// netboxRunner returns a function that runs the plugin against srv, after
// running init --apply once.
func netboxRunner(t *testing.T, srv *netboxtest.Server) func(args ...string) (string, string, int) {
	t.Helper()
	env := map[string]string{"NETBOX_URL": srv.URL, "NETBOX_TOKEN": "nbt_test.token"}
	run := func(args ...string) (string, string, int) {
		t.Helper()
		a, out, errOut := testApp()
		a.Getenv = func(k string) string { return env[k] }
		root := a.Command()
		root.SetArgs(append(args, "--netbox-insecure-http"))
		err := root.ExecuteContext(context.Background())
		code := RenderExit(errOut, err, false)
		return out.String(), errOut.String(), code
	}
	if _, errOut, code := run("init", "--apply"); code != ExitOK {
		t.Fatalf("init --apply: exit %d\n%s", code, errOut)
	}
	return run
}

func TestSkipInstancesWithPrune(t *testing.T) {
	srv := netboxtest.New()
	defer srv.Close()
	run := netboxRunner(t, srv)
	fx := []string{"--source-fixtures", "../../testdata/project"}
	if _, errOut, code := run(append([]string{"sync"}, fx...)...); code != ExitOK {
		t.Fatalf("sync: exit %d\n%s", code, errOut)
	}
	vms := len(srv.All("virtualization/virtual-machines"))
	if vms == 0 {
		t.Fatal("sync created no VMs")
	}

	// Without --prune, leaving instances out keeps them and says so.
	if _, errOut, code := run(append([]string{"sync", "--skip-instances"}, fx...)...); code != ExitOK || !strings.Contains(errOut, "not exported by this run") {
		t.Errorf("sync --skip-instances: exit %d; want 0 and a note about kept objects:\n%s", code, errOut)
	}
	if got := len(srv.All("virtualization/virtual-machines")); got != vms {
		t.Errorf("VMs after sync --skip-instances = %d, want %d kept", got, vms)
	}

	// With --prune, NetBox is made to match the run.
	if _, errOut, code := run(append([]string{"sync", "--skip-instances", "--prune", "--yes"}, fx...)...); code != ExitOK {
		t.Fatalf("sync --skip-instances --prune: exit %d\n%s", code, errOut)
	}
	for _, ep := range []string{"virtualization/virtual-machines", "virtualization/interfaces", "ipam/services"} {
		if got := len(srv.All(ep)); got != 0 {
			t.Errorf("%s after pruning instances: %d left, want 0", ep, got)
		}
	}
	if len(srv.All("ipam/vrfs")) == 0 || len(srv.All("dcim/sites")) == 0 {
		t.Error("pruning instances removed networks or sites")
	}
	if out, _, _ := run(append([]string{"plan", "--skip-instances", "--prune"}, fx...)...); !strings.Contains(out, "No changes") {
		t.Errorf("plan after pruning instances is not clean:\n%s", out)
	}

	// A normal run puts them back: a fresh run fixes state either way.
	if _, errOut, code := run(append([]string{"sync"}, fx...)...); code != ExitOK || len(srv.All("virtualization/virtual-machines")) != vms {
		t.Errorf("sync after pruning: exit %d, %d VMs, want %d\n%s", code, len(srv.All("virtualization/virtual-machines")), vms, errOut)
	}

	if _, _, code := run(append([]string{"plan", "--skip-instances", "--include", "networks,compute"}, fx...)...); code != ExitUsage {
		t.Errorf("--skip-instances with --include compute: exit %d, want NETBOX_USAGE", code)
	}
}

func TestAllProjects(t *testing.T) {
	srv := netboxtest.New()
	defer srv.Close()
	run := netboxRunner(t, srv)
	// testdata holds a projects list naming "project" and "project-b" (and
	// one being deleted), each with its own subdirectory.
	fx := []string{"--all-projects", "--source-fixtures", "../../testdata"}

	out, errOut, code := run(append([]string{"plan", "-o", "json"}, fx...)...)
	if code != ExitOK {
		t.Fatalf("plan --all-projects: exit %d\n%s", code, errOut)
	}
	var docs []planDoc
	if err := json.Unmarshal([]byte(out), &docs); err != nil {
		t.Fatalf("plan --all-projects -o json is not a list: %v\n%s", err, out)
	}
	var names []string
	for _, d := range docs {
		names = append(names, d.Project.Name)
	}
	if diff := cmp.Diff([]string{"project", "project-b"}, names); diff != "" {
		t.Errorf("projects mismatch (-want +got):\n%s", diff)
	}

	if _, errOut, code := run(append([]string{"sync"}, fx...)...); code != ExitOK {
		t.Fatalf("sync --all-projects: exit %d\n%s", code, errOut)
	}
	if got := len(srv.All("tenancy/tenants")); got != 2 {
		t.Errorf("tenants = %d, want 2", got)
	}
	if got := len(srv.All("dcim/sites")); got != 2 {
		t.Errorf("sites = %d, want 2 shared by both projects", got)
	}
	if got := len(srv.All("ipam/vrfs")); got != 2 {
		t.Errorf("VRFs = %d, want one per project's network", got)
	}
	out, _, _ = run(append([]string{"plan", "--prune"}, fx...)...)
	if strings.Count(out, "No changes") != 2 {
		t.Errorf("re-plan of both projects is not clean:\n%s", out)
	}

	// Pruning one project leaves the other alone.
	if _, errOut, code := run("sync", "--project", "project-b", "--skip-instances", "--prune", "--yes",
		"--source-fixtures", "../../testdata/project-b"); code != ExitOK {
		t.Fatalf("prune project-b: exit %d\n%s", code, errOut)
	}
	left := map[string]int{}
	for _, vm := range srv.All("virtualization/virtual-machines") {
		left[vm["custom_fields"].(map[string]any)["datum_project"].(string)]++
	}
	if left["project-b"] != 0 || left["project"] == 0 {
		t.Errorf("VMs per project after pruning project-b = %v, want only project's left", left)
	}
}

func TestEmptyFixtureDirectory(t *testing.T) {
	_, errOut, code := run(t, "export", "--source-fixtures", t.TempDir())
	if code != ExitUsage || !strings.Contains(errOut, "no list documents") {
		t.Errorf("exit %d, stderr %q; want NETBOX_USAGE naming the directory", code, errOut)
	}
}

// A quiet sync that changes nothing prints nothing, so cron sends no mail.
func TestQuietUnchangedSyncIsSilent(t *testing.T) {
	srv := netboxtest.New()
	defer srv.Close()
	env := map[string]string{"NETBOX_URL": srv.URL, "NETBOX_TOKEN": "nbt_test.token"}
	runEnv := func(args ...string) (string, string, int) {
		t.Helper()
		a, out, errOut := testApp()
		a.Getenv = func(k string) string { return env[k] }
		root := a.Command()
		root.SetArgs(append(args, "--netbox-insecure-http"))
		code := RenderExit(errOut, root.ExecuteContext(context.Background()), false)
		return out.String(), errOut.String(), code
	}
	if _, errOut, code := runEnv("init", "--apply"); code != ExitOK {
		t.Fatalf("init: exit %d\n%s", code, errOut)
	}
	fx := "--source-fixtures=../../testdata/project"
	if _, errOut, code := runEnv("sync", "-q", fx); code != ExitOK {
		t.Fatalf("first sync: exit %d\n%s", code, errOut)
	}
	if out, errOut, code := runEnv("sync", "-q", "--prune", "--yes", fx); code != ExitOK || out != "" || errOut != "" {
		t.Errorf("second quiet sync: exit %d, stdout %q, stderr %q; want 0 and no output", code, out, errOut)
	}
}

// With --all-projects, a project missing from the org's list is pruned only
// when Datum confirms it's gone, and only if it was synced from this org.
func TestGoneProjects(t *testing.T) {
	srv := netboxtest.New()
	defer srv.Close()
	run := netboxRunner(t, srv)
	if _, errOut, code := run("init", "--apply"); code != ExitOK {
		t.Fatalf("init: exit %d\n%s", code, errOut)
	}
	owner := map[string]any{"id": float64(ownerID(t, srv))}
	tenant := func(key, ref string) {
		srv.Put("tenancy/tenants", map[string]any{"name": "Datum " + key, "owner": owner,
			"custom_fields": map[string]any{"datum_id": "project/" + key, "datum_project": key, "datum_ref": ref}})
	}
	tenant("uid-active", "Project lab-org/active")
	tenant("uid-deleted", "Project lab-org/deleted")
	tenant("uid-recreated", "Project lab-org/recreated")
	tenant("uid-new", "Project lab-org/created-since-listing")
	tenant("uid-moved", "Project lab-org/wrong-org")
	tenant("uid-other", "Project other-org/elsewhere")

	a, _, errOut := testApp()
	a.lookupProject = func(_ context.Context, name string) (*datumProject, error) {
		switch name {
		case "deleted":
			return nil, datum.ErrNotFound
		case "recreated":
			return &datumProject{UID: "uid-recreated-2", Org: "lab-org"}, nil
		case "created-since-listing":
			return &datumProject{UID: "uid-new", Org: "lab-org"}, nil
		case "wrong-org":
			return &datumProject{UID: "uid-moved", Org: "other-org"}, nil
		}
		t.Errorf("unexpected lookup of %s", name)
		return nil, datum.ErrNotFound
	}
	root := a.Command()
	root.SetArgs([]string{"sync", "--org", "lab-org"})
	cmd, _, _ := root.Find([]string{"sync"})
	_ = root.ParseFlags([]string{"--org", "lab-org"})
	cmd.SetContext(context.Background())
	nb, err := netbox.New(netbox.Config{URL: srv.URL, Token: "nbt_test.token", AllowHTTP: true})
	if err != nil {
		t.Fatal(err)
	}
	ow, err := reconcile.FindOwner(context.Background(), nb)
	if err != nil {
		t.Fatal(err)
	}
	f := &syncFlags{sources: sourceFlags{allProjects: true}, prune: true}
	runs := []*projectRun{{project: "active", inv: &inventory.Inventory{Project: inventory.Project{Name: "active", UID: "uid-active"}}}}
	gone, err := a.goneProjects(cmd, f, &session{nb: nb, owner: ow}, runs)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, r := range gone {
		names = append(names, r.inv.Project.Name)
	}
	if diff := cmp.Diff([]string{"deleted", "recreated"}, names); diff != "" {
		t.Errorf("gone projects mismatch (-want +got):\n%s\nstderr: %s", diff, errOut)
	}

	// Fixture runs are keyed by name, so they never look for gone projects.
	f.sources.fixtures = "../../testdata"
	if gone, _ := a.goneProjects(cmd, f, &session{nb: nb, owner: ow}, runs); len(gone) != 0 {
		t.Errorf("fixture run found gone projects: %d", len(gone))
	}
}

// A project read through the API root reports its organization; a run that
// names another one stops instead of recording the wrong org.
func TestSameOrg(t *testing.T) {
	if err := sameOrg("p", "lab-org", "other-org"); err == nil || !strings.Contains(err.Error(), "belongs to organization other-org") {
		t.Errorf("sameOrg(mismatch) = %v, want an error naming other-org", err)
	}
	for _, named := range []string{"", "lab-org"} {
		if err := sameOrg("p", named, "lab-org"); err != nil {
			t.Errorf("sameOrg(%q, lab-org) = %v, want nil", named, err)
		}
	}
}

// A network Datum hasn't given a prefix yet is created by a later run. It
// isn't a failure: a quiet sync exits 0 and prints nothing.
func TestQuietSyncWaitsForNetworkPrefix(t *testing.T) {
	srv := netboxtest.New()
	defer srv.Close()
	run := netboxRunner(t, srv)
	if _, errOut, code := run("init", "--apply"); code != ExitOK {
		t.Fatalf("init: exit %d\n%s", code, errOut)
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../testdata/project")); err != nil {
		t.Fatal(err)
	}
	path := dir + "/networks.networking.datumapis.com.json"
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var list map[string]any
	if err := json.Unmarshal(data, &list); err != nil {
		t.Fatal(err)
	}
	for _, n := range list["items"].([]any) {
		delete(n.(map[string]any), "status")
	}
	data, _ = json.Marshal(list)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	fx := "--source-fixtures=" + dir
	if _, errOut, code := run("sync", "-q", fx); code != ExitOK {
		t.Fatalf("first sync: exit %d\n%s", code, errOut)
	}
	if out, errOut, code := run("sync", "-q", fx); code != ExitOK || out != "" || errOut != "" {
		t.Errorf("second quiet sync: exit %d, stdout %q, stderr %q; want 0 and no output", code, out, errOut)
	}
	if out, _, _ := run("plan", fx); !strings.Contains(out, "wait") {
		t.Errorf("plan doesn't show the waiting prefix:\n%s", out)
	}
}
