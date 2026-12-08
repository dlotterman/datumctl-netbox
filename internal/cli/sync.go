// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/inventory"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
	"github.com/dlotterman/datumctl-netbox/internal/reconcile"
)

func (a *App) initCommand() *cobra.Command {
	var nf netboxFlags
	var apply bool
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Prepare NetBox: custom fields, tag and owner, and the permissions sync needs",
		Long: `Prepare NetBox: custom fields, tag and owner, and the permissions sync needs.

Without --apply it only reports what is missing and prints the permissions to
grant the NetBox user that runs sync. With --apply it creates what is
missing; that needs a token allowed to manage custom fields, tags and owners,
usually an administrator's.

Run it once per NetBox, then give sync its own user with only the printed
permissions. Writes are limited to objects owned by "datumctl-netbox", so
NetBox itself refuses any change to objects people made.`,
		Example: `  # See what is missing and the permissions to grant
  datumctl netbox init

  # Create it, with an administrator's token
  NETBOX_TOKEN=$ADMIN_TOKEN datumctl netbox init --apply`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := outputFormat(cmd, "table", "wide", "json", "yaml")
			if err != nil {
				return err
			}
			nb, _, err := a.connect(cmd.Context(), &nf, "datumctl-netbox init")
			if err != nil {
				return err
			}
			items, err := reconcile.Schema(cmd.Context(), nb)
			if err != nil {
				return err
			}
			if apply {
				if err := reconcile.ApplySchema(cmd.Context(), nb, items); err != nil {
					return err
				}
			}
			perms := reconcile.Permissions()
			switch format {
			case "json":
				return printJSON(cmd.OutOrStdout(), map[string]any{"schema": items, "permissions": perms})
			case "yaml":
				return printYAML(cmd.OutOrStdout(), map[string]any{"schema": items, "permissions": perms})
			}
			t := newTable(cmd.OutOrStdout(), "KIND", "NAME", "STATE", "DETAIL")
			missing := false
			for _, it := range items {
				t.row(it.Kind, it.Name, it.State, it.Detail)
				missing = missing || it.State == "missing" || it.State == "outdated"
			}
			if err := t.flush(); err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			fmt.Fprintln(w, "\nPermissions for the NetBox user that runs sync:")
			for _, p := range perms {
				fmt.Fprintf(w, "  %s\n    actions:      %s\n    object types: %s\n", p.Name, strings.Join(p.Actions, ", "), strings.Join(p.ObjectTypes, ", "))
				if p.Constraints != nil {
					fmt.Fprintf(w, "    constraints:  {\"owner__name\": %q}\n", reconcile.OwnerName)
				}
			}
			if missing && !quiet(cmd) {
				fmt.Fprintln(cmd.ErrOrStderr(), "\nNext steps:\n  datumctl netbox init --apply      # with an administrator's token")
			}
			return nil
		},
	}
	nf.register(cmd)
	cmd.Flags().BoolVar(&apply, "apply", false, "Create or update what is missing")
	return cmd
}

// syncFlags are shared by plan and sync.
type syncFlags struct {
	netbox  netboxFlags
	sources sourceFlags
	prune   bool
}

func (f *syncFlags) register(cmd *cobra.Command) {
	f.netbox.register(cmd)
	f.sources.register(cmd)
	cmd.Flags().BoolVar(&f.prune, "prune", false,
		"Make NetBox match this run exactly: delete what earlier syncs of the project created that this run doesn't export")
}

// projectRun is one project's part of a plan or sync.
type projectRun struct {
	project string
	inv     *inventory.Inventory
	plan    *reconcile.Plan
	results []reconcile.Result
	err     error
}

func (a *App) planCommand() *cobra.Command {
	var f syncFlags
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Show what sync would change in NetBox, without changing it",
		Long: `Show what sync would change in NetBox, without changing it.

Each object is created, updated, unchanged, or a conflict (NetBox already
holds an equal object the plugin doesn't own). Objects earlier syncs created
that this run doesn't export are orphans; with --prune they would be deleted.`,
		Example: `  datumctl netbox plan
  datumctl netbox plan --prune -o json
  datumctl netbox plan --all-projects`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := outputFormat(cmd, "table", "wide", "json", "yaml")
			if err != nil {
				return err
			}
			runs, _, err := a.planProjects(cmd, &f, "")
			if err != nil {
				return err
			}
			var docs []planDoc
			for _, r := range runs {
				if r.err != nil {
					continue
				}
				if format == "json" || format == "yaml" {
					docs = append(docs, newPlanDoc(r.plan, r.inv))
					continue
				}
				a.header(cmd, &f.sources, r.project)
				if err := printPlanTable(cmd, r.plan, format == "wide"); err != nil {
					return err
				}
			}
			if err := printDocs(cmd, format, docs, f.sources.allProjects); err != nil {
				return err
			}
			return a.finish(cmd, &f.sources, runs)
		},
	}
	f.register(cmd)
	return cmd
}

