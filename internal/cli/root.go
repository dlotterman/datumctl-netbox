// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

// Package cli implements the datumctl netbox commands. It is the only package
// that depends on Cobra and the datumctl plugin SDK.
package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"go.datum.net/datumctl/plugin"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
)

const short = "Export the IP addresses your Datum Cloud project uses to NetBox"

// App holds the plugin's dependencies, so commands can be tested without a
// Datum session or a NetBox.
type App struct {
	// Version is the plugin version, set at build time.
	Version string
	In      io.Reader
	Out     io.Writer
	Err     io.Writer
	// Getenv reads environment variables.
	Getenv func(string) string
	// Context returns the datumctl plugin context.
	Context func() plugin.PluginContext
	// Token returns a fresh Datum access token.
	Token func() (string, error)
	// lookupProject, when set, replaces reading a project from Datum (tests).
	lookupProject func(ctx context.Context, name string) (*datumProject, error)
}

// NewApp returns an App wired to the real environment.
func NewApp(version string) *App {
	return &App{
		Version: version,
		In:      os.Stdin,
		Out:     os.Stdout,
		Err:     os.Stderr,
		Getenv:  os.Getenv,
		Context: plugin.Context,
		Token:   plugin.Token,
	}
}

// Command returns the root command.
func (a *App) Command() *cobra.Command {
	root := plugin.NewRootCmd("netbox", short)
	root.Long = short + `.

datumctl netbox reads the networks, subnets, compute instances, load
balancers and Connect bindings in your project, and records them in NetBox
as VRFs, prefixes, IP addresses, virtual machines and services. It only
changes objects it owns, and it never deletes anything unless you pass
--prune.`
	root.SilenceUsage = true
	root.SilenceErrors = true
	root.SetIn(a.In)
	root.SetOut(a.Out)
	root.SetErr(a.Err)
	// NewRootCmd reads the org and project defaults from the process
	// environment; take them from the App's context instead, so tests and
	// embedders control them.
	pctx := a.Context()
	for name, val := range map[string]string{"org": pctx.Org, "project": pctx.Project} {
		if f := root.PersistentFlags().Lookup(name); f != nil {
			f.DefValue = val
			_ = f.Value.Set(val)
		}
	}
	if f := root.PersistentFlags().Lookup("output"); f != nil {
		f.Usage = "Output format. One of: table|wide|json|yaml"
	}
	pf := root.PersistentFlags()
	pf.BoolP("verbose", "v", false, "Show the underlying cause of errors")
	pf.BoolP("quiet", "q", false, "Suppress progress and hints on stderr")
	pf.String("color", "auto", "Colorize output. One of: auto|always|never")
	pf.BoolP("yes", "y", false, "Skip confirmation prompts")
	_ = root.RegisterFlagCompletionFunc("output", completeEnum("table", "wide", "json", "yaml"))
	_ = root.RegisterFlagCompletionFunc("color", completeEnum("auto", "always", "never"))
	root.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return usageErrorf("%v", err).withFix(fmt.Sprintf("run `datumctl %s --help` to see the flags.", cmd.CommandPath()))
	})
	root.Args = func(cmd *cobra.Command, args []string) error {
		if len(args) == 0 {
			return nil
		}
		return unknownCommand(cmd, args[0])
	}
	root.RunE = func(cmd *cobra.Command, _ []string) error { return cmd.Help() }

	root.AddCommand(
		a.versionCommand(),
		a.exportCommand(),
		a.checkCommand(),
		a.initCommand(),
		a.planCommand(),
		a.syncCommand(),
	)
	return root
}

// Verbose reports whether --verbose was set on the parsed root command.
func Verbose(root *cobra.Command) bool {
	v, _ := root.PersistentFlags().GetBool("verbose")
	return v
}

func unknownCommand(cmd *cobra.Command, name string) *Error {
	msg := fmt.Sprintf("unknown command %q for %q", name, "datumctl "+cmd.CommandPath())
	if s := cmd.SuggestionsFor(name); len(s) > 0 {
		msg += "\n\nDid you mean this?\n\t" + strings.Join(s, "\n\t")
	}
	return newError(ExitUsage, msg)
}

func completeEnum(values ...string) cobra.CompletionFunc {
	return func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return values, cobra.ShellCompDirectiveNoFileComp
	}
}

// outputFormat returns the validated --output value.
func outputFormat(cmd *cobra.Command, allowed ...string) (string, error) {
	f, _ := cmd.Root().PersistentFlags().GetString("output")
	if slices.Contains(allowed, f) {
		return f, nil
	}
	return "", usageErrorf("invalid output format %q: must be one of %s", f, strings.Join(allowed, ", "))
}

