# AGENTS.md

Guidance for people and agents changing this repository.

## What this is

A third-party `datumctl` plugin. It must look and behave like the official
plugins (`alb`, `network`, `compute`, `ipam`), so compare with their source
before inventing a convention:

- `github.com/datum-cloud/network-services-operator`: `cmd/datumctl-alb`,
  `internal/cmd/alb/{plugincli,util}`
- `github.com/datum-cloud/compute`: `cmd/datumctl-compute`, `internal/cmd/compute`
- `github.com/milo-os/ipam`: `cmd/milo-ipam`
- The plugin SDK: `go.datum.net/datumctl/plugin` and `docs/developer/plugins.md`
  in `github.com/datum-cloud/datumctl`

## Rules

- **Licensing:** Apache-2.0. Every Go file starts with
  `// Copyright 2026 dlotterman` and `// SPDX-License-Identifier: Apache-2.0`.
  Do not import the Datum service API packages (`go.datum.net/compute/api/...`,
  `go.datum.net/network-services-operator/api/...`). They are AGPL-3.0-only.
  Decode the fields you need into the small types in `internal/datum/types.go`.
- **Package boundaries:** `internal/cli` is the only package that imports Cobra
  or the plugin SDK. `internal/inventory` is pure data with no I/O.
- **User-facing behavior:**
  - Data goes to stdout; skipped sources, notes and hints go to stderr.
  - Errors render as `Error:` / `Fix:` / `exit status N   # NETBOX_<NAME>`.
  - The exit codes in `internal/cli/errors.go` are a contract. Don't renumber them.
- **NetBox safety:**
  - Change only objects the plugin owns. With `--prune`, recover missing `datum_id` values only from unambiguous project, kind, name and source matches.
  - Delete only with `--prune`; preserve objects from requested sources that could not be read. Explicitly excluded sources are pruned.
  - NetBox ignores unknown filters, so check every object client-side before acting on a list.
- **Never** take a NetBox token as a flag value.
- **Style:** the [Google Go Style Guide](https://google.github.io/styleguide/go/guide.html).
  - Name packages by what they provide (no `util`).
  - Get the context from `cmd.Context()`; don't use package-level state for test injection.
  - Wrap errors with `%w` at the end.
  - Tests use `testing` and `go-cmp` (no assertion libraries), with `httptest` servers over the real HTTP transport.
- Run `gofmt -l .`, `go vet ./...` and `go test ./...` before pushing.

## Design notes

- Datum host addresses depend on the source:
  - a compute instance uses its `/96` block's first address
  - a Connect binding uses block+1
  - NetBox refuses a block's network ID as an interface address, so a block becomes a Prefix and the host a `/128`
- NLB addresses are VIPs. ALBs have no IPs of their own; their hostnames go on the Service.
- Metal and Connect data are fixture-backed until their APIs are readable.
  Keep fixtures in the live schema shape and mark synthetic ones with `_note`.
