---
paths:
  - "toolkit/source*.go"
  - "internal/synth/**"
---
# Sources

- **`FromCdkAppDirectory` reads cdk.json when the source produces, and fails there with Codes `CdkJsonMissing`, `CdkJsonInvalid` and `CdkJsonIncomplete` as toolkit errors.**
  Because a Go constructor that returns a `Source` has no error to return, and every other source does its work, and fails, when it produces ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
- **The synthesis overrides of an app directory are a `SynthOverrides` of `*bool` fields, where nil leaves cdk.json's setting.**
  Because only the settings the caller sets may override cdk.json, as upstream merges only those, and a zero value can't say "not set" ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
- **The overrides of asset staging, bundling stacks and debug reach the app, over cdk.json's `staging`, `bundlingStacks` and `debugApp`.**
  Because upstream's overrides of asset staging and debug set settings under other names, which nothing reads, so they silently do nothing, the defect already fixed for `FromCdkApp`, while its override of bundling stacks works since toolkit-lib 1.48.1 ([#24](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/24), [#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283), [#297](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/297), [#299](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/299)).
- **The user's ~/.cdk.json is read only when the caller names it, as `UserFile`.**
  Because the library never reads process globals such as the home directory ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
- **An empty `bundlingStacks`, in cdk.json or `SynthOverrides`, bundles no stack's assets, while an empty `AppSynthOptions.BundlingStacks` bundles every stack's.**
  Because upstream sends an empty list to the app as it is, from cdk.json and from its options, while `AppSynthOptions` already documents empty as every stack, its zero value being upstream's default, so `internal/synth` tells nil from empty ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283), [#297](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/297), [#299](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/299)).
- **A cdk.json setting of the wrong type, such as an `app` that is not a string or a null `bundlingStacks` pattern, fails with `CdkJsonInvalid` when the source produces.**
  Because upstream passes such values on, to fail later or in the app with an error that doesn't name cdk.json ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
- **`FromCdkAppDirectory` does not run cdk.json's `build` command.**
  Because upstream's doesn't, and a caller whose app needs building can build it first ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
