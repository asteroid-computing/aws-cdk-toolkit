// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// CloudFormation is the part of the CloudFormation API the package uses.
type CloudFormation interface {
	stackevents.CloudFormation
	cloudformation.DescribeChangeSetAPIClient
	cloudformation.ListChangeSetsAPIClient
	cloudformation.DescribeEventsAPIClient
	DescribeStacks(ctx context.Context, in *cloudformation.DescribeStacksInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeStacksOutput, error)
	ListHookResults(ctx context.Context, in *cloudformation.ListHookResultsInput, opts ...func(*cloudformation.Options)) (*cloudformation.ListHookResultsOutput, error)
}

// Options configure a [Diagnoser].
type Options struct {
	// CFN is the CloudFormation client of the stack's environment.
	CFN CloudFormation

	// IO is where the diagnoser sends its debug messages and warnings.
	IO *iohelper.Helper

	// Tracer traces problems to the constructs that define them; nil means [NoSourceTrace].
	Tracer SourceTracer

	// TopLevelStackHierarchicalID is the hierarchical ID of the stack being diagnosed, which locates problems that have no construct path.
	TopLevelStackHierarchicalID string

	// ToolkitVersion gives the bootstrap stack's version for the warning when DescribeEvents is denied, which needs version 30; nil, or an error, means the warning says "unknown".
	ToolkitVersion func(context.Context) (int, error)

	// FetchHookFailureDetails fetches, with GetHookResult, the details of the hooks that failed resources, and adds them to the problems.
	// Deploy leaves it off, because the activity stream already shows them; the diagnose action turns it on.
	FetchHookFailureDetails bool

	// Exploration returns the configuration for the investigations' read-only calls, typically through the stack's lookup role, since the deploy role may not be allowed them: upstream's additionalExplorationSdkProvider.
	// Nil runs no investigations.
	// It is called when there is a first problem to investigate, and again only after a call cut short by the context; the diagnosers of nested change sets share what it returns, and a failure is a debug message, after which the investigations are skipped.
	Exploration func(context.Context) (aws.Config, error)
}

// Diagnoser diagnoses a stack's failures: upstream's CloudFormationStackDiagnoser.
type Diagnoser struct {
	opts     Options
	explorer *explorer

	// parents are the logical IDs of the nested stacks of the stack being diagnosed, outermost first, when it is a nested stack.
	parents []string
}

// New returns a diagnoser.
func New(opts Options) *Diagnoser {
	if opts.Tracer == nil {
		opts.Tracer = NoSourceTrace
	}
	return &Diagnoser{opts: opts, explorer: &explorer{exploration: opts.Exploration, io: opts.IO}}
}

// ChangeSetOptions configure [Diagnoser.ChangeSet].
type ChangeSetOptions struct {
	// RequireExecutable makes a change set that can't be executed a problem.
	// Otherwise only a change set that failed to be created is: one with no changes, or still being created, is no problem, as for deploy those are normal.
	RequireExecutable bool
}

// ErrorsOptions configure [Diagnoser.FromErrors].
type ErrorsOptions struct {
	// AllowFallback reads the stack's events, back to its most recent deployment attempt, when there are no errors, in case the errors were collected before the failure's events arrived.
	AllowFallback bool

	// RollbackEnabled says whether the deployment rolls back on failure, which deletes what the investigations would read: upstream's rollbackEnabled.
	// The diagnoses of change sets, which have no such setting, take it as enabled, upstream's default.
	RollbackEnabled bool

	// Principals are the roles and Lambda functions the deployment's events named, [stackevents.ResourceErrors.Principals], which the CloudTrail investigation takes as the stacks' own besides those the stacks hold: upstream's ResourceErrors.principals.
	Principals []stackevents.OperationPrincipal
}

// resourceError is a failure to explain, before it is traced: upstream's ResourceError.
type resourceError struct {
	StackARN              string
	ParentStackLogicalIDs []string
	LogicalID             string
	ResourceType          string
	PhysicalID            string
	Message               string
	ErrorCode             string
	HookFailures          []stackevents.HookFailure

	// Timestamp is when the failure was reported, which bounds the investigations' log reads; it is the zero time for the failures of change sets.
	Timestamp time.Time

	// Warnings are notes about the failure, such as that more detail exists but couldn't be fetched.
	Warnings []string
}

const stackType = "AWS::CloudFormation::Stack"

