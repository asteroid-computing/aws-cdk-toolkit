// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	smithywaiter "github.com/aws/smithy-go/waiter"
)

// waiterState is what a waiter's check found: upstream's WaiterState, of the SDK's waiters.
type waiterState string

const (
	waiterRetry   waiterState = "RETRY"
	waiterSuccess waiterState = "SUCCESS"
	waiterFailure waiterState = "FAILURE"
	waiterTimeout waiterState = "TIMEOUT"
)

// waiterError is a wait that ended in failure or timed out.
// An operation's apply returns it, and [apply] reports it as an error with Code "HotswapWaiterFailed": upstream's formatWaiterErrorResult.
type waiterError struct {
	state  waiterState
	reason string

	// observed counts the responses the check read, by upstream's description of each: "200: OK" for a response read.
	observed map[string]int
}

func (e *waiterError) Error() string {
	msg := "Resource is not in the expected state due to waiter status: " + string(e.state) + "."
	if e.reason != "" {
		msg += " " + e.reason + "."
	}
	if len(e.observed) > 0 {
		msg += " Observed responses:"
		for _, k := range slices.Sorted(maps.Keys(e.observed)) {
			msg += fmt.Sprintf("\n  - %s (%d)", k, e.observed[k])
		}
	}
	return msg
}

// observedResponse describes a failed read as the SDK's waiters count it: its HTTP status and message, or the error alone when it has no response.
func observedResponse(err error) string {
	msg := err.Error()
	if apiErr, ok := errors.AsType[smithy.APIError](err); ok {
		msg = apiErr.ErrorMessage()
	}
	if respErr, ok := errors.AsType[*smithyhttp.ResponseError](err); ok {
		return fmt.Sprintf("%d: %s", respErr.HTTPStatusCode(), msg)
	}
	return msg
}

// waitFor calls check until it reports success or failure, the first time at once and then after delays from minDelay to maxDelay, doubling with jitter, as the SDK's waiters wait, for at most maxWait: upstream's runWaiter, of the SDK.
// An error check returns is retried, as any other response is that is neither success nor failure.
// It returns a [*waiterError] on failure or when the next delay would pass maxWait, and ctx's error when ctx is done.
func waitFor(ctx context.Context, minDelay, maxDelay, maxWait time.Duration, check func(ctx context.Context) (waiterState, error)) error {
	observed := map[string]int{}
	deadline := time.Now().Add(maxWait)
	for attempt := int64(1); ; attempt++ {
		if attempt > 1 {
			delay, err := smithywaiter.ComputeDelay(attempt-1, minDelay, maxDelay, math.MaxInt64)
			if err != nil {
				return err
			}
			if time.Now().Add(delay).After(deadline) {
				return &waiterError{state: waiterTimeout, reason: "Waiter has timed out", observed: observed}
			}
			if err := sleep(ctx, delay); err != nil {
				return err
			}
		}
		state, err := check(ctx)
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			// A failed read is retried, as the SDK's waiters retry a response no acceptor matches, so that a function not found yet is waited for.
			observed[observedResponse(err)]++
			continue
		}
		observed["200: OK"]++
		switch state {
		case waiterSuccess:
			return nil
		case waiterFailure:
			return &waiterError{state: waiterFailure, observed: observed}
		}
	}
}
