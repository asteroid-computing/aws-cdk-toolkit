# Cloud assembly schemas

`cloud-assembly.schema.json`, `assets.schema.json` and `version.json` are copied verbatim from `packages/@aws-cdk/cloud-assembly-schema/schema/` in [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli), at the commit pinned in [`cmd/walle/internal/upstream`](../../../cmd/walle/internal/upstream/upstream.go) and recorded in [the upstream baseline](../../../docs/getting-started/upstream-baseline.md).
Package `cloudassembly`'s tests check its types against them.

Do not edit them by hand.
To refresh them after moving the pin, run the command below and review the diff:

```bash
./walle upstream schema
```

## Licence

The schemas are part of the AWS Cloud Development Kit (AWS CDK), Copyright 2018-2024 Amazon.com, Inc. or its affiliates, and are licensed under the Apache License, Version 2.0.
See cloud-assembly-schema's [LICENSE](https://github.com/aws/aws-cdk-cli/blob/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/cloud-assembly-schema/LICENSE) and [NOTICE](https://github.com/aws/aws-cdk-cli/blob/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/cloud-assembly-schema/NOTICE) at the pinned commit, and this repository's [NOTICE](../../../NOTICE).
