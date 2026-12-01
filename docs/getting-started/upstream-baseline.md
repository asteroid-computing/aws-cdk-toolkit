# Upstream baseline

The Go port is translated from one fixed commit of the TypeScript library, not from whatever `main` happens to be.
Every behaviour question is settled by reading the code at this commit.

|                       |                                                                                                                                                   |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Repository            | [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli)                                                                                             |
| Commit                | [`c3b0413b0202cc73f8e8c5f8dd065230858cafac`](https://github.com/aws/aws-cdk-cli/tree/c3b0413b0202cc73f8e8c5f8dd065230858cafac)                    |
| Package               | [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/c3b0413b0202cc73f8e8c5f8dd065230858cafac/packages/%40aws-cdk/toolkit-lib) 1.46.2 |
| Cloud assembly schema | v55                                                                                                                                               |
| Resource spec         | `@aws-cdk/aws-service-spec` 0.1.232                                                                                                               |
| Bootstrap template    | v34                                                                                                                                               |
| IO message codes      | 119                                                                                                                                               |
| Owner                 | AJ Beck                                                                                                                                           |

The commit is the one the `@aws-cdk/toolkit-lib@v1.46.2` and `aws-cdk@v2.1149.0` release tags both name, so the package source is exactly the 1.46.2 release.
The baseline moved here from toolkit-lib 1.46.1 (`fcf5e34`) on 2026-12-01, and to 1.46.1 from 1.42.0 (`00fb6f6`) on 2026-11-17; each move's pull request records what was carried over and what wasn't.

The same commit is pinned in code as `upstream.Commit` in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go).
A change to one must change the other.

## Reading the source at the baseline

```bash
git clone https://github.com/aws/aws-cdk-cli.git
```

```bash
git -C aws-cdk-cli checkout c3b0413b0202cc73f8e8c5f8dd065230858cafac
```

## Fixtures

`internal/fixtures/testdata` holds the test fixtures of toolkit-lib, cloud-assembly-api and cloud-assembly-schema at the baseline.
[Its README](../../internal/fixtures/README.md) says what is included and what is left out.
Refresh it with:

```bash
./walle upstream fixtures
```

## Message codes

`iohost/codes_gen.go` (the message codes) and `internal/iohelper/spans_gen.go` (the span definitions) are generated from toolkit-lib's message registry at the baseline.
A copy of the registry, `cmd/walle/internal/codes/messages.ts`, is kept in the repository so that `./walle check` can verify the generated files without a network.
Refresh both with:

```bash
./walle upstream codes
```

## Cloud assembly schema

`cloudassembly/testdata/schema` holds a copy of the cloud assembly JSON Schemas and `version.json` from `cloud-assembly-schema` at the baseline.
Package `cloudassembly`'s tests check its manifest types against them, and its `SchemaVersion` against `version.json`.
Refresh them with:

```bash
./walle upstream schema
```

## Resource spec

`internal/spec/resources.tsv` holds the CloudFormation resource facts the template diff reads, extracted from the `@aws-cdk/aws-service-spec` version that the baseline's `yarn.lock` resolves, the copy the pinned CLI bundles.
The database is megabytes, so it isn't kept here: `./walle check` checks only that the table's header names the baseline, and the Resource spec workflow regenerates it over the network on pull requests that touch the table, its generator or the pin.
Refresh it with:

```bash
./walle upstream spec
```

## Bootstrap template

`internal/bootstrap/bootstrap-template.yaml` is the CDK CLI's bootstrap template, `packages/aws-cdk/lib/api/bootstrap/bootstrap-template.yaml`, at the baseline, embedded in the library as the template `Toolkit.Bootstrap` deploys.
A test in `internal/bootstrap` pins its bootstrap version and variant, so a baseline move that changes them is noticed.
Refresh it with:

```bash
./walle upstream bootstrap
```

## Moving the baseline

Moving the baseline is a deliberate change, made in one pull request:

1. Update `Commit` and `ToolkitLibVersion` in `cmd/walle/internal/upstream/upstream.go`, the table above, and the commit in `NOTICE`, copying it to the module roots, as `./walle check` requires ([ADR 0002](adr-0002-licence-and-upstream-attribution.md)).
2. Run `./walle upstream fixtures`, `./walle upstream codes`, `./walle upstream schema`, `./walle upstream spec` and `./walle upstream bootstrap`, and review the fixture, message-code, schema, resource-spec and bootstrap template diffs.
   If the bootstrap template's version changed, update the version the test in `internal/bootstrap` expects.
   If the schema changed, update `cloudassembly`'s types and `SchemaVersion` until its tests pass, and regenerate our own fixtures with `./walle fixtures synth` against an `aws-cdk-go` release that writes the new version.
3. Run `./walle upstream differential`, and review `./walle compare differential`'s report, since a new upstream release changes the reference and the port together (L.4-D8).
4. Review the upstream changes between the old and new commits in areas already ported, and record what was carried over or deliberately not.

## Upstream releases

`./walle upstream report` reports each toolkit-lib release since the baseline, one issue per release labelled `upstream-release`, which step 4 above starts from.
[Development](development.md#upstream-releases) describes it.
It never moves the baseline.
