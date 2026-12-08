// Copyright 2026 dlotterman
// SPDX-License-Identifier: Apache-2.0

package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dlotterman/datumctl-netbox/internal/datum"
	"github.com/dlotterman/datumctl-netbox/internal/netbox"
)

// netboxFlags are the flags for reaching NetBox.
type netboxFlags struct {
	url       string
	tokenFile string
	caFile    string
	allowHTTP bool
	branch    string
}

func (f *netboxFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.url, "netbox-url", "", "NetBox URL, such as https://netbox.example.com (default $NETBOX_URL)")
	cmd.Flags().StringVar(&f.tokenFile, "netbox-token-file", "", "Read the NetBox API token from this file (default $NETBOX_TOKEN)")
	cmd.Flags().StringVar(&f.caFile, "netbox-ca-file", "", "PEM file of CA certificates to trust for NetBox")
	cmd.Flags().StringVar(&f.branch, "netbox-branch", "", "Write into this NetBox Branching branch (its schema ID) for review")
	cmd.Flags().BoolVar(&f.allowHTTP, "netbox-insecure-http", false, "Allow a plain-HTTP NetBox URL (local test instances only)")
	_ = cmd.Flags().MarkHidden("netbox-insecure-http")
}

// netboxClient builds a NetBox client from flags and the environment. The
// token is never accepted as a flag value, so it stays out of shell history
// and process listings.
func (a *App) netboxClient(f *netboxFlags, message string) (*netbox.Client, error) {
	u := f.url
	if u == "" {
		u = a.Getenv("NETBOX_URL")
	}
	if u == "" {
		return nil, usageErrorf("no NetBox URL").withFix("pass --netbox-url or set NETBOX_URL.")
	}
	tok := a.Getenv("NETBOX_TOKEN")
	if f.tokenFile != "" {
		b, err := os.ReadFile(f.tokenFile)
		if err != nil {
			return nil, usageErrorf("reading the NetBox token: %v", err)
		}
		tok = strings.TrimSpace(string(b))
	}
	if tok == "" {
		return nil, usageErrorf("no NetBox token").withFix("set NETBOX_TOKEN or pass --netbox-token-file.")
	}
	hc, err := httpClient(f.caFile)
	if err != nil {
		return nil, err
	}
	c, err := netbox.New(netbox.Config{
		URL: u, Token: tok, HTTPClient: hc, UserAgent: "datumctl-netbox/" + a.Version,
		AllowHTTP: f.allowHTTP, Branch: f.branch, ChangelogMessage: message,
	})
	if err != nil {
		return nil, usageErrorf("%v", err)
	}
	return c, nil
}

// checkResult is one line of `check` output.
type checkResult struct {
	Target string `json:"target"`
	Check  string `json:"check"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

func (a *App) checkCommand() *cobra.Command {
	var nf netboxFlags
	var sf sourceFlags
	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check access to NetBox and to each Datum source",
		Long: `Check access to NetBox and to each Datum source.

It confirms that NetBox is reachable, new enough, and accepts the token, and
which Datum sources this account can read. It changes nothing.`,
		Example: `  NETBOX_URL=https://netbox.example.com NETBOX_TOKEN=... datumctl netbox check`,
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := outputFormat(cmd, "table", "wide", "json", "yaml")
			if err != nil {
				return err
			}
			results, diagnosis := a.runChecks(cmd, &nf, &sf)
			switch format {
			case "json":
				err = printJSON(cmd.OutOrStdout(), results)
			case "yaml":
				err = printYAML(cmd.OutOrStdout(), results)
			default:
				t := newTable(cmd.OutOrStdout(), "TARGET", "CHECK", "RESULT", "DETAIL")
				for _, r := range results {
					res := "ok"
					if !r.OK {
						res = "FAILED"
					}
					t.row(r.Target, r.Check, res, r.Detail)
				}
				err = t.flush()
				if err == nil {
					fmt.Fprintf(cmd.ErrOrStderr(), "\nDiagnosis:\n  %s\n", diagnosis)
				}
			}
			if err != nil {
				return err
			}
			for _, r := range results {
				if !r.OK {
					return &Error{Code: ExitPartial}
				}
			}
			return nil
		},
	}
	nf.register(cmd)
	sf.register(cmd)
	return cmd
}

