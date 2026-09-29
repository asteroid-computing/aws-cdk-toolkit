# Fixture corpus

`testdata/` is copied verbatim from three test fixture directories in [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli), at the commit pinned in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go) and recorded in [the upstream baseline](../../docs/getting-started/upstream-baseline.md).

Do not edit it by hand.
To refresh it after moving the pin, run the command below and review the diff:

```bash
./walle upstream fixtures
```

## What is included

- From `packages/@aws-cdk/toolkit-lib/test/_fixtures`:
  - every synthesized cloud assembly, `<name>/cdk.out/`, as `testdata/<name>/cdk.out/`;
  - the two directories of bare JSON documents, `cloud-assembly-trees/` and `nested-stack-templates/`.
- All of `packages/@aws-cdk/cloud-assembly-api/test/fixtures`, as `testdata/cloud-assembly-api/`.
  Each directory is a small hand-written cloud assembly, some of them invalid on purpose, such as `invalid-depends`.
- All of `packages/@aws-cdk/cloud-assembly-schema/test/fixtures`, as `testdata/cloud-assembly-schema/`.
  Each directory holds one manifest for testing version checks and decoding; some are malformed on purpose, such as `high-version-with-cli`, which has a trailing comma.

## What is left out

- The TypeScript and JavaScript CDK apps beside the assemblies, such as `index.ts` and `app.js`.
  Upstream synthesizes them at test time, which needs Node.
  They will be added when the synthesis work needs them.
- The fixtures that are only apps and have no `cdk.out`, such as `stage-only` and `validation-error`, for the same reason.
- The rest of the corpus planned in [issue 0.4](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/5) is still to come: builder fixtures frozen with upstream's `gen-fixture`, templates extracted from inline test code, and `cdk.out` directories from our own Go CDK apps.

## Licence

The upstream files are part of the AWS Cloud Development Kit (AWS CDK), Copyright 2018-2025 Amazon.com, Inc. or its affiliates, and are licensed under the Apache License, Version 2.0.
See toolkit-lib's [LICENSE](https://github.com/aws/aws-cdk-cli/blob/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/toolkit-lib/LICENSE) and [NOTICE](https://github.com/aws/aws-cdk-cli/blob/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/toolkit-lib/NOTICE) at the pinned commit.
This repository's own licence is still to be decided (see ADR 0001).
