// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package iohost defines how the toolkit talks to its caller: a [Host] that receives messages and answers requests.
//
// Every toolkit action reports what it does as a stream of [Message] values sent to the Host's Notify method.
// A message has text that is safe to show a person, and most also carry a code, such as "CDK_TOOLKIT_I5502", and a payload in Data.
// Per upstream's compatibility contract, only a message's code and payload are stable: match on the code, not on the text or the level.
//
// A few messages are requests, which ask the Host to decide something, such as whether to deploy a security-sensitive change.
// A Host answers through its Request method, and every request carries a default response the toolkit uses when the Host returns none.
//
// This package is a Go port of the IoHost protocol in upstream's toolkit-lib.
// Its message codes are [Code] values generated from upstream's registry, such as [ToolkitI5502], each with the Go type of its payload where it has been ported.
package iohost
