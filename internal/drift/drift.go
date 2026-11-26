// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package drift detects the drift of a deployed stack and formats it: upstream's api/drift, its detectStackDrift and its DriftFormatter (K.5).
//
// [Detect] starts CloudFormation's drift detection of a stack, waits for it, and reads the resources' drift records, as upstream's detectStackDrift does: it polls every 2 seconds, sends a trace every 10 seconds while it waits, and gives up after 5 minutes (K.5-D10).
// A detection CloudFormation reports failed fails the stack, as upstream's does, though CloudFormation keeps the results of the resources it could check (K.5-D9).
// It reads every page of the records, as upstream's has since toolkit-lib 1.44.0, so that on a large stack the resources beyond the first page aren't reported unchecked with their drift unseen (K.5-D1, which fixed upstream's defect first).
// "No drift results available" keeps upstream's meaning: there was only one page, and it has no StackResourceDrifts member.
//
// [Format] is upstream's DriftFormatter without colour (K.5-D4): the counts, the four sections, the header and the summary, as upstream writes them.
// Its construct paths come from the template's aws:cdk:path metadata, then the assembly's logical-ID metadata, as upstream's buildLogicalToPathMap reads them, and are shortened as upstream's formatLogicalId shortens them, which differs from [cloudassembly.ResourceMetadata]'s simplified path: it drops the first component, whatever it is, and a final Default as well as a final Resource.
// The map stays here until another part of the toolkit, such as the diff's formatter, needs it.
package drift

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// CloudFormation is the part of a CloudFormation client that drift detection uses.
type CloudFormation interface {
	DetectStackDrift(ctx context.Context, in *cloudformation.DetectStackDriftInput, opts ...func(*cloudformation.Options)) (*cloudformation.DetectStackDriftOutput, error)
	DescribeStackDriftDetectionStatus(ctx context.Context, in *cloudformation.DescribeStackDriftDetectionStatusInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeStackDriftDetectionStatusOutput, error)
	DescribeStackResourceDrifts(ctx context.Context, in *cloudformation.DescribeStackResourceDriftsInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeStackResourceDriftsOutput, error)
}

// The timings of upstream's waitForDriftDetection.
const (
	pollInterval    = 2 * time.Second
	checkInInterval = 10 * time.Second
	maxWait         = 5 * time.Minute
)

// Detection is what [Detect] found.
type Detection struct {
	// Available reports whether CloudFormation returned drift results; upstream reports "No drift results available" for a stack without them, and leaves the stack out of its result.
	Available bool

	// ResourceDrifts are the resources' drift records, as CloudFormation returned them.
	ResourceDrifts []types.StackResourceDrift
}

