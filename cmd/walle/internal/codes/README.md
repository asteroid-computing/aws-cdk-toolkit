# Message registry

`messages.ts` is copied verbatim from toolkit-lib's `packages/@aws-cdk/toolkit-lib/lib/api/io/private/messages.ts` in [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli), at the commit pinned in [`cmd/walle/internal/upstream`](../upstream/upstream.go) and recorded in [the upstream baseline](../../../../docs/getting-started/upstream-baseline.md).
The package generates `iohost/codes_gen.go` and `internal/iohelper/spans_gen.go` from it, and `./walle check` verifies them against it without a network.

Do not edit it by hand.
To refresh it after moving the pin, run the command below and review the diff:

```bash
./walle upstream codes
```

## Licence

`messages.ts` is part of the AWS Cloud Development Kit (AWS CDK), Copyright 2018-2025 Amazon.com, Inc. or its affiliates, and is licensed under the Apache License, Version 2.0.
See toolkit-lib's [LICENSE](https://github.com/aws/aws-cdk-cli/blob/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/toolkit-lib/LICENSE) and [NOTICE](https://github.com/aws/aws-cdk-cli/blob/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/toolkit-lib/NOTICE) at the pinned commit, and this repository's [NOTICE](../../../../NOTICE).
The files generated from it carry the licence header with the derivation line.
