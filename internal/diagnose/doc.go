// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package diagnose explains why a deployment failed, or why a change set failed to be created, as upstream's api/diagnosing does, and describes change sets, as its api/change-sets does (EG-2, G.9).
//
// A [Diagnoser] finds the problem from a deployment's resource errors ([Diagnoser.FromErrors]), from a change set ([Diagnoser.ChangeSet]), or from a stack's current state ([Diagnoser.FromFresh]).
// A failed change set is diagnosed in upstream's order: one that failed for having no changes is no problem; early validation reads the failed events with DescribeEvents; a nested change set's failure is found among the parent's changes and diagnosed in turn; a failed automatic import has its resources read from the reason; otherwise DescribeEvents, then the change set's failed hooks, then the reason itself.
// Each problem is traced to the construct that defines it by a [SourceTracer], such as [NewStackTracer].
//
// As upstream, diagnosing never fails: an error while diagnosing gives a [Diagnosis] of kind [ErrorDiagnosing], which keeps the error, so that [Diagnosis.Err] wraps it and a cancelled context still satisfies errors.Is (G.9-D1).
// [Diagnosis.Err] gives the error upstream's throwOnError throws, a [cdkerr.Error] of Kind [cdkerr.KindDeployment] whose message is the diagnosis formatted by [Format], byte for byte upstream's, and which carries the diagnosis itself as [cdkerr.Error.Diagnosis], where upstream's carries only the text (G.9-D2).
//
// A [Describer] waits for a change set to settle and describes it, with IncludePropertyValues and every page of its changes; when CloudFormation says it left data out of that description, or the description would hide a difference between the templates the change set goes from and to, which the describer requires, it describes the change set again without property values and puts back what was dropped.
// The describer and the diagnoser use each other, which is why they share this package: the describer asks the diagnoser whether a change set can be executed, and the diagnoser describes nested change sets, without property values, since it needs only which resources change.
//
// The CloudTrail sweep and the resource investigations are G.12's, and the diagnose action and its messages M.9's (G.9-D3).
//
// Upstream's defects fixed (G.9-D4):
//
//   - [Diagnoser.FromFresh] reads every page of the stack's change sets, and passes over those that failed for having no changes, where upstream reads one page and takes the first failed change set, so that a change set with no changes hides one that failed;
//   - the change set's hook results are read page by page, where upstream reads one page;
//   - tracing a nested stack's own problem leaves its path whole, where upstream's tracer shortens the list of nested stacks it is given, which the problem shares, so that the problem loses its innermost nested stack;
//   - [Format] sorts a copy of the problems, so that a [cdkerr.Diagnosis] keeps them oldest first, where upstream sorts them in place;
//   - the location of a stack's own problem without a construct path is the top-level stack and its nested stacks joined by "/", where upstream writes the nested stacks joined by commas after a "/", and a top-level stack as its ID followed by "/".
//
// Problems are sorted by location in an approximation of the order of JavaScript's localeCompare, which compares letters case-insensitively, then puts lower case first, with punctuation before digits before letters, where a byte comparison would put upper case first (G.9-D5).
//
// Change sets are polled every 5 seconds, and a wait has no timeout but the context's, as upstream's has none at all: upstream's ChangeSetTimeout can't happen there, and isn't ported (G.9-D3).
//
// The CloudFormation client is an interface of the operations used, which *cloudformation.Client satisfies, so tests run real SDK clients against internal/awsfake.
package diagnose