// FromFresh diagnoses a stack from its current state: upstream's diagnoseFromFresh.
// A stack in progress can't be diagnosed; a failed or rolled-back stack is diagnosed from its events; any other from its change sets that failed, other than for having no changes.
func (d *Diagnoser) FromFresh(ctx context.Context, stackName string) Diagnosis {
	out, err := d.opts.CFN.DescribeStacks(ctx, &cloudformation.DescribeStacksInput{StackName: aws.String(stackName)})
	if err != nil {
		return errorDiagnosingErr(err)
	}
	if len(out.Stacks) == 0 {
		return errorDiagnosing(fmt.Sprintf("Stack with name %s not found", stackName))
	}
	stack := out.Stacks[0]
	status := cfnstack.StackStatus{Name: string(stack.StackStatus), Reason: aws.ToString(stack.StackStatusReason)}
	if status.IsInProgress() {
		return errorDiagnosing(fmt.Sprintf("Stack with name %s is currently being updated (%s). Try again when it's finished.", stackName, status.Name))
	}
	var diag Diagnosis
	if status.IsFailure() || status.IsRollbackSuccess() {
		diag, err = d.viaStackEvents(ctx, stack, true)
	} else {
		diag, err = d.fromChangeSets(ctx, stack)
	}
	if err != nil {
		return errorDiagnosingErr(err)
	}
	return diag
}

// ChangeSet diagnoses a change set: upstream's diagnoseChangeSet.
func (d *Diagnoser) ChangeSet(ctx context.Context, cs ChangeSet, opts ChangeSetOptions) Diagnosis {
	diag, err := d.changeSet(ctx, cs, opts)
	if err != nil {
		return errorDiagnosingErr(err)
	}
	return diag
}

// FromErrors diagnoses a deployment from the resource errors its monitor collected, and the stack as it is now: upstream's diagnoseFromErrorCollection.
func (d *Diagnoser) FromErrors(ctx context.Context, errs []stackevents.ResourceError, stack types.Stack, opts ErrorsOptions) Diagnosis {
	diag, err := d.fromErrors(ctx, errs, stack, opts)
	if err != nil {
		return errorDiagnosingErr(err)
	}
	return diag
}

func (d *Diagnoser) fromErrors(ctx context.Context, errs []stackevents.ResourceError, stack types.Stack, opts ErrorsOptions) (Diagnosis, error) {
	if len(errs) == 0 {
		if opts.AllowFallback {
			diag, err := d.viaStackEvents(ctx, stack, opts.RollbackEnabled)
			if err == nil {
				return diag, nil
			}
			if ctx.Err() != nil {
				return Diagnosis{}, ctx.Err()
			}
			if err := d.opts.IO.Debugf(ctx, "Fallback diagnosis failed: %s", errorMessage(err)); err != nil {
				return Diagnosis{}, err
			}
		}
		return noProblem(), nil
	}
	input := make([]resourceError, len(errs))
	for i, e := range errs {
		input[i] = resourceError{
			StackARN:              e.StackARN,
			ParentStackLogicalIDs: e.ParentStackLogicalIDs,
			LogicalID:             e.LogicalID,
			ResourceType:          e.ResourceType,
			PhysicalID:            e.PhysicalID,
			Message:               e.Message,
			ErrorCode:             e.ErrorCode,
			HookFailures:          e.HookFailures,
			Timestamp:             e.Timestamp,
		}
	}
	problems, err := d.trace(ctx, input, opts.RollbackEnabled)
	if err != nil {
		return Diagnosis{}, err
	}
	if problems, err = d.addCloudTrailContext(ctx, problems, input, opts.Principals); err != nil {
		return Diagnosis{}, err
	}
	return problem(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceDeployment, StackStatus: string(stack.StackStatus), StatusReason: aws.ToString(stack.StackStatusReason)}, problems), nil
}

