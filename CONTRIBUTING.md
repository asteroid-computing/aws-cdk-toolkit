# Contributing

Thank you for helping with the port.
This page covers how to propose a change; [AGENTS.md](AGENTS.md) holds the repository's standing rules, for people and coding agents alike, and [development](docs/getting-started/development.md) the toolchain.

## Before you start

- **Open an issue first** for anything beyond a small fix, so that the approach can be agreed before you write it.
- **The port follows one upstream commit.**
  When asking how something should behave, read `@aws-cdk/toolkit-lib` at the commit [upstream baseline](docs/getting-started/upstream-baseline.md) records, not upstream's `main`.
  A change that departs from upstream's behaviour is a decision: say so in the issue, with the options and your reasoning, and it is recorded in the package documentation or an ADR once accepted.
- **Report security problems privately,** as [SECURITY.md](SECURITY.md) describes, not in an issue.
- **Everyone taking part follows the [code of conduct](CODE_OF_CONDUCT.md).**

## Making a change

1. Install the toolchain with `mise install`, or install Go 1.27 yourself; see [development](docs/getting-started/development.md).
2. Make the change, with tests.
   Never edit generated files by hand; AGENTS.md lists them and the `./walle` command that writes each.
3. Run the gate CI runs, and make it pass:

   ```bash
   ./walle check
   ```

4. Open a pull request against `main`.

## Style

- Go follows the [Google Go style guide](https://google.github.io/styleguide/go/); where the TypeScript shape and Go idiom disagree, Go idiom wins.
- Every Go file starts with the licence header, and a file that ports upstream code adds the derivation line; `./walle headers` writes it, and [ADR 0002](docs/getting-started/adr-0002-licence-and-upstream-attribution.md) explains it.
- In comments and Markdown, write one sentence per line, and never wrap a line to fit a column width.

## Commits and pull requests

Pull request titles follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/), scoped by the area they change: `toolkit`, `cdkerr`, `cloudassembly`, `iohost`, `cfndiff`, `fixtures`, `walle`, `docs` or `ci`.
For example: `feat(cloudassembly): load nested assemblies`.
Pull requests are squash-merged, so the title becomes the commit on `main`, and release-please builds the changelog and the next version from it, as [releasing](docs/getting-started/releasing.md) explains.

## Licence

The repository is licensed under the [Apache License 2.0](LICENSE).
Unless you say otherwise, a contribution you submit is under the same licence, as section 5 of the licence provides.
