// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// ResourceError is a resource's failure, as a stack event reports it: upstream's ResourceError.
type ResourceError struct {
	// StackARN is the ID, an ARN, of the stack the resource is in.
	StackARN string

	// ParentStackLogicalIDs are the logical IDs of the nested stacks the resource's stack is in, outermost first.
	ParentStackLogicalIDs []string

	LogicalID    string
	ResourceType string
	PhysicalID   string

	// Message is CloudFormation's reason for the failure.
	Message string

	// ErrorCode is the failure's code, as [ErrorCode] gives it.
	ErrorCode string

	// Timestamp is when the failure was reported.
	Timestamp time.Time

	// HookFailures are the failed hooks that caused the failure.
	HookFailures []HookFailure
}

// HookFailure is a CloudFormation hook's failed invocation on a resource: upstream's ResourceHookFailure.
type HookFailure struct {
	// HookType is the hook's type name, such as Private::Guard::TestHook.
	HookType string

	// HookInvocationID identifies the invocation, whose details GetHookResult gives.
	HookInvocationID string

	// HookStatusReason is the reason on the hook's stack event, usually a terse summary.
	HookStatusReason string
}

// OperationPrincipal is a stack resource that can act as an AWS principal, seen in an event of a stack operation: upstream's OperationPrincipal.
type OperationPrincipal struct {
	// StackARN is the ID, an ARN, of the stack the resource is in.
	StackARN string

	LogicalID    string
	ResourceType string

	// PhysicalID is the role's or the function's name.
	PhysicalID string
}

// IsPrincipalType reports whether a resource of type t identifies the caller of an AWS API call in CloudTrail: a role is in the session ARN of whoever assumes it, and a Lambda function is the session name of the calls its code makes.
func IsPrincipalType(t string) bool {
	return t == "AWS::IAM::Role" || t == "AWS::Lambda::Function"
}

// ResourceErrors collects the resource failures in a stack's events, to find their root cause, and the roles and functions the events name: upstream's ResourceErrors.
// Cancellations, failures of stacks, and nested stacks' own failures are left out: a nested stack's poller reports the failure that caused them.
// The zero value is ready to use.
type ResourceErrors struct {
	errs []ResourceError

	// hooks are the failed hooks seen, by stack ID and logical ID, which the resource failures they cause name; a hook's failure comes before its resource's.
	hooks map[string][]HookFailure

	// principals are kept in the order they were first seen; principalAt indexes them by stack ID, logical ID and physical ID.
	principals  []OperationPrincipal
	principalAt map[[3]string]int
}

// All returns the errors, oldest first.
func (r *ResourceErrors) All() []ResourceError {
	return r.errs
}

// Empty reports whether there are no errors.
func (r *ResourceErrors) Empty() bool {
	return len(r.errs) == 0
}

// Messages returns the errors' messages, oldest first.
func (r *ResourceErrors) Messages() []string {
	var out []string
	for _, e := range r.errs {
		out = append(out, e.Message)
	}
	return out
}

// RootCauseErrorCode returns the code of the oldest error, the likely root cause, or "" when there are none.
func (r *ResourceErrors) RootCauseErrorCode() string {
	if len(r.errs) == 0 {
		return ""
	}
	return r.errs[0].ErrorCode
}

// Principals returns the roles and Lambda functions named in any event, in the order they were first seen, with each physical ID a resource had: those the operation created and rolled back, and both the old and the new of one it replaced, among them.
func (r *ResourceErrors) Principals() []OperationPrincipal {
	return r.principals
}

// update adds the failures among events, which come oldest first.
func (r *ResourceErrors) update(events ...ResourceEvent) {
	for _, e := range events {
		r.trackHookFailure(e.Event)
		r.trackPrincipal(e.Event)
		if isErrorEvent(e.Event) && !isCancellationEvent(e.Event) && isRegularResourceEvent(e.Event) {
			r.errs = append(r.errs, errorFromEvent(e, r.hookFailuresFor(e.Event)))
		}
	}
}

func (r *ResourceErrors) trackPrincipal(e types.StackEvent) {
	p := OperationPrincipal{StackARN: aws.ToString(e.StackId), LogicalID: aws.ToString(e.LogicalResourceId), ResourceType: aws.ToString(e.ResourceType), PhysicalID: aws.ToString(e.PhysicalResourceId)}
	if p.StackARN == "" || p.LogicalID == "" || p.PhysicalID == "" || !IsPrincipalType(p.ResourceType) {
		return
	}
	k := [3]string{p.StackARN, p.LogicalID, p.PhysicalID}
	if i, ok := r.principalAt[k]; ok {
		r.principals[i] = p
		return
	}
	if r.principalAt == nil {
		r.principalAt = map[[3]string]int{}
	}
	r.principalAt[k] = len(r.principals)
	r.principals = append(r.principals, p)
}