// Detect detects the drift of the named stack, waits for the detection to finish, and reads the resources' drift records: upstream's detectStackDrift.
//
// It sends traces through io: the detection's ID, a check-in every 10 seconds while it waits, the reason when the stack's drift status is UNKNOWN, and the resources whose status is UNKNOWN.
// It fails with a [cdkerr.Error] of Kind [cdkerr.KindToolkit] and Code "DriftDetectionFailed" when CloudFormation reports the detection failed, or "DriftDetectionTimeout" when it hasn't finished after 5 minutes; an AWS error is returned as it is.
// Cancelling ctx stops the wait, and the detection goes on in CloudFormation.
func Detect(ctx context.Context, cfn CloudFormation, io *iohelper.Helper, stackName string) (*Detection, error) {
	started, err := cfn.DetectStackDrift(ctx, &cloudformation.DetectStackDriftInput{StackName: aws.String(stackName)})
	if err != nil {
		return nil, err
	}
	id := aws.ToString(started.StackDriftDetectionId)
	if err := io.Tracef(ctx, "Detecting drift with ID %s for stack %s...", id, stackName); err != nil {
		return nil, err
	}
	status, err := waitForDetection(ctx, cfn, io, id)
	if err != nil {
		return nil, err
	}
	if status.StackDriftStatus == types.StackDriftStatusUnknown {
		if err := io.Tracef(ctx, "Stack drift status is UNKNOWN. This may occur when CloudFormation is unable to detect drift for at least one resource and all other resources are IN_SYNC.\nReason: %s", formatReason(status.DetectionStatusReason)); err != nil {
			return nil, err
		}
	}
	d, err := readResourceDrifts(ctx, cfn, stackName)
	if err != nil {
		return nil, err
	}
	var unknown []string
	for _, r := range d.ResourceDrifts {
		if r.StackResourceDriftStatus == types.StackResourceDriftStatusUnknown {
			unknown = append(unknown, fmt.Sprintf("  - %s: %s", aws.ToString(r.LogicalResourceId), formatReason(r.DriftStatusReason)))
		}
	}
	if len(unknown) > 0 {
		if err := io.Tracef(ctx, "Some resources have UNKNOWN drift status. This may be due to insufficient permissions or throttling:\n%s", strings.Join(unknown, "\n")); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// readResourceDrifts reads the stack's resource drift records, every page of them, with the SDK's paginator, sending no MaxResults, so that each page is the service's default.
// The results are available when the first page has a StackResourceDrifts member, or there is more than one page, as upstream's are: upstream merges each later page's records into a list, even when no page has the member.
//
// Reading every page mirrors upstream since toolkit-lib 1.44.0 (K.5-D1, #84): before it, upstream made one DescribeStackResourceDrifts call, so only the first page was read, and on a stack with more records than a page holds, the resources on later pages were reported as unchecked and their drift was never seen.
func readResourceDrifts(ctx context.Context, cfn CloudFormation, stackName string) (*Detection, error) {
	pages := cloudformation.NewDescribeStackResourceDriftsPaginator(cfn, &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String(stackName)})
	var d *Detection
	for pages.HasMorePages() {
		out, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		if d == nil {
			d = &Detection{Available: out.StackResourceDrifts != nil, ResourceDrifts: out.StackResourceDrifts}
			continue
		}
		d.Available = true
		d.ResourceDrifts = append(d.ResourceDrifts, out.StackResourceDrifts...)
	}
	return d, nil
}

// waitForDetection polls the detection with the ID until it finishes, and returns its status: upstream's waitForDriftDetection.
func waitForDetection(ctx context.Context, cfn CloudFormation, io *iohelper.Helper, id string) (*cloudformation.DescribeStackDriftDetectionStatusOutput, error) {
	deadline := time.Now().Add(maxWait)
	checkIn := time.Now().Add(checkInInterval)
	for {
		status, err := cfn.DescribeStackDriftDetectionStatus(ctx, &cloudformation.DescribeStackDriftDetectionStatusInput{StackDriftDetectionId: aws.String(id)})
		if err != nil {
			return nil, err
		}
		switch status.DetectionStatus {
		case types.StackDriftDetectionStatusDetectionComplete:
			return status, nil
		case types.StackDriftDetectionStatusDetectionFailed:
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DriftDetectionFailed", Msg: "Drift detection failed: " + formatReason(status.DetectionStatusReason)}
		}
		if time.Now().After(deadline) {
			return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "DriftDetectionTimeout", Msg: fmt.Sprintf("Drift detection failed: Timed out after %d seconds.", int(maxWait/time.Second))}
		}
		if time.Now().After(checkIn) {
			if err := io.Tracef(ctx, "Waiting for drift detection to complete..."); err != nil {
				return nil, err
			}
			checkIn = time.Now().Add(checkInInterval)
		}
		t := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

// formatReason returns a reason CloudFormation gave, trimmed, or "No reason provided" for none: upstream's formatReason.
func formatReason(reason *string) string {
	if r := strings.TrimSpace(aws.ToString(reason)); r != "" {
		return r
	}
	return "No reason provided"
}
