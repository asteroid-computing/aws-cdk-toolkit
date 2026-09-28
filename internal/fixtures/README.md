# Fixture corpus

`testdata/` is copied verbatim from `packages/@aws-cdk/toolkit-lib/test/_fixtures` in [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli), at the commit pinned in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go) and recorded in [the upstream baseline](../../docs/getting-started/upstream-baseline.md).

Do not edit it by hand. To refresh it after moving the pin, run the command below and review the diff:

```bash
./walle upstream fixtures
```

## What is included

- Every synthesized cloud assembly, `_fixtures/<name>/cdk.out/`, as `testdata/<name>/cdk.out/`.
- The two directories of bare JSON documents, `cloud-assembly-trees/` and `nested-stack-templates/`.

## What is left out

- The TypeScript and JavaScript CDK apps beside the assemblies, such as `index.ts` and `app.js`. Upstream synthesizes them at test time, which needs Node. They will be added when the synthesis work needs them.
- The fixtures that are only apps and have no `cdk.out`, such as `stage-only` and `validation-error`, for the same reason.
- Fixtures synthesized from our own Go CDK apps. Those are tracked separately in issue 0.4.

## Licence

The upstream files are Apache-2.0, copyright Amazon.com, Inc. or its affiliates. See the [upstream licence](https://github.com/aws/aws-cdk-cli/blob/main/LICENSE).