func (a *App) syncCommand() *cobra.Command {
	var f syncFlags
	cmd := &cobra.Command{
		Use:   "sync",
		Short: "Record the project's addresses and networks in NetBox",
		Long: `Record the project's addresses and networks in NetBox.

sync creates and updates only objects owned by "datumctl-netbox", and only the
fields it manages: comments, contacts, journal entries and your own custom
fields are left alone. It is safe to run on a schedule; a run that changes
nothing writes nothing.

Without --prune it never deletes. With --prune it makes NetBox match the run
exactly: everything earlier syncs of the project created that this run
doesn't export is deleted, including what --include or --skip-instances now
leaves out. Objects from a source that could not be read are kept, because an
unreadable source says nothing about what exists. Deleting asks for
confirmation unless you pass --yes.

Each write carries a change-log message naming the run, so a run's changes can
be found together in NetBox's change log.`,
		Example: `  datumctl netbox sync
  datumctl netbox sync --prune --yes                    # in cron or CI
  datumctl netbox sync --skip-instances --prune --yes   # networks and VIPs, not instances
  datumctl netbox sync --all-projects`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := outputFormat(cmd, "table", "wide", "json", "yaml")
			if err != nil {
				return err
			}
			runID := time.Now().UTC().Format("20060102T150405Z")
			sess, err := a.start(cmd, &f, "datumctl-netbox sync "+runID)
			if err != nil {
				return err
			}
			// Projects are planned and applied one at a time, so each plan
			// sees what the previous project wrote (such as shared sites).
			var runs []*projectRun
			var docs []syncDoc
			apply := func(r *projectRun) error {
				if n := r.plan.Summary()[reconcile.ActionDelete]; n > 0 {
					if err := a.confirmDelete(cmd, n); err != nil {
						return err
					}
				}
				r.results, err = reconcile.Apply(cmd.Context(), sess.nb, r.plan)
				if err != nil {
					return err
				}
				if format == "json" || format == "yaml" {
					docs = append(docs, syncDoc{inventory.SchemaVersion, runID, r.inv.Project, summaryMap(r.plan), r.results})
					return nil
				}
				a.header(cmd, &f.sources, r.project)
				return printResultsTable(cmd, runID, r.plan, r.results)
			}
			for _, proj := range sess.projects {
				r := &projectRun{project: proj}
				runs = append(runs, r)
				r.inv, r.plan, r.err = a.planProject(cmd, &f, sess.nb, sess.version, sess.owner, proj)
				if r.err != nil {
					if !f.sources.allProjects {
						return r.err
					}
					continue
				}
				if err := apply(r); err != nil {
					return err
				}
			}
			gone, err := a.goneProjects(cmd, &f, sess, runs)
			if err != nil {
				return err
			}
			for _, r := range gone {
				runs = append(runs, r)
				if err := apply(r); err != nil {
					return err
				}
			}
			if err := printDocs(cmd, format, docs, f.sources.allProjects); err != nil {
				return err
			}
			return a.finish(cmd, &f.sources, runs)
		},
	}
	f.register(cmd)
	return cmd
}

// connect builds the NetBox client and checks the server's version.
func (a *App) connect(ctx context.Context, nf *netboxFlags, message string) (*netbox.Client, netbox.Version, error) {
	nb, err := a.netboxClient(nf, message)
	if err != nil {
		return nil, netbox.Version{}, err
	}
	st, err := nb.Status(ctx)
	if err != nil {
		return nil, netbox.Version{}, err
	}
	if !st.Version.AtLeast(netbox.MinVersion) {
		return nil, netbox.Version{}, newError(ExitInvalid, fmt.Sprintf("NetBox %s is older than the minimum %s", st.Version, netbox.MinVersion)).
			withFix("upgrade NetBox; the plugin needs object ownership and v2 tokens from 4.5.")
	}
	return nb, st.Version, nil
}

// session is what a plan or sync needs once per run: the projects it covers
// and a checked NetBox connection with the plugin's owner.
type session struct {
	projects []string
	nb       *netbox.Client
	version  netbox.Version
	owner    reconcile.Owner
}

