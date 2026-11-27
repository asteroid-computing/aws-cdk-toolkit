// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudtrail"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

const (
	// sweepBefore is how far before the first failure the sweep starts, since the call that failed comes before CloudFormation records the failure, sometimes by minutes.
	sweepBefore = 5 * time.Minute

	// sweepAfter is how far after the last failure the sweep ends, short so that the rollback's errors, which follow at once, are left out.
	sweepAfter = 2 * time.Minute

	maxSweepPages  = 10
	sweepPageSize  = 50
	maxEventsShown = 5

	// minIdentityKeyLength keeps out keys so short that a segment of an unrelated caller's ARN could equal one.
	minIdentityKeyLength = 4

	// deliveryLatency is how long CloudTrail can take to deliver an event, so that a sweep of a more recent failure may miss some.
	deliveryLatency = 15 * time.Minute
)

// dryRunSuccessCodes are the error codes CloudTrail records for a dry run that would have succeeded, which services make as permission checks for a resource, and which aren't failures.
var dryRunSuccessCodes = []string{"DryRunOperationException", "Client.DryRunOperation"}

// stackIdentity ties CloudTrail events to a stack's resource: key is a segment to look for in the ARNs of an event's caller.
type stackIdentity struct {
	key         string
	stackARN    string
	logicalID   string
	description string
}

// cloudTrailError is an errored CloudTrail event attributed to a stack's resource.
type cloudTrailError struct {
	stackARN    string
	logicalID   string
	description string
	message     string
}

// cloudTrailInvestigation is what the sweep found: the errors, deduplicated, earliest first, at most [maxEventsShown], and notes about the sweep itself.
type cloudTrailInvestigation struct {
	errors []cloudTrailError
	notes  []string
}

// cloudTrailEvent is what the investigation reads of a CloudTrail event.
type cloudTrailEvent struct {
	eventTime    time.Time
	eventSource  *string
	eventName    *string
	errorCode    string
	errorMessage string

	// callers are the ARNs of the calling principal, never those of the resources the call touched, which would attribute others' calls on the stack's resources to the stack.
	callers []string

	// credentialsIssuedTo is the ARN of the resource the caller's credentials were issued to, such as the Lambda function that made the call.
	credentialsIssuedTo string
}

// cloudTrail sweeps CloudTrail around the failures for errored calls made by the stacks' own roles and functions, and attributes them to their resources: upstream's investigateStackViaCloudTrail.
// The stacks' identities are the roles and functions on every page of each stack's resources, and those in principals, the ones the operation's events named.
// It returns nil when the sweep can't run: no failure has a time to bound it, no identity was found, or the lookup failed, which is a warning when it is denied and a debug message otherwise.
// It returns an error only when ctx is done or the host fails.
func (x investigator) cloudTrail(ctx context.Context, errs []resourceError, principals []stackevents.OperationPrincipal) (*cloudTrailInvestigation, error) {
	var first, last time.Time
	for _, e := range errs {
		if e.Timestamp.IsZero() {
			continue
		}
		if first.IsZero() || e.Timestamp.Before(first) {
			first = e.Timestamp
		}
		if e.Timestamp.After(last) {
			last = e.Timestamp
		}
	}
	if first.IsZero() {
		return nil, x.debugf(ctx, "CloudTrail investigation: no failure timestamps to bound the window")
	}
	start, end := first.Add(-sweepBefore), last.Add(sweepAfter)

	var stacks []string
	for _, e := range errs {
		if e.StackARN != "" && !slices.Contains(stacks, e.StackARN) {
			stacks = append(stacks, e.StackARN)
		}
	}
	var identities []stackIdentity
	for _, s := range stacks {
		ids, err := x.stackIdentities(ctx, s, principals)
		if err != nil {
			return nil, err
		}
		identities = append(identities, ids...)
	}
	if len(identities) == 0 {
		return nil, x.debugf(ctx, "CloudTrail investigation: no stack identities to correlate against")
	}

	sw, err := x.sweep(ctx, start, end)
	if err != nil || sw == nil {
		return nil, err
	}
	shown, omitted := presentEvents(correlateEvents(sw.events, identities))
	var notes []string
	if sw.truncated {
		notes = append(notes, fmt.Sprintf("(only the most recent %d CloudTrail events in the window were checked)", sw.checked))
	}
	if omitted > 0 {
		notes = append(notes, fmt.Sprintf("(%d more distinct CloudTrail error event(s) not shown)", omitted))
	}
	// The call that failed may still be on its way though an earlier one has arrived; an event from after the window says the window is complete.
	if time.Since(last) < deliveryLatency {
		delivered, err := x.deliveredPast(ctx, end)
		if err != nil {
			return nil, err
		}
		if !delivered {
			notes = append(notes, "CloudTrail delivery can lag up to 15 minutes behind the failure; re-run `cdk diagnose` in a few minutes to check for additional control-plane errors (e.g. AccessDenied).")
		}
	}
	return &cloudTrailInvestigation{errors: shown, notes: notes}, nil
}