// viaStackEvents diagnoses a failed deployment from the stack's events, back to its most recent deployment attempt, which takes in a failed creation and the rollback after it.
func (d *Diagnoser) viaStackEvents(ctx context.Context, stack types.Stack, rollbackEnabled bool) (Diagnosis, error) {
	poller := stackevents.NewPoller(d.opts.CFN, aws.ToString(stack.StackId), stackevents.MostRecentDeploymentAttempt())
	events, err := poller.Poll(ctx)
	if err != nil {
		return Diagnosis{}, err
	}
	if len(poller.Errors().All()) == 0 {
		errs, err := d.validationErrors(ctx, events)
		if err != nil {
			return Diagnosis{}, err
		}
		if len(errs) > 0 {
			problems, err := d.trace(ctx, errs, rollbackEnabled)
			if err != nil {
				return Diagnosis{}, err
			}
			return problem(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceDeployment, StackStatus: string(stack.StackStatus), StatusReason: aws.ToString(stack.StackStatusReason)}, problems), nil
		}
	}
	return d.fromErrors(ctx, poller.Errors().All(), stack, ErrorsOptions{RollbackEnabled: rollbackEnabled, Principals: poller.Errors().Principals()})
}

// validationErrors returns the errors of the first operation among events that failed CloudFormation's validation before it provisioned anything, such as for a resource name that already exists: upstream's fetchOperationValidationErrors.
// Such an operation has no event for a resource that failed, only its stack's, with the detailed status VALIDATION_FAILED; DescribeEvents has the resources, by the operation's ID.
// The stack may be a nested one, whose operation is its own, so the event says which stack to ask about and which to trace the errors in.
// When the events can't be read, it sends a warning and returns none.
func (d *Diagnoser) validationErrors(ctx context.Context, events []stackevents.ResourceEvent) ([]resourceError, error) {
	i := slices.IndexFunc(events, func(e stackevents.ResourceEvent) bool {
		return e.Event.DetailedStatus == types.DetailedStatusValidationFailed && aws.ToString(e.Event.OperationId) != ""
	})
	if i < 0 {
		return nil, nil
	}
	failed := events[i]
	found, err := d.failedEvents(ctx, &cloudformation.DescribeEventsInput{StackName: failed.Event.StackId, OperationId: failed.Event.OperationId})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, d.opts.IO.Warnf(ctx, "Could not retrieve additional details about the validation failure (%s). %s", errorMessage(err), d.describeEventsAdvice(ctx))
	}
	var errs []resourceError
	for _, ev := range found {
		if ev.EventType == types.EventTypeValidationError {
			errs = append(errs, validationError(ev, aws.ToString(failed.Event.StackId), failed.ParentStackLogicalIDs))
		}
	}
	return errs, nil
}

// validationError returns the failure that ev, one of DescribeEvents' events, reports of a resource of the stack: upstream's resourceErrorFromEarlyValidationError.
func validationError(ev types.OperationEvent, stackARN string, parents []string) resourceError {
	return resourceError{
		LogicalID:             aws.ToString(ev.LogicalResourceId),
		PhysicalID:            aws.ToString(ev.PhysicalResourceId),
		ResourceType:          aws.ToString(ev.ResourceType),
		Message:               aws.ToString(ev.ValidationStatusReason) + " (at " + aws.ToString(ev.ValidationPath) + ")",
		ErrorCode:             aws.ToString(ev.ValidationName) + "_" + string(ev.EventType),
		ParentStackLogicalIDs: parents,
		StackARN:              stackARN,
	}
}

// fromChangeSets diagnoses a stack from its change sets, every page of them: none may be being created, and the first that failed for a reason other than having no changes is diagnosed (G.9-D4).
func (d *Diagnoser) fromChangeSets(ctx context.Context, stack types.Stack) (Diagnosis, error) {
	var summaries []types.ChangeSetSummary
	pages := cloudformation.NewListChangeSetsPaginator(d.opts.CFN, &cloudformation.ListChangeSetsInput{StackName: stack.StackId})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return Diagnosis{}, err
		}
		summaries = append(summaries, page.Summaries...)
	}
	for _, s := range summaries {
		if s.Status == types.ChangeSetStatusCreateInProgress || s.Status == types.ChangeSetStatusCreatePending {
			return errorDiagnosing(fmt.Sprintf("Stack with name %s has change sets currently being created (%s). Try again when it's finished.", aws.ToString(stack.StackName), aws.ToString(s.ChangeSetName))), nil
		}
	}
	for _, s := range summaries {
		if cs := ChangeSetFromSummary(s); cs.Status == types.ChangeSetStatusFailed && !HasNoChanges(cs) {
			return d.changeSet(ctx, cs, ChangeSetOptions{})
		}
	}
	return noProblem(), nil
}