func (a *App) start(cmd *cobra.Command, f *syncFlags, message string) (*session, error) {
	ctx := cmd.Context()
	if _, err := f.sources.list(); err != nil {
		return nil, err
	}
	projects, err := a.projects(cmd, &f.sources)
	if err != nil {
		return nil, err
	}
	nb, version, err := a.connect(ctx, &f.netbox, message)
	if err != nil {
		return nil, err
	}
	owner, err := reconcile.FindOwner(ctx, nb)
	if errors.Is(err, reconcile.ErrNoOwner) {
		return nil, newError(ExitNotFound, err.Error()).
			withFix("run `datumctl netbox init --apply` once with an administrator's token.")
	}
	if err != nil {
		return nil, err
	}
	return &session{projects: projects, nb: nb, version: version, owner: owner}, nil
}

// planProjects plans every project the run covers. With --all-projects a
// project that fails is reported and the others still run.
func (a *App) planProjects(cmd *cobra.Command, f *syncFlags, message string) ([]*projectRun, *netbox.Client, error) {
	s, err := a.start(cmd, f, message)
	if err != nil {
		return nil, nil, err
	}
	var runs []*projectRun
	for _, proj := range s.projects {
		r := &projectRun{project: proj}
		r.inv, r.plan, r.err = a.planProject(cmd, f, s.nb, s.version, s.owner, proj)
		if r.err != nil && !f.sources.allProjects {
			return nil, nil, r.err
		}
		runs = append(runs, r)
	}
	gone, err := a.goneProjects(cmd, f, s, runs)
	if err != nil {
		return nil, nil, err
	}
	return append(runs, gone...), s.nb, nil
}

// goneProjects plans, for --all-projects, the objects of projects that are
// no longer in the organization: orphans, or deletes with --prune. It runs
// only when every project was read, since a project that failed would look
// gone.
func (a *App) goneProjects(cmd *cobra.Command, f *syncFlags, s *session, runs []*projectRun) ([]*projectRun, error) {
	if !f.sources.allProjects || f.sources.fixtures != "" {
		return nil, nil // fixture projects are keyed differently from live ones
	}
	active := map[string]bool{}
	for _, r := range runs {
		if r.err != nil {
			if !quiet(cmd) {
				fmt.Fprintln(cmd.ErrOrStderr(), "Note: not looking for deleted projects, because a project could not be read.")
			}
			return nil, nil
		}
		active[projectKey(r.inv)] = true
	}
	org, _ := project(cmd)
	gone, err := reconcile.GoneProjects(cmd.Context(), s.nb, s.owner, org, active)
	if err != nil {
		return nil, err
	}
	var out []*projectRun
	for _, g := range gone {
		// The org's project list can be stale (a project created since), and
		// a tenant's org can be wrong, so confirm with Datum before treating
		// a project as gone.
		if why, err := a.confirmGone(cmd.Context(), org, g); err != nil {
			return nil, err
		} else if why != "" {
			if !quiet(cmd) {
				fmt.Fprintf(cmd.ErrOrStderr(), "Note: project %s is not in the project list but %s; leaving its objects.\n", g.Name, why)
			}
			continue
		}
		p, err := reconcile.MakePlan(cmd.Context(), s.nb, nil, reconcile.PlanOptions{Owner: s.owner, Project: g.Key, Prune: f.prune})
		if err != nil {
			return nil, err
		}
		out = append(out, &projectRun{
			project: g.Name + " (no longer in Datum)",
			inv: &inventory.Inventory{SchemaVersion: inventory.SchemaVersion,
				Project: inventory.Project{Org: org, Name: g.Name, UID: g.Key}},
			plan: p,
		})
	}
	return out, nil
}

func (a *App) planProject(cmd *cobra.Command, f *syncFlags, nb *netbox.Client, version netbox.Version, owner reconcile.Owner, proj string) (*inventory.Inventory, *reconcile.Plan, error) {
	org, _ := project(cmd)
	inv, err := a.readInventory(cmd, &f.sources, org, proj, true)
	if err != nil {
		return nil, nil, err
	}
	// The project key scopes every object sync owns; without one, a prune
	// could not tell this project's objects from another's.
	if projectKey(inv) == "" {
		return nil, nil, usageErrorf("no project set").
			withFix("pass --project, or select one with `datumctl ctx use <org>/<project>`.")
	}
	var skipped []string
	for _, s := range inv.Sources {
		if s.State != "read" {
			skipped = append(skipped, string(s.Source))
		}
	}
	if f.prune && len(skipped) > 0 && !quiet(cmd) {
		prefix := ""
		if f.sources.allProjects {
			prefix = "Project " + proj + ": "
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "%sNote: keeping objects from sources that could not be read: %s.\n", prefix, strings.Join(skipped, ", "))
	}
	p, err := reconcile.MakePlan(cmd.Context(), nb, reconcile.Desired(inv, version), reconcile.PlanOptions{
		Owner: owner, Project: projectKey(inv), Skipped: skipped, Prune: f.prune,
	})
	if err != nil {
		return nil, nil, err
	}
	return inv, p, nil
}