// stackIdentities returns the identities of the stack's roles and functions, those on every page of its resources, then those principals name: upstream's buildStackIdentitySet.
// A function's identities are its name and, for an ARN, its last segment, since session ARNs hold names; a role's likewise.
// A failure to list the resources is a debug message, and the identities from the pages read and from principals are still returned.
func (x investigator) stackIdentities(ctx context.Context, stackARN string, principals []stackevents.OperationPrincipal) ([]stackIdentity, error) {
	var out []stackIdentity
	seen := map[string]bool{}
	add := func(key, logicalID, resourceType string) {
		if len(key) >= minIdentityKeyLength && !seen[key] {
			seen[key] = true
			out = append(out, stackIdentity{key: key, stackARN: stackARN, logicalID: logicalID, description: logicalID + " (" + resourceType + ")"})
		}
	}
	addPrincipal := func(logicalID, resourceType, physicalID string) {
		if stackevents.IsPrincipalType(resourceType) {
			add(physicalID, logicalID, resourceType)
			add(nameSegment(physicalID), logicalID, resourceType)
		}
	}

	pages := cloudformation.NewListStackResourcesPaginator(x.c.cfn, &cloudformation.ListStackResourcesInput{StackName: aws.String(stackARN)})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			if err := x.debugf(ctx, "CloudTrail investigation: failed to list stack resources: %s", errorMessage(err)); err != nil {
				return nil, err
			}
			break
		}
		for _, r := range page.StackResourceSummaries {
			if id, physical, t := aws.ToString(r.LogicalResourceId), aws.ToString(r.PhysicalResourceId), aws.ToString(r.ResourceType); id != "" && physical != "" && t != "" {
				addPrincipal(id, t, physical)
			}
		}
	}
	for _, p := range principals {
		if p.StackARN == stackARN {
			addPrincipal(p.LogicalID, p.ResourceType, p.PhysicalID)
		}
	}
	return out, nil
}

// sweepResult is what a sweep found: the errored events, the number of events read, and whether pages were left unread.
type sweepResult struct {
	events    []cloudTrailEvent
	checked   int
	truncated bool
}

// sweep reads up to [maxSweepPages] pages of CloudTrail's events from start to end, with no filter, and keeps those that errored, other than successful dry runs: upstream's sweepCloudTrail.
// A failed lookup gives nil: a denied one is a warning naming the permission, any other a debug message.
func (x investigator) sweep(ctx context.Context, start, end time.Time) (*sweepResult, error) {
	r := &sweepResult{}
	var next *string
	for pages := 0; ; {
		out, err := x.c.cloudtrail.LookupEvents(ctx, &cloudtrail.LookupEventsInput{StartTime: aws.Time(start), EndTime: aws.Time(end), MaxResults: aws.Int32(sweepPageSize), NextToken: next})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if isAccessDenied(err) {
				return nil, x.io.Warnf(ctx, "Could not query CloudTrail for control-plane errors: the lookup role is missing the `cloudtrail:LookupEvents` permission. Grant it to surface errors (e.g. AccessDenied) that resource logs may not show.")
			}
			return nil, x.io.Debugf(ctx, "CloudTrail investigation: lookup failed: %s", errorMessage(err))
		}
		pages++
		for _, e := range out.Events {
			r.checked++
			if ev, ok := parseCloudTrailEvent(aws.ToString(e.CloudTrailEvent)); ok && ev.errorCode != "" && !slices.Contains(dryRunSuccessCodes, ev.errorCode) {
				r.events = append(r.events, ev)
			}
		}
		next = out.NextToken
		if aws.ToString(next) == "" {
			return r, nil
		}
		if pages >= maxSweepPages {
			r.truncated = true
			return r, nil
		}
	}
}

