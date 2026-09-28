# Development

## Toolchain

The repository needs Go 1.27 and nothing else.
[mise](https://mise.jdx.dev) provisions it from `mise.toml`:

```bash
mise install
```

Go 1.27 turns on `encoding/json/v2` by default, and the library depends on it, so no `GOEXPERIMENT` setting is needed.
If an older `go` comes first on your `PATH`, it downloads a 1.27 toolchain to satisfy the `go` directive, unless `GOTOOLCHAIN=local` is set, in which case it refuses to build.

## walle

`./walle` runs every developer task.
It wraps a small Go program in `cmd/walle`, so it needs only the Go toolchain, and it acts on the whole repository from any directory.
List the commands with:

```bash
./walle --help
```

Before committing, run the gate that CI also runs:

```bash
./walle check
```

It fails at the first problem it finds, in this order: gofmt drift, generated code that is out of date, then for each module `go vet`, `go vet` with `GOOS=windows` (CI runs on Linux, so this is what type-checks the Windows-only files), [staticcheck](https://staticcheck.dev/docs/), `go test -race` and `go mod tidy -diff`.

## Modules

The repository holds two Go modules:

- `github.com/asteroid-computing/aws-cdk-toolkit` at the root is the library.
  Its `go.mod` should list only what the library itself needs, because every consumer inherits it.
- `github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle` is the task runner.
  It is a separate module so that its dependencies, such as kong and staticcheck, never reach the library's consumers.
  Developer tools are pinned there with `tool` directives.
  Add one with `go -C cmd/walle get -tool <package>@<version>`.

## Fixtures

Tests read the upstream toolkit-lib fixtures through `internal/fixtures`.
See [upstream baseline](upstream-baseline.md) for where they come from and how to refresh them.
