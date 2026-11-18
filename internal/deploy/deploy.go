// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package deploy deploys, destroys and rolls back one stack at a time, as upstream's api/deployments does (EG-2).
//
// It has the rules for what a deployment sends CloudFormation besides the template (G.5): the stack's parameters, resolved from the values given, the deployed values and the template's defaults; its tags; its notification ARNs; its capabilities; and whether its termination protection changes.
//
// Four of upstream's defects there are fixed:
//
//   - parameters that a deployment doesn't set keep their deployed values, as upstream documents and as the CDK CLI behaves, where upstream's library sets them to the template's defaults (G.5-D2); see [StackParameters];
//   - a parameter key such as "Stack:Param:x" is split at its first colon only, so that CloudFormation rejects the parameter "Param:x" by name, where upstream drops the ":x" and sets "Param" (G.5-D5);
//   - an SNS topic ARN in any partition is accepted, where upstream accepts only "aws" (G.5-D6);
//   - a template's default that isn't a string, such as the number 5, is compared with the deployed value as JavaScript's String() writes it, where upstream compares the number with a string and always finds a change (G.5-D7).
//
// # Change-set deployment
//
// Upstream's deployStack deploys a stack in one call, with a method switch, and its deploy action calls it twice: once to prepare a change set, and again, after approval, to execute it.
// Here the deployment is steps on a handle (G.1-D1), which K.3's deploy action runs in upstream's order:
//
//  1. [Lookup] looks the stack up, deleting it first if its creation failed;
//  2. the caller resolves the parameters against the stack Lookup returned, asks [CanSkip] whether the deployment would change nothing (G.6), and only if it would builds the template body and publishes it if it was uploaded (F.3);
//  3. [Prepare] creates the change set, waits for it and has it diagnosed, returning a [ChangeSet];
//  4. after approval, [ChangeSet.Execute] executes it, monitors the deployment and waits for it; on any other way out, [ChangeSet.Cleanup] removes it.
//
// [DescribeExisting] is the handle for a change set an earlier command prepared, as for the CLI's --method=execute-change-set.
// Lookup is a step of its own, though G.1-D1 put it in Prepare, because the parameters, the skip decision and the template body all depend on the stack as it is after a failed creation is cleaned up (G.1-D1, amended).
//
// Every request mirrors upstream's, field for field, as do the messages; the change set's name is the CLI's, [DefaultChangeSetName], and the express-mode and rollback checks are upstream's.
// Every wait is bounded by its context rather than a timeout, so upstream's ChangeSetTimeout can't happen (G.1-D10).
//
// Upstream's defects here that are fixed:
//
//   - rollback has three states, [Rollback], so that an express deployment can turn rollback on explicitly, and an express deployment with the default is diagnosed as one that didn't roll back, where upstream tells the diagnoser it did (G.1-D4);
//   - an old change set of the same name that fails to delete fails the deployment with its reason, where upstream counts it as gone and then fails to create the new one (G.1-D5);
//   - Execute executes the change set Prepare created, by its ARN, where upstream finds it again by name and executes whichever change set another deployment has put there meanwhile (G.1-D6);
//   - termination protection is set when the change set is executed, where upstream sets it when it creates the change set, which protects the empty stack of a new one, so that declining fails to clean it up, and changes the stack under --no-execute (G.1-D7);
//   - a change set left unexecuted, because it failed, because the deployment was cancelled, or because the caller stopped, is deleted, with the stack it created when that holds no other change sets, where upstream cleans up only after a declined approval, and then deletes any REVIEW_IN_PROGRESS stack (G.1-D8); one cancelled while CloudFormation is still computing it can't be deleted, and Prepare warns that it is left;
//   - a stack being deleted is waited for and then created, where upstream treats it as one to update, which CloudFormation refuses (G.1-D9).
//
// A stack that describes assets in its metadata, as CDK v1 apps do, is refused, because publishing those assets isn't ported; the CDK CLI deploys it (EE-3).
//
// Deleting a stack whose creation failed still happens before approval, as upstream's does, since no change set can be created on it.
// A replacement is looked for among the stack's own resources only, as upstream does: one inside a nested stack doesn't ask for a rollback first.
//
// # Validation change set
//
// [ValidationChangeSet] creates the change set of the validate action's online validation, which is never executed, and returns its diagnosis, as upstream's createValidationChangeSet does (M.10).
// Its request is upstream's, field for field, and its cleanup is upstream's validation cleanup, not [ChangeSet.Cleanup]: it deletes the change set, and the stack only when no stack existed before, in any state, each failure a warning (M.10-D3).
// What it reads of the stack before creating the change set, whether it exists for an UPDATE and whether it existed at all, is the part of upstream's prepareChangeSetEnv that J.6's diff change set shares (M.10-D2); the rest of that preparation, the roles, the template's publishing and its body, is the toolkit's, which the caller passes in [Target] and [StackInputs].
//
// # Diff change set
//
// [DiffChangeSet] creates the change set of the diff action, which is never executed, and returns its description, as upstream's createDiffChangeSet does (J.6-D7); falling back to a template diff when it fails is the caller's.
// Its request is upstream's, field for field, and it reads the stack as the validation change set does; [Prepare] isn't reused, since its messages, description, client token, notification ARNs and deployment config are a deployment's.
// It returns the change set for the caller to delete once it has described the change sets CloudFormation created for the stack's nested stacks, which deleting it deletes.
// Its cleanup is a deployment's, [ChangeSet.Cleanup], so that a REVIEW_IN_PROGRESS stack is deleted only when no change sets are left on it, where upstream deletes the stack whenever it didn't count as existing, with any change sets someone prepared on it (J.6-D7).
//
// # Skipping unchanged deployments
//
// [CanSkip] makes upstream's checks, in its order and with its messages, before anything is prepared, so that an unchanged deployment makes no change to the stack, not even an empty change set.
// Upstream's defects there that are fixed:
//
//   - a change-set deployment is skipped, where upstream prepares every change set with execute false, which its skip check refuses, so cdk deploy never skips one, and a stack with nested stacks, whose change set always shows them changed, goes through approval and an update every time (G.6-D2);
//   - notification ARNs left alone aren't compared, so a stack whose topics are managed elsewhere can be skipped (G.6-D3);
//   - a REVIEW_IN_PROGRESS stack counts as none (G.6-D4).
//
// The CDK CLI's hotswap template cache is read and written here, exactly as the CLI reads and writes it, so that the two can share an assembly directory (M.1-D8): [CanSkip] refuses to skip a deployment whose template differs from the cache's, upstream's last check, [ReadHotswapCache] and [WriteHotswapCache] are internal/hotswap's, and [InvalidateHotswapCache] deletes the cache when a deployment executed a change set or deployed directly, where upstream deletes it when a deployment starts, before approval (G.6-D5).
//
// # Direct deployment
//
// [Direct] deploys a stack without a change set, by CreateStack or UpdateStack, as upstream's direct method does (G.2): it is the step after Lookup that takes the place of Prepare and Execute, and shares their inputs, [StackInputs], and their monitoring and diagnosis.
// Upstream's defects there that are fixed:
//
//   - a stack paused in a failed state, which CloudFormation updates only with rollback disabled, needs a rollback first when the deployment would roll back, as on the change-set path, where upstream sends UpdateStack and fails (G.2-D2);
//   - an empty REVIEW_IN_PROGRESS stack is deleted and then created, and one holding change sets is refused, naming them, where upstream sends CreateStack, which CloudFormation refuses (G.2-D3);
//   - the events of a stack Direct creates are all reported, where upstream reports those from its local clock's start time, which skew can lose (G.2-D5); an update still reads from the local clock, as upstream's does.
//
// Refusing an import with the direct method belongs to the importer, G.13, which can refuse before anything changes, where upstream refuses after deleting a failed stack and publishing assets (G.2-D4).
//
// # Rollback
//
// [RollbackStack] rolls back a stack a failed deployment left paused, or whose rollback failed, as upstream's rollbackStack does (G.7); it is a step of its own, since Lookup would delete a stack that failed creation and Target's wait counts a rolled-back creation as a failure (G.7-D1).
// A forced rollback sends ContinueUpdateRollback's ForceRollback, as upstream does, so that CloudFormation picks the resources to skip, nested stacks' included, and reports what it skipped from the rollback's events.
// Upstream's defects there that are fixed:
//
//   - a rollback succeeds only when the stack ends rolled back, where upstream counts one the event monitor saw no failure of as a success, whatever status the stack ends in, so that a missed event turns a failed rollback into a success (G.7-D2);
//   - the events are read from before the request, where upstream reads them from after it returns, losing the first (G.7-D3);
//   - a forced rollback that skipped nothing and still failed stops with its error, where upstream repeats it nine more times (G.7-D4, as revised);
//   - resources named to orphan on a stack that must be rolled back first are skipped when that rollback fails, where upstream ignores them (G.7-D5);
//   - a stack that doesn't exist is reported as not rollbackable, where upstream fails (G.7-D6).
//
// # Destroy
//
// [Destroy] deletes one stack and waits for it, as upstream's destroyStack does (G.8): it looks the stack up itself, since nothing happens between the lookup and the deletion, and has no diagnoser, as upstream's has none.
// The destroy action, which orders the stacks with I.1's work graph, resolves the roles and asks for confirmation, is toolkit's (G.8-D1).
// Upstream's defect there that is fixed: only a deletion that fails is a deployment error, with upstream's message and code, where upstream wraps every error as one, so that a refused request, such as for a stack with termination protection, loses its cause, and a cancelled wait would be reported as a failed deletion (G.8-D3).
//
// # Outputs
//
// [OutputsFile] writes the outputs of the stacks a deployment deploys in the format of upstream's outputs file, which the CDK CLI, the integ-runner and scripts read, and [OutputsText] is the text of the message that lists them (G.11).
// The format is upstream's: an object of CloudFormation stack names to objects of output keys to values, as JSON.stringify writes it with two-space indentation, and a final newline.
// What changes is when the file is written, in what order, and what happens when it can't be; these fixes of upstream's defects take effect when K.3's deploy action wires the file in:
//
//   - the file is written once, when the deployment returns, however it returns, where upstream writes it after each stack that gets far enough, so that stacks finishing together write it at the same time, and a deployment that fails early leaves an earlier run's file (G.11-D3);
//   - a file that can't be written doesn't hide the deployment's error: the two are joined, the deployment's first, where upstream's write error replaces it (G.11-D4);
//   - stacks and their outputs are in the order of their names and keys, where upstream's are in the order the stacks finished, so the same deployment writes the same bytes (G.11-D5);
//   - two selected stacks with one name fail the deployment before anything is deployed, when a file is asked for, where upstream writes the outputs of whichever finished last (G.11-D6).
//
// # Cancellation
//
// The steps keep the promise toolkit's package documentation makes for a cancelled action (G.10), by these rules, which the other engine packages follow too:
//
//   - every wait's error wraps its context's and names what it waited for, and a stack's wait says the status it last read, since the operation goes on in CloudFormation (G.10-D1, G.10-D2);
//   - a request that starts an operation, CreateChangeSet, ExecuteChangeSet, CreateStack, UpdateStack, DeleteStack, RollbackStack or ContinueUpdateRollback, is sent under [context.WithoutCancel] once the context is checked, and a termination protection change goes with the request after it as one unit, so that the caller always knows whether the operation started (G.10-D4);
//   - once [Prepare] has created a change set, every way out of it that returns none deletes it, unless NoExecute keeps it, and once it returns one, the caller defers [ChangeSet.Cleanup], which does nothing once the change set was executed;
//   - cleanup, and the monitor's last read of the events, run under [context.WithoutCancel]; diagnosis isn't cleanup, and runs under the context;
//   - a change set CloudFormation is still computing can't be deleted, so it is left, with a warning (G.10-D5).
package deploy
