# AGENTS.md

Guidance for coding agents, and for people, working in this repository.

## What this is

A native Go port of [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/main/packages/%40aws-cdk/toolkit-lib), the TypeScript library behind the AWS CDK CLI.
The decision and its reasoning are in [ADR 0001](docs/getting-started/adr-0001-port-toolkit-lib-to-go.md).
The port is translated from one pinned upstream commit, recorded in [upstream baseline](docs/getting-started/upstream-baseline.md).
When asking how something should behave, read the upstream source at that commit, not upstream `main`.

## Layout

- `toolkit/`, `cdkerr/`, `cloudassembly/`, `iohost/`, `iohost/console/`, `cfndiff/`, `toolkittest/`: the public packages, laid out as ADR 0001 sets out.
  The engine goes under `internal/`.
- `internal/fixtures/`: the fixture corpus, embedded, with helpers for tests.
  `testdata` is copied from upstream by `./walle upstream fixtures`, and `synth` is synthesized from the Go CDK app in `internal/fixtures/apps` (its own Go module) by `./walle fixtures synth`.
  Both are generated; never edit them by hand.
- `iohost/codes_gen.go` and `internal/iohelper/spans_gen.go`: the message codes and span definitions, generated from upstream's registry by `./walle upstream codes`.
  Never edit them by hand.
- `internal/spec/resources.tsv`: the CloudFormation resource facts the diff reads, generated from `@aws-cdk/aws-service-spec` by `./walle upstream spec`.
  Never edit it by hand.
- `internal/assets/mime_gen.go`: the file extensions' content types, generated from the `mime` package's type lists by `./walle upstream mime`.
  Never edit it by hand.
- `internal/bootstrap/bootstrap-template.yaml`: the CDK CLI's bootstrap template, copied from upstream by `./walle upstream bootstrap`.
  Never edit it by hand.
- `cmd/walle/`: the developer task runner, its own Go module.
  `internal/upstream` holds the upstream pin.
- `docs/getting-started/`: ADRs (`adr-NNNN-slug.md`) and developer documentation.
  All documentation goes here for now.
- `.github/workflows/`: CI, which runs `./walle check`, and the release workflow.
- `release-please-config.json`, `.release-please-manifest.json` and `CHANGELOG.md`: release-please's configuration, and the files its release pull request writes.
  Never edit the manifest or the changelog by hand; see [releasing](docs/getting-started/releasing.md).

## Standing rules

- **Use walle, not raw go commands, for repository-wide tasks.**
  `./walle check` is the gate CI runs; it must pass before a commit.
  `./walle --help` lists the rest.
  See [development](docs/getting-started/development.md).
- **Go 1.27, no GOEXPERIMENT.**
  `encoding/json/v2` is on by default in 1.27, and the library uses it.
- **Keep the library's `go.mod` lean.**
  Every consumer inherits it.
  Developer tools and their dependencies belong in `cmd/walle/go.mod`, as `tool` directives.
- **Read the package documentation before changing a package.**
  Package docs record the design decisions and the upstream behaviour they mirror or deliberately diverge from.
- **Follow the [Google Go style guide](https://google.github.io/styleguide/go/)** (guide, decisions, best practices).
  Where the TypeScript shape and Go idiom disagree, Go idiom wins; ADR 0001 lists the standing translations.
- **Attribute what we didn't write.**
  Every Go file starts with the licence header, and a file that ports upstream code adds its derivation line; `./walle headers` adds it, and `./walle check` enforces the header.
  Material copied verbatim carries no header, and a Licence note in a README beside it instead.
  See [ADR 0002](docs/getting-started/adr-0002-licence-and-upstream-attribution.md).
- **Surface decisions, don't make them silently.**
  When a change needs a choice the code, docs or upstream don't settle, raise it with the options, your reasoning and a recommendation.
  Record accepted decisions as ADRs.

## Line length and formatting

- **scut owns the layout of Go and Markdown files.**
  It runs as a Claude Code hook after every edit, so write the content and let it settle the formatting; don't hand-format, and don't undo what it changes.
  To run it yourself, use `scut format go <file>...` or `scut format markdown <file>...`, and add `--check` to verify without writing.
  In CI, the gofmt step of `./walle check` is the backstop for Go.
- **Never soft wrap.**
  Don't break a line to fit a column width, in any file or message: code, comments, Markdown, YAML, shell, commit messages or pull request descriptions.
  A line is as long as its content needs, and breaks go only where the structure calls for them.
  The one hard limit is a commit subject line, at 72 characters.
- **One sentence per line, in comments and Markdown prose.**
  Start every sentence on a new line, and never split a sentence across lines.
  A diff then shows the sentence that changed rather than a whole reflowed paragraph, and a sentence moves as one line.
  The rendered output is unchanged, because Markdown and godoc join consecutive lines into one paragraph.
  The practice goes back to Brian Kernighan; see [Semantic Linefeeds](https://rhodesmill.org/brandon/2012/one-sentence-per-line/).
- **In a Markdown list item, each further sentence goes on its own line, indented to the item's text,** so it stays part of the item.

## Commits and pull requests

Commits follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/), scoped by the area they change: `toolkit`, `cdkerr`, `cloudassembly`, `iohost`, `cfndiff`, `fixtures`, `walle`, `docs`, `ci`.
For example: `feat(cloudassembly): load nested assemblies`.

Work is tracked in the [aws-cdk-toolkit project](https://github.com/orgs/asteroid-computing/projects/2).
Each epic is an issue, and its items are sub-issues.

Pull request titles should follow the same [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/) format as commits.
For example: `feat(cloudassembly): load nested assemblies`.
A squash merge makes the title the commit on `main`, and release-please builds the changelog and the next version from those commits, as [releasing](docs/getting-started/releasing.md) explains.
