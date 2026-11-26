// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Decision is what a [PollRange] decides about an event.
type Decision int

const (
	// Continue reads the event and carries on.
	Continue Decision = iota

	// StopIncluding reads the event and stops.
	StopIncluding

	// StopExcluding stops before the event.
	StopExcluding
)

// PollRange decides how far back a poller's first poll reads, shown the events newest first: upstream's IPollRange.
// Later polls read back to the newest event already read.
// A PollRange may keep state, so each poller needs its own.
type PollRange func(ResourceEvent) Decision

// SinceTime reads the events at or after t: upstream's PollRange.sinceTimestamp.
// Like upstream, it compares milliseconds, the precision of CloudFormation's timestamps.
func SinceTime(t time.Time) PollRange {
	start := t.UnixMilli()
	return func(e ResourceEvent) Decision {
		if e.Event.Timestamp != nil && e.Event.Timestamp.UnixMilli() < start {
			return StopExcluding
		}
		return Continue
	}
}

// SinceStackStatus reads back to the polled stack's entering one of statuses, such as ROLLBACK_IN_PROGRESS, and includes that event: upstream's PollRange.sinceStackStatus.
func SinceStackStatus(statuses ...string) PollRange {
	return func(e ResourceEvent) Decision {
		if e.IsRootStackEvent && slices.Contains(statuses, string(e.Event.ResourceStatus)) {
			return StopIncluding
		}
		return Continue
	}
}

// MostRecentOperation reads the events of the newest operation, stopping at the first event with a different operation ID: upstream's PollRange.mostRecentOperation.
func MostRecentOperation() PollRange {
	var id *string
	return func(e ResourceEvent) Decision {
		if id == nil {
			id = new(aws.ToString(e.Event.OperationId))
			return Continue
		}
		if aws.ToString(e.Event.OperationId) == *id {
			return Continue
		}
		return StopExcluding
	}
}

// MostRecentDeploymentAttempt reads the newest deployment attempt: upstream's PollRange.mostRecentDeploymentAttempt.
//
// A failed deployment that rolls back is two operations, the failed create or update and the rollback, and the resource failures belong to the first.
// So when the newest operation is a rollback, which some event of it shows by a ROLLBACK status, it reads on through the operation before it; otherwise it stops at the first operation boundary, as [MostRecentOperation] does.
// An event without an operation ID counts as an operation of its own.
func MostRecentDeploymentAttempt() PollRange {
	var ids []string
	newestIsRollback := false
	return func(e ResourceEvent) Decision {
		id := aws.ToString(e.Event.OperationId)
		if !slices.Contains(ids, id) {
			// Newest first, a new ID is an older operation; cross into it only once, and only when the newest is a rollback.
			if len(ids) >= 2 || len(ids) == 1 && !newestIsRollback {
				return StopExcluding
			}
			ids = append(ids, id)
		}
		if len(ids) == 1 && strings.Contains(string(e.Event.ResourceStatus), "ROLLBACK") {
			newestIsRollback = true
		}
		return Continue
	}
}

// ConsumeAll reads every event: upstream's PollRange.consumeAll.
func ConsumeAll() PollRange {
	return func(ResourceEvent) Decision { return Continue }
}

// Poller reads a stack's events, and its nested stacks', across many polls, each returning the events that arrived since the last: upstream's StackEventPoller.
//
// Each poll reads DescribeStackEvents newest first, back to the newest event already read or, on the first poll, as far as its [PollRange] says, and returns the events oldest first.
// When the stack reports a nested stack's operation starting, the poller polls that stack too, from then on, until its operation ends.
// A Poller is not safe for concurrent use.
type Poller struct {
	cfn      CloudFormation
	stackARN string
	parents  []string
	initial  PollRange

	seen     map[string]bool
	complete bool
	nested   []*nestedPoller // in the order they were found

	errors         ResourceErrors
	deleteFailures []DeleteFailure
	stabilizing    []StabilizingResource
	skipped        []SkippedResource
}