// changeSet diagnoses a change set, and with RequireExecutable makes one that can't be executed a problem, unless it failed, which its own diagnosis explains better.
func (d *Diagnoser) changeSet(ctx context.Context, cs ChangeSet, opts ChangeSetOptions) (Diagnosis, error) {
	diag, err := d.changeSetProblems(ctx, cs)
	if err != nil {
		return Diagnosis{}, err
	}
	if opts.RequireExecutable && diag.Kind == NoProblem && cs.Status != types.ChangeSetStatusCreateComplete {
		status := string(cs.Status)
		if status == "" {
			status = "UNKNOWN"
		}
		return problem(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSetNotReady, ChangeSetName: cs.Name, ChangeSetStatus: status, StatusReason: cs.StatusReason}, nil), nil
	}
	return diag, nil
}

// changeSetProblems diagnoses why a change set failed to be created, trying each known cause in turn.
func (d *Diagnoser) changeSetProblems(ctx context.Context, cs ChangeSet) (Diagnosis, error) {
	if cs.Status != types.ChangeSetStatusFailed || HasNoChanges(cs) {
		return noProblem(), nil
	}
	changeSetSource := cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: cs.Name, ChangeSetStatus: string(cs.Status), StatusReason: cs.StatusReason}
	switch {
	case strings.Contains(cs.StatusReason, "AWS::EarlyValidation"):
		return d.fromChangeSetEvents(ctx, cs, cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: cs.Name})
	case strings.Contains(cs.StatusReason, "Nested change set"):
		return d.nestedChangeSet(ctx, cs)
	}
	if errs, ok := d.failedAutoImport(cs); ok {
		problems, err := d.trace(ctx, errs, true)
		if err != nil {
			return Diagnosis{}, err
		}
		return problem(changeSetSource, problems), nil
	}
	return d.fromChangeSetEvents(ctx, cs, changeSetSource)
}

// fromChangeSetEvents reports a change set's failure from its failed events, or else from the hooks that failed it, or else from its reason.
func (d *Diagnoser) fromChangeSetEvents(ctx context.Context, cs ChangeSet, source cdkerr.ProblemSource) (Diagnosis, error) {
	events, err := d.failedEvents(ctx, &cloudformation.DescribeEventsInput{StackName: optional(cs.StackName), ChangeSetName: optional(cs.Name)})
	switch {
	case err == nil && len(events) > 0:
		errs := make([]resourceError, len(events))
		for i, ev := range events {
			errs[i] = validationError(ev, cs.StackID, d.parents)
		}
		problems, err := d.trace(ctx, errs, true)
		if err != nil {
			return Diagnosis{}, err
		}
		return problem(source, problems), nil
	case err != nil:
		if ctx.Err() != nil {
			return Diagnosis{}, ctx.Err()
		}
		if err := d.opts.IO.Warnf(ctx, "Could not retrieve additional details about change set creation errors (%s). %s", errorString(err), d.describeEventsAdvice(ctx)); err != nil {
			return Diagnosis{}, err
		}
	}

	// A hook targeting change sets fails one without events; its details are only in the hook results.
	// When they can't be read, the reason is reported with a warning that more detail exists.
	hookErrors, err := d.changeSetHookErrors(ctx, cs)
	var warnings []string
	if err != nil {
		if ctx.Err() != nil {
			return Diagnosis{}, ctx.Err()
		}
		warnings = []string{fmt.Sprintf("Could not fetch extra hook failure detail for change set %s (%s). Run again with -v to see the full error.", cs.Name, errorMessage(err))}
	}
	if len(hookErrors) > 0 {
		problems, err := d.trace(ctx, hookErrors, true)
		if err != nil {
			return Diagnosis{}, err
		}
		return problem(source, problems), nil
	}
	return d.nonSpecific(ctx, cs, source, warnings)
}

// failedEvents reads the failed events of the change set or operation in names, with DescribeEvents, every page of them.
func (d *Diagnoser) failedEvents(ctx context.Context, in *cloudformation.DescribeEventsInput) ([]types.OperationEvent, error) {
	in.Filters = &types.EventFilter{FailedEvents: aws.Bool(true)}
	var events []types.OperationEvent
	pages := cloudformation.NewDescribeEventsPaginator(d.opts.CFN, in)
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		events = append(events, page.OperationEvents...)
	}
	return events, nil
}

