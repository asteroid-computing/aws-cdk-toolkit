# aws-cdk-toolkit

A native Go port of [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/main/packages/%40aws-cdk/toolkit-lib), the library behind the AWS CDK CLI: synthesize, diff, deploy and destroy CDK apps from Go, without Node in the deploy path.

It is in early development and has no usable API yet.

- [ADR 0001: port toolkit-lib to Go](docs/getting-started/adr-0001-port-toolkit-lib-to-go.md) explains why and how.
- [Upstream baseline](docs/getting-started/upstream-baseline.md) records the upstream commit the port follows.
- [Development](docs/getting-started/development.md) covers the toolchain and `./walle`.
- [Project board](https://github.com/orgs/asteroid-computing/projects/2) tracks the work.