func (a *App) runChecks(cmd *cobra.Command, nf *netboxFlags, sf *sourceFlags) ([]checkResult, string) {
	ctx := cmd.Context()
	var results []checkResult
	diagnosis := "everything needed for a sync is in place."
	fail := func(d string) {
		if diagnosis == "everything needed for a sync is in place." {
			diagnosis = d
		}
	}

	// NetBox.
	nb, err := a.netboxClient(nf, "")
	if err != nil {
		results = append(results, checkResult{Target: "NetBox", Check: "configuration", Detail: err.Error()})
		fail("configure NetBox with --netbox-url and NETBOX_TOKEN.")
	} else {
		results = append(results, a.checkNetBox(ctx, nb, fail)...)
	}

	// Datum: try every source, so the user sees all of them at once.
	org, proj := project(cmd)
	lister, err := a.lister(sf, org, proj)
	if err != nil {
		results = append(results, checkResult{Target: "Datum", Check: "project", Detail: classify(err).Msg})
		fail("select a Datum project with --project or `datumctl ctx use`.")
		return results, diagnosis
	}
	snap, err := datum.Read(ctx, lister, datum.AllSources)
	if err != nil {
		results = append(results, checkResult{Target: "Datum", Check: "read", Detail: err.Error()})
		if errors.Is(err, datum.ErrForbidden) {
			fail("the account can't read the project; give it a role on the project (Viewer is enough).")
		} else {
			fail("Datum could not be read; see the detail above.")
		}
		return results, diagnosis
	}
	// plan and sync key everything by the project's UID, so check that it
	// can be read; a service account needs a role on its project for this.
	project := checkResult{Target: "Datum", Check: "project", OK: true, Detail: org + "/" + proj}
	if sf.fixtures == "" {
		uid, owner, err := a.projectUID(ctx, proj)
		if err != nil {
			project.OK, project.Detail = false, classify(err).Msg
			fail("plan and sync need to read the project; give the account a role on it (Viewer is enough).")
		} else {
			project.Detail = cmp.Or(org, owner) + "/" + proj + " (" + uid + ")"
		}
	}
	results = append(results, project)
	var skipped []string
	for _, s := range snap.Sources {
		r := checkResult{Target: "Datum", Check: "source " + string(s.Source), OK: true, Detail: s.Reason}
		if s.State != datum.StateRead {
			r.Detail = "skipped: " + s.Reason
			skipped = append(skipped, string(s.Source))
		}
		results = append(results, r)
	}
	if len(skipped) > 0 && diagnosis == "everything needed for a sync is in place." {
		diagnosis = "ready to sync; these sources will be skipped: " + strings.Join(skipped, ", ") + "."
	}
	return results, diagnosis
}

func (a *App) checkNetBox(ctx context.Context, nb *netbox.Client, fail func(string)) []checkResult {
	st, err := nb.Status(ctx)
	if err != nil {
		e := classify(err)
		fail(firstNonEmpty(e.Fix, "NetBox is not reachable with these settings."))
		return []checkResult{{Target: "NetBox", Check: "reachable", Detail: e.Msg}}
	}
	out := []checkResult{{Target: "NetBox", Check: "reachable", OK: true, Detail: "NetBox " + st.Raw}}
	if !st.Version.AtLeast(netbox.MinVersion) {
		out = append(out, checkResult{Target: "NetBox", Check: "version", Detail: fmt.Sprintf("%s is older than the minimum %s", st.Version, netbox.MinVersion)})
		fail(fmt.Sprintf("upgrade NetBox to %s or later.", netbox.MinVersion))
	} else {
		out = append(out, checkResult{Target: "NetBox", Check: "version", OK: true, Detail: st.Version.String()})
	}
	if _, err := nb.List(ctx, "ipam/prefixes", url.Values{"limit": {"1"}, "brief": {"1"}}); err != nil {
		out = append(out, checkResult{Target: "NetBox", Check: "token can read IPAM", Detail: classify(err).Msg})
		fail(firstNonEmpty(classify(err).Fix, "the token cannot read IPAM."))
	} else {
		out = append(out, checkResult{Target: "NetBox", Check: "token can read IPAM", OK: true})
	}
	return out
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// errNoCA is returned when a CA file holds no certificates.
var errNoCA = errors.New("no certificates found")

func httpClient(caFile string) (*http.Client, error) {
	if caFile == "" {
		return nil, nil
	}
	pool, err := loadCAs(caFile)
	if err != nil {
		return nil, usageErrorf("reading --netbox-ca-file: %v", err)
	}
	return newHTTPClient(pool), nil
}