// header names the project before its table when a run covers several.
func (a *App) header(cmd *cobra.Command, f *sourceFlags, proj string) {
	if f.allProjects {
		fmt.Fprintf(cmd.OutOrStdout(), "\nProject %s\n", proj)
	}
}

// finish reports skipped sources and failed projects, and picks the exit code.
func (a *App) finish(cmd *cobra.Command, f *sourceFlags, runs []*projectRun) error {
	partial := false
	for _, r := range runs {
		prefix := ""
		if f.allProjects {
			prefix = "Project " + r.project + ": "
		}
		if r.err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "%sError: %s\n", prefix, classify(r.err).Msg)
			partial = true
			continue
		}
		for _, res := range r.results {
			partial = partial || (res.Outcome != reconcile.OutcomeDone && res.Outcome != reconcile.OutcomeWaiting)
		}
		if err := reportSources(cmd, r.inv, f.include != "", prefix); err != nil {
			partial = true
		}
	}
	if partial {
		return &Error{Code: ExitPartial}
	}
	return nil
}

func complete(inv *inventory.Inventory) bool {
	for _, s := range inv.Sources {
		if s.State != "read" {
			return false
		}
	}
	return true
}

// projectKey scopes owned objects to one project, so syncing one project
// never prunes another's objects.
func projectKey(inv *inventory.Inventory) string {
	if inv.Project.UID != "" {
		return inv.Project.UID
	}
	return inv.Project.Name
}

// confirmDelete asks before deleting, unless --yes. Without a terminal it
// refuses rather than guessing.
func (a *App) confirmDelete(cmd *cobra.Command, n int) error {
	if yes, _ := cmd.Root().PersistentFlags().GetBool("yes"); yes {
		return nil
	}
	if !isTerminal(a.In) {
		return newError(ExitAborted, fmt.Sprintf("refusing to delete %d objects without confirmation", n)).
			withFix("review them with `datumctl netbox plan --prune`, then pass --yes.")
	}
	fmt.Fprintf(cmd.ErrOrStderr(), "Delete %d objects that are no longer in Datum? [y/N] ", n)
	line, _ := bufio.NewReader(a.In).ReadString('\n')
	if ans := strings.ToLower(strings.TrimSpace(line)); ans != "y" && ans != "yes" {
		return newError(ExitAborted, "not confirmed")
	}
	return nil
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && term.IsTerminal(int(f.Fd()))
}

type planDoc struct {
	SchemaVersion string             `json:"schemaVersion"`
	Project       inventory.Project  `json:"project"`
	Summary       map[string]int     `json:"summary"`
	Changes       []reconcile.Change `json:"changes"`
}

func newPlanDoc(p *reconcile.Plan, inv *inventory.Inventory) planDoc {
	return planDoc{inventory.SchemaVersion, inv.Project, summaryMap(p), p.Changes}
}

func summaryMap(p *reconcile.Plan) map[string]int {
	out := map[string]int{}
	for k, v := range p.Summary() {
		out[string(k)] = v
	}
	return out
}

// printDocs prints machine output: one document for a single project, a
// list with --all-projects.
func printDocs[T any](cmd *cobra.Command, format string, docs []T, all bool) error {
	if format != "json" && format != "yaml" {
		return nil
	}
	var v any = docs
	if !all {
		if len(docs) == 0 {
			return nil
		}
		v = docs[0]
	}
	if format == "json" {
		return printJSON(cmd.OutOrStdout(), v)
	}
	return printYAML(cmd.OutOrStdout(), v)
}