type nestedPoller struct {
	logicalID string
	poller    *Poller
}

// DeleteFailure is a resource that CloudFormation failed to delete, other than a nested stack; during an update CloudFormation skips it and completes anyway.
// It is iohost's type, since the deploy action's result and its CDK_TOOLKIT_I5900 message carry it (K.3-D12).
type DeleteFailure = iohost.ResourceDeleteFailure

// StabilizingResource is a resource that Express Mode reports complete while it is still settling, with the reason CloudFormation gives.
// It is iohost's type, for the same reason as DeleteFailure.
type StabilizingResource = iohost.StabilizingResource

// SkippedResource is a resource CloudFormation skipped while continuing an update rollback: upstream's SkippedResource.
type SkippedResource struct {
	LogicalResourceID string
	ResourceType      string

	// ParentStackLogicalIDs are the logical IDs of the nested stacks the resource is in, outermost first, or none for the stack's own resource.
	ParentStackLogicalIDs []string
}

// skippedDuringUpdateRollback is the reason CloudFormation gives in the event of a resource it skipped during an update rollback.
// ContinueUpdateRollback's response says nothing of what it skipped, so the events are the only record.
const skippedDuringUpdateRollback = "Resource skipped during UpdateRollback"

// NewPoller returns a poller of the stack named by stackARN, a name or an ARN, whose first poll reads as far back as initial says.
func NewPoller(cfn CloudFormation, stackARN string, initial PollRange) *Poller {
	return newPoller(cfn, stackARN, nil, initial)
}

func newPoller(cfn CloudFormation, stackARN string, parents []string, initial PollRange) *Poller {
	return &Poller{cfn: cfn, stackARN: stackARN, parents: parents, initial: initial, seen: map[string]bool{}}
}

// Errors returns the resource errors in the events read so far.
func (p *Poller) Errors() *ResourceErrors {
	return &p.errors
}

// DeleteFailures returns the resources, other than nested stacks, that failed to delete in the events read so far, oldest first.
func (p *Poller) DeleteFailures() []DeleteFailure {
	return p.deleteFailures
}

// StabilizingResources returns the resources reported complete while still settling in the events read so far, oldest first.
func (p *Poller) StabilizingResources() []StabilizingResource {
	return p.stabilizing
}

// SkippedResources returns the resources CloudFormation skipped while continuing an update rollback in the events read so far, the nested stacks' included, oldest first: those named to skip and those a forced rollback picked alike.
func (p *Poller) SkippedResources() []SkippedResource {
	return p.skipped
}

// Poll reads the events that arrived since the last poll, the nested stacks' included, and returns them oldest first.
//
// When a read fails, Poll returns the events read before it with the error, and they count as read, so that no event is lost (G.4-D6).
// A stack that doesn't exist has no events.
func (p *Poller) Poll(ctx context.Context) ([]ResourceEvent, error) {
	events, err := p.poll(ctx)
	if err == nil {
		for _, n := range slices.Clone(p.nested) {
			var nested []ResourceEvent
			nested, err = n.poller.Poll(ctx)
			events = append(events, nested...)
			if err != nil {
				break
			}
			if n.poller.complete {
				p.nested = slices.DeleteFunc(p.nested, func(m *nestedPoller) bool { return m == n })
			}
		}
	}

	slices.SortStableFunc(events, func(a, b ResourceEvent) int {
		return timestamp(a.Event).Compare(timestamp(b.Event))
	})
	p.errors.update(events...)
	for _, e := range events {
		ev := e.Event
		if ev.ResourceStatus == types.ResourceStatusDeleteFailed && aws.ToString(ev.ResourceType) != stackType {
			p.deleteFailures = append(p.deleteFailures, DeleteFailure{
				LogicalResourceID:  aws.ToString(ev.LogicalResourceId),
				PhysicalResourceID: aws.ToString(ev.PhysicalResourceId),
				ResourceType:       aws.ToString(ev.ResourceType),
				Reason:             aws.ToString(ev.ResourceStatusReason),
			})
		}
		if isStabilizingResourceEvent(ev) {
			p.stabilizing = append(p.stabilizing, StabilizingResource{
				LogicalResourceID: aws.ToString(ev.LogicalResourceId),
				ResourceType:      aws.ToString(ev.ResourceType),
				Reason:            aws.ToString(ev.ResourceStatusReason),
			})
		}
		if ev.ResourceStatus == types.ResourceStatusUpdateComplete && aws.ToString(ev.ResourceStatusReason) == skippedDuringUpdateRollback {
			p.skipped = append(p.skipped, SkippedResource{LogicalResourceID: aws.ToString(ev.LogicalResourceId), ResourceType: aws.ToString(ev.ResourceType), ParentStackLogicalIDs: e.ParentStackLogicalIDs})
		}
	}
	return events, err
}

