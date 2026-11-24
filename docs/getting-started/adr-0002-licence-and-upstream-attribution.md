# ADR 0002: Licence and upstream attribution

- **Status:** Accepted
- **Date:** 2026-10-20
- **Decided:** 2026-10-06, by the owner, on [L.6](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/104): L.6-D1 and L.6-D2 as stated, L.6-D3 to L.6-D7 as recommended
- **Decided:** 2026-10-22, by the owner, on [#200](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/200): the port of node-semver carries its own derivation line and the SPDX expression `Apache-2.0 AND ISC`, with node-semver's ISC licence kept beside the code, and no `THIRD_PARTY_LICENSES` file yet; the fixed 2026 year, and the derivation line's scope, as built
- **Decided:** 2026-11-18, by the owner, on [#216](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/216): the port of yaml 2.9.1's writer, `internal/cfntemplate/yamlemit.go`, carries yaml's derivation line after the AWS CDK's and the SPDX expression `Apache-2.0 AND ISC`, with yaml's ISC licence kept beside it and a credit in `NOTICE`; `internal/cfntemplate/yaml.go`'s core-schema patterns, which restate the YAML 1.2 core schema, carry no yaml attribution.
  This is the last amendment: later decisions are recorded in their issues and in `.claude/rules`, as AGENTS.md says.
- **Upstream baseline:** `@aws-cdk/toolkit-lib` 1.46.1, [aws/aws-cdk-cli@fcf5e34](https://github.com/aws/aws-cdk-cli/tree/fcf5e3404c03ffed5c708ee0506a6f9a357de6bf)
- **Tracking:** [Epic L: Quality and release](https://github.com/orgs/asteroid-computing/projects/2), [L.6](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/104)

## Decision

The repository is licensed under the Apache License, Version 2.0, and Asteroid Computing holds the copyright in our own work.
`LICENSE` holds the licence's text, and `NOTICE` the attribution of what the port draws on.
Every Go file starts with a copyright and SPDX header, and a file that ports upstream code says so in a third line.
The ports of node-semver and of yaml's writer are the two exceptions: their files say `Apache-2.0 AND ISC`, node-semver's third line names node-semver, and the yaml writer's header names yaml in a line after the AWS CDK's.
Material copied verbatim from elsewhere carries no header; a Licence section in a README beside it names its source and licence.

This is not legal advice; if the repository is published, a lawyer's read of the licence, the holder and the headers is cheap insurance.

## Context

The port is a translation of Apache-2.0 code, as [ADR 0001](adr-0001-port-toolkit-lib-to-go.md) says, so Apache-2.0's section 4 applies to it whatever licence we choose: to anyone redistributing the work or a derivative, it says (a) give recipients a copy of the licence, (b) make modified files carry prominent notices that they were changed, (c) keep the source's copyright, patent, trademark and attribution notices, and (d) include a readable copy of the attribution notices in the work's `NOTICE`, leaving out those that pertain to no part of the derivative.

Upstream, at the pinned commit:

- Every package the port draws on is `Apache-2.0`, with the same licence text as the repository's `LICENSE`.
- toolkit-lib's and the CLI's `NOTICE` read "AWS Cloud Development Kit (AWS CDK)", "Copyright 2018-2025 Amazon.com, Inc. or its affiliates. All Rights Reserved.", the licence's short notice, and a pointer to the `THIRD_PARTY_LICENSES` of the npm packages each bundles.
  cloudformation-diff's and cdk-assets' are the first two lines alone (cdk-assets says 2018-2024); cloud-assembly-schema's adds the notices of jsonschema and semver, which it bundles; cdk-assets-lib and cloud-assembly-api have none.
- No source file carries a header; attribution lives in each package's `LICENSE` and `NOTICE`.

The repository holds three Go modules, the library at the root, `cmd/walle` and `internal/fixtures/apps`, and a module's zip holds only its own directory, leaving out any directory with its own `go.mod`.

## Licence (L.6-D1)

Apache-2.0, upstream's licence: one licence for the whole repository, the derived and the original code under the same terms, and the same patent grant upstream gives.
A different permissive licence for our own code would be nominal, since almost every library file is derived, and each file's terms would need stating; a proprietary licence would close off publishing the port.

## Copyright holder and NOTICE (L.6-D2, L.6-D5)

Our own work is "Copyright 2026 Asteroid Computing".
`NOTICE` carries, in order:

- our line;
- the port's origin: a Go port of the AWS CDK Toolkit Library and parts of the AWS CDK CLI, from aws/aws-cdk-cli at the pinned commit;
- toolkit-lib's attribution lines, "AWS Cloud Development Kit (AWS CDK)" and "Copyright 2018-2025 Amazon.com, Inc. or its affiliates. All Rights Reserved.", which also cover the CLI, cloudformation-diff, cloud-assembly-schema and cdk-assets, whose `NOTICE` files say the same with 2024 or 2025, and the licence;
- a credit for `@aws-cdk/aws-service-spec`, which `internal/spec/resources.tsv` is extracted from, though it has no `NOTICE`;
- a credit for yaml 2.9.1, which `internal/cfntemplate/yamlemit.go` ports, pointing to its licence beside the port;
- mime's MIT licence in full, because `internal/assets/mime_gen.go` is generated from mime's type lists and is in the library's module, while the copy of mime's `LICENSE` beside the lists is in `cmd/walle`'s, which the library's module zip leaves out (L.6-D5).

It leaves out, as section 4(d) allows for notices that pertain to no part of the work, upstream's pointer to `THIRD_PARTY_LICENSES` and cloud-assembly-schema's notices for jsonschema and semver, which the port neither copies nor bundles.
mime's licence is in `NOTICE` because its own copy doesn't reach the library's module; a `THIRD_PARTY_LICENSES` file would take over if a second licence needed carrying that way.

`NOTICE` doesn't mention node-semver.
`internal/notices/semver`, which ports node-semver's satisfies and coerce (M.7, after L.6 was approved), keeps node-semver's ISC licence in the `LICENSE` beside the port, inside the library's module, so the licence ships with the code it covers, as ISC asks, and each of its files names node-semver in its header (see Headers).
The owner chose that on 2026-10-22 over moving the licence into `NOTICE` or a `THIRD_PARTY_LICENSES` file, which can wait until a licence doesn't reach the module by itself.

`internal/cfntemplate/yamlemit.go`, which ports yaml 2.9.1's stringifier function by function, the writer upstream's templates are written with, is treated the same way: yaml's ISC licence is in `internal/cfntemplate/LICENSE-yaml`, named so because the rest of the package is Apache-2.0 alone, and the file's header names yaml (see Headers).
`NOTICE` also carries a one-line credit for it, pointing to that file (approved 2026-11-18).

`NOTICE` names the pinned commit, so moving the pin changes it, as [upstream baseline](upstream-baseline.md#moving-the-baseline) lists.

## Headers (L.6-D3)

Every Go file starts with this header, before the package clause and any `//go:build` line or "Code generated" comment, and separated from what follows by a blank line, so godoc never takes it for the package comment:

```go
// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.
```

The third paragraph, the derivation line, goes only on files that port upstream code, and says they are modified, as section 4(b) asks; the port's files are translations, new files derived from upstream's rather than edited copies, and the line settles the question either way.
Upstream's sources have no headers, so section 4(c) has nothing per file to keep.

- `./walle headers` adds the header to every Go file that lacks it, and `./walle headers --derived <file>...` adds the derivation line to the files named.
- `./walle check` fails unless every Go file in every module starts with the first two lines followed, after any further comment lines, by a blank line.
  The lines must be exactly these, except in `internal/notices/semver` and `internal/cfntemplate/yamlemit.go`, where the SPDX line must be the `Apache-2.0 AND ISC` variant below, which no other file may use, and the header must have the node-semver or yaml derivation line.
  Only a reader knows whether a file ports upstream, so the derivation line is checked in review.
- The generators write the header: `./walle upstream codes` with the derivation line, since the codes and spans come from upstream's message registry, and `./walle upstream mime` with a line pointing to mime's licence in `NOTICE` instead.
  The resource table, `internal/spec/resources.tsv`, isn't Go, and already names its licence in its header.

When the headers were added, the derivation line went on:

- every Go file in the library's module, tests included, since the packages translate upstream's code and their tests port upstream's cases or pin its behaviour, except the packages below;
- `internal/fixtures/apps/upstream.go`, which translates six of toolkit-lib's TypeScript fixture builders.

It didn't go on code of our own, which ports nothing: `cmd/walle`, the rest of `internal/fixtures/apps`, `internal/fixtures`' helpers, `internal/awsfake`, `internal/tools`, and `toolkittest`.
Nor on `internal/notices/semver`, which ports node-semver, not the AWS CDK.
Its files carry node-semver's variant of the header instead, which `./walle headers` writes for any file in that directory, the derivation line always included:

```go
// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from node-semver (github.com/npm/node-semver), Copyright (c) Isaac Z. Schlueter and Contributors, licensed under the ISC License, and modified; see the LICENSE file beside this one.
```

The SPDX expression says both licences apply to the file: our changes under Apache-2.0, and node-semver's code under ISC, whose notice is in the `LICENSE` beside it, with the copyright holder as that file gives it (approved 2026-10-22).

`internal/cfntemplate/yamlemit.go` ports both the AWS CDK, whose output it must match, and yaml's code, so its header keeps the AWS CDK's derivation line and adds yaml's after it, which `./walle headers` writes for that file (approved 2026-11-18):

```go
// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.
// Portions derived from yaml (github.com/eemeli/yaml), Copyright Eemeli Aro <eemeli@gmail.com>, licensed under the ISC License, and modified; see the LICENSE-yaml file beside this one.
```

## Copied material (L.6-D4)

Verbatim copies carry no header: `cmd/walle/internal/codes/messages.ts` and `internal/bootstrap/bootstrap-template.yaml` are byte for byte upstream's, refreshed by `./walle upstream`, and the bootstrap template's bytes are what CloudFormation receives, so a comment in it would change the template the toolkit deploys from the CLI's.
A Licence section in a README beside each copy names the upstream file, the commit, the copyright holder and the licence, as `internal/fixtures/README.md` and `internal/spec/README.md` already did:

- `cloudassembly/testdata/schema/README.md`, for cloud-assembly-schema's JSON Schemas;
- `internal/bootstrap/README.md`, for the CLI's bootstrap template;
- `cmd/walle/internal/codes/README.md`, for toolkit-lib's message registry;
- `internal/fixtures/README.md`, for upstream's fixture corpus, extended to `apps/upstream.go`'s translations;
- `internal/spec/README.md`, for the resource table;
- `cmd/walle/internal/mimetypes/LICENSE`, mime's own licence beside its type lists.

The refresh commands write only the copies, and leave the READMEs alone.

## Module roots (L.6-D6)

Every module root holds a `LICENSE` and `NOTICE` byte-identical to the repository root's, and `./walle check` verifies it, since a module's zip holds only its own directory.
With the docker credential helper out of the port ([H.4](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/65)), the rule covers `cmd/walle` and `internal/fixtures/apps`, which nobody installs; the copies keep the check's rule simple, and a module added later gets them by the same check.

## Files attributed inline (L.6-D7)

Four Node oracles in the library's testdata hold upstream code, and each names its source, the commit, the changes made, the copyright and the licence inline: `cfndiff/testdata/equal/equal.mjs` (cloudformation-diff's `deepEqual`, `dependsOnEqual` and `safeParseFloat`), `cfndiff/testdata/security/extract.mjs` and `render.mjs` (its IAM, security-group and `renderIntrinsics` code), and `cloudassembly/testdata/asset-entries/expand.mjs` (cdk-assets-lib's asset-manifest expansion).
`internal/cfntemplate/testdata/js/oracle.mjs` and `tostring.mjs`, listed on L.6, hold no upstream code: they run JavaScript's built-ins over our own tables, and need no attribution.

## Consequences

- The licence obligations bite at the first release, or the first time the repository is shared outside its owners; until then nothing is distributed.
- A new Go file needs the header, or `./walle check` fails, and a reviewer checks that a file porting upstream code has the derivation line.
- A new module needs copies of `LICENSE` and `NOTICE`, or `./walle check` fails.
- New copied material needs a Licence section beside it.
  A new third-party source in the library's module needs its notice to reach the module: beside the code, as node-semver's and yaml's do, or in `NOTICE`, as mime's does, or in a `THIRD_PARTY_LICENSES` file once a second licence has to be carried that way.
  A port of another third party's code needs its own header variant, and the check taught to accept it in that directory only.
- Moving the pin changes the commit `NOTICE` names, in every copy.
- The release process (L.5, [#91](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/91)) and the weekly upstream report (L.7, [#105](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/105)) watch the attribution: the first that `NOTICE`'s commit is the pin, the second for a new `NOTICE` or `THIRD_PARTY_LICENSES` entry upstream.

## Alternatives considered

- **Another licence:** MIT or BSD-3-Clause for our own code, with the derived files under Apache-2.0, or proprietary and private (L.6-D1); see Licence above.
- **The holder:** the individual authors as git records them, or "The aws-cdk-toolkit Authors" with an `AUTHORS` file, as the Go project does (L.6-D2).
- **One statement per package,** in each package's documentation, and no header per file: less noise, but a file read alone, or copied out, says nothing (L.6-D3).
- **`NOTICE` only,** with no headers: the least work, and the weakest reading of section 4(b) (L.6-D3).
- **Headers in the verbatim copies,** prepended by the refresh commands: breaks the byte comparison with upstream, and changes the deployed bootstrap template (L.6-D4).
- **A `THIRD_PARTY_LICENSES` file** for mime's licence from the start, as upstream's CLI keeps one (L.6-D5).
- **Copies only in a module someone installs** (L.6-D6): fewer files, and a rule that has to be remembered when a module is added.