// describeEventsAdvice says what to do when DescribeEvents can't be called, which the bootstrap stack's roles may do from version 30: upstream's describeEventsUnavailableAdvice.
func (d *Diagnoser) describeEventsAdvice(ctx context.Context) string {
	version := "unknown"
	if d.opts.ToolkitVersion != nil {
		if v, err := d.opts.ToolkitVersion(ctx); err == nil {
			version = fmt.Sprint(v)
		}
	}
	return fmt.Sprintf("Make sure you have permissions to call the DescribeEvents API, or re-bootstrap your environment by running 'cdk bootstrap' to update the Bootstrap CDK Toolkit stack. Bootstrap toolkit stack version 30 or later is needed; current version: %s.", version)
}

// changeSetHookErrors returns the hooks that failed a change set, every page of them, as stack-level errors; hooks whose failure mode is WARN don't fail a change set, so they are left out.
func (d *Diagnoser) changeSetHookErrors(ctx context.Context, cs ChangeSet) ([]resourceError, error) {
	var results []types.HookResultSummary
	in := &cloudformation.ListHookResultsInput{TargetType: types.ListHookResultsTargetTypeChangeSet, TargetId: optional(cs.ID)}
	for {
		out, err := d.opts.CFN.ListHookResults(ctx, in)
		if err != nil {
			return nil, err
		}
		results = append(results, out.HookResults...)
		if aws.ToString(out.NextToken) == "" || aws.ToString(out.NextToken) == aws.ToString(in.NextToken) {
			break
		}
		in.NextToken = out.NextToken
	}

	var errs []resourceError
	for _, h := range results {
		if !stackevents.IsFailedHookStatus(h.Status) || h.FailureMode != types.HookFailureModeFail {
			continue
		}
		details, err := d.hookResultDetails(ctx, h)
		if err != nil {
			return nil, err
		}
		typeName := aws.ToString(h.TypeName)
		if typeName == "" {
			typeName = "unknown"
		}
		msg := "Hook '" + typeName + "' failed"
		if details != "" {
			msg += ": " + details
		}
		errs = append(errs, resourceError{
			Message:               msg,
			ErrorCode:             "HookFailed",
			ParentStackLogicalIDs: d.parents,
			StackARN:              cs.StackID,
			PhysicalID:            cs.StackID,
			ResourceType:          stackType,
		})
	}
	return errs, nil
}

// hookResultDetails returns a hook result's failure details, from GetHookResult, whose annotations a Guard hook fills, or else from the summary, whose reason other hooks fill.
func (d *Diagnoser) hookResultDetails(ctx context.Context, h types.HookResultSummary) (string, error) {
	if id := aws.ToString(h.HookResultId); id != "" {
		details, ok, err := stackevents.HookResultDetails(ctx, d.opts.CFN, d.opts.IO, id)
		if err != nil || ok {
			return details, err
		}
	}
	details, _ := stackevents.FormatHookResult(h.Status, aws.ToString(h.HookStatusReason), nil)
	return details, nil
}

// nonSpecific reports a change set's reason as a problem of the stack, when no resource can be named.
func (d *Diagnoser) nonSpecific(ctx context.Context, cs ChangeSet, source cdkerr.ProblemSource, warnings []string) (Diagnosis, error) {
	problems, err := d.trace(ctx, []resourceError{{
		Message:               cs.StatusReason,
		ParentStackLogicalIDs: d.parents,
		StackARN:              cs.StackID,
		PhysicalID:            cs.StackID,
		ResourceType:          stackType,
		Warnings:              warnings,
	}}, true)
	if err != nil {
		return Diagnosis{}, err
	}
	return problem(source, problems), nil
}

// nestedChangeSet diagnoses the nested change set whose failure failed cs.
// The reason names only the nested change set's ID, so the nested stack is found among cs's changes.
// Both change sets are described without property values, as upstream's are since aws-cdk-cli#2045: diagnosing needs only the status and which resources change, and such a description lists every change, so it needs no templates and no second description.
func (d *Diagnoser) nestedChangeSet(ctx context.Context, cs ChangeSet) (Diagnosis, error) {
	root, err := describeAllPages(ctx, d.opts.CFN, cs.StackID, cs.ID, false)
	if err != nil {
		return Diagnosis{}, err
	}
	for _, c := range root.Changes {
		rc := c.ResourceChange
		if c.Type != types.ChangeTypeResource || rc == nil || aws.ToString(rc.ResourceType) != stackType || aws.ToString(rc.ChangeSetId) == "" || !strings.Contains(cs.StatusReason, aws.ToString(rc.ChangeSetId)) {
			continue
		}
		nested, err := describeAllPages(ctx, d.opts.CFN, aws.ToString(rc.PhysicalResourceId), aws.ToString(rc.ChangeSetId), false)
		if err != nil {
			return Diagnosis{}, err
		}
		child := &Diagnoser{opts: d.opts, explorer: d.explorer, parents: append(slices.Clone(d.parents), aws.ToString(rc.LogicalResourceId))}
		return child.changeSet(ctx, ChangeSetFromDescription(nested), ChangeSetOptions{})
	}
	// That's odd: report the reason.
	return d.nonSpecific(ctx, cs, cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: cs.Name, ChangeSetStatus: string(cs.Status), StatusReason: cs.StatusReason}, nil)
}