// deliveredPast reports whether CloudTrail has delivered an event from t or later, a sign, not a promise, that it has delivered those up to t, since it doesn't deliver in order: upstream's deliveredPast.
// A failed probe is a debug message, and reports false, so that the hint to run again is kept.
func (x investigator) deliveredPast(ctx context.Context, t time.Time) (bool, error) {
	out, err := x.c.cloudtrail.LookupEvents(ctx, &cloudtrail.LookupEventsInput{StartTime: aws.Time(t), EndTime: aws.Time(time.Now()), MaxResults: aws.Int32(1)})
	if err != nil {
		return false, x.debugf(ctx, "CloudTrail investigation: delivery probe failed: %s", errorMessage(err))
	}
	return len(out.Events) > 0, nil
}

// isAccessDenied reports whether err is an AWS error named AccessDenied or AccessDeniedException: upstream's isAccessDeniedError.
func isAccessDenied(err error) bool {
	e, ok := errors.AsType[smithy.APIError](err)
	return ok && (e.ErrorCode() == "AccessDenied" || e.ErrorCode() == "AccessDeniedException")
}

// parseCloudTrailEvent reads a CloudTrail event's JSON, and reports false when it isn't a JSON object: upstream's parseCloudTrailEvent.
func parseCloudTrailEvent(s string) (cloudTrailEvent, bool) {
	var obj map[string]any
	if s == "" || json.Unmarshal([]byte(s), &obj) != nil {
		return cloudTrailEvent{}, false
	}
	str := func(v any, path ...string) (string, bool) {
		for _, k := range path {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		s, ok := v.(string)
		return s, ok
	}
	var ev cloudTrailEvent
	if t, ok := str(obj, "eventTime"); ok {
		ev.eventTime, _ = time.Parse(time.RFC3339Nano, t)
	}
	if v, ok := str(obj, "eventSource"); ok {
		ev.eventSource = &v
	}
	if v, ok := str(obj, "eventName"); ok {
		ev.eventName = &v
	}
	ev.errorCode, _ = str(obj, "errorCode")
	ev.errorMessage, _ = str(obj, "errorMessage")
	if v, ok := str(obj, "userIdentity", "arn"); ok {
		ev.callers = append(ev.callers, v)
	}
	if v, ok := str(obj, "userIdentity", "sessionContext", "sessionIssuer", "arn"); ok {
		ev.callers = append(ev.callers, v)
	}
	ev.credentialsIssuedTo, _ = str(obj, "userIdentity", "inScopeOf", "credentialsIssuedTo")
	return ev, true
}

// correlated is an event and the identity it is attributed to.
type correlated struct {
	event    cloudTrailEvent
	identity stackIdentity
}

// correlateEvents attributes each event to the identity that matches it best, and leaves out those none matches, such as the deploying principal's, whose errors are in the resources' reasons already: upstream's correlateEvents.
func correlateEvents(events []cloudTrailEvent, identities []stackIdentity) []correlated {
	var out []correlated
	for _, e := range events {
		if id, ok := mostSpecificMatch(e, identities); ok {
			out = append(out, correlated{e, id})
		}
	}
	return out
}

// mostSpecificMatch returns the identity that matches the event's caller best: the resource its credentials were issued to when the event names one, else any of its caller's ARNs; a match of the session name, which is the caller itself, beats one of the role it borrowed, and a longer key a shorter one, so that the result doesn't depend on the order of the stack's resources: upstream's mostSpecificMatch.
func mostSpecificMatch(e cloudTrailEvent, identities []stackIdentity) (stackIdentity, bool) {
	var sessions []string
	for _, c := range e.callers {
		if s := assumedRoleSessionName(c); s != "" {
			sessions = append(sessions, s)
		}
	}
	callers := e.callers
	if e.credentialsIssuedTo != "" {
		callers = []string{e.credentialsIssuedTo}
	}
	var best stackIdentity
	bestRank := -1
	for _, id := range identities {
		if !slices.ContainsFunc(callers, func(c string) bool { return identityMatches(c, id.key) }) {
			continue
		}
		rank := len(id.key)
		if slices.Contains(sessions, id.key) {
			rank += 1_000_000
		}
		if rank > bestRank {
			best, bestRank = id, rank
		}
	}
	return best, bestRank >= 0
}

// presentEvents collapses the events with the same source, name and error code into the earliest, with its own attribution and the count, and returns the first [maxEventsShown], earliest first, and how many more there were: upstream's presentEvents.
func presentEvents(events []correlated) (shown []cloudTrailError, omitted int) {
	type entry struct {
		correlated
		count int
	}
	var distinct []*entry
	byKey := map[string]*entry{}
	for _, c := range events {
		key := aws.ToString(c.event.eventSource) + "|" + aws.ToString(c.event.eventName) + "|" + c.event.errorCode
		e := byKey[key]
		if e == nil {
			e = &entry{c, 1}
			byKey[key] = e
			distinct = append(distinct, e)
			continue
		}
		e.count++
		if !c.event.eventTime.IsZero() && !e.event.eventTime.IsZero() && c.event.eventTime.Before(e.event.eventTime) {
			e.correlated = c
		}
	}
	slices.SortStableFunc(distinct, func(a, b *entry) int { return cmp.Compare(millis(a.event.eventTime), millis(b.event.eventTime)) })
	for _, e := range distinct[:min(len(distinct), maxEventsShown)] {
		shown = append(shown, cloudTrailError{stackARN: e.identity.stackARN, logicalID: e.identity.logicalID, description: e.identity.description, message: formatCloudTrailEvent(e.event, e.count)})
	}
	return shown, len(distinct) - len(shown)
}

// millis returns t in milliseconds since the epoch, and 0 for the zero time, where an event without a time sorts.
func millis(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func formatCloudTrailEvent(e cloudTrailEvent, count int) string {
	source, name := "?", "?"
	if e.eventSource != nil {
		source = *e.eventSource
	}
	if e.eventName != nil {
		name = *e.eventName
	}
	message, occurrences := "", ""
	if e.errorMessage != "" {
		message = " — " + e.errorMessage
	}
	if count > 1 {
		occurrences = fmt.Sprintf(" (%d occurrences, earliest shown)", count)
	}
	return e.errorCode + " on " + source + ":" + name + message + occurrences
}

// attributedCloudTrailContext is a CloudTrail context and the resource it belongs to.
type attributedCloudTrailContext struct {
	stackARN    string
	logicalID   string
	description string
	context     cdkerr.DiagnosticContext
}

// attributedCloudTrailContexts groups the investigation's errors by their resource, by stack and logical ID, since logical IDs repeat across nested stacks, in the order the resources first appear: upstream's attributedCloudTrailContexts.
func attributedCloudTrailContexts(inv *cloudTrailInvestigation) []attributedCloudTrailContext {
	var out []attributedCloudTrailContext
	for _, e := range inv.errors {
		i := slices.IndexFunc(out, func(a attributedCloudTrailContext) bool {
			return a.stackARN == e.stackARN && a.logicalID == e.logicalID
		})
		if i < 0 {
			out = append(out, attributedCloudTrailContext{stackARN: e.stackARN, logicalID: e.logicalID, description: e.description, context: cdkerr.DiagnosticContext{Source: "CloudTrail Errors"}})
			i = len(out) - 1
		}
		out[i].context.Messages = append(out[i].context.Messages, e.message)
	}
	return out
}

// addCloudTrailContext runs the CloudTrail investigation once for the diagnosis, and adds what it found to the problems: upstream's addCloudTrailContext.
// A finding about a resource that is a problem, by stack and logical ID, is added to that problem; the others, labelled with their resource, and the notes about the sweep are added to the first problem, since they have none of their own.
// It does nothing without exploration access or problems, and returns an error only when ctx is done or the host fails.
func (d *Diagnoser) addCloudTrailContext(ctx context.Context, problems []cdkerr.ResourceProblem, errs []resourceError, principals []stackevents.OperationPrincipal) ([]cdkerr.ResourceProblem, error) {
	if len(problems) == 0 {
		return problems, nil
	}
	c, err := d.explorer.get(ctx)
	if err != nil || c == nil {
		return problems, err
	}
	inv, err := investigator{c: c, io: d.opts.IO}.cloudTrail(ctx, errs, principals)
	if err != nil || inv == nil {
		return problems, err
	}
	attached := make([][]cdkerr.DiagnosticContext, len(problems))
	var stackLevel []cdkerr.DiagnosticContext
	for _, a := range attributedCloudTrailContexts(inv) {
		if i := slices.IndexFunc(problems, func(p cdkerr.ResourceProblem) bool { return p.LogicalID == a.logicalID && p.StackARN == a.stackARN }); i >= 0 {
			attached[i] = append(attached[i], a.context)
			continue
		}
		labelled := cdkerr.DiagnosticContext{Source: a.context.Source}
		for _, m := range a.context.Messages {
			labelled.Messages = append(labelled.Messages, a.description+": "+m)
		}
		stackLevel = append(stackLevel, labelled)
	}
	if len(inv.notes) > 0 {
		stackLevel = append(stackLevel, cdkerr.DiagnosticContext{Source: "CloudTrail", Messages: inv.notes})
	}
	attached[0] = append(attached[0], stackLevel...)
	for i := range problems {
		problems[i].AdditionalContext = append(problems[i].AdditionalContext, attached[i]...)
	}
	return problems, nil
}