func quiet(cmd *cobra.Command) bool {
	q, _ := cmd.Root().PersistentFlags().GetBool("quiet")
	return q
}

// project returns the Datum project and org from the flags, which default to
// the context datumctl injected.
func project(cmd *cobra.Command) (org, proj string) {
	org, _ = cmd.Root().PersistentFlags().GetString("org")
	proj, _ = cmd.Root().PersistentFlags().GetString("project")
	return org, proj
}

// sourceFlags are the flags shared by commands that read Datum.
type sourceFlags struct {
	include       string
	skipInstances bool
	allProjects   bool
	fixtures      string
	fixturesFor   string
}

func (f *sourceFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.include, "include", "",
		"Comma-separated sources to read: networks, compute, nlb, alb, connect, metal (default: all but metal)")
	cmd.Flags().BoolVar(&f.skipInstances, "skip-instances", false,
		"Leave compute instances, and the services on them, out of the export")
	cmd.Flags().BoolVar(&f.allProjects, "all-projects", false,
		"Run for every project in the organization")
	cmd.Flags().StringVar(&f.fixtures, "source-fixtures", "",
		"Read sources from list documents in this directory instead of Datum (for tests and demos)")
	cmd.Flags().StringVar(&f.fixturesFor, "source-fixtures-for", "",
		"With --source-fixtures: only these API groups come from the directory; the rest are read live")
	_ = cmd.Flags().MarkHidden("source-fixtures")
	_ = cmd.Flags().MarkHidden("source-fixtures-for")
	_ = cmd.RegisterFlagCompletionFunc("include", completeEnum(sourceNames()...))
}

// list returns the sources to read: --include (or the defaults), less
// compute with --skip-instances.
func (f *sourceFlags) list() ([]datum.Source, error) {
	sources, err := datum.ParseSources(f.include)
	if err != nil {
		return nil, usageErrorf("%v", err)
	}
	if !f.skipInstances {
		return sources, nil
	}
	if f.include != "" && slices.Contains(sources, datum.SourceCompute) {
		return nil, usageErrorf("--skip-instances conflicts with --include compute")
	}
	return slices.DeleteFunc(sources, func(s datum.Source) bool { return s == datum.SourceCompute }), nil
}

// projects returns the projects a run covers: the current one, or with
// --all-projects every project in the organization.
func (a *App) projects(cmd *cobra.Command, f *sourceFlags) ([]string, error) {
	org, proj := project(cmd)
	if !f.allProjects {
		return []string{proj}, nil
	}
	if org == "" {
		return nil, usageErrorf("--all-projects needs an organization").
			withFix("pass --org, or select one with `datumctl ctx use <org>`.")
	}
	var l datum.Lister = datum.FixtureLister{Dir: f.fixtures}
	if f.fixtures == "" {
		c, err := a.liveClient(org, "", false)
		if err != nil {
			return nil, err
		}
		l = c
	}
	names, err := datum.ProjectNames(cmd.Context(), l)
	if err != nil {
		return nil, fmt.Errorf("listing the organization's projects: %w", err)
	}
	if len(names) == 0 {
		return nil, newError(ExitNotFound, "no projects in organization "+org)
	}
	return names, nil
}

func sourceNames() []string {
	out := make([]string, len(datum.AllSources))
	for i, s := range datum.AllSources {
		out[i] = string(s)
	}
	return out
}

// readInventory reads the requested sources of one project and normalizes them.
// With requireUID, failing to look up the project's UID is an error: plan and
// sync key every object they own by it, and a key that changed between runs
// would strand what earlier runs wrote.
func (a *App) readInventory(cmd *cobra.Command, f *sourceFlags, org, proj string, requireUID bool) (*inventory.Inventory, error) {
	sources, err := f.list()
	if err != nil {
		return nil, err
	}
	lister, err := a.lister(f, org, proj)
	if err != nil {
		return nil, err
	}
	snap, err := datum.Read(cmd.Context(), lister, sources)
	if err != nil {
		return nil, err
	}
	p := inventory.Project{Org: org, Name: proj}
	if f.fixtures == "" {
		var owner string
		p.UID, owner, err = a.projectUID(cmd.Context(), proj)
		if err != nil && requireUID {
			return nil, err
		}
		// Project reads don't go through the organization, so a wrong --org
		// would go unnoticed and be recorded on the tenant, where an
		// --all-projects run of that org would later find it "gone".
		if err := sameOrg(proj, p.Org, owner); err != nil {
			return nil, err
		}
		p.Org = cmp.Or(owner, p.Org)
	}
	return inventory.Build(snap, p), nil
}