// trace traces errors to the constructs that define them, and adds their context, in upstream's order: the failed hooks' details, the explanation of a known error, the investigations', then the warnings: upstream's enhanceErrors.
// The errors are investigated at once; rollbackEnabled says whether the operation rolled back.
func (d *Diagnoser) trace(ctx context.Context, errs []resourceError, rollbackEnabled bool) ([]cdkerr.ResourceProblem, error) {
	investigated, err := d.investigateAll(ctx, errs, rollbackEnabled)
	if err != nil {
		return nil, err
	}
	problems := make([]cdkerr.ResourceProblem, len(errs))
	for i, e := range errs {
		// Each problem has a list of parents of its own, so that nothing shares it (G.9-D4).
		parents := slices.Clone(e.ParentStackLogicalIDs)
		var trace *cdkerr.SourceTrace
		var err error
		if e.LogicalID != "" {
			trace, err = d.opts.Tracer.TraceResource(e.StackARN, parents, e.LogicalID)
		} else {
			trace, err = d.opts.Tracer.TraceStack(e.StackARN, parents)
		}
		if err != nil {
			return nil, err
		}
		extra, err := d.hookFailureContext(ctx, e)
		if err != nil {
			return nil, err
		}
		extra = append(extra, explainKnownError(e.Message)...)
		extra = append(extra, investigated[i]...)
		if len(e.Warnings) > 0 {
			extra = append(extra, cdkerr.DiagnosticContext{Source: "Warnings", Messages: e.Warnings})
		}
		problems[i] = cdkerr.ResourceProblem{
			StackARN:                    e.StackARN,
			TopLevelStackHierarchicalID: d.opts.TopLevelStackHierarchicalID,
			ParentStackLogicalIDs:       parents,
			LogicalID:                   e.LogicalID,
			ResourceType:                e.ResourceType,
			PhysicalID:                  e.PhysicalID,
			Message:                     e.Message,
			ErrorCode:                   e.ErrorCode,
			SourceTrace:                 trace,
			AdditionalContext:           extra,
		}
	}
	return problems, nil
}

// hookFailureContext returns the details of the hooks that failed a resource, when FetchHookFailureDetails is set.
// A resource's reason only names the hooks; their details come from GetHookResult, or else from the hook event's reason.
func (d *Diagnoser) hookFailureContext(ctx context.Context, e resourceError) ([]cdkerr.DiagnosticContext, error) {
	if !d.opts.FetchHookFailureDetails {
		return nil, nil
	}
	var out []cdkerr.DiagnosticContext
	for _, h := range e.HookFailures {
		details, ok := "", false
		if h.HookInvocationID != "" {
			var err error
			if details, ok, err = stackevents.HookResultDetails(ctx, d.opts.CFN, d.opts.IO, h.HookInvocationID); err != nil {
				return nil, err
			}
		}
		if !ok && h.HookStatusReason != "" {
			details, ok = stackevents.NormalizeHookMessage(h.HookStatusReason), true
		}
		if !ok {
			continue
		}
		lines := strings.Split(details, "\n")
		lines[0] = "Hook '" + h.HookType + "' failed: " + lines[0]
		out = append(out, cdkerr.DiagnosticContext{Source: "CloudFormation Hook (" + h.HookType + ")", Messages: lines})
	}
	return out, nil
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// errorMessage returns an error's message, as JavaScript's error.message gives it: an AWS error's message without the SDK's wrapping.
func errorMessage(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorMessage()
	}
	return err.Error()
}

// errorString returns an error as JavaScript writes one: its name, a colon and its message.
func errorString(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode() + ": " + e.ErrorMessage()
	}
	return "Error: " + err.Error()
}