// poll reads this stack's new events, newest first: upstream's doPoll.
func (p *Poller) poll(ctx context.Context) ([]ResourceEvent, error) {
	// After the first event, a poll can only read back to the events already read.
	decide := p.initial
	if len(p.seen) > 0 {
		decide = ConsumeAll()
	}

	var events []ResourceEvent
	var token *string
	for {
		out, err := p.cfn.DescribeStackEvents(ctx, &cloudformation.DescribeStackEventsInput{StackName: aws.String(p.stackARN), NextToken: token})
		if err != nil {
			// CloudFormation echoes the name it was given.
			if e, ok := errors.AsType[smithy.APIError](err); ok && e.ErrorCode() == "ValidationError" && e.ErrorMessage() == "Stack ["+p.stackARN+"] does not exist" {
				return events, nil
			}
			return events, err
		}
		for _, ev := range out.StackEvents {
			id := aws.ToString(ev.EventId)
			if p.seen[id] {
				return events, nil
			}
			root := isRootStackEvent(ev)
			e := ResourceEvent{Event: ev, ParentStackLogicalIDs: p.parents, IsRootStackEvent: root}
			d := decide(e)
			if d == StopExcluding {
				return events, nil
			}
			p.seen[id] = true
			events = append(events, e)
			if d == StopIncluding {
				return events, nil
			}
			if !root && aws.ToString(ev.ResourceType) == stackType && isOperationStart(ev.ResourceStatus) {
				p.trackNested(ev)
			}
			if root && !strings.HasSuffix(string(ev.ResourceStatus), "_IN_PROGRESS") {
				p.complete = true
			}
		}
		token = out.NextToken
		if token == nil {
			return events, nil
		}
	}
}

// trackNested starts polling the nested stack whose operation ev reports starting, unless it is polled already.
func (p *Poller) trackNested(ev types.StackEvent) {
	logicalID, physicalID := aws.ToString(ev.LogicalResourceId), aws.ToString(ev.PhysicalResourceId)
	// A nested stack's CREATE_IN_PROGRESS comes twice, first without its physical ID.
	if logicalID == "" || physicalID == "" {
		return
	}
	if slices.ContainsFunc(p.nested, func(n *nestedPoller) bool { return n.logicalID == logicalID }) {
		return
	}
	parents := append(slices.Clone(p.parents), logicalID)
	p.nested = append(p.nested, &nestedPoller{logicalID: logicalID, poller: newPoller(p.cfn, physicalID, parents, SinceTime(timestamp(ev)))})
}

// isOperationStart reports whether a nested stack in status s has an operation starting.
func isOperationStart(s types.ResourceStatus) bool {
	switch s {
	case "CREATE_IN_PROGRESS", "UPDATE_IN_PROGRESS", "DELETE_IN_PROGRESS", "UPDATE_ROLLBACK_IN_PROGRESS", "ROLLBACK_IN_PROGRESS":
		return true
	}
	return false
}
