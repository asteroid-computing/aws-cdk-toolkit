# Bootstrap template

`bootstrap-template.yaml` is copied verbatim from the CDK CLI's `packages/aws-cdk/lib/api/bootstrap/bootstrap-template.yaml` in [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli), at the commit pinned in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go) and recorded in [the upstream baseline](../../docs/getting-started/upstream-baseline.md).
The package embeds it and deploys it as the default bootstrap template, so its bytes are what CloudFormation receives, and it carries no licence comment of its own (L.6-D4).

Do not edit it by hand.
To refresh it after moving the pin, run the command below and review the diff:

```bash
./walle upstream bootstrap
```

## Licence

The template is part of the AWS Cloud Development Kit (AWS CDK), Copyright 2018-2025 Amazon.com, Inc. or its affiliates, and is licensed under the Apache License, Version 2.0.
See the CLI's [LICENSE](https://github.com/aws/aws-cdk-cli/blob/fcf5e3404c03ffed5c708ee0506a6f9a357de6bf/packages/aws-cdk/LICENSE) and [NOTICE](https://github.com/aws/aws-cdk-cli/blob/fcf5e3404c03ffed5c708ee0506a6f9a357de6bf/packages/aws-cdk/NOTICE) at the pinned commit, and this repository's [NOTICE](../../NOTICE).
