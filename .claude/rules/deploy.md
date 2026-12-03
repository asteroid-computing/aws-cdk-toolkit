---
paths:
  - "toolkit/deploy.go"
  - "internal/deploy/**"
  - "toolkit/migrate.go"
  - "toolkit/import.go"
  - "toolkit/diff.go"
  - "internal/resourceimport/**"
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
- **The migrate file is the one `DeployOptions.MigrateFile` names; the library never looks for migrate.json in the working directory.**
  Because the library reads no process globals, and a Go program's working directory is rarely its app's, so a stray migrate.json there would silently turn a deployment into an import and be deleted unasked ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **A migrate file that is missing or malformed fails the deployment before any AWS call, naming the file.**
  Because the caller named it, and upstream's silence deploys without the import, whose creation then fails on the resources that already exist ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **A migration that would import nothing, through a change set that isn't executed or a hotswap without a fallback, is refused before the stack is looked up, and a direct method, or a hotswap whose fallback is direct, is refused there with Code `ImportRequiresChangeSet`.**
  Because upstream reports such a migration as a success and deletes the file though nothing was imported, and refuses the direct method only after deleting a stack whose creation failed ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **The migration's import submits a copy of the stack's template without its CDKMetadata resource and its Outputs.**
  Because upstream strips the stack's own cached template, so the deployment that follows, and its approval, never see the Outputs and the metadata, and a stack whose template isn't published never gets them ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **The migration's import sends the role, the method and the rollback setting, keeps the deployed parameter values, and polls at the deployment's interval; it sends no tags, notification ARNs, rollback configuration or express mode.**
  Because those are what upstream's migrator sends, the deployment that follows applies the rest, and the polling interval is passed wherever upstream drops it, as for the empty stack's deletion ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **An import into a stack that must be rolled back first removes its change set, sends CDK_TOOLKIT_E3900, and fails with Code `ImportNeedsRollback`, naming the stack's status and `Toolkit.Rollback`.**
  Because upstream fails with an internal error that asks to be reported, and leaves the change set on the stack ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **CDK_TOOLKIT_I5002's text has no quote marks.**
  Because upstream's carries stray quotes from a template literal around a quoted string, and the registry makes only a message's code and data stable ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#286](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/286)).
- **`Toolkit.Import` is an action of the toolkit's, modelled on the CDK CLI's cdk import over toolkit-lib's importer, with the mapping as data, `RecordOnly` returning the mapping, and the host answering CDK_TOOLKIT_I3100 and CDK_TOOLKIT_I3110 in place of a terminal.**
  Because toolkit-lib ships the importer but no action, so a Go program could otherwise reach it only through the CLI, and the library reads no files and needs no terminal ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#288](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/288)).
- **When the stack changes besides the additions, `Toolkit.Import` shows the stack's diff and asks CDK_TOOLKIT_I7010 "Perform import?", failing with Code `ImportAborted` on a decline, unless `Force` is set, which warns instead.**
  Because that is the CLI's question, so that a person can decide, and a host that answers no requests imports, as the CLI's default does ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#288](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/288)).
- **`Toolkit.Import` never deploys after the import; its result names the additions skipped and the other changes, which a deployment applies.**
  Because the follow-up deployment is the caller's, with `Toolkit.Deploy`, where the CLI offers to run it ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#288](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/288)).
- **`DiffOptions.MigrateFile` diffs the first selected stack alone as its migration imports it, and a file that is missing or malformed fails the diff before any AWS call, unless the diff is against a local file, which ignores it.**
  Because the diff previews what `Toolkit.Deploy` with the same file does, and the deployment migrates the first selected stack alone, where upstream's diff applies the file to every selected stack in its environment, whose change sets then name resources their templates don't have ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#PRNUM](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/PRNUM)).
- **The diff's IMPORT change set leaves out nested stacks.**
  Because a deployment's import leaves them out, as upstream's deployStack does, so that the diff's change set is the one the migration creates, where upstream's diff includes them ([#59](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/59), [#PRNUM](https://github.com/asteroid-computing/aws-cdk-toolkit/pull/PRNUM)).
