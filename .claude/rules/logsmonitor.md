---
paths:
  - "internal/logsmonitor/**"
  - "toolkit/deploy.go"
---
# Log monitor

- **A failure to find a stack's log groups is sent as CDK_TOOLKIT_E5035 and never replaces the result of the stack's deployment.**
  Because upstream's deploy finds the log groups in the `finally` of each stack's deployment, so the finder's error replaces the deployment's own and fails a deployment that succeeded ([#60](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/60), [#250](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/250)).
- **Stopping the monitor cancels a read in flight, then reads its log groups once more, under `context.WithoutCancel` and for at most 30 seconds, before CDK_TOOLKIT_I5034.**
  Because upstream's `deactivate` stops at once and forgets the log groups, so the events logged since its last read are never sent, while the SDK has no request timeout, so a stalled connection would hold Stop for ever if it waited for a read in flight, or made a last read that ignores cancellation without a limit ([#60](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/60), [#250](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/250)).
- **The finder makes no STS call for the partition.**
  Because nothing the finder uses reads the partition, and upstream's call for it is one more call per stack whose failure fails the finder ([#60](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/60), [#250](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/250)).
- **A function's LoggingConfig that refers by `Ref` to a resource whose `LogGroupName` isn't a string gives no log group.**
  Because upstream passes the value, such as an `Fn::Join`, to FilterLogEvents as the log group's name, and every read of it fails, while the log group it refers to is found by its own resource anyway, unless an ignored resource refers to it ([#60](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/60), [#250](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/250)).
- **A function without a physical ID gives the log group `/aws/lambda/`.**
  Because upstream's gives `/aws/lambda/undefined`, JavaScript's text for the missing value, which is the log group of any function named `undefined`, so it can tail another function's logs, while no function has `/aws/lambda/` ([#60](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/60), [#250](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/250)).
- **CDK_TOOLKIT_I5033 gives its time as `15:04:05`, in local time, without colour.**
  Because that is how stack events give theirs, and upstream's form depends on the machine's locale, which Go's standard library doesn't read ([#60](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/60), [#250](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/250), [#50](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/50)).
