# AGENTS.md

Guidance for coding agents, and for people, working in this repository.

## What this is

A native Go port of [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/main/packages/%40aws-cdk/toolkit-lib), the TypeScript library behind the AWS CDK CLI. The decision and its reasoning are in [ADR 0001](docs/getting-started/adr-0001-port-toolkit-lib-to-go.md). The port is translated from one pinned upstream commit, recorded in [upstream baseline](docs/getting-started/upstream-baseline.md). When asking how something should behave, read the upstream source at that commit, not upstream `main`.

## Layout

- `cmd/walle/`: the developer task runner, its own Go module. `internal/upstream` holds the upstream pin.
- `internal/fixtures/`: the upstream fixture corpus, embedded, with helpers for tests. Generated; never edit `testdata` by hand.
- `docs/getting-started/`: ADRs (`adr-NNNN-slug.md`) and developer documentation. All documentation goes here for now.
- `.github/workflows/`: CI, which runs `./walle check`.

The library's package layout is set out in ADR 0001. Packages are created when their first code lands, not ahead of it.

## Standing rules

- **Use walle, not raw go commands, for repository-wide tasks.** `./walle check` is the gate CI runs; it must pass before a commit. `./walle --help` lists the rest. See [development](docs/getting-started/development.md).
- **Go 1.27, no GOEXPERIMENT.** `encoding/json/v2` is on by default in 1.27, and the library uses it.
- **Keep the library's `go.mod` lean.** Every consumer inherits it. Developer tools and their dependencies belong in `cmd/walle/go.mod`, as `tool` directives.
- **Read the package documentation before changing a package.** Package docs record the design decisions and the upstream behaviour they mirror or deliberately diverge from.
- **Follow the [Google Go style guide](https://google.github.io/styleguide/go/)** (guide, decisions, best practices). Where the TypeScript shape and Go idiom disagree, Go idiom wins; ADR 0001 lists the standing translations.
- **Comments: one sentence per line.** Do not reflow comments to a column width. A diff then shows the sentence that changed, not the paragraph.
- **Surface decisions, don't make them silently.** When a change needs a choice the code, docs or upstream don't settle, raise it with the options, your reasoning and a recommendation, and record accepted decisions as ADRs.

## Commits and pull requests

Commits follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/), scoped by the area they change: `toolkit`, `cloudassembly`, `iohost`, `cfndiff`, `fixtures`, `walle`, `docs`, `ci`. For example: `feat(cloudassembly): load nested assemblies`.

Work is tracked in the [aws-cdk-toolkit project](https://github.com/orgs/asteroid-computing/projects/2). Each epic is an issue, and its items are sub-issues.
