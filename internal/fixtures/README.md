# Fixture corpus

The corpus has two parts: `testdata/`, copied from upstream, and `synth/`, synthesized by our own Go CDK app in `apps/`.
Tests reach both through the package's helpers, by fixture name.

## Upstream fixtures: `testdata/`

`testdata/` is copied verbatim from three test fixture directories in [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli), at the commit pinned in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go) and recorded in [the upstream baseline](../../docs/getting-started/upstream-baseline.md).

Do not edit it by hand.
To refresh it after moving the pin, run the command below and review the diff:

```bash
./walle upstream fixtures
```

### What is included

- From `packages/@aws-cdk/toolkit-lib/test/_fixtures`:
  - every synthesized cloud assembly, `<name>/cdk.out/`, as `testdata/<name>/cdk.out/`;
  - the two directories of bare JSON documents, `cloud-assembly-trees/` and `nested-stack-templates/`.
- All of `packages/@aws-cdk/cloud-assembly-api/test/fixtures`, as `testdata/cloud-assembly-api/`.
  Each directory is a small hand-written cloud assembly, some of them invalid on purpose, such as `invalid-depends`.
- All of `packages/@aws-cdk/cloud-assembly-schema/test/fixtures`, as `testdata/cloud-assembly-schema/`.
  Each directory holds one manifest for testing version checks and decoding; some are malformed on purpose, such as `high-version-with-cli`, which has a trailing comma.

### What is left out

- The TypeScript and JavaScript CDK apps beside the assemblies, such as `index.ts` and `app.js`.
- The six fixtures that are only a TypeScript builder, such as `stage-only`.
  They are translated into the fixture app instead, under the same names, and appear in `synth/`.
- The fixtures that are `app.js` programs run as a subprocess, such as `environment-variable` and `validation-error`.
  They test synthesis itself, so they arrive with that work (Epic C).
- Templates written inline in upstream's test code.
  Each is extracted when the test that uses it is ported.

## Our own fixtures: `synth/`

`apps/` is a small Go CDK app, in its own Go module so that `aws-cdk-go` never reaches the library's `go.mod`.
It pins the `aws-cdk-go` version in its `go.mod`, and synthesizes one cloud assembly per fixture into `synth/<name>/cdk.out/`.
Its `go.mod` also requires the library, replaced by the checkout, for its opt-in test of in-process synthesis; see [development](../../docs/getting-started/development.md#fixtures).
The output is stable: running it again with the same pins changes nothing.
That holds only while no fixture raises an aws-cdk-lib warning, whose recorded stack trace holds the jsii runtime's temporary directories; `cross-stack-references` sets its reference strength for that reason.

Do not edit `synth/` by hand.
To regenerate it after changing the app or its pins, run the command below and review the diff:

```bash
./walle fixtures synth
```

It needs Node, because `aws-cdk-go` runs `aws-cdk-lib` through jsii; `mise install` provides it.
Nothing else in the repository needs Node, other than two opt-in tests, and `./walle check` doesn't build the app.

The one CI job that builds it is the Fixtures workflow (B.6): Dependabot opens a pull request for each new `aws-cdk-go` release, and the workflow regenerates `synth/` with it, runs `./walle check`, and commits the fixtures to the pull request when the check passes; a red pull request means the loader can't read that release's assemblies.

The fixtures:

- Translations of upstream's TypeScript-only builders: `exclude-refactor`, `multiple-environments`, `stack-with-nested-validation-report`, `stack-with-stage`, `stack-with-two-buckets` and `stage-only`.
- Scenarios of our own:
  - `cross-stack-references`: a stack that reads another's output, and a stack name that differs from its construct ID;
  - `feature-flags`: an app that configures two feature flags, one to its recommended value and one against it, so its feature flag report has user values;
  - `nested-stack`: a stack holding a nested stack;
  - `refactored-before` and `refactored-after`: an app of two stacks before and after a refactor that renames a bucket and moves a queue to the other stack, for the diff's moves;
  - `stack-with-file-and-image-assets`: a file asset and a container image asset;
  - `stages`: two Stages, which are nested assemblies, in two environments, with a dependency inside each.

## Licence

The upstream files in `testdata/` are part of the AWS Cloud Development Kit (AWS CDK), Copyright 2018-2025 Amazon.com, Inc. or its affiliates, and are licensed under the Apache License, Version 2.0.
So are the six TypeScript builders that `apps/upstream.go` translates into Go; that file carries the licence header with the derivation line.
See toolkit-lib's [LICENSE](https://github.com/aws/aws-cdk-cli/blob/c3b0413b0202cc73f8e8c5f8dd065230858cafac/packages/%40aws-cdk/toolkit-lib/LICENSE) and [NOTICE](https://github.com/aws/aws-cdk-cli/blob/c3b0413b0202cc73f8e8c5f8dd065230858cafac/packages/%40aws-cdk/toolkit-lib/NOTICE) at the pinned commit.
This repository is licensed under the Apache License, Version 2.0; see its [LICENSE](../../LICENSE), its [NOTICE](../../NOTICE) and [ADR 0002](../../docs/getting-started/adr-0002-licence-and-upstream-attribution.md).