func (a *App) lister(f *sourceFlags, org, proj string) (datum.Lister, error) {
	dir := f.fixtures
	if dir != "" && f.allProjects {
		dir = filepath.Join(dir, proj) // one subdirectory per project
	}
	if dir != "" {
		if m, _ := filepath.Glob(filepath.Join(dir, "*.json")); len(m) == 0 {
			return nil, usageErrorf("no list documents (*.json) in fixture directory %s", dir)
		}
	}
	if dir != "" && f.fixturesFor == "" {
		return datum.FixtureLister{Dir: dir}, nil
	}
	live, err := a.liveClient(org, proj, true)
	if err != nil {
		return nil, err
	}
	if dir == "" {
		return live, nil
	}
	groups := map[string]bool{}
	for _, g := range strings.Split(f.fixturesFor, ",") {
		groups[strings.TrimSpace(g)] = true
	}
	return datum.Overlay{Live: live, Fixtures: datum.FixtureLister{Dir: dir}, Groups: groups}, nil
}

// liveClient returns a client for the project's (or, with project false, the
// organization's) control plane.
func (a *App) liveClient(org, proj string, projectScope bool) (*datum.Client, error) {
	pctx := a.Context()
	pctx.Org, pctx.Project = org, proj
	if projectScope && proj == "" {
		return nil, usageErrorf("no project set").
			withFix("pass --project, or select one with `datumctl ctx use <org>/<project>`.")
	}
	if !projectScope {
		pctx.Project = ""
	}
	base, err := pctx.ControlPlaneURL()
	if err != nil {
		return nil, newError(ExitUnavailable, err.Error()).
			withFix("run this through datumctl: `datumctl netbox ...`.")
	}
	return datum.NewClient(datum.ClientConfig{
		BaseURL:   base,
		Token:     func(context.Context) (string, error) { return a.Token() },
		UserAgent: "datumctl-netbox/" + a.Version,
	})
}

// datumProject is what the plugin reads about a project.
type datumProject struct {
	UID      string
	Org      string
	Deleting bool
}

// projectUID looks up the project's UID and owning organization.
func (a *App) projectUID(ctx context.Context, proj string) (uid, org string, err error) {
	if proj == "" {
		return "", "", nil // reported by the caller
	}
	p, err := a.readProject(ctx, proj)
	if err != nil {
		return "", "", err
	}
	if p.UID == "" {
		return "", "", fmt.Errorf("looking up project %s: the response has no UID", proj)
	}
	return p.UID, p.Org, nil
}

// readProject reads a project from the API root, which needs no
// organization: datumctl passes an empty DATUM_ORG when the context is a
// project, and a service account has no context at all. A service account
// needs a role on its project (Viewer is enough) to read it. A missing
// project is datum.ErrNotFound.
func (a *App) readProject(ctx context.Context, proj string) (*datumProject, error) {
	if a.lookupProject != nil {
		return a.lookupProject(ctx, proj)
	}
	pctx := a.Context()
	pctx.Org, pctx.Project = "", proj
	cp, err := pctx.ControlPlaneURL()
	if err != nil {
		return nil, newError(ExitUnavailable, err.Error()).
			withFix("run this through datumctl: `datumctl netbox ...`.")
	}
	c, err := datum.NewClient(datum.ClientConfig{
		BaseURL:   strings.TrimSuffix(cp, "/control-plane"),
		Token:     func(context.Context) (string, error) { return a.Token() },
		UserAgent: "datumctl-netbox/" + a.Version,
	})
	if err != nil {
		return nil, err
	}
	var p struct {
		Metadata datum.ObjectMeta `json:"metadata"`
		Spec     struct {
			OwnerRef struct {
				Kind string `json:"kind"`
				Name string `json:"name"`
			} `json:"ownerRef"`
		} `json:"spec"`
	}
	if err := c.Get(ctx, "", &p); err != nil {
		return nil, fmt.Errorf("looking up project %s: %w", proj, err)
	}
	out := &datumProject{UID: p.Metadata.UID, Deleting: p.Metadata.DeletionTimestamp != ""}
	if p.Spec.OwnerRef.Kind == "Organization" {
		out.Org = p.Spec.OwnerRef.Name
	}
	return out, nil
}

// sameOrg checks the organization a run names against the one the project
// belongs to.
func sameOrg(proj, named, actual string) error {
	if named != "" && actual != "" && named != actual {
		return usageErrorf("project %s belongs to organization %s, not %s", proj, actual, named).
			withFix("pass --org " + actual + ", or leave --org out.")
	}
	return nil
}
