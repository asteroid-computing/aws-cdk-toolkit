// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package toolkit synthesizes, diffs, deploys and destroys AWS CDK apps: a Go port of @aws-cdk/toolkit-lib, the library behind the AWS CDK CLI.
//
// Upstream features not ported yet are listed in the README's Status section.
// Where this package deliberately behaves differently from upstream, the section on the action says so.
// Its design, and how it maps upstream's TypeScript API into Go, are recorded in docs/getting-started/adr-0001-port-toolkit-lib-to-go.md.
//
// # Getting started
//
// An action runs on a cloud assembly, the directory a CDK app synthesizes into, and takes three things to run: a [Source], which says where the assembly comes from; a [Toolkit], which [New] makes; and the action, a method of the toolkit.
// The toolkit reports what the action does to a host, which is a field of its [Options]; the default host writes to the terminal.
//
// This program deploys every stack of the CDK app in ./infra, with the default AWS credentials and region:
//
//	package main
//
//	import (
//		"context"
//		"fmt"
//		"log"
//
//		"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
//	)
//
//	func main() {
//		ctx := context.Background()
//
//		tk, err := toolkit.New(toolkit.Options{})
//		if err != nil {
//			log.Fatal(err)
//		}
//
//		// The CDK app in ./infra, run as cdk.json's "app" would run it.
//		app := toolkit.FromCdkApp("go run .", toolkit.CdkAppOptions{WorkingDir: "infra"})
//
//		res, err := tk.Deploy(ctx, app, toolkit.DeployOptions{})
//		if err != nil {
//			log.Fatal(err)
//		}
//		for _, s := range res.Stacks {
//			fmt.Println("deployed", s.StackName)
//		}
//	}
//
// The default host answers every request with its default, which includes approving a deployment that broadens permissions; see Messages and requests before a program that nobody watches deploys anything.
// Synth, List and Diff against a local file need no AWS credentials on a source read from a directory, and the examples for them run under go test; a source that runs an app asks AWS for the app's default account and region unless its options say otherwise.
//
// # Sources
//
// A [Source] produces the cloud assembly an action works on, afresh for each action.
// It is a value that can be shared and used again, and there are three ways to make one:
//
//   - [FromAssemblyDirectory] reads an assembly that is already on disk, such as a cdk.out, without running anything or needing Node.
//   - [FromCdkApp] runs a command, as cdk.json's "app" does, and reads the assembly it writes.
//     When the app reports context it lacks, such as the result of a VPC lookup, the toolkit looks it up in AWS, keeps it in a [ContextStore], and runs the app again.
//   - [FromAssemblyBuilder] calls a Go function that synthesizes an app in the caller's own process, as an aws-cdk-go app does with awscdk.NewApp and App.Synth.
//
// The [*Assembly] that [Toolkit.Synth] returns is a source too, so several actions can work on one synthesis.
// See Ownership for who closes what.
//
// # Actions
//
// Each action is a method of [Toolkit] that takes a source and its own options, and returns its result; where an option's zero value can stand for upstream's default, it does.
//
// To look at an app:
//
//   - [Toolkit.Synth] produces the assembly and reports its stacks and validation findings.
//   - [Toolkit.List] lists the stacks with their dependencies.
//   - [Toolkit.Diff] compares each stack's template with the deployed one, or with a file.
//   - [Toolkit.Validate] returns the validation report of the stacks.
//   - [Toolkit.Flags] returns the feature flags the app's libraries report.
//   - [Toolkit.Drift] finds resources changed outside CloudFormation.
//   - [Toolkit.Diagnose] finds why a stack's deployment failed.
//
// To change AWS:
//
//   - [Toolkit.Bootstrap] deploys the bootstrap stack to environments.
//   - [Toolkit.Deploy] deploys stacks, each after the stacks it depends on.
//   - [Toolkit.Rollback] rolls back stacks a failed deployment left paused.
//   - [Toolkit.Destroy] deletes stacks, each after the stacks that depend on it.
//   - [Toolkit.PublishAssets] publishes the stacks' assets without deploying the stacks.
//   - [Toolkit.Orphan] detaches resources from their stack without deleting them.
//   - [Toolkit.Refactor] moves resources that moved between stacks, or were renamed, in the app, without replacing them.
//   - [Toolkit.Import] brings existing resources into a stack, in place of resources its template adds.
//
// To work on an app as it changes:
//
//   - [Toolkit.WatchSynth] synthesizes it again each time one of its files changes.
//   - [Toolkit.WatchDeploy] deploys it again each time one of its files changes, by a hotswap unless told otherwise.
//   - [Toolkit.WatchValidate] validates it again each time one of its files changes.
//
// The actions that deploy, publish or read from an environment use the roles of its bootstrap stack, as the CDK CLI does, and fail with an error of [cdkerr.KindBootstrap] when it isn't bootstrapped; Drift, for one, uses the base credentials and assumes no role.
// Each action's section below describes what it does and where it departs from upstream.
//
// # Messages and requests
//
// An action reports its progress as messages sent to the toolkit's host, an [iohost.Host], and asks it to decide as requests.
// A message has a code, such as "CDK_TOOLKIT_I5502", and a payload whose type the code determines; only a message's code and payload are stable, so a host matches on them and never on the text or the level.
// The [iohost] package documents that contract and lists every code.
//
// The default host, [console.Default], writes lines of text to the terminal, and answers every request with its default: it deploys what it is asked to deploy.
// A program that must hold back security-sensitive changes supplies its own host.
// The toolkit asks CDK_TOOLKIT_I5060 before it deploys a stack's changes, with the diff in its payload, and a host answers false to decline; [iohost.NeedsApproval] applies the CDK CLI's --require-approval policies, so that a host asks a person only about the changes that policy covers.
// A deployment that is declined fails with an error of [cdkerr.KindAborted].
// A host's errors fail the action that sent the message.
//
// To test code that uses the toolkit, pass a [github.com/asteroid-computing/aws-cdk-toolkit/toolkittest.Recorder] as the host.
//
// # Stack selection
//
// Most actions take a [cloudassembly.Selector] in their options, which says which stacks to act on.
// The zero Selector selects every stack, those of nested assemblies included, and adds none; a Selector that has patterns or an expansion must also name its Strategy.
//
//   - A pattern strategy selects the stacks whose hierarchical IDs the glob patterns match: "*" matches the stacks at the top level, "**" any stack, "MyStage/*" a stage's stacks, and "!MyStack" excludes one.
//   - An expansion adds stacks beside the selected ones: [cloudassembly.ExpandUpstream] those they depend on, which cdk deploy adds, and [cloudassembly.ExpandDownstream] those that depend on them, which cdk destroy adds.
//     The CLI's expansions are not the zero value here, so a caller that wants them asks.
//
// A selection that fails, such as a pattern that matches nothing under [cloudassembly.StrategyPatternMustMatch], is an error before the action does anything.
//
// # Errors
//
// The toolkit's own failures are [*cdkerr.Error] values, which have a Kind for their category, a Code for upstream's code of the specific failure, and the details of the failure, such as the environment that isn't bootstrapped.
// Test for a category with [errors.Is] and a sentinel such as [cdkerr.ErrBootstrap], and reach the details with [errors.As].
// An error from the caller's host, from the context, or from an AWS call that the action's documentation says it returns as it is, comes back without one, so check what errors.As reports.
// An action that fails after it has done part of its work returns the part it did beside the error, as its documentation says.
// A cancelled context stops an action; see Cancellation.
//
// # AWS access
//
// The toolkit resolves credentials and the region as the AWS CLI and the CDK CLI do: from the environment, the shared config files and AWS_PROFILE, and from the instance or container role.
// [AWSOptions] overrides that: a profile, a region, a ready [aws.Config], an HTTP client for proxies and CA bundles, a file that caches the default account, and [CredentialPlugin] values that supply credentials for accounts the default ones aren't for.
//
// # Toolkit
//
// A [Toolkit] runs actions on the cloud assemblies a [Source] produces.
// [New] makes one; its [Options] choose the host that receives the toolkit's messages, whether their text keeps emojis and colour, and how the toolkit reaches AWS.
// The toolkit reaches AWS only when an action needs it, such as to give a CDK app its default account or to look up context, and then keeps that access for its life.
//
// Upstream's other toolkit options arrive with the actions that use them.
// Its plugin host is not ported, because a Go program links its plugins rather than loading them by name.
// Credential plugins are Go values in [AWSOptions.CredentialPlugins].
// Context-provider plugins, which answer the lookups an app makes with provider "plugin", are Go values in [Options.ContextProviderPlugins]; as upstream's do, they get no AWS credentials from the toolkit.
// Neither is its list of unstable features: a feature still being settled says so in its documentation.
//
// # Ownership
//
//   - A Toolkit holds nothing that needs releasing, so it has no Close, and it is safe for concurrent use.
//   - A Source is a value that can be shared and used again; each action produces its assembly afresh.
//   - Every action closes the assembly it produced before returning, failed or not, except [Toolkit.Synth], which returns it for the caller to close.
//   - The [*Assembly] that Synth returns is itself a Source, so other actions can work on it without synthesizing again.
//     They borrow it and never close it; closing it while an action is using it is a bug in the caller.
//   - The toolkit never closes or reconfigures the caller's host.
//   - Cancelling an action's context stops the action, and its cleanup, such as releasing locks and removing temporary directories, still runs; see Cancellation.
//
// # Cancellation
//
// Cancelling an action's context, or passing its deadline, stops the action as soon as the step in progress allows, and nothing new starts: no stack, environment or context lookup.
//
//   - A CloudFormation operation already started is left running, as when the CDK CLI is interrupted: the toolkit stops watching it after one last read of its events, and the error names the stack and the status it was last seen in.
//     The toolkit never calls CancelUpdateStack; to undo, roll the stack back once the operation ends.
//   - A request that starts an operation, such as executing a change set, is sent whole once begun, so the action always knows whether the operation started.
//   - Cleanup runs under [context.WithoutCancel] and has finished when the action returns: deleting a change set that wasn't executed and the empty stack it created, releasing locks, removing temporary directories, stopping the app, and saving the context values found before the cancellation.
//     It is bounded by CloudFormation, not by the context; a program that must stop at once exits, as the CLI does on a second interrupt, and the lock files it leaves are stale to the next run.
//   - The one thing cleanup can't remove is a change set CloudFormation is still computing; it is left, with a warning naming it, and goes when a change set is next executed on the stack.
//   - The action's error satisfies errors.Is(err, ctx.Err()); check that before its Kind, since some cancelled errors also carry one, such as a synthesis's [cdkerr.KindAssembly].
//     A deployment that was only cancelled is never [cdkerr.KindDeployment], which means CloudFormation reported a failure, nor [cdkerr.KindAborted], which means a confirmation was declined.
//   - No goroutine the action started outlives it, and it makes no AWS call after returning.
//
// # Context
//
// A [ContextStore] holds the context an app is synthesized with, including the values context lookups find.
// [AppContext] keeps it as the CLI does, in an app directory's cdk.json and cdk.context.json, and writes cdk.context.json byte for byte as the TypeScript CLI writes it, so the two can take turns on one app without needless changes to the file.
// It differs from upstream's CdkAppMultiContext in one way: it reads the user's ~/.cdk.json only when the caller names the file, because the library never reads process globals such as the home directory.
// [FileContext] writes a final newline, which upstream's does not, so that every file this package writes has the same form.
//
// # App directories
//
// [FromCdkAppDirectory] synthesizes the app in a directory as the CDK CLI does, from its cdk.json: its "app" command, its "output" directory, its context through [AppContext], and its synthesis settings, which [SynthOverrides] override as the CLI's command line does.
// It departs from upstream in these places:
//
//   - cdk.json is read each time the source produces, so a source made before the file is written works once it is, and its errors come from producing, where upstream reads it once, when the source is made, and fails there;
//   - the overrides of asset staging, bundling stacks and debug take effect over cdk.json's "staging", "bundlingStacks" and "debugApp", where upstream's of asset staging and debug set settings under other names, which nothing reads, so they do nothing;
//   - the user's ~/.cdk.json adds its context only when the caller names it as UserFile, as [AppContext] reads it;
//   - a cdk.json setting of the wrong type, such as an "app" that is not a string, fails with Code "CdkJsonInvalid", where upstream's fails later or passes the value to the app.
//
// As upstream's, it does not run cdk.json's "build" command, though the CLI does; a caller whose app needs building builds it first.
//
// # Flags
//
// [Toolkit.Flags] returns the feature flags an app's libraries report in the cloud assembly, with the values the app configures, as upstream's flags does.
// Upstream marks the action unstable, and refuses it unless the toolkit enables the unstable feature "flags"; this package has no unstable features, so Flags runs for any caller, but its result may change as upstream's does (M.6-D3).
//
// Only the top-level assembly's feature flag reports are read, not those of nested assemblies, such as a Stage's, as upstream reads them.
// The flags keep the order the reports list them in (M.6-D2), and their values are raw JSON (M.6-D1).
// How the CDK CLI shows them, sorted, with an effective value, and how it sets them in cdk.json, belong to the CLI, not to this package.
//
// # Diagnose
//
// [Toolkit.Diagnose] finds why stacks' deployments failed, from their state in CloudFormation, with the diagnosis a failed deployment's error carries as [cdkerr.Error.Diagnosis].
// Upstream marks it unstable, and refuses it unless the toolkit enables the unstable feature diagnose; here it needs no opt-in, as unstable features need none, so its results and messages may still change (M.9-D2).
// It works best on a source whose [AppSynthOptions] set Debug, which records the stack traces of the constructs that define the failed resources; the CDK CLI turns debug mode on for cdk diagnose, and the library leaves that to the caller.
// Through the stack's lookup role, or its deploy role when the lookup role can't be used, the diagnosis also looks into each failed ECS service and custom resource, and into CloudTrail for the failed calls of the stack's own roles and functions, as upstream's additional diagnostic context does; so does a failed deployment's diagnosis.
//
// It departs from upstream in these places:
//
//   - a zero Concurrency means 10, upstream's default, since Go can't tell an unset field from zero, where upstream's explicit 0 fails after synthesis (M.9-D4);
//   - a negative Concurrency is refused before synthesis, where upstream fails after it (M.9-D5);
//   - when a stack's environment can't be accessed, no further stack is started, those started finish, and the stacks diagnosed are returned beside the errors, joined, where upstream rejects with the first error while the other stacks run on and their results are lost; a cancelled context does the same, and a diagnosis that finishes once the context is done is neither sent nor returned (M.9-D7);
//   - the result's diagnoses keep the error that stopped a diagnosis, beside its message (M.9-D1).
//
// It fixes an upstream defect, as the owner approved: the bootstrap stack whose version a diagnosis reads, for its warning when DescribeEvents is denied, is the toolkit's [Options.ToolkitStackName], as upstream's deploy, rollback, bootstrap and destroy name it, and DiagnoseOptions has no name of its own, where upstream's diagnose ignores the toolkit's toolkitStackName and reads CDKToolkit unless each call repeats the name in its own option (M.9-D3, #101).
//
// # Notices
//
// [Notices] fetches the CDK notices, announcements of bugs and security issues that affect particular versions of the CDK, and shows the ones that affect the caller's app, as the CDK CLI does before and after its commands.
// [NewNotices] makes one, [Notices.Refresh] fetches the notices, and [Notices.Filter] and [Notices.Display] pick and show the ones that apply.
// Upstream's Notices is internal to toolkit-lib, and only its CLI uses it; it is public here, for a Go program that drives the toolkit to do what the CLI does (M.7-D1).
// Upstream keeps one Notices for the whole process, into which every toolkit records the bootstrap versions it checks; here a toolkit records into the Notices passed as [Options.Notices], if any (M.7-D2).
// Deploy, rollback, orphan, publish assets, validate and diff record the bootstrap version of each environment they check, before the check can fail, so that an outdated environment is recorded too; [Notices.AddBootstrappedEnvironment] records an environment a caller checks itself.
//
// A notice names the components it affects and the node-semver ranges of their versions, and it matches when every component of one of its conjunctions matches one the app uses, as upstream's filter decides:
//
//   - the constructs in the tree.json of [NoticesOptions].AssemblyDirectory, by class, such as aws-cdk-lib.aws_s3.Bucket, or by module, as in aws-cdk-lib.;
//   - "cli", at CLIVersion;
//   - "node", at NodeVersion, when it is set;
//   - "language:<Language>", when Language is set;
//   - "bootstrap", once for each environment recorded, at its bootstrap version.
//
// A bootstrap version that isn't a number isn't recorded, where upstream records it as NaN, and its filter then warns "While filtering notices, could not coerce bootstrap version 'NaN' into semver" and skips it; the environment matches no bootstrap notice either way, and the owner approved leaving out the warning (M.7-D10, #99).
//
// The caller supplies what upstream reads from its process, because the library never reads process globals (M.7-D5):
//
//   - CLIVersion stands in for the CLI's own version, which upstream's caller supplies too (M.7-D3).
//     The notices' cli ranges describe releases of the TypeScript CLI, and this module follows the TypeScript CLI 2.1151.0, the newest release at or before the commit it is ported from; a caller that wants the notices that release would see passes "2.1151.0".
//     Empty matches no range, so no notice about the CLI matches.
//   - NodeVersion stands in for process.version, the Node that upstream runs in; a Go program has none, though a Go CDK app synthesizes with one through jsii (M.7-D4).
//     A leading "v", as node --version prints, is removed, as upstream removes it from process.version.
//     Empty means no node component at all, so no notice about Node matches, where upstream always has one, at the version of the Node it runs in; the owner approved this divergence (M.7-D4, #99).
//   - AssemblyDirectory stands in for cdk.out under the working directory; empty reads no tree.
//   - CacheDirectory stands in for $CDK_HOME/cache or ~/.cdk/cache; empty caches nothing, so every Refresh asks the website.
//   - Timeout stands in for CDK_NOTICES_TIMEOUT, and its default, 3 seconds, is upstream's outside its own integration tests.
//   - HTTPClient stands in for Node's global agent, which the CLI replaces with its proxy agent; its default, [http.DefaultClient], honours HTTPS_PROXY and NO_PROXY.
//
// The cache directory holds the CDK CLI's two files, in its formats, so a caller that names ~/.cdk/cache shares them with the CLI:
//
//   - notices.json, {"expiration": <milliseconds since the epoch>, "notices": [...]}, keeps the notices for an hour, each as it was received; after a failed refresh it keeps no notices for a minute, in place of what it held, so that the next refresh in that minute doesn't ask again (M.7-D7);
//   - connection.json, {"expiration": ..., "hasConnectivity": true}, keeps the answer to the check that the website can be reached, which comes before every fetch, for an hour, whether the answer was yes or no (M.7-D6).
//     The check asks for URL's headers; upstream's always asks the official website, whatever its URL.
//
// A cancelled refresh changes neither file (M.7-D11).
// Notices never fail an action: a refresh's error is the caller's to show or ignore, as the CLI ignores it.
//
// # Bootstrap
//
// [Toolkit.Bootstrap] deploys the bootstrap stack the CDK CLI at the pinned commit deploys, or a template of one's own, to each environment, as cdk bootstrap does, so that either tool can bootstrap again what the other bootstrapped.
// It departs from upstream where upstream is wrong or where Go idiom differs:
//
//   - ApplyPermissionsBoundaryToAllRoles turned on is warned of as having no effect only when no boundary is in effect, neither given nor deployed, where upstream warns whenever none is given, though a deployed one is kept;
//   - a template that doesn't declare ApplyPermissionsBoundaryToAllRoles, when the option is set, is refused before any IAM call, where upstream's creates the example boundary first;
//   - [BootstrapEnvironmentsFromSource] bootstraps an environment that several stacks share once, where upstream bootstraps it once for each, concurrently;
//   - the results are in the order the environments were given, where upstream's are in the order they finished;
//   - a failure doesn't leave the other environments running unwatched: the action waits for every environment it started, and starts none still queued once its context is done, where upstream's returns at the first failure while the others carry on (G.10-D3);
//   - a legacy bootstrap template, one without a bootstrap version, is refused, because bootstrapping with it is left to the CDK CLI;
//   - an environment's span ends when it fails, where upstream's is left open, so that a host timing it waits for an end that never comes.
//
// # Deploy
//
// [Toolkit.Deploy] deploys the selected stacks, each after the stacks it depends on, as cdk deploy does, with the stacks' deploy roles and execution roles, through a change set it prepares and, once approved, executes, or directly, or by executing a change set an earlier command prepared, so that it can deploy what either tool deployed, and either can execute a change set the other prepared.
// It builds and publishes the stacks' assets first, the template every stack aws-cdk-lib's default synthesizer writes publishes included, through the same glue and publisher as [Toolkit.PublishAssets], leaving out those published already unless forced, and uploads a template too large to pass to CloudFormation directly to the staging bucket, as cdk deploy does, so that either tool finds published what the other published (K.7); with [ExecuteChangeSetDeployment] it publishes nothing, as upstream's doesn't.
// Before a stack's changes are deployed, CDK_TOOLKIT_I5060 asks to deploy them, with the stack's diff, its nested stacks' included, in the question and the payload, as upstream's does; a host applies an approval policy with [iohost.NeedsApproval], the CDK CLI's rule for its --require-approval, since the toolkit asks whatever the policy, as upstream's does.
// The approval's diff marks no moved resources, as upstream's doesn't.
// [DeployOptions.RollbackConfiguration] gives each stack CloudFormation rollback triggers, the CloudWatch alarms that roll its deployment back when one goes into the ALARM state, as upstream's rollbackConfiguration does: nil leaves the stack's triggers as they are, a configuration with no triggers removes them, and one with triggers sets them; it is sent when a stack is created or updated, directly or by a change set, but not with the change sets of a diff or a validation, and a deployment that would otherwise change nothing isn't skipped when the stack's configuration differs.
// [DeployOptions.MigrateFile] names the resources file `cdk migrate` wrote for an app, as upstream's migrate.json: when it applies to the first selected stack's environment, that stack is first created by importing the resources the file names, through an IMPORT change set of its template without its CDKMetadata resource and its Outputs, and the file is deleted; the deployment then deploys the stack as usual, which adds them.
// With [DeployOptions.TraceLogs], each stack's CloudWatch Logs log groups are found once its deployment has started, however it ends, and reported as CDK_TOOLKIT_I5031, as upstream's traceLogs does; Deploy tails none of them, as upstream's doesn't, and [Toolkit.WatchDeploy] tails them between its deployments.
// It departs from upstream where upstream is wrong or where Go idiom differs:
//
//   - a negative stack or asset build concurrency is refused, and an asset build concurrency of zero means 1, where upstream's run never settles;
//   - an invalid rollback configuration is refused before synthesis, where upstream refuses it as it deploys each stack;
//   - the rollback configuration's monitoring time is a [time.Duration], refused unless it is a whole number of minutes, and always sent, 0 included, where upstream's is a number of minutes, sent only when given;
//   - the migrate file is the one the caller names, never migrate.json in the working directory, and one that is missing or malformed is an error, where upstream deploys as if there were none;
//   - a migration that would import nothing, through a change set that isn't executed or a hotswap without a fallback, is refused before anything changes, where upstream deletes the file though nothing was imported;
//   - the migration's import submits a copy of the template, so that the deployment that follows sees the synthesized template, where upstream strips the stack's own and, for a template that isn't published, never adds the Outputs and the CDKMetadata resource;
//   - an import into a stack that must be rolled back first removes its change set and fails with Code "ImportNeedsRollback", where upstream leaves the change set and fails with an internal error;
//   - a failure returns the stacks deployed until then beside every stack's error, where upstream rejects with the last error only;
//   - each deployed stack's environment is resolved, where upstream's is the manifest's, unknown for an environment-agnostic stack;
//   - the request to approve a stack's deployment carries the change set it will execute, a field upstream's lacks, and its diffs as a tree of the stack and its nested stacks, where upstream's are a map by name;
//   - the approval's diff of a nested stack goes through the change set the stack's change set created for it, where upstream diffs nested stacks by their templates alone;
//   - after a rollback the deployment performs first, the new change set, a hotswap's fallback's too, is approved again before it is executed, where upstream asks once, before the rollback, so that changes the approved diff didn't show are deployed unasked; a direct retry, or a hotswap the retry attempts again, isn't asked again, as upstream's isn't;
//   - a REVIEW_IN_PROGRESS stack's deployed template is empty, without a GetTemplate call, where upstream calls it, though such a stack has never been deployed; a diff of such a stack shows every resource as an addition;
//   - the deployed templates the approval diffs are read through the stack's deploy role, and for a change set once, after the skip check, where upstream reads them through the lookup role before it; a direct or hotswap deployment, asked before its skip check as upstream's is, reads them with a lookup of its own;
//   - a stack's error is "<stack name> failed: " and its cause, which errors.Is and errors.As find, such as a deployment's or a bootstrap stack's error, where upstream's is a new error named after the cause's code;
//   - the outputs file is written once, however the deployment ends, a file that can't be written is joined with the deployment's error, and two selected stacks with one name are refused before anything is deployed, where upstream writes the file after each stack, replaces the deployment's error with the file's, and writes the outputs of whichever of the two finished last;
//   - every message of a rollback the deployment performs first carries the deploy action, where upstream's work sends its own with the rollback action;
//   - a stack's span ends when it fails, and an asset's when its build or publish fails, where upstream's are left open;
//   - a replacement in a deployment with rollback disabled executes the change set approved again, with rollback enabled, where upstream removes it and executes a new one nobody approved;
//   - a stack with no resources is deleted polling at the deployment's interval, where upstream polls at the defaults;
//   - leaving out the assets published already follows each environment's cross-account rule, so that an object in another account's bucket isn't taken as published where that is forbidden, where upstream's check reads no rule.
//
// # Rollback
//
// [Toolkit.Rollback] rolls back the selected stacks, one at a time, that a failed deployment left paused, or whose rollback failed, as cdk rollback does, with the stacks' deploy roles and execution roles.
// It departs from upstream where upstream is wrong:
//
//   - a failure returns the stacks rolled back until then beside the error, where upstream returns none;
//   - each stack's environment is resolved, where upstream's is the manifest's;
//   - the polling interval is an option, where upstream always polls at its defaults;
//   - a stack's span ends when it fails, where upstream's is left open.
//
// # Destroy
//
// [Toolkit.Destroy] deletes the selected stacks, each after the stacks that depend on it, as cdk destroy does, with the stacks' deploy roles and execution roles, so that it can destroy what either tool deployed.
// It departs from upstream where upstream is wrong:
//
//   - declining the confirmation is an error of [cdkerr.KindAborted], as the CDK CLI makes it, where upstream's library returns success with no stacks;
//   - a negative concurrency is refused, where upstream's run never settles;
//   - a failure returns the stacks destroyed until then beside every stack's error, where upstream rejects with the last error only;
//   - each destroyed stack's environment is resolved, where upstream's is the manifest's, unknown for an environment-agnostic stack;
//   - only a deletion that fails is [cdkerr.KindDeployment]; an AWS error, such as a refused DeleteStack for a stack with termination protection, is returned as it is, where upstream wraps every error as a failed destroy;
//   - a stack's span ends when it fails, where upstream's is left open.
//
// # Drift
//
// [Toolkit.Drift] checks the selected stacks, one at a time, for drift, as cdk drift does, with CloudFormation's drift detection and the base credentials for each stack's environment, assuming no role, as upstream does.
// Its formatted sections carry no colour: ADR 0001's translation of coloured strings inside results into structured results, rendered separately, applied (K.5-D4).
// Every page of each stack's drift records is read, as upstream reads them since toolkit-lib 1.44.0 (K.5-D1).
// It departs from upstream where upstream is wrong, where Go idiom differs, or where an approved rule applies:
//
//   - the result is a slice of the stacks in the order they were selected, where upstream's is an object keyed by display name, and each entry carries the stack's name, its environment, resolved, and its drift records, besides upstream's counts and sections (K.5-D2, K.5-D3);
//   - a failure returns the stacks checked until then beside the error, as rollback's does, where upstream returns none (K.5-D5);
//   - a stack's error names the stack, where upstream's doesn't say which stack failed (K.5-D6);
//   - the span ends when the checks fail, where upstream's is left open (K.3-D10).
//
// # Publish assets
//
// [Toolkit.PublishAssets] builds and publishes the file assets and container images of the selected stacks' asset manifests, without deploying the stacks, as cdk publish-assets does, with each destination's role and the cross-account rule of each stack's environment, so that either tool finds published what the other published.
// It leaves out the destinations that have their assets already, unless forced, and ignores a stack's CDK v1 metadata assets, as upstream does.
// The glue between the work graph's asset nodes and the publisher is shared with deploy's asset publishing (H.5-D3).
// It departs from upstream where upstream is wrong, or where an approved rule applies:
//
//   - it runs for every caller, where upstream refuses it unless the toolkit enables the unstable feature publish-assets, since this toolkit has no list of unstable features (H.5-D2);
//   - a negative concurrency is refused, and zero means 4, where upstream's run never settles for either (I.1-D4);
//   - a failure returns the assets published until then beside every asset's error, where upstream rejects with the last error only and returns none (H.5-D4);
//   - leaving out the destinations that have their assets already follows each environment's cross-account rule, read from its toolkit stack, so that an object in another account's bucket isn't taken as published where that is forbidden, where upstream's check reads no rule and takes it as published (H.2-D5);
//   - an asset's span ends when its build or publish fails, where upstream's is left open (K.3-D10).
//
// # Validate
//
// [Toolkit.Validate] returns the selected stacks' validation report, as cdk validate does: the app's own report and the stacks' annotations, which synth and deploy enforce, here returned rather than failing the action, and, unless [ValidateOptions] says Offline, CloudFormation's early validation of each stack.
// The zero options validate online, as upstream's default does, so Validate with no options reaches AWS, and creates and deletes a change set in every selected stack's account, through its deploy role (M.10-D1).
// An app writes its validation report despite errors only when it is synthesized with the context value @aws-cdk/core:failSynthOnValidationErrors false, which the CLI sets for cdk validate and a caller sets in its source's context.
//
// Online validation creates a change set for each stack, publishing its template first, as deploy does (M.10-D5); it never executes the change set, and deletes it again, with the stack it created, as upstream's validation does, keeping a stack that existed before in any state (M.10-D3).
// The change set's preparation is shared with the diff's change set, [Toolkit.Diff] (M.10-D2).
// An error in one stack's online validation is a warning, CDK_TOOLKIT_W9602, and the next stack is validated, as upstream's is.
// It departs from upstream where upstream is wrong:
//
//   - the change set gets the parameters a deployment would send, every deployed value kept and the template's defaults for the rest, where upstream's gets the defaults alone, so that an existing stack is validated with its defaults, and one with a parameter without a default can't be validated online at all (M.10-D4);
//   - an error from the host while a stack is validated online fails the action, as in every other action, where upstream's becomes CDK_TOOLKIT_W9602, sent to the same host (M.10-D7);
//   - a template too large to pass directly, of a stack without a template asset, is uploaded to the staging bucket before the change set is created, where upstream adds it to an asset manifest it discards, so that the change set names an object never uploaded and the stack can't be validated online;
//   - a violation's template path is the stack's template file, where upstream's is "<stack name>.template.json", which names no file for a stack in a stage (M.10-D8).
//
// It departs from upstream where Go idiom differs: cancelling the context stops the action with an error and no result, after deleting the change set in progress, where upstream can't be cancelled, and a report cut short would conclude in a success it hasn't established (M.10-D6).
//
// # Import
//
// [Toolkit.Import] imports existing resources into a stack, in place of the resources its synthesized template adds to the deployed one, as cdk import does: toolkit-lib ships the importer but no action for it, so the action follows the CDK CLI's command over toolkit-lib's importer.
// Each resource's identifier comes from [ImportOptions.Mapping], the CLI's --resource-mapping read by the caller, or from the host: CDK_TOOLKIT_I3100 confirms an identifier the template gives, and CDK_TOOLKIT_I3110 asks for each property of one it doesn't, so that a host that answers no requests imports the resources whose identifiers the template gives and skips the rest.
// The import is an IMPORT change set of the deployed template with the resources added, executed without asking, as [DeployOptions.MigrateFile]'s import is; resources the stack changes otherwise are left to a deployment, after CDK_TOOLKIT_I7010 confirms the import, unless [ImportOptions.Force] is set.
// It departs from the CLI's command where the command reads a file or a terminal:
//
//   - the mapping is data, so there is no InvalidResourceMapping, and its identifiers' properties are shown sorted by name, where the CLI shows them in its file's order;
//   - no terminal is needed, where the CLI requires a mapping when its output isn't a terminal (ResourceMappingRequired), since the host answers the requests;
//   - RecordOnly returns the mapping in the result, where the CLI writes it to a file;
//   - it never deploys after the import, where the CLI offers to, since the deployment is the caller's, and the result names what a deployment would change;
//   - a change set that isn't executed, or a hotswap without a fallback, is refused, as for a migration, where the CLI would report a success that imported nothing.
//
// # Orphan
//
// [Toolkit.Orphan] detaches the resources under construct paths from their stack without deleting them, as cdk orphan does, a feature upstream marks unstable, in up to three change-set deployments of the stack's deployed template: one that resolves the resources' attributes through temporary outputs, one that sets Retain on them and replaces every reference to them with its value, and one that removes them.
// Nothing is removed until the second deployment has set Retain and succeeded, and no step starts once one has failed, as upstream orders them.
// Each step is a change-set deployment as deploy makes one (M.5-D2), so a failed step rolls back, and its error carries the deployment's diagnosis.
//
// What a failure leaves, which upstream doesn't say:
//
//   - a failed step 1 or step 2 rolls the stack back to what it was before that step, which after step 1 holds at most step 1's temporary outputs, CdkOrphan<logical ID><attribute>, until the next deployment of the app removes them;
//   - a failed step 3 leaves the resources in the stack, retained and decoupled; running the action again completes it, since its plan finds them, and step 1 finds nothing left to resolve;
//   - a cancellation stops the action before the next step starts, with the stack as the last finished step left it.
//
// It fixes upstream defects, as the owner approved (#97):
//
//   - a stack whose creation failed, ROLLBACK_COMPLETE or ROLLBACK_FAILED, is refused after the plan, before CDK_TOOLKIT_I8810 and before anything changes, since there is nothing to orphan, where upstream's first step deletes it and creates it afresh from the deployed template, as every deployment does (M.5-D4);
//   - each step sends the parameters the template it deploys declares, each keeping its deployed value, where upstream's are those the app's template declares, so a parameter only the deployed template declares takes its default, updating what reads it, and one only the app's declares makes the step fail (M.5-D3);
//   - a resolved value written into an Fn::Sub string is written as it is, where upstream's is read as a JavaScript replacement pattern, so "$&", "$$", "$`" and "$'" in it are substituted (M.5-D5);
//   - a construct path names the resource at the path itself as well as those below it, and paths that overlap list each resource once, where upstream's names only those below it, so an L1 construct's path matches nothing, and lists a resource once for each path (M.5-D6).
//
// It departs from upstream where Go idiom differs, or where an approved rule applies:
//
//   - the result names the stack, the resources orphaned and the mapping an import of them needs, where upstream's returns nothing and writes the mapping into its final message only (M.5-D1);
//   - it runs for every caller, where upstream refuses it unless the toolkit enables the unstable feature orphan, since this toolkit has no list of unstable features (K.1-D6);
//   - [OrphanOptions] has no toolkit stack name option, where upstream's has one that deployStack never reads, so that upstream's steps always read the toolkit's bootstrap stack, as these do, named by [Options.ToolkitStackName];
//   - the role option is documented as CloudFormation's execution role, which is what upstream passes it as, where upstream documents it as a role to assume (M.5-D7);
//   - a step's error is "orphan step <n>: " and its cause, which errors.As finds, such as the deployment's error and its diagnosis (M.5-D9);
//   - cancelling the context stops the action between steps, and once step 3 has finished the result is returned beside the error, where upstream can't be cancelled (M.5-D9);
//   - an attribute named by anything but a string, such as Fn::GetAtt's dynamic form, isn't resolved.
//
// # Refactor
//
// [Toolkit.Refactor] moves the resources that moved to another stack or were renamed in the app between the deployed stacks, with CloudFormation's stack refactors, so that they aren't replaced, as cdk refactor does, a feature upstream marks unstable.
// It goes through the app's environments one at a time: it shows the moves it finds, as CDK_TOOLKIT_I8900, asks CDK_TOOLKIT_I8910 to make them, makes them, and deploys the stacks it changed.
// [DiffOptions.IncludeMoves] shows the same moves in a diff, but leaves out the resources that changed besides, where a refactor fails for them: deploy such changes first, or after.
//
//   - [RefactorOptions.DryRun] stops once the moves are shown, before anything is uploaded or asked.
//   - Resources that are the same can't be told apart when more than one of them moved; [RefactorOptions.Overrides] says where each went, and without them the environment is left as it is, its ambiguous moves in the result and in CDK_TOOLKIT_I8900.
//   - A resource that moves out of a stack the app no longer has is found when [RefactorOptions.AdditionalStackNames] names the stack.
//   - Every stack must be deployed already, since the bootstrap stack's deploy role can't read all that CloudFormation needs to create one, and the bootstrap stack must have version 28 or later, whose deploy role may refactor.
//
// CloudFormation refuses a refactor that would leave a stack without resources, or that moves a resource of a type it doesn't support, and the environment's error gives its reason.
//
// It fixes these upstream defects:
//
//   - only the stacks an environment's refactor changed are deployed after it, where upstream deploys every stack of the app, those of environments not yet refactored included;
//   - they are deployed from the cloud assembly the refactor was found in, where upstream synthesizes the app again while it still holds the output directory's lock, which fails for an app with a fixed one, such as cdk.out, once its resources have moved;
//   - the environments' errors are returned, joined, each naming its environment, and a declined confirmation is one of them, where upstream only sends messages and succeeds;
//   - the stacks' templates are built, and uploaded when they are large, only once the refactor is to be made, where upstream's dry run uploads them, and fails for them in an environment that isn't bootstrapped;
//   - an environment-agnostic stack's deploy role is used, where upstream uses the base credentials;
//   - the waits last as long as the context allows and end at every status CloudFormation doesn't move on from, where upstream's stop after 10 minutes, and a failed execution's message names its execution status, where upstream's names the creation's;
//   - a template's size is measured in bytes, as CloudFormation measures it;
//   - the selected stacks' validation findings are checked before anything else, where upstream checks them only in the deployment that finishes the refactor, which refuses a stack with an error once its resources have moved.
//
// It departs from upstream where Go idiom differs, or where another action's rule applies:
//
//   - the result says what was found and done in each environment, where upstream's returns nothing;
//   - it runs for every caller, where upstream refuses it unless the toolkit enables the unstable feature refactor, since this toolkit has no list of unstable features;
//   - CDK_TOOLKIT_I8910 is asked whatever standard output is, and defaults to yes, where upstream asks it only when standard output is a terminal, since the library reads nothing of the process's and the host decides who answers;
//   - the overrides are data, checked before synthesis as the CDK CLI checks its override file;
//   - its messages carry no colour.
//
// # Diff
//
// [Toolkit.Diff] diffs each selected stack's new template against its deployed one, with its CDK-managed nested stacks', or against a template file, as cdk diff does: with a change set CloudFormation computes and the toolkit deletes again, falling back to the templates alone when it can't be created, or with the templates alone, or against a local file, without reaching AWS (J.6-D1).
// The change set is created as a deployment's would be, through the stack's deploy role, after its templates are published as its asset manifests publish them, and the change sets CloudFormation creates for its nested stacks are used for theirs; its preparation is shared with online validation's (M.10-D2).
// The diffs are rendered by cfndiff's Format and FormatSecurity, without colour, as every toolkit message is; a host that wants colour renders the payload's diffs itself (J.6-D11).
// The diffs in the result and the payloads encode as JSON, with encoding/json or encoding/json/v2, as cfndiff's TemplateDiff says, so that a host can forward them.
// Each stack's entry lists the destructive changes of the diffs shown, its nested stacks' included: the resources they replace, may replace, destroy or orphan, without the AWS::CDK::Metadata resource, as upstream's do, and so does the deploy approval's payload (CDK_TOOLKIT_I5060).
// With [DiffOptions.IncludeMoves], each added or removed resource that is one end of a move between the deployed stacks and the selected ones, as upstream's refactor command detects moves, carries the move, which the text shows as "(OR move from <stack>.<logical ID> via refactoring)" or "(OR move to …)"; nested stacks get their root's moves, which never name them, as upstream's do.
// The deployed stacks are listed and read with the base credentials of each environment and no role, as upstream's are, so the diff fails for an environment those credentials aren't for, as it does for any other failure to detect the moves.
// It departs from upstream where upstream is wrong, or where Go idiom differs (#76):
//
//   - the result, and the payloads, hold the diffs as a tree of each stack and its nested stacks, in selection order, where upstream's is one map by name, in which names collide (J.6-D2);
//   - each nested stack's diff is computed and shown for itself, where upstream caches diffs by name, so two undeployed nested stacks with one logical ID under different parents both show the first one's (J.6-D3);
//   - only the CheckBootstrapVersion rule is hidden from a diff that isn't strict, where upstream hides every change to Rules beside it, so that cdk diff omits a changed rule and counts the stack as unchanged (J.6-D4);
//   - the re-diff that hides likely mangled characters keeps the import marking, and the diffs returned are those shown, where upstream's re-diff drops the import, and its result keeps the unfiltered, unmangled diff (J.6-D5);
//   - the change set is cleaned up as a deployment's is, so that a REVIEW_IN_PROGRESS stack holding change sets someone prepared is kept, where upstream deletes it with them (J.6-D7);
//   - the change sets CloudFormation created for nested stacks are described before the stack's change set is deleted, since deleting it deletes them, where upstream deletes it first, so that its nested descriptions race the deletion and can find them gone (J.6-D13);
//   - the change set gets the parameters a deployment with the same [StackParameters] would send, deployed values kept by default, where upstream's gets the template's defaults, so that a parameter deployed with another value shows as changing back, and one without a default makes the change set fail (J.6-D8);
//   - FormattedDiff.Security is the security diff, empty without security changes, where upstream's is the whole diff (J.6-D10);
//   - the span ends when the diff fails, where upstream's is left open (K.3-D10);
//   - a cancelled context stops the diff, after deleting the change set in progress, where upstream can't be cancelled, and a change set cut short by the cancellation doesn't fall back to the templates; one CloudFormation is still computing is left, with a warning naming it, as the Cancellation section says;
//   - a change set that can't be deleted is a warning naming what is left, as a deployment's is, where upstream's error is hidden by the fallback to the templates;
//   - with IncludeMoves, an environment-agnostic stack's moves are found, by its resolved environment, where upstream looks them up by the manifest's environment, which is never the one they are found in;
//   - with IncludeMoves, a resource's location is its stack's CloudFormation name and its logical ID, as the moves name it, where upstream's uses the display name, so that a stack in a stage or with its own stack name never has its moves marked; the header still shows the display name.
//
// A stack without a template asset whose template is too large to pass directly has it uploaded to the staging bucket before its change set is created, as a deployment's is, and so does online validation's, where upstream adds it to an asset manifest it discards, so that the change set names an object never uploaded, fails, and the diff falls back to the templates.
// [DiffOptions.MigrateFile] diffs a migration, as upstream's diff of migrate.json does: when the file applies to the first selected stack's environment, that stack's template is diffed without its CDKMetadata resource and its Outputs, as the migration submits it, every changed resource is marked as an import, with the note that parameters and rules created during migration don't affect resource configuration, and the change set is an IMPORT of the resources the file names.
// It departs from upstream's in three places:
//
//   - the migrate file is the one the caller names, never migrate.json in the working directory, and one that is missing or malformed is an error, unless the diff is against a local file, which ignores it;
//   - the file applies to the first selected stack alone, the one a deployment migrates, where upstream's applies it to every selected stack in its environment, whose change sets then name resources their templates don't have;
//   - the IMPORT change set leaves out nested stacks, as a deployment's import does, where upstream's includes them.
//
// # Hotswap
//
// [HotswapDeployment] deploys a stack's changes by updating the affected resources through their own APIs instead of through CloudFormation, as cdk deploy --hotswap and --hotswap-fallback do, for development only: the stack drifts from its template until a deployment through CloudFormation with --revert-drift reconciles it.
// The stack's synthesized template is diffed against the templates deployed, nested stacks' included, or against the CDK CLI's hotswap template cache in the assembly's directory when a hotswap deployed last, which it reads and writes as the CLI does, so that either tool picks up where the other left off (M.1-D8).
// A Lambda function's changed Code, Environment or Description is updated through Lambda, each update waited for, for at most 600 s, until the function has finished updating; a version referring to the function is then published, and each alias referring to such a version updated to it.
// An S3 bucket deployment's change is applied by invoking its handler with the event CloudFormation would send, and a change to an IAM policy used only by bucket deployments' handlers is ignored.
// Changed resources of the types upstream hotswaps through Cloud Control are updated by a JSON patch of their changed properties, except their create-only ones; changed outputs, resources created, deleted or retyped, and resources of other types can't be hotswapped.
// An ECS task definition's changed ContainerDefinitions are registered as a new revision, and each ECS service that refers to it is updated to the revision with a forced new deployment and waited for until it is stable, as [HotswapDeployment]'s ECS properties set.
// An AppSync resolver's, function's or schema's changed mapping templates, code or definition, inline or in S3, and an API key's expiry are updated through AppSync, and a schema's creation waited for.
// A CodeBuild project's changed Source, Environment or SourceVersion is updated through CodeBuild.
// The template's values are decoded into the services' typed inputs, matched by name ignoring case, and a value whose type doesn't fit fails its update before it is sent.
// With a fallback, any change that can't be hotswapped deploys the stack through the fallback instead; without one, such changes are listed, skipped and left undeployed, and the synthesized templates are written to the cache all the same, as upstream writes them (M.1-D9).
// The deployment is the HOTSWAP span, CDK_TOOLKIT_I5400 to CDK_TOOLKIT_I5410, with the plan in CDK_TOOLKIT_I5401, and CDK_TOOLKIT_I5402 and CDK_TOOLKIT_I5403 around each update.
// A wait that times out, or whose resource reports a failed update, fails the stack with Code "HotswapWaiterFailed".
//
// It departs from upstream where upstream is wrong:
//
//   - each Cloud Control update is waited for until it succeeds, bounded only by the context, and one that fails or is cancelled fails the stack with Code "HotswapFailed", where upstream reports success once the update is accepted, and never reports one that fails (M.1-D6);
//   - each update's calls carry its own user agent, cdk-hotswap/success-<service>, where upstream adds it to the client every update shares, so that updates running at once carry each other's (M.1-D12);
//   - every update runs to its end before the stack fails, where upstream fails at the first error while the others carry on unwatched;
//   - the HOTSWAP span ends, with the error, when the deployment fails before applying any update, such as on a template expression that can't be evaluated, where upstream leaves it open;
//   - a Lambda function whose update failed, or an ECS service that is missing, draining or inactive, fails the stack with Code "HotswapWaiterFailed", where upstream's error has no code and its message is the waiter's result as JSON;
//   - an ECS task definition whose family can't be found, in the template or among the deployed resources, can't be hotswapped, so fall-back mode deploys it through CloudFormation, where upstream fails the stack with a TypeError.
//
// A deployment through CloudFormation deletes the cache only once a change set is executed, or a direct deployment changes the stack, where upstream deletes it when the deployment starts, before approval (G.6-D5).
// So after a hotswap is reverted in the app, a deployment whose change set is empty keeps the cache, since the resources are still as the hotswap left them, and the next deployment isn't skipped either, until one deploys through CloudFormation with --revert-drift or changes the stack.
//
// Cancelling the context stops the waits, and the deployment, with no cache written and no fallback started; an update already sent goes on.
//
// # Watch
//
// [Toolkit.WatchSynth] synthesizes an app again each time one of its files changes, [Toolkit.WatchDeploy] deploys it again, and [Toolkit.WatchValidate] validates it again, until the context is done, as cdk watch does.
// It produces the assembly once, which gives the output directory to ignore and is the first run's, then observes the watch directory: each file and directory found is CDK_TOOLKIT_I5311, CDK_TOOLKIT_I5314 starts the first run, and each change after that is CDK_TOOLKIT_I5312 and a run.
// A change while a run is in progress is CDK_TOOLKIT_I5313, and however many arrive, one more run follows the one in progress, after CDK_TOOLKIT_I5315; each run after the first produces the assembly again from the source.
// A run that fails is sent as an error message of the watch action, with no code, and the watch goes on, so that an app broken mid-edit is synthesized, deployed or validated again on the next save; a failed deployment's message is its error, which carries a failed stack's diagnosis.
// WatchDeploy deploys as [Toolkit.Deploy] does, its messages carrying the watch action, by a hotswap without a fallback unless its options name another method, and each stack's CloudFormation calls carry the user agent cdk-watch/hotswap-on, or cdk-watch/hotswap-off for another method.
// With TraceLogs, one log monitor tails the CloudWatch Logs log groups of the stacks deployed while the watch waits for a change: it is stopped before each batch of deployments, each stack deployed adds its log groups, as [DeployOptions.TraceLogs] finds them, and it is started again after the batch, and stopped once more when the watch is over, as upstream's is; the monitor's rules are in internal/logsmonitor.
// CDK_TOOLKIT_I5310 gives the settings: the directory, the include patterns, and the exclude patterns, the options' or the defaults, followed by those always ignored.
//
// The patterns are picomatch's globs with its dot option, as upstream's are, matched against paths relative to the watch directory, braces expanded; a pattern without "*", "?" or "[" names a directory and everything under it.
// The watch directory is observed through the operating system's notifications, each directory the patterns keep watched on its own, and directories added and removed followed; on macOS every file and directory watched takes a file descriptor, so a large tree wants its excludes.
// Changes are reported as chokidar reports them to upstream: a file written changes once per 50 milliseconds at most, and a file removed and written again within 100 milliseconds, as an editor's atomic save does, is one change.
//
// It departs from upstream in seven places:
//
//   - the action blocks until its context is done, and returns its error, where upstream returns a watcher at once, to be disposed; cancelling the context also stops the run in progress, as it stops any action, where upstream's dispose waits for the run to finish;
//   - a pattern with an extglob, such as "!(test)/**", is refused with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] naming the pattern, before anything is produced, where picomatch matches it;
//   - an empty Exclude means the defaults, and NoDefaultExcludes means none, where upstream tells a missing list from an empty one; and the options' lists are copied, where upstream appends to the caller's own;
//   - a host's error ends the watch with that error, as it ends any action, where upstream reports it as a failed run and goes on;
//   - a change to a file's mode alone is no change, where chokidar reports one for a file not read since it was last written;
//   - a file added to a directory already watched is reported 100 milliseconds later, if it is still there, so that an editor's temporary file, written and renamed over the file it saves, is never reported, where chokidar reports what it finds when it next reads the directory;
//   - symbolic links are reported as files and not followed, where chokidar follows them.
//
// No goroutine the watch starts outlives it, as the toolkit's Cancellation section says.
package toolkit
