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
  Because upstream's set settings under other names, which nothing reads, so they silently do nothing, the defect already fixed for `FromCdkApp` ([#24](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/24), [#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
- **The user's ~/.cdk.json is read only when the caller names it, as `UserFile`.**
  Because the library never reads process globals such as the home directory ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
- **`FromCdkAppDirectory` does not run cdk.json's `build` command.**
  Because upstream's doesn't, and a caller whose app needs building can build it first ([#218](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/218), [#283](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/283)).
