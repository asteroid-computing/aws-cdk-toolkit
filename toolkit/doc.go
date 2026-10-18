// Package toolkit synthesizes, diffs, deploys and destroys AWS CDK apps: a Go port of @aws-cdk/toolkit-lib.
//
// The package is being built: [Toolkit.Synth] and [Toolkit.List] are its first actions.
// Its design, and how it maps upstream's TypeScript API into Go, are recorded in docs/getting-started/adr-0001-port-toolkit-lib-to-go.md.
//
// # Toolkit
//
// A [Toolkit] runs actions on the cloud assemblies a [Source] produces.
// [New] makes one; its [Options] choose the host that receives the toolkit's messages, whether their text keeps emojis and colour, and how the toolkit reaches AWS.
// The toolkit reaches AWS only when an action needs it, such as to give a CDK app its default account or to look up context, and then keeps that access for its life.
//
// Upstream's other toolkit options arrive with the actions that use them.
// Its plugin host is not ported: credential and context-provider plugins will be options of their own.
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
//   - Cancelling an action's context stops the action, and its cleanup, such as releasing locks and removing temporary directories, still runs.
//
// # Context
//
// A [ContextStore] holds the context an app is synthesized with, including the values context lookups find.
// [AppContext] keeps it as the CLI does, in an app directory's cdk.json and cdk.context.json, and writes cdk.context.json byte for byte as the TypeScript CLI writes it, so the two can take turns on one app without needless changes to the file.
// It differs from upstream's CdkAppMultiContext in one way: it reads the user's ~/.cdk.json only when the caller names the file, because the library never reads process globals such as the home directory.
// [FileContext] writes a final newline, which upstream's does not, so that every file this package writes has the same form.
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
// The CloudTrail sweep and the resource investigations, upstream's additional diagnostic context, are not ported yet.
//
// It departs from upstream in these places:
//
//   - a zero Concurrency means 10, upstream's default, since Go can't tell an unset field from zero, where upstream's explicit 0 fails after synthesis (M.9-D4);
//   - a negative Concurrency is refused before synthesis, where upstream fails after it (M.9-D5);
//   - when a stack's environment can't be accessed, no further stack is started, those started finish, and the stacks diagnosed are returned beside the errors, joined, where upstream rejects with the first error while the other stacks run on and their results are lost; a cancelled context does the same, and a diagnosis that finishes once the context is done is neither sent nor returned (M.9-D7);
//   - the result's diagnoses keep the error that stopped a diagnosis, beside its message (M.9-D1).
//
// It fixes an upstream defect, as the owner approved: the bootstrap stack whose version a diagnosis reads, for its warning when DescribeEvents is denied, is the toolkit's [Options.ToolkitStackName], as upstream's deploy, rollback, bootstrap and destroy name it, and DiagnoseOptions has no name of its own, where upstream's diagnose ignores the toolkit's toolkitStackName and reads CDKToolkit unless each call repeats the name in its own option (M.9-D3, #101).
package toolkit