func (r *ResourceErrors) trackHookFailure(e types.StackEvent) {
	if !IsFailedHookStatus(e.HookStatus) || aws.ToString(e.HookType) == "" || aws.ToString(e.LogicalResourceId) == "" || aws.ToString(e.StackId) == "" {
		return
	}
	if r.hooks == nil {
		r.hooks = map[string][]HookFailure{}
	}
	k := hookFailureKey(e)
	r.hooks[k] = append(r.hooks[k], HookFailure{
		HookType:         aws.ToString(e.HookType),
		HookInvocationID: aws.ToString(e.HookInvocationId),
		HookStatusReason: aws.ToString(e.HookStatusReason),
	})
}

// hookFailuresFor returns the failed hooks recorded for e's resource that e's reason names, as in "The following hook(s) failed: [Private::Guard::TestHook]".
func (r *ResourceErrors) hookFailuresFor(e types.StackEvent) []HookFailure {
	reason := aws.ToString(e.ResourceStatusReason)
	var out []HookFailure
	for _, h := range r.hooks[hookFailureKey(e)] {
		if strings.Contains(reason, h.HookType) {
			out = append(out, h)
		}
	}
	return out
}

func hookFailureKey(e types.StackEvent) string {
	return aws.ToString(e.StackId) + "|" + aws.ToString(e.LogicalResourceId)
}

func errorFromEvent(e ResourceEvent, hooks []HookFailure) ResourceError {
	ev := e.Event
	return ResourceError{
		StackARN:              aws.ToString(ev.StackId),
		ParentStackLogicalIDs: e.ParentStackLogicalIDs,
		LogicalID:             aws.ToString(ev.LogicalResourceId),
		ResourceType:          aws.ToString(ev.ResourceType),
		PhysicalID:            aws.ToString(ev.PhysicalResourceId),
		Message:               aws.ToString(ev.ResourceStatusReason),
		ErrorCode:             ErrorCode(ev),
		Timestamp:             timestamp(ev),
		HookFailures:          hooks,
	}
}

var handlerErrorCode = regexp.MustCompile(`(?:HandlerErrorCode:|Error Code:) ([a-zA-Z0-9:-]+)`)

// ErrorCode returns the code of the failure e reports, the resource type without its "AWS::" and colons, a colon, and the handler's error code from the reason, as in "S3Bucket:AlreadyExists": upstream's extractErrorCode.
// The handler's code is [cdkerr.DeploymentUnknownError] when the reason has none.
// A resource whose type isn't an AWS type is [cdkerr.DeploymentPrivateResourceError], unless it is one of the custom resources the CDK's own library creates, whose type is kept whole, as in "CustomS3AutoDeleteObjects:UnknownError".
func ErrorCode(e types.StackEvent) string {
	t := aws.ToString(e.ResourceType)
	ours := slices.Contains(cdkCustomResourceTypes, t)
	parts := strings.Split(t, "::")
	if parts[0] != "AWS" && !ours {
		return cdkerr.DeploymentPrivateResourceError
	}
	resourceType := strings.Join(parts[1:], "")
	if ours {
		resourceType = strings.Join(parts, "")
	}
	code := cdkerr.DeploymentUnknownError
	if m := handlerErrorCode.FindStringSubmatch(aws.ToString(e.ResourceStatusReason)); m != nil {
		code = m[1]
	}
	return resourceType + ":" + code
}

// cdkCustomResourceTypes are the custom resource types that the CDK's library creates, whose failures upstream wants to tell apart.
var cdkCustomResourceTypes = []string{
	"Custom::AWS",
	"Custom::AWSCDK-EKS-Cluster",
	"Custom::AWSCDK-EKS-FargateProfile",
	"Custom::AWSCDK-EKS-HelmChart",
	"Custom::AWSCDK-EKS-KubernetesObjectValue",
	"Custom::AWSCDK-EKS-KubernetesPatch",
	"Custom::AWSCDK-EKS-KubernetesResource",
	"Custom::AWSCDKCfnJson",
	"Custom::AWSCDKCfnJsonStringify",
	"Custom::AWSCDKOpenIdConnectProvider",
	"Custom::CDKBucketDeployment",
	"Custom::CloudwatchLogResourcePolicy",
	"Custom::CrossAccountZoneDelegation",
	"Custom::CrossRegionExportReader",
	"Custom::CrossRegionExportWriter",
	"Custom::CrossRegionStringParameterReader",
	"Custom::DeleteExistingRecordSet",
	"Custom::DescribeCognitoUserPoolClient",
	"Custom::DynamoDBReplica",
	"Custom::ECRAutoDeleteImages",
	"Custom::ElasticsearchAccessPolicy",
	"Custom::LogRetention",
	"Custom::OpenSearchAccessPolicy",
	"Custom::S3AutoDeleteObjects",
	"Custom::S3BucketNotifications",
	"Custom::SyntheticsAutoDeleteUnderlyingResources",
	"Custom::Trigger",
	"Custom::UserPoolCloudFrontDomainName",
	"Custom::VpcRestrictDefaultSG",
}
