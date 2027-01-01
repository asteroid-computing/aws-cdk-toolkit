---
paths:
  - "toolkit/refactor.go"
  - "internal/refactor/**"
---
# Refactor

- **The deployment that finishes an environment's refactor is forced, and selects only that environment's stacks the refactor changed.**
  Because upstream deploys every stack of the app after each environment, which sends other environments' templates before their refactors have run ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **The finishing deployment deploys from the cloud assembly the refactor was found in; the app isn't synthesized again.**
  Because upstream synthesizes again while the action still holds its read lock on the output directory, so for an app with a fixed one it fails after CloudFormation has moved the resources, and another synthesis could give other templates than those refactored ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **`Toolkit.Refactor` carries on through the environments, then returns their errors joined, each naming its environment, and a declined confirmation is an error of `cdkerr.KindAborted`.**
  Because upstream turns every failure into a message and resolves, so `cdk refactor` exits 0 when every environment failed ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **The stack definitions are built only after the dry-run, ambiguity and confirmation checks.**
  Because upstream builds them first, so a dry run uploads large templates to the staging bucket, or fails in an environment that isn't bootstrapped ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **The deploy role of an environment's refactor is found by comparing resolved environments.**
  Because upstream compares the manifest's environments, so for an environment-agnostic stack it finds no role and runs on the base credentials ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **The waits poll `DescribeStackRefactor` every 6 seconds for as long as the context allows, and a failed execution's message names its `ExecutionStatus`.**
  Because upstream's waits stop at 600 seconds while CloudFormation carries on, and its message prints the creation's status ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **A template's size is measured in bytes, as the deployment measures it, and refactor's messages carry no colour.**
  Because upstream measures UTF-16 code units, so a template with enough text outside ASCII is passed inline and rejected, and a host, not the library, decides how its messages look ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
- **The selected stacks' validation findings are checked before the first environment, for a dry run too.**
  Because upstream first checks them in the finishing deployment, so a stack with an error annotation has its resources moved and is then refused its deployment ([#96](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/96), [#303](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/303)).
