// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package iohost defines how the toolkit talks to its caller: a [Host] that receives messages and answers requests.
//
// Every toolkit action reports what it does as a stream of [Message] values sent to the Host's Notify method.
// A message has text that is safe to show a person, and most also carry a code, such as "CDK_TOOLKIT_I5502", and a payload in Data.
//
// A few messages are requests, which ask the Host to decide something, such as whether to deploy a security-sensitive change.
// A Host answers through its Request method, and every request carries a default response the toolkit uses when the Host returns none.
//
// This package is a Go port of the IoHost protocol in upstream's toolkit-lib.
// Its message codes are [Code] values generated from upstream's registry, such as [ToolkitI5502], each with the Go type of its payload where it has been ported.
// Each variable documents its code's level, its description and its payload type, which makes the variables the registry: godoc lists them.
//
// # Writing a host
//
// A host is any type with the two methods of [Host], and a program picks the one that suits it:
//
//   - [github.com/asteroid-computing/aws-cdk-toolkit/iohost/console.NonInteractive] writes lines of text to a terminal or a log, and answers every request with its default; it is the host the toolkit uses when its caller passes none.
//   - [SlogHost] sends each message to a [log/slog.Logger].
//   - [github.com/asteroid-computing/aws-cdk-toolkit/toolkittest.Recorder] keeps every message, for tests.
//   - A host of one's own matches the messages it cares about on their codes, and takes their payloads through the code: [Code.Data] returns a message's payload as the type its code names.
//
// A host keeps this contract with the toolkit:
//
//   - It is safe for concurrent use.
//     The toolkit may call Notify and Request from several goroutines at once, such as while it deploys stacks concurrently.
//     Messages of one operation, which share a SpanID, arrive in the order they were sent, and nothing orders messages of different operations.
//   - An error from Notify or Request fails the action that sent the message, and the action cleans up as it does for any failure.
//   - Request answers with a value of the dynamic type of the request's Default, which is bool for a yes or no and string for a question, or with nil to accept the Default.
//     An answer of another type fails the action.
//   - Request returns once its context is done, because the toolkit acts on no answer after that.
//     A host that waits for a person does so with the context.
//   - The toolkit never closes or reconfigures the caller's host.
//   - The messages an action sends while it cleans up after its context was cancelled carry a context that isn't cancelled, so that a host that fails messages once their context is done still receives them.
//
// The toolkit sends every message, whatever its level, and it is the host's job to leave out the ones that aren't wanted: [Level] is the toolkit's recommendation of how much a message matters, and console.NonInteractive drops those below its own Level.
// Showing every message of [LevelInfo] and above is the usual choice.
//
// # Compatibility
//
// Messages and requests are a part of the toolkit's public contract, on the same terms as upstream's:
//
//   - Depend only on messages and requests that have a code.
//     A message without one is informational, and may change or disappear without notice.
//   - Only a message's Code and Data are covered.
//     A payload changes only in type-compatible, additive ways: a field may be added, and information is never removed.
//   - These changes are not breaking: a change to a message's text or level, to the default response of a request, to the order in which messages and requests are sent, the addition of new messages and requests, and the removal of a message that has no code.
//
// This module's own versions follow Go's: while it is v0, a release makes no compatibility promise, and its notes say what changed.
package iohost
