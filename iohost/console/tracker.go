// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// minTypeWidth is the narrowest resource-type column, the width of "AWS::CloudFormation::Stack", as upstream starts it.
const minTypeWidth = len("AWS::CloudFormation::Stack")

// statusWidth is the width of the status column; longer statuses are cut to fit, as upstream does.
const statusWidth = 23

// tracker follows one stack's deployment through its activity messages: which resources are in progress, which have failed, and how far the deployment has got.
// It ports upstream's ActivityPrinterBase, which the history printer and the bar printer share.
type tracker struct {
	typeWidth     int
	isStackUpdate bool
	rollingBack   bool
	progress      *iohost.StackProgress
	failures      []iohost.StackActivity

	// inProgress holds the latest activity of each resource in progress, in the order upstream's object keeps them: first insertion, with a deleted key moving to the end when it returns.
	inProgress     map[string]iohost.StackActivity
	inProgressKeys []string

	// hookFailures holds, per logical ID, the reasons failed hooks gave, in the order the hooks first failed.
	hookFailures map[string][]hookFailure
}

type hookFailure struct {
	hookType string
	reason   string
}

func (t *tracker) start(evt iohost.StackMonitoringControlEvent) {
	*t = tracker{
		typeWidth:     typeWidth(evt.Stack),
		isStackUpdate: evt.IsStackUpdate,
		inProgress:    map[string]iohost.StackActivity{},
		hookFailures:  map[string][]hookFailure{},
	}
}

// typeWidth returns the width of the resource-type column for a stack: the length of the longest resource type in its template, and at least minTypeWidth, as upstream computes it.
// Without a stack, or with a template that can't be read, it is the minimum; upstream would fail instead, part-way through a deployment.
func typeWidth(s *cloudassembly.Stack) int {
	w := minTypeWidth
	if s == nil {
		return w
	}
	t, err := s.ReadTemplate()
	if err != nil {
		return w
	}
	resources, _ := t["Resources"].(map[string]any)
	for _, r := range resources {
		resource, _ := r.(map[string]any)
		typ, _ := resource["Type"].(string)
		w = max(w, len(typ))
	}
	return w
}

func (t *tracker) add(a iohost.StackActivity) {
	if t.inProgress == nil {
		// Activity without a start message: track it anyway, as upstream does with its initial state.
		t.start(iohost.StackMonitoringControlEvent{})
	}
	e := a.Event
	status := string(e.ResourceStatus)
	if status == "" || e.LogicalResourceId == nil {
		return
	}
	id := *e.LogicalResourceId

	progress := a.Progress
	t.progress = &progress

	if e.ResourceStatus == types.ResourceStatusRollbackInProgress || e.ResourceStatus == types.ResourceStatusUpdateRollbackInProgress {
		t.rollingBack = true
	}
	if strings.HasSuffix(status, "_IN_PROGRESS") {
		if _, ok := t.inProgress[id]; !ok {
			t.inProgressKeys = append(t.inProgressKeys, id)
		}
		t.inProgress[id] = a
	}
	if isErrorEvent(e) && !isCancellationEvent(e) && !isRootStackEvent(e) {
		t.failures = append(t.failures, a)
	}
	if strings.HasSuffix(status, "_COMPLETE") || strings.HasSuffix(status, "_FAILED") {
		if _, ok := t.inProgress[id]; ok {
			delete(t.inProgress, id)
			t.inProgressKeys = slices.DeleteFunc(t.inProgressKeys, func(k string) bool { return k == id })
		}
	}
	if strings.HasSuffix(string(e.HookStatus), "_COMPLETE_FAILED") && e.HookType != nil {
		t.addHookFailure(id, *e.HookType, deref(e.HookStatusReason))
	}
}

func (t *tracker) addHookFailure(id, hookType, reason string) {
	failures := t.hookFailures[id]
	for i := range failures {
		if failures[i].hookType == hookType {
			failures[i].reason = reason
			return
		}
	}
	t.hookFailures[id] = append(failures, hookFailure{hookType, reason})
}

// failureReason is the event's status reason, with the reason a failed hook gave appended when the status reason names the hook.
func (t *tracker) failureReason(a iohost.StackActivity) string {
	reason := deref(a.Event.ResourceStatusReason)
	for _, h := range t.hookFailures[deref(a.Event.LogicalResourceId)] {
		if strings.Contains(reason, h.hookType) {
			return reason + " : " + h.reason
		}
	}
	return reason
}

// isProvisionalFailure reports a DELETE_FAILED during a stack update, which CloudFormation will skip past.
func (t *tracker) isProvisionalFailure(a iohost.StackActivity) bool {
	return t.isStackUpdate && a.Event.ResourceStatus == types.ResourceStatusDeleteFailed
}

// skippedDeletesWarning is upstream's warning about skipped deletes, or "" if there were none.
func (t *tracker) skippedDeletesWarning(color bool) string {
	if slices.ContainsFunc(t.failures, t.isProvisionalFailure) {
		return paint(color, yellow, "\n ⚠️  Some resources failed to delete but were skipped. These resources may still exist and could incur charges. Clean them up manually.\n")
	}
	return ""
}

// isActivityForTheStack reports an event about the stack itself rather than one of its resources.
func isActivityForTheStack(a iohost.StackActivity) bool {
	return sameString(a.Event.PhysicalResourceId, a.Event.StackId)
}

func isErrorEvent(e types.StackEvent) bool {
	return strings.HasSuffix(string(e.ResourceStatus), "_FAILED") ||
		e.ResourceStatus == types.ResourceStatusRollbackInProgress ||
		e.ResourceStatus == types.ResourceStatusUpdateRollbackInProgress
}

// isCancellationEvent reports a failure caused by CloudFormation cancelling a resource because another one failed.
func isCancellationEvent(e types.StackEvent) bool {
	return strings.Contains(deref(e.ResourceStatusReason), "cancelled")
}

func isRootStackEvent(e types.StackEvent) bool {
	return deref(e.ResourceType) == "AWS::CloudFormation::Stack" && sameString(e.PhysicalResourceId, e.StackId)
}

// sameString compares two optional strings the way upstream's === compares optional fields: two missing values are equal, a missing value and "" are not.
func sameString(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// padRight pads s with spaces to width, and leaves a longer s as it is.
func padRight(width int, s string) string {
	if n := width - len(s); n > 0 {
		return s + strings.Repeat(" ", n)
	}
	return s
}
