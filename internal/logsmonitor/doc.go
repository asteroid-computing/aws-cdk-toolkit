// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package logsmonitor finds the CloudWatch Logs log groups of deployed stacks and tails them: upstream's api/logs-monitor.
//
// [FindLogGroups] finds a stack's log groups from its deployed resources and its template.
// A [Monitor] reads the new events of the log groups added to it while it runs, and sends each to the host as CDK_TOOLKIT_I5033, a line of the form "[<log group>] <time> <message>".
// [Monitor.AddStack] finds a stack's log groups, adds them to a monitor, and sends CDK_TOOLKIT_I5031 naming them, as upstream's deploy does for each stack it deploys when it traces logs.
// Upstream's watch starts its monitor between deployments and stops it while deploying, so that log events and deployment events don't interleave.
//
// It differs from upstream in these ways:
//
//   - A failure to find a stack's log groups is sent by [Monitor.AddStack] as CDK_TOOLKIT_E5035, the code of the monitor's own failures, and never becomes the result of the stack's deployment.
//     Upstream's deploy finds them in the finally of the stack's deployment, so the failure replaces the deployment's own error, or fails a deployment that succeeded.
//   - [Monitor.Stop] cancels a read in flight, then reads the log groups once more, for at most 30 seconds, before it sends CDK_TOOLKIT_I5034, so that the events logged since the last read are sent.
//     Upstream's deactivate stops reading at once and forgets the log groups, so those events are never read.
//   - [FindLogGroups] makes no STS call for the partition.
//     Upstream's finder asks STS for it, to build a template evaluator whose functions it never calls, so a failure of that call fails the finder.
//   - A function's LoggingConfig that refers by Ref to a resource whose LogGroupName isn't a string, such as an Fn::Join, gives no log group.
//     Upstream's gives the value itself as the log group's name, and every read of it fails.
//     The log group the Ref names is found anyway by its own resource, unless an ignored resource refers to it.
//   - CDK_TOOLKIT_I5033 gives its time as 15:04:05, in local time, without colour, as stack events do.
//     Upstream's form depends on the machine's locale.
//   - A function without a physical ID gives the log group "/aws/lambda/", which no function has.
//     Upstream's gives "/aws/lambda/undefined", the log group of any function named undefined, so it can tail another function's logs.
package logsmonitor
