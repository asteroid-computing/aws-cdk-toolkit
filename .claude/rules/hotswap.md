---
paths:
  - "internal/hotswap/**"
---
# Hotswap

- **The HOTSWAP span is ended, with the deployment's error, when the deployment fails before applying any update, such as on a template expression that can't be evaluated.**
  Because every other action's span is ended however it ends, while upstream's tryHotswapDeployment leaves the span open when hotswapDeployment throws, so a host never learns that the span it was told began has ended ([#92](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/92), [#93](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/93), [#269](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/269)).
- **A wait that ends in failure, such as Lambda's for a function whose last update Failed, fails its operation with Code "HotswapWaiterFailed", as a wait that times out does.**
  Because upstream codes only a wait's timeout and abort, and throws a failure as an uncoded error whose message is the waiter's result as JSON, so a host can't tell a failed update from any other error ([#93](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/93), [#269](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/269)).
