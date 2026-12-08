# Changelog

Format: [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). Versions:
[SemVer](https://semver.org/); before 1.0.0, minor versions may break.

The release workflow publishes the section matching the tag.

## [Unreleased]

## [0.1.0] - 2026-12-08

### Added

- `export`: print the networks, subnets, compute instances, NLB addresses,
  ALB hostnames and Connect bindings a project uses, as a table or as a
  versioned JSON/YAML document (`netbox.datumctl.datum.net/v1alpha1`).
- `check`: NetBox reachability, version and token, and access to each Datum
  source.
- `init`: create the custom fields, tag and owner sync needs, and print the
  sync user's least-privilege permissions.
- `plan` and `sync`: idempotent reconcile into NetBox 4.5 or later, writing
  only objects the plugin owns.
- `--prune`: make NetBox match the run, keeping objects from sources that
  could not be read, other projects' objects and shared objects; recover
  objects whose `datum_id` was cleared.
- Unreadable sources change nothing: their objects and the fields other
  objects take from them are kept, and new addresses whose VRF is unknown are
  held (`hold` in `plan`).
- `--prune` refuses deletes that NetBox would cascade to objects people
  made, such as an address added to a Datum VM's interface.
- `--include`, `--skip-instances` and `--all-projects`.
- Release archives for Linux, macOS and Windows with `checksums.txt`, for
  `datumctl plugin install dlotterman/datumctl-netbox`.

### Known limitations

- Connect and Metal mappings are built against fixtures until their APIs are
  readable; a live run skips them with a reason.