func printPlanTable(cmd *cobra.Command, p *reconcile.Plan, wide bool) error {
	if !wide && len(p.Changes) == p.Summary()[reconcile.ActionUnchanged] {
		fmt.Fprintln(cmd.OutOrStdout(), "No changes. NetBox matches Datum.")
		if !quiet(cmd) {
			fmt.Fprintln(cmd.ErrOrStderr(), summaryLine("Plan", p.Summary()))
		}
		return nil
	}
	headers := []string{"ACTION", "KIND", "NAME", "DETAIL"}
	if wide {
		headers = append(headers, "DATUM", "NETBOX ID")
	}
	t := newTable(cmd.OutOrStdout(), headers...)
	for _, c := range p.Changes {
		if c.Action == reconcile.ActionUnchanged && !wide {
			continue
		}
		detail := c.Reason
		if c.Action == reconcile.ActionUpdate {
			detail = "changes " + strings.Join(c.Fields, ", ")
		}
		cells := []string{string(c.Action), c.Label, c.Name, detail}
		if wide {
			id := ""
			if c.NetBoxID != 0 {
				id = fmt.Sprint(c.NetBoxID)
			}
			cells = append(cells, c.Source, id)
		}
		t.row(cells...)
	}
	if err := t.flush(); err != nil {
		return err
	}
	if !quiet(cmd) {
		fmt.Fprintln(cmd.ErrOrStderr(), summaryLine("Plan", p.Summary()))
	}
	return nil
}

func summaryLine(prefix string, s map[reconcile.Action]int) string {
	line := fmt.Sprintf("%s: %d to create, %d to update, %d unchanged", prefix,
		s[reconcile.ActionCreate], s[reconcile.ActionUpdate], s[reconcile.ActionUnchanged])
	if n := s[reconcile.ActionConflict]; n > 0 {
		line += fmt.Sprintf(", %d conflicts", n)
	}
	if n := s[reconcile.ActionHold]; n > 0 {
		line += fmt.Sprintf(", %d held until their sources can be read", n)
	}
	if n := s[reconcile.ActionWait]; n > 0 {
		line += fmt.Sprintf(", %d waiting for Datum to assign them", n)
	}
	if n := s[reconcile.ActionDelete]; n > 0 {
		line += fmt.Sprintf(", %d to delete", n)
	}
	if n := s[reconcile.ActionOrphan]; n > 0 {
		line += fmt.Sprintf(", %d not exported by this run (kept; --prune deletes them)", n)
	}
	return line + "."
}

type syncDoc struct {
	SchemaVersion string             `json:"schemaVersion"`
	Run           string             `json:"run"`
	Project       inventory.Project  `json:"project"`
	Summary       map[string]int     `json:"summary"`
	Results       []reconcile.Result `json:"results"`
}

func printResultsTable(cmd *cobra.Command, runID string, p *reconcile.Plan, results []reconcile.Result) error {
	if quiet(cmd) {
		// Waiting records recur every run until Datum finishes them; quiet
		// leaves them out so cron mails only changes and errors.
		results = slices.DeleteFunc(slices.Clone(results), func(r reconcile.Result) bool {
			return r.Outcome == reconcile.OutcomeWaiting
		})
	}
	if len(results) > 0 {
		t := newTable(cmd.OutOrStdout(), "ACTION", "KIND", "NAME", "RESULT", "DETAIL")
		for _, r := range results {
			t.row(string(r.Action), r.Label, r.Name, string(r.Outcome), r.Error)
		}
		if err := t.flush(); err != nil {
			return err
		}
	} else if !quiet(cmd) {
		// Quiet and unchanged prints nothing, so cron mails only changes.
		fmt.Fprintln(cmd.OutOrStdout(), "No changes. NetBox matches Datum.")
	}
	if !quiet(cmd) {
		done, failed := 0, 0
		for _, r := range results {
			if r.Outcome == reconcile.OutcomeDone {
				done++
			} else {
				failed++
			}
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "%s %d written, %d not.\n", summaryLine("Sync "+runID, p.Summary()), done, failed)
	}
	return nil
}

// confirmGone checks with Datum that a project missing from the org's list is
// really gone: not found, being deleted, or replaced by a new project of the
// same name. It returns why not otherwise.
func (a *App) confirmGone(ctx context.Context, org string, g reconcile.GoneProject) (string, error) {
	p, err := a.readProject(ctx, g.Name)
	switch {
	case errors.Is(err, datum.ErrNotFound):
		return "", nil
	case err != nil:
		return "", err
	case p.Deleting:
		return "", nil
	case p.Org != org:
		return "it belongs to organization " + p.Org, nil
	case p.UID != g.Key:
		return "", nil // recreated under the same name; the old one is gone
	}
	return "it still exists", nil
}
