---
paths:
  - "toolkit/deploy.go"
  - "internal/deploy/**"
---
# Deploy

- **`DeployOptions.RollbackConfiguration` is a pointer: nil leaves each stack's rollback triggers as they are, a configuration with no triggers removes them, and one with triggers sets them.**
  Because those are upstream's three states, and a Go struct value can't tell upstream's missing configuration from one with no triggers ([#217](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/217), [#285](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/285)).
- **The rollback configuration's monitoring time is a `time.Duration`, and a value that isn't a whole number of minutes is refused with Code `InvalidRollbackConfiguration`.**
  Because the toolkit's options give times as durations, while CloudFormation takes whole minutes, so a fraction can't be sent and rounding it would deploy a time nobody asked for ([#217](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/217), [#285](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/285)).
- **An invalid rollback configuration is refused before synthesis.**
  Because the deploy action's other options are, so that a mistake fails before the app runs, while upstream refuses it only as each stack with resources is deployed ([#217](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/217), [#285](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/285)).
- **The rollback configuration's monitoring time is always sent, a zero `MonitoringTime` as 0.**
  Because a zero duration can't tell upstream's missing monitoring time from 0, and CloudFormation's reference doesn't say that a missing one replaces the stack's, so sending 0 is the only way to be sure the stack ends with the time asked for ([#217](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/217), [#285](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/285)).
