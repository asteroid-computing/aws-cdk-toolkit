# aws-cdk-toolkit

A native Go port of [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/main/packages/%40aws-cdk/toolkit-lib), the library behind the AWS CDK CLI: synthesize, diff, deploy and destroy CDK apps from Go, without Node in the deploy path.

This is an independent project.
It is not affiliated with, endorsed by or supported by Amazon Web Services; AWS and AWS CDK are trademarks of Amazon.com, Inc. or its affiliates.
Report problems with this port here, not to the AWS CDK project.

## Status

The port is in active development and has not reached v1.0.0.
Its API may change in any release before then, and the release notes say what changed.

It follows one pinned upstream commit, which [upstream baseline](docs/getting-started/upstream-baseline.md) records, and translates upstream's behaviour from that commit rather than from upstream's `main`.
Where the port deliberately behaves differently, the package documentation says so.

These upstream features are not ported yet:

- the diff in the deploy approval, and `RequireApproval`: [#77](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/77).
- `IncludeMoves` in the diff: [#78](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/78).
- CloudFormation rollback triggers: [#217](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/217).
- resource import: [#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59).
- the CloudTrail sweep of the diagnosis investigations: [#58](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/58).
- the docker credentials file: [#65](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/65).
- hotswap beyond Cloud Control resources: [#93](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/93).
- watch: [#94](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/94).
- garbage collection's deletion: [#95](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/95).
- refactor: [#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96).
- `FromCdkAppDirectory`: [#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218).

## Install

The library needs Go 1.27 or later.

```bash
go get github.com/asteroid-computing/aws-cdk-toolkit
```

## Use

A `toolkit.Toolkit` runs actions, such as `Synth`, `Diff`, `Deploy` and `Destroy`, on the cloud assembly a source produces.
This deploys every stack of the CDK app in `./infra`, with the default AWS credentials and region:

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

func main() {
	ctx := context.Background()

	tk, err := toolkit.New(toolkit.Options{})
	if err != nil {
		log.Fatal(err)
	}

	// The CDK app in ./infra, run as cdk.json's "app" would run it.
	app := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})

	res, err := tk.Deploy(ctx, app, toolkit.DeployOptions{})
	if err != nil {
		log.Fatal(err)
	}
	for _, s := range res.Stacks {
		fmt.Println("deployed", s.StackName)
	}
}
```

The packages are:

- [`toolkit`](toolkit): the toolkit and its actions.
- [`cloudassembly`](cloudassembly): reading cloud assemblies, the `cdk.out` directories a CDK app synthesizes, and selecting stacks.
- [`cfndiff`](cfndiff): the difference between two CloudFormation templates, as `cdk diff` shows it.
- [`iohost`](iohost) and [`iohost/console`](iohost/console): the messages the toolkit sends its caller, and hosts that write them to a terminal.
- [`cdkerr`](cdkerr): the error type the toolkit returns.
- [`toolkittest`](toolkittest): helpers for testing code that uses the toolkit.

## Documentation

- [ADR 0001: port toolkit-lib to Go](docs/getting-started/adr-0001-port-toolkit-lib-to-go.md) explains why and how.
- [Upstream baseline](docs/getting-started/upstream-baseline.md) records the upstream commit the port follows.
- [Development](docs/getting-started/development.md) covers the toolchain and `./walle`.
- [Contributing](CONTRIBUTING.md) explains how to propose a change, [security](SECURITY.md) how to report a vulnerability, and the [code of conduct](CODE_OF_CONDUCT.md) how we treat each other.

## Licence

Apache License 2.0; see [LICENSE](LICENSE).
The port is derived from the AWS CDK, and [NOTICE](NOTICE) carries its attribution and that of the other material it draws on, as [ADR 0002](docs/getting-started/adr-0002-licence-and-upstream-attribution.md) describes.
