# Contributing

- Open an issue before a large change.
- Follow [AGENTS.md](AGENTS.md).
- Changes to what `sync` or `--prune` touch need a test.
- Add user-visible changes under `[Unreleased]` in [CHANGELOG.md](CHANGELOG.md).

```sh
go test ./...
go vet ./...
gofmt -l .                                            # prints nothing
go test ./internal/cli ./internal/inventory -update   # rewrite golden files
```

Run any command offline with `--source-fixtures testdata/project`.
`go run ./hack/fakenetbox` serves the in-memory NetBox from the tests and
prints its URL; use it with `--netbox-insecure-http`.

Contributions are under the [Apache License 2.0](LICENSE).
