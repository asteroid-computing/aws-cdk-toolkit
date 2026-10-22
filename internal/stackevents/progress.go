// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"math"
	"strconv"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// progress counts a deployment's completed resources: upstream's StackProgressMonitor.
type progress struct {
	// total is the number of resources expected to complete, the stack's own completion included, or 0 when that isn't known.
	total  int
	digits int
	done   int

	// prev is each resource's last completed status; completing again means rolling back.
	prev map[string]string

	// cleanup are the resources counted at their *_COMPLETE_CLEANUP_IN_PROGRESS status, whose *_COMPLETE isn't counted again; that is the stack itself.
	cleanup map[string]bool
}

// newProgress returns the progress of a deployment of resources resources, or of an unknown number when that is 0.
func newProgress(resources int) *progress {
	p := &progress{prev: map[string]string{}, cleanup: map[string]bool{}}
	if resources > 0 {
		// The stack reports its own completion too.
		p.total = resources + 1
		p.digits = int(math.Ceil(math.Log10(float64(p.total))))
	}
	return p
}

// process counts e, when it is about a resource of the stack itself rather than a nested stack's.
func (p *progress) process(e ResourceEvent) {
	if len(e.ParentStackLogicalIDs) > 0 {
		return
	}
	status, id := string(e.Event.ResourceStatus), aws.ToString(e.Event.LogicalResourceId)
	if status == "" || id == "" {
		return
	}
	if strings.HasSuffix(status, "_COMPLETE_CLEANUP_IN_PROGRESS") {
		p.done++
		p.cleanup[id] = true
	}
	if strings.HasSuffix(status, "_COMPLETE") {
		switch {
		case p.cleanup[id]:
			delete(p.cleanup, id)
		case p.prev[id] == "":
			p.done++
		default:
			p.done = max(p.done-1, 0)
		}
		p.prev[id] = status
	}
}

// report returns the progress, formatted as upstream writes it: "34/42", padded to the total's width, or the count alone, padded to three, when the total isn't known.
func (p *progress) report() iohost.StackProgress {
	var f string
	if p.total == 0 {
		f = padLeft(3, strconv.Itoa(p.done))
	} else {
		f = padLeft(p.digits, strconv.Itoa(p.done)) + "/" + padLeft(p.digits, strconv.Itoa(p.total))
	}
	return iohost.StackProgress{Total: p.total, Completed: p.done, Formatted: f}
}

func padLeft(n int, s string) string {
	return strings.Repeat(" ", max(0, n-len(s))) + s
}
