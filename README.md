# datumctl-netbox

[![test](https://github.com/dlotterman/datumctl-netbox/actions/workflows/test.yml/badge.svg)](https://github.com/dlotterman/datumctl-netbox/actions/workflows/test.yml)

A `datumctl` plugin that records the IP addresses and networks your Datum Cloud
project uses in your NetBox, next to the rest of your infrastructure.

> [!WARNING]
> Alpha. The Datum APIs it reads are `v1alpha`, and the commands and output
> may change.

## What it reads

| Source | Datum objects | Default |
|---|---|---|
| `networks` | Networks (Galactic VPC) and their per-location subnets | yes |
| `compute` | Compute instances (MicroVM and general-purpose) and NetworkServices | yes |
| `nlb` | Network Load Balancers and their public addresses | yes |
| `alb` | Application Load Balancer hostnames, attached to the services they route to | yes |
| `connect` | Devices joined to a network through Datum Connect | yes |
| `metal` | Bare-metal machines | no: `--include …,metal` |

The default is everything that uses a Datum-assigned IP address. A source you
can't read, or that isn't enabled in the project, is skipped with a reason. If
you named it in `--include`, the command exits `7` (`NETBOX_PARTIAL`).

## Install

```sh
datumctl plugin install dlotterman/datumctl-netbox          # latest release
datumctl plugin install dlotterman/datumctl-netbox@v0.1.0   # a specific one
datumctl netbox version
```

`datumctl` downloads the archive for your platform from the GitHub release and
checks it against the release's `checksums.txt`. `datumctl plugin upgrade
netbox` moves to the newest release.

To build from source instead:

```sh
go build -o datumctl-netbox ./cmd/datumctl-netbox
# Put datumctl-netbox on your PATH, then allow datumctl to run it:
datumctl plugin trust netbox
```

`datumctl` refuses to run a plugin from your PATH until you trust it, and again
after the binary changes, so re-run `datumctl plugin trust netbox` after every
rebuild.

## Use

```sh
# What your project uses, without touching NetBox
datumctl netbox export
datumctl netbox export -o json > inventory.json    # stable, versioned document

# Check NetBox access and which Datum sources you can read
export NETBOX_URL=https://netbox.example.com
export NETBOX_TOKEN=nbt_xxxxxxxx.yyyyyyyy          # or --netbox-token-file
datumctl netbox check

# Once per NetBox, with an administrator's token: custom fields, tag, owner
datumctl netbox init --apply

# Then, with the sync user's token
datumctl netbox plan                               # what would change
datumctl netbox sync                               # apply it
```

### Setting up NetBox

`datumctl netbox init` lists what it needs and prints the permissions for the
NetBox user that runs `sync`; `--apply` creates what is missing:

- custom fields `datum_id` (unique), `datum_ref`, `datum_project` and
  `datum_hostnames`, read-only in the UI;
- the tag `datum-managed`;
- the owner group `Datum Cloud` and the owner `datumctl-netbox`.

Give the sync user `view` on the plugin's object types and on the objects
NetBox deletes with a VM or device (virtual disks, device components), and
`add`, `change` and `delete` constrained to
`{"owner__name": "datumctl-netbox"}`. `init` prints the exact lists. NetBox then
refuses any write by that user to objects people made, whatever the plugin
does.

### What sync writes

| Datum | NetBox |
|---|---|
| Project | Tenant |
| Location | Site (group `Datum Cloud`) and Cluster (type `Datum Compute`) |
| Network | VRF `datum/<project>/<network>` and its `/48` as a container Prefix |
| Subnet | Prefix scoped to the location's site |
| Compute instance | VM (platform `Datum <runtime>`) with an interface, its `/96` block as a pool Prefix, and its address as a `/128` IP, set as primary |
| Network service | Service on each backing VM, with the NLB addresses that route to it and its ALB hostnames in `datum_hostnames` |
| NLB address | IP address with role VIP in the global table |
| Connect binding | `/96` block Prefix and `/128` IP in the network's VRF |
| Machine (`--include …,metal`) | Device with interface, MAC address and IP |

Every object carries the owner `datumctl-netbox`, the tag `datum-managed` and a
unique `datum_id`. `sync` changes only those objects and only the fields above;
comments, contacts, journal entries and your own custom fields are kept. Each
write carries the change-log message `datumctl-netbox sync <run>`.

A source that can't be read (forbidden, or not enabled in the project) changes
nothing, with or without `--prune`. Its objects are kept, and so are the
fields other objects take from it: a Service keeps its NLB addresses while
`nlb` is unreadable, and an instance address keeps its VRF while `networks` is.
A new address whose VRF is unknown is held, not written to the global table,
and created by the first run that can read `networks`. If a source is only
partly readable (instances, but not instance types), the whole source is
treated as unreadable.

An address that NetBox already holds in the global table, not owned by the
plugin, is reported as a conflict and skipped; the run continues and exits `7`.

### Deleting

Nothing is deleted unless you pass `--prune`. With `--prune`, a run makes
NetBox match exactly what it exports for the project: everything earlier syncs
of that project created that this run doesn't produce is deleted. That
includes objects whose Datum resources are gone, and objects a narrower run
leaves out on purpose: `--skip-instances` removes the instances synced before,
and `--include networks` removes everything but networks. A fresh pruning run
repairs whatever state earlier runs left, such as objects whose `datum_id` was
cleared. When kind, project, name/address and source uniquely identify a desired
object, its identity is restored in place, preserving its NetBox ID and dependents.
A Datum object recreated under the same name (an instance with a new UID)
takes over its old NetBox objects the same way, with or without `--prune`.

What `--prune` never deletes:

- objects of other projects (`datum_project`), or objects people made (no
  `datumctl-netbox` owner);
- objects from a source the run asked for but could not read (for example
  Connect without access): an unreadable source says nothing about what exists;
- shared objects (sites, clusters, platforms, roles, manufacturers, device
  types) that serve every project;
- objects that something people made depends on. NetBox deletes a VM's
  interfaces, disks and services with it, and an interface's addresses with
  the interface, whatever the sync user's permissions say. So before deleting
  a VM, device or interface, `sync` checks for such objects it doesn't own and
  refuses the delete (exit `7`) until they are moved or removed.

Each delete is re-checked against the object just before it is made. Deleting
asks for confirmation; in cron or CI pass `--yes`, otherwise the run stops
with exit `9`.

### Instances that come and go

Compute instances are exported by default. If your workloads autoscale and you
don't want instances in NetBox, add `--skip-instances`: networks, subnets and
load-balancer addresses are still exported. Combine it with `--prune` to remove
the instances earlier runs recorded. Without `--prune`, instances that went
away are reported as not exported and kept.

### All projects

`--all-projects` runs `export`, `plan` or `sync` for every project in the
organization (`--org`, or the current context). Each project gets its own
tenant and its own `datum_project`, so pruning one project never touches
another's objects; sites and clusters are shared. `sync` handles the projects
one after another. A project that can't be read is reported and the others
still run (exit `7`). With `-o json` the output is a list with one document per
project.

A project that has left the organization (deleted, or being deleted) is
listed as `<project> (no longer in Datum)` with its objects not exported;
`--prune` deletes them. This needs every project in the run to be read, and
only touches projects synced from the same organization.

### Running on a schedule

A scheduled run signs in to Datum as a
[service account](https://www.datum.net/docs/projects/service-accounts):

1. Create a service account in the project and download its credentials file.
2. Give it the **Viewer** role on the project. A role change can take a few
   minutes to apply.
3. On the host that runs the job:

```sh
datumctl login --credentials /etc/datumctl-netbox/datum-credentials.json
datumctl plugin install dlotterman/datumctl-netbox
datumctl netbox check --project my-project
```

```sh
*/10 * * * * flock -n /tmp/datumctl-netbox.lock datumctl netbox sync --project my-project --prune --yes -q
```

- A service account has no context, so pass `--project`. `--org` isn't
  needed.
- A service account sees only its own project, so `--all-projects` needs a
  person's sign-in. Sync each project with its own service account.
- With `-q`, a run that changes nothing prints nothing, so cron mails only
  changes and errors. Sources not enabled for the account (such as Connect)
  are skipped silently unless named in `--include`.
- `flock` keeps a slow run from overlapping the next one on the same host.
  If two runs do overlap (two hosts, or a manual run during the cron one),
  both can create the same object; the next run reports the newer copy as
  not exported, and `--prune` removes it.
- Keep both credentials files `0600` and out of the crontab: the NetBox token
  goes in a file passed with `--netbox-token-file`, or in `NETBOX_TOKEN` set by
  the job's environment.

A run that finds nothing to change writes nothing to NetBox. Exit codes tell a
monitor what happened: `0` clean, `7` finished with skipped sources or
conflicts, anything else failed (see [Exit codes](#exit-codes)).

The NetBox token is never taken as a flag value, so it stays out of shell
history. Use `--netbox-ca-file` for a NetBox behind an internal CA.

Requests NetBox couldn't serve (429, 502, 503, 504 or a dropped connection)
are retried with backoff, honoring `Retry-After`; a create is retried only on
429. Once a request has failed
every retry, the rest of the run fails fast rather than waiting on each
timeout, and the next run starts afresh. The plugin never follows a redirect,
so a token can't be carried to another host; point `--netbox-url` at the
final address.

### Commands

| Command | What it does |
|---|---|
| `version` | Plugin version, export schema, minimum NetBox. Works offline. |
| `export` | Reads Datum and prints the inventory. Changes nothing. |
| `check` | Checks NetBox reachability, version and token, and each Datum source. |
| `init` | Reports, and with `--apply` creates, the custom fields, tag and owner; prints the sync user's permissions. |
| `plan` | Shows what `sync` would change. |
| `sync` | Writes the inventory to NetBox. `--prune` deletes what the run doesn't export. |

`export`, `plan` and `sync` take `--include`, `--skip-instances` and `--all-projects`.

### Output

Data goes to stdout and everything else (skipped sources, notes, hints) to
stderr. `-o json` and `-o yaml` are a stable contract identified by
`schemaVersion` (`netbox.datumctl.datum.net/v1alpha1`).

### Exit codes

| Code | Name | Meaning |
|---|---|---|
| 0 | `NETBOX_OK` | Success |
| 1 | `NETBOX_ERROR` | Unexpected error |
| 2 | `NETBOX_USAGE` | Bad flags or arguments |
| 3 | `NETBOX_FORBIDDEN` | Datum or NetBox refused the credentials or the action |
| 4 | `NETBOX_NOT_FOUND` | Something named doesn't exist |
| 5 | `NETBOX_CONFLICT` | NetBox already holds an object the plugin doesn't own |
| 6 | `NETBOX_INVALID` | NetBox rejected a request |
| 7 | `NETBOX_PARTIAL` | Finished, but skipped requested sources or failed checks |
| 8 | `NETBOX_UNAVAILABLE` | Datum or NetBox could not be reached, or NetBox answered 429 or 5xx |
| 9 | `NETBOX_ABORTED` | Cancelled |

## Requirements

- `datumctl` v0.15.0 or later, signed in to the project, with read access to
  the services above (the Viewer role).
- NetBox **4.5 or later**. The plugin relies on object ownership and v2 API
  tokens, both new in 4.5.
  Tested with NetBox 4.5.10 and 4.7.6.

## Roadmap

- Live Connect and Metal data, which currently come from fixtures in
  `testdata/`. Their mappings are built and tested against those fixtures.
- Batched writes (NetBox 4.7 per-object bulk errors) for large projects.


## Contributing

Bug reports and pull requests are welcome; see [CONTRIBUTING.md](CONTRIBUTING.md).
Report security problems privately as described in [SECURITY.md](SECURITY.md).

## Development

```sh
go test ./...
go test ./internal/cli ./internal/inventory -update   # rewrite golden files
go vet ./...
```

`testdata/project/` holds list documents shaped like `datumctl get <kind> -o json`.
Most come from a real project (names and public addresses replaced); the Metal
and Connect files are synthetic and say so in their `_note`. Run any command
against them with the hidden `--source-fixtures DIR` flag.

## License

[Apache License 2.0](LICENSE).
