// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's cloudtrail-investigation.test.ts, whose fixtures are modelled on two failed stacks: a custom resource whose handler was denied s3:CreateBucket, and a VPC-attached function whose role couldn't call ec2:CreateNetworkInterface, a call the Lambda service makes under a session name it makes up.
// The stack's resources are read with ListStackResources, every page, where upstream's are read with DescribeStackResources.

const (
	trailAccount      = "123456789012"
	trailStackARN     = "arn:aws:cloudformation:us-east-1:" + trailAccount + ":stack/MyStack/abc"
	crFunctionName    = "MyStack-CrHandler8F2F7DBF-mMR596IDq0hl"
	crRoleName        = "MyStack-CrHandlerServiceRole2D0F6-hA5P1ui2vtp5"
	vpcRoleName       = "MyStack-VpcFnRole-MD1RNDeRclyR"
	vpcFunctionName   = "MyStack-VpcFn-iB66SjyhkS37"
	serviceSession    = "awslambda_320_20260619115800000"
	unrelatedRoleName = "other-stack-OtherRole-yyy"
)

// summary is a stack resource in ListStackResources' response.
func summary(logicalID, resourceType, physicalID string) types.StackResourceSummary {
	return types.StackResourceSummary{LogicalResourceId: aws.String(logicalID), ResourceType: aws.String(resourceType), PhysicalResourceId: aws.String(physicalID), ResourceStatus: types.ResourceStatusCreateFailed, LastUpdatedTimestamp: aws.Time(time.Now())}
}

var trailResources = []types.StackResourceSummary{
	summary("CrHandler", "AWS::Lambda::Function", crFunctionName),
	summary("CrHandlerRole", "AWS::IAM::Role", crRoleName),
	summary("VpcFn", "AWS::Lambda::Function", vpcFunctionName),
	summary("VpcFnRole", "AWS::IAM::Role", vpcRoleName),
	summary("MyCustomResource", "Custom::MyThing", "2026/06/19/[$LATEST]abc123"),
}

// listedResources answers ListStackResources with pages of the resources.
func listedResources(f *awsfake.Server, pages ...[]types.StackResourceSummary) {
	f.Handle("ListStackResources", func(c awsfake.Call) awsfake.Response {
		i := 0
		fmt.Sscan(c.Params.Get("NextToken"), &i)
		out := &cloudformation.ListStackResourcesOutput{StackResourceSummaries: pages[i]}
		if i+1 < len(pages) {
			out.NextToken = aws.String(fmt.Sprint(i + 1))
		}
		return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("ListStackResources", out)}
	})
}

// trailError is upstream's resourceError helper: the custom resource's failure, at failed.
func trailError(failed time.Time) resourceError {
	return resourceError{StackARN: trailStackARN, LogicalID: "MyCustomResource", ResourceType: "Custom::MyThing", Message: "Received response status [FAILED] from custom resource", Timestamp: failed}
}

// trailEvent is a LookupEvents event whose CloudTrailEvent is base with fields set over it.
func trailEvent(base, fields map[string]any) map[string]any {
	e := maps.Clone(base)
	maps.Copy(e, fields)
	return map[string]any{"CloudTrailEvent": jsonBody(e)}
}

// handlerEvent is a call the custom resource's handler made, in its role's session.
func handlerEvent(fields map[string]any) map[string]any {
	return trailEvent(map[string]any{
		"eventTime":    "2026-06-19T11:59:00Z",
		"eventSource":  "s3.amazonaws.com",
		"eventName":    "CreateBucket",
		"errorCode":    "AccessDenied",
		"errorMessage": "User: arn:aws:sts::" + trailAccount + ":assumed-role/" + crRoleName + "/" + crFunctionName + " is not authorized to perform: s3:CreateBucket",
		"userIdentity": map[string]any{
			"arn":            "arn:aws:sts::" + trailAccount + ":assumed-role/" + crRoleName + "/" + crFunctionName,
			"sessionContext": map[string]any{"sessionIssuer": map[string]any{"arn": "arn:aws:iam::" + trailAccount + ":role/" + crRoleName}},
			"inScopeOf":      map[string]any{"credentialsIssuedTo": "arn:aws:lambda:us-east-1:" + trailAccount + ":function:" + crFunctionName},
		},
	}, fields)
}

// serviceOnBehalfEvent is a call the Lambda service made with the VPC function's role, under a session name it made up.
func serviceOnBehalfEvent(fields map[string]any) map[string]any {
	return trailEvent(map[string]any{
		"eventTime":    "2026-06-19T11:58:00Z",
		"eventSource":  "ec2.amazonaws.com",
		"eventName":    "CreateNetworkInterface",
		"errorCode":    "Client.UnauthorizedOperation",
		"errorMessage": "User: arn:aws:sts::" + trailAccount + ":assumed-role/" + vpcRoleName + "/" + serviceSession + " is not authorized to perform: ec2:CreateNetworkInterface",
		"userIdentity": map[string]any{
			"arn":            "arn:aws:sts::" + trailAccount + ":assumed-role/" + vpcRoleName + "/" + serviceSession,
			"sessionContext": map[string]any{"sessionIssuer": map[string]any{"arn": "arn:aws:iam::" + trailAccount + ":role/" + vpcRoleName}},
		},
	}, fields)
}

// unrelatedEvent is an errored call by a principal of another stack in the account.
func unrelatedEvent() map[string]any {
	return trailEvent(map[string]any{
		"eventTime":    "2026-06-19T11:59:30Z",
		"eventSource":  "lambda.amazonaws.com",
		"eventName":    "GetFunction20150331v2",
		"errorCode":    "ResourceNotFoundException",
		"errorMessage": "Function not found: arn:aws:lambda:us-east-1:123456789012:function:other-stack-OtherFn-zzz",
		"userIdentity": map[string]any{
			"arn":            "arn:aws:sts::" + trailAccount + ":assumed-role/" + unrelatedRoleName + "/session",
			"sessionContext": map[string]any{"sessionIssuer": map[string]any{"arn": "arn:aws:iam::" + trailAccount + ":role/" + unrelatedRoleName}},
		},
	}, nil)
}

// caller is the userIdentity of a call made in role's session session, with credentials issued to issuedTo unless it is "".
func caller(role, session, issuedTo string) map[string]any {
	id := map[string]any{
		"arn":            "arn:aws:sts::" + trailAccount + ":assumed-role/" + role + "/" + session,
		"sessionContext": map[string]any{"sessionIssuer": map[string]any{"arn": "arn:aws:iam::" + trailAccount + ":role/" + role}},
	}
	if issuedTo != "" {
		id["inScopeOf"] = map[string]any{"credentialsIssuedTo": issuedTo}
	}
	return id
}

// lookupResponse is a LookupEvents response with the events, and the next token unless it is "".
func lookupResponse(next string, events ...map[string]any) awsfake.Response {
	out := map[string]any{"Events": events}
	if events == nil {
		out["Events"] = []any{}
	}
	if next != "" {
		out["NextToken"] = next
	}
	return awsfake.Response{Status: http.StatusOK, Body: jsonBody(out)}
}

// lookups answers the sweep's LookupEvents calls with sweep, and the delivery probe's, with MaxResults 1, with probe.
func lookups(t *testing.T, f *awsfake.Server, sweep, probe awsfake.Response) {
	f.Handle("LookupEvents", func(c awsfake.Call) awsfake.Response {
		if params(t, c)["MaxResults"] == float64(1) {
			return probe
		}
		return sweep
	})
}

// newTrail returns a fake of AWS whose stack holds the fixture's resources and has no events in CloudTrail, an investigator whose clients reach it, and the recorder of its messages.
func newTrail(t *testing.T) (*awsfake.Server, investigator, *toolkittest.Recorder) {
	f, x, rec := newInvestigator(t)
	listedResources(f, trailResources)
	lookups(t, f, lookupResponse(""), lookupResponse(""))
	return f, x, rec
}

// anHourAgo is when the fixture's failures happened in most tests, so that the sweep needs no delivery probe; it is whole seconds, as LookupEvents' times are sent.
func anHourAgo() time.Time {
	return time.Now().Add(-time.Hour).Truncate(time.Second)
}

// investigate runs the CloudTrail investigation of the errors, failing the test if it returns an error.
func investigate(t *testing.T, x investigator, principals []stackevents.OperationPrincipal, errs ...resourceError) *cloudTrailInvestigation {
	t.Helper()
	inv, err := x.cloudTrail(t.Context(), errs, principals)
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

// wantErrors checks that inv has an error for each logical ID, in order, whose message matches the pattern beside it.
func wantErrors(t *testing.T, inv *cloudTrailInvestigation, want ...string) {
	t.Helper()
	if inv == nil {
		t.Fatalf("no investigation, want errors %q", want)
	}
	if len(inv.errors) != len(want)/2 {
		t.Fatalf("errors = %+v, want %d", inv.errors, len(want)/2)
	}
	for i, e := range inv.errors {
		if id, pattern := want[2*i], want[2*i+1]; e.logicalID != id || !regexp.MustCompile(pattern).MatchString(e.message) {
			t.Errorf("error %d = %s: %q, want %s matching %q", i, e.logicalID, e.message, id, pattern)
		}
	}
}

func wantNote(t *testing.T, inv *cloudTrailInvestigation, pattern string) {
	t.Helper()
	if inv == nil || !regexp.MustCompile(pattern).MatchString(strings.Join(inv.notes, "\n")) {
		t.Errorf("investigation = %+v, want a note matching %q", inv, pattern)
	}
}

func TestCloudTrailCorrelation(t *testing.T) {
	failed := anHourAgo()
	vpcFn := trailError(failed)
	vpcFn.LogicalID, vpcFn.ResourceType = "VpcFn", "AWS::Lambda::Function"

	t.Run("attributes a custom-resource handler's AccessDenied to the handler function", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", handlerEvent(nil), unrelatedEvent()), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "CrHandler", `AccessDenied on s3\.amazonaws\.com:CreateBucket.*not authorized to perform: s3:CreateBucket`)
	})
	t.Run("attributes a service-on-your-behalf denial via the role name in the session ARN", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", serviceOnBehalfEvent(nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, vpcFn), "VpcFnRole", `Client\.UnauthorizedOperation on ec2\.amazonaws\.com:CreateNetworkInterface`)
	})
	t.Run("excludes errored events from unrelated principals in the same account", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", unrelatedEvent(), unrelatedEvent()), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	for _, role := range []struct{ how, name string }{{"imported by the stack", "shared-role"}, {"created by the stack", crRoleName}} {
		t.Run("excludes calls by a Lambda outside the stack that shares a role "+role.how, func(t *testing.T) {
			// The credentials name the other stack's function as the caller, so the shared role doesn't claim the call.
			f, x, _ := newTrail(t)
			event := trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "dynamodb.amazonaws.com", "eventName": "DescribeTable", "errorCode": "AccessDenied", "userIdentity": caller(role.name, "other-stack-fn", "arn:aws:lambda:us-east-1:"+trailAccount+":function:other-stack-fn")}, nil)
			lookups(t, f, lookupResponse("", event), lookupResponse(""))
			wantErrors(t, investigate(t, x, nil, trailError(failed)))
		})
	}
	t.Run("attributes calls by a stack Lambda running with an imported role", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", handlerEvent(map[string]any{"userIdentity": caller("shared-role", crFunctionName, "arn:aws:lambda:us-east-1:"+trailAccount+":function:"+crFunctionName)})), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "CrHandler", `AccessDenied`)
	})
	t.Run("attributes calls by a stack Lambda on an imported role via its session name, without inScopeOf", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", handlerEvent(map[string]any{"userIdentity": caller("shared-role", crFunctionName, "")})), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "CrHandler", `AccessDenied`)
	})
	t.Run("excludes errored calls made by the deploying principal (already in StatusReason)", func(t *testing.T) {
		f, x, _ := newTrail(t)
		id := caller("deploy-role", "AWSCloudFormation", "")
		id["invokedBy"] = "cloudformation.amazonaws.com"
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "sns.amazonaws.com", "eventName": "GetTopicAttributes", "errorCode": "AccessDenied", "userIdentity": id}, nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	for _, dryRun := range []struct {
		service string
		fields  map[string]any
	}{
		{"KMS", map[string]any{"eventSource": "kms.amazonaws.com", "eventName": "Decrypt", "errorCode": "DryRunOperationException", "errorMessage": "The request would have succeeded, but the DryRun option is set.", "requestParameters": map[string]any{"dryRun": true, "dryRunModifiers": []any{"IGNORE_CIPHERTEXT"}}}},
		{"EC2", map[string]any{"eventTime": "2026-06-19T11:57:00Z", "errorCode": "Client.DryRunOperation", "errorMessage": "Request would have succeeded, but DryRun flag is set."}},
	} {
		t.Run("excludes successful "+dryRun.service+" dry-run calls made with a stack role", func(t *testing.T) {
			f, x, _ := newTrail(t)
			lookups(t, f, lookupResponse("", serviceOnBehalfEvent(dryRun.fields), serviceOnBehalfEvent(nil)), lookupResponse(""))
			wantErrors(t, investigate(t, x, nil, vpcFn), "VpcFnRole", `Client\.UnauthorizedOperation on ec2\.amazonaws\.com:CreateNetworkInterface`)
		})
	}
	t.Run("does not correlate via resources[].ARN — only the calling principal counts", func(t *testing.T) {
		f, x, _ := newTrail(t)
		event := trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "PutBucketPolicy", "errorCode": "AccessDenied", "userIdentity": caller("some-unrelated-ci-role", "ci-session", ""), "resources": []any{map[string]any{"ARN": "arn:aws:lambda:us-east-1:" + trailAccount + ":function:" + crFunctionName}}}, nil)
		lookups(t, f, lookupResponse("", event), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	t.Run("attributes to the session-name identity (the caller) when multiple identities match", func(t *testing.T) {
		// The role comes before the function, so that taking the first match would attribute the call to the role.
		f, x, _ := newTrail(t)
		listedResources(f, []types.StackResourceSummary{summary("CrHandlerRole", "AWS::IAM::Role", crRoleName), summary("CrHandler", "AWS::Lambda::Function", crFunctionName)})
		lookups(t, f, lookupResponse("", handlerEvent(nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "CrHandler", `AccessDenied`)
	})
	t.Run("attributes to the session name over a longer role name when the credentials name no resource", func(t *testing.T) {
		// The role's name is the longer key, so that only the session name's precedence attributes the call to the function.
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", handlerEvent(map[string]any{"userIdentity": caller(crRoleName, crFunctionName, "")})), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "CrHandler", `AccessDenied`)
	})
	t.Run("does not match an identity that is a prefix of another principal name", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "CreateBucket", "errorCode": "AccessDenied", "userIdentity": caller("other-role", vpcFunctionName+"x", "")}, nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	t.Run("does not correlate via a role that is not a stack resource", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "PutBucketPolicy", "errorCode": "AccessDenied", "userIdentity": caller("imported-firehose-role", "firehose-session", "")}, nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	t.Run("does not use physical IDs of non-principal resources as identities", func(t *testing.T) {
		f, x, _ := newTrail(t)
		listedResources(f, []types.StackResourceSummary{summary("CrHandler", "AWS::Lambda::Function", crFunctionName), summary("Stage", "AWS::ApiGateway::Stage", "prod")})
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "GetObject", "errorCode": "AccessDenied", "userIdentity": caller("other-role", "prod", "")}, nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	t.Run("does not use a physical ID shorter than 4 characters as an identity", func(t *testing.T) {
		f, x, _ := newTrail(t)
		listedResources(f, []types.StackResourceSummary{summary("CrHandler", "AWS::Lambda::Function", crFunctionName), summary("Fn", "AWS::Lambda::Function", "abc")})
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "GetObject", "errorCode": "AccessDenied", "userIdentity": caller("other-role", "abc", "")}, nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)))
	})
	t.Run("uses a physical ID of exactly 4 characters as an identity", func(t *testing.T) {
		f, x, _ := newTrail(t)
		listedResources(f, []types.StackResourceSummary{summary("Fn", "AWS::Lambda::Function", "abcd")})
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "GetObject", "errorCode": "AccessDenied", "userIdentity": map[string]any{"arn": "arn:aws:sts::" + trailAccount + ":assumed-role/other-role/abcd"}}, nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "Fn", `AccessDenied`)
	})
	t.Run("matches a principal whose physical ID is an ARN by its name", func(t *testing.T) {
		// The caller's only ARN is its session's, which holds the role's name, not its ARN.
		f, x, _ := newTrail(t)
		listedResources(f, nil)
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "GetObject", "errorCode": "AccessDenied", "userIdentity": map[string]any{"arn": "arn:aws:sts::" + trailAccount + ":assumed-role/MyStack-ArnRole-xyz123/session"}}, nil)), lookupResponse(""))
		principals := []stackevents.OperationPrincipal{{StackARN: trailStackARN, LogicalID: "ArnRole", ResourceType: "AWS::IAM::Role", PhysicalID: "arn:aws:iam::" + trailAccount + ":role/MyStack-ArnRole-xyz123"}}
		wantErrors(t, investigate(t, x, principals, trailError(failed)), "ArnRole", `AccessDenied`)
	})
	t.Run("keeps the identities of the pages read when a later page of the stack's resources fails", func(t *testing.T) {
		f, x, rec := newTrail(t)
		f.Handle("ListStackResources", func(c awsfake.Call) awsfake.Response {
			if c.Params.Get("NextToken") != "" {
				return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>Invalid token</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: []types.StackResourceSummary{summary("VpcFnRole", "AWS::IAM::Role", vpcRoleName)}, NextToken: aws.String("1")})}
		})
		lookups(t, f, lookupResponse("", serviceOnBehalfEvent(nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "VpcFnRole", `CreateNetworkInterface`)
		if got, want := debugs(rec), []string{"CloudTrail investigation: failed to list stack resources: Invalid token"}; !slices.Equal(got, want) {
			t.Errorf("debug messages = %q, want %q", got, want)
		}
	})
	t.Run("correlates via a role the operation created and then rolled back", func(t *testing.T) {
		const rolledBack = "MyStack-NewFnRole-QWERTY123456"
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", serviceOnBehalfEvent(map[string]any{"userIdentity": caller(rolledBack, serviceSession, "")})), lookupResponse(""))
		principals := []stackevents.OperationPrincipal{{StackARN: trailStackARN, LogicalID: "NewFnRole", ResourceType: "AWS::IAM::Role", PhysicalID: rolledBack}}
		wantErrors(t, investigate(t, x, principals, trailError(failed)), "NewFnRole", `CreateNetworkInterface`)
	})
	t.Run("ignores operation principals of other stacks", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", unrelatedEvent()), lookupResponse(""))
		principals := []stackevents.OperationPrincipal{{StackARN: "arn:aws:cloudformation:us-east-1:" + trailAccount + ":stack/OtherStack/def", LogicalID: "OtherRole", ResourceType: "AWS::IAM::Role", PhysicalID: unrelatedRoleName}}
		wantErrors(t, investigate(t, x, principals, trailError(failed)))
	})
	t.Run("still uses the operation's principals when ListStackResources fails", func(t *testing.T) {
		f, x, rec := newTrail(t)
		f.Handle("ListStackResources", func(awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusForbidden, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDeniedException</Code><Message>not authorized</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
		})
		lookups(t, f, lookupResponse("", handlerEvent(nil)), lookupResponse(""))
		principals := []stackevents.OperationPrincipal{{StackARN: trailStackARN, LogicalID: "CrHandler", ResourceType: "AWS::Lambda::Function", PhysicalID: crFunctionName}}
		wantErrors(t, investigate(t, x, principals, trailError(failed)), "CrHandler", `AccessDenied`)
		if got, want := debugs(rec), []string{"CloudTrail investigation: failed to list stack resources: not authorized"}; !slices.Equal(got, want) {
			t.Errorf("debug messages = %q, want %q", got, want)
		}
	})
	t.Run("still uses the operation's principals when a later page of ListStackResources fails", func(t *testing.T) {
		f, x, _ := newTrail(t)
		f.Handle("ListStackResources", func(c awsfake.Call) awsfake.Response {
			if c.Params.Get("NextToken") != "" {
				return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>Invalid token</Message></Error><RequestId>1</RequestId></ErrorResponse>`}
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("ListStackResources", &cloudformation.ListStackResourcesOutput{StackResourceSummaries: []types.StackResourceSummary{summary("Queue", "AWS::SQS::Queue", "MyStack-Queue-ABCDEF123456")}, NextToken: aws.String("1")})}
		})
		lookups(t, f, lookupResponse("", handlerEvent(nil)), lookupResponse(""))
		principals := []stackevents.OperationPrincipal{{StackARN: trailStackARN, LogicalID: "CrHandler", ResourceType: "AWS::Lambda::Function", PhysicalID: crFunctionName}}
		wantErrors(t, investigate(t, x, principals, trailError(failed)), "CrHandler", `AccessDenied`)
		if got := len(f.CallsTo("ListStackResources")); got != 2 {
			t.Errorf("ListStackResources called %d times, want 2", got)
		}
	})
}

func TestCloudTrailPresentation(t *testing.T) {
	failed := anHourAgo()
	t.Run("collapses repeated identical errors and leads with the earliest distinct event", func(t *testing.T) {
		// Retries after the denial give many identical errors, which would hide the denial if the last were shown.
		f, x, _ := newTrail(t)
		var events []map[string]any
		for i := range 67 {
			events = append(events, handlerEvent(map[string]any{"eventTime": fmt.Sprintf("2026-06-19T11:59:%dZ", 10+i/10), "eventSource": "lambda.amazonaws.com", "eventName": "GetFunctionConfiguration20150331v2", "errorCode": "ResourceNotFoundException", "errorMessage": "Function not found"}))
		}
		events = append(events, serviceOnBehalfEvent(map[string]any{"eventTime": "2026-06-19T11:58:00Z"}))
		lookups(t, f, lookupResponse("", events...), lookupResponse(""))
		e := trailError(failed)
		e.LogicalID = "VpcFn"
		wantErrors(t, investigate(t, x, nil, e), "VpcFnRole", `CreateNetworkInterface`, "CrHandler", `ResourceNotFoundException.*67 occurrences`)
	})
	t.Run("caps distinct events at 5 and discloses the cut as a note", func(t *testing.T) {
		f, x, _ := newTrail(t)
		var events []map[string]any
		for i := range 7 {
			events = append(events, handlerEvent(map[string]any{"eventName": fmt.Sprint("DistinctCall", i), "eventTime": fmt.Sprintf("2026-06-19T11:59:0%dZ", i)}))
		}
		lookups(t, f, lookupResponse("", events...), lookupResponse(""))
		inv := investigate(t, x, nil, trailError(failed))
		wantErrors(t, inv, "CrHandler", `DistinctCall0`, "CrHandler", `DistinctCall1`, "CrHandler", `DistinctCall2`, "CrHandler", `DistinctCall3`, "CrHandler", `DistinctCall4`)
		wantNote(t, inv, `2 more distinct CloudTrail error event\(s\) not shown`)
	})
	t.Run("keeps the earlier event's own attribution when dedup replaces a later duplicate", func(t *testing.T) {
		// LookupEvents gives the newest first, so the later event, by another resource's principal, is read first.
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("",
			handlerEvent(map[string]any{"eventTime": "2026-06-19T12:01:00Z", "eventSource": "iam.amazonaws.com", "eventName": "PassRole", "errorCode": "AccessDenied", "errorMessage": "handler denied"}),
			serviceOnBehalfEvent(map[string]any{"eventTime": "2026-06-19T11:58:00Z", "eventSource": "iam.amazonaws.com", "eventName": "PassRole", "errorCode": "AccessDenied", "errorMessage": "vpc role denied"}),
		), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(failed)), "VpcFnRole", `vpc role denied.*2 occurrences`)
	})
	t.Run("formats an event without a message or a source", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", trailEvent(map[string]any{"errorCode": "AccessDenied", "userIdentity": caller(crRoleName, crFunctionName, "")}, nil)), lookupResponse(""))
		inv := investigate(t, x, nil, trailError(failed))
		if inv == nil || len(inv.errors) != 1 || inv.errors[0].message != "AccessDenied on ?:?" {
			t.Errorf("investigation = %+v, want one error, %q", inv, "AccessDenied on ?:?")
		}
	})
}

// seconds is t as LookupEvents' parameters give it, in seconds since the epoch.
func seconds(t time.Time) float64 {
	return float64(t.Unix())
}

func TestCloudTrailSweep(t *testing.T) {
	t.Run("sweeps without a LookupAttribute, bounded to the failure window", func(t *testing.T) {
		f, x, _ := newTrail(t)
		failed := anHourAgo()
		investigate(t, x, nil, trailError(failed))
		calls := f.CallsTo("LookupEvents")
		if len(calls) != 1 {
			t.Fatalf("LookupEvents called %d times, want once", len(calls))
		}
		wantJSONParams(t, calls[0], map[string]any{"StartTime": seconds(failed.Add(-5 * time.Minute)), "EndTime": seconds(failed.Add(2 * time.Minute)), "MaxResults": 50})
		if p := params(t, calls[0]); p["LookupAttributes"] != nil {
			t.Errorf("LookupAttributes = %v, want none", p["LookupAttributes"])
		}
	})
	t.Run("bounds the window by the earliest and the latest failure", func(t *testing.T) {
		f, x, _ := newTrail(t)
		failed := anHourAgo()
		later := trailError(failed.Add(3 * time.Minute))
		investigate(t, x, nil, later, trailError(failed), resourceError{StackARN: trailStackARN, LogicalID: "NoTime"})
		wantJSONParams(t, f.CallsTo("LookupEvents")[0], map[string]any{"StartTime": seconds(failed.Add(-5 * time.Minute)), "EndTime": seconds(failed.Add(5 * time.Minute))})
	})
	t.Run("pages through results and discloses truncation with the number of events checked", func(t *testing.T) {
		// Each page has an errored and a clean event, so the count is of the events read, not those kept.
		f, x, _ := newTrail(t)
		clean := map[string]any{"CloudTrailEvent": jsonBody(map[string]any{"eventTime": "2026-06-19T11:59:00Z", "eventSource": "s3.amazonaws.com", "eventName": "CreateBucket"})}
		lookups(t, f, lookupResponse("more", handlerEvent(nil), clean), lookupResponse(""))
		inv := investigate(t, x, nil, trailError(anHourAgo()))
		if got := len(f.CallsTo("LookupEvents")); got != 10 {
			t.Errorf("LookupEvents called %d times, want 10", got)
		}
		wantNote(t, inv, `only the most recent 20 CloudTrail events in the window were checked`)
	})
	t.Run("follows the next token until there is none", func(t *testing.T) {
		f, x, _ := newTrail(t)
		f.Handle("LookupEvents", func(c awsfake.Call) awsfake.Response {
			if params(t, c)["NextToken"] == "2" {
				return lookupResponse("", serviceOnBehalfEvent(nil))
			}
			return lookupResponse("2")
		})
		e := trailError(anHourAgo())
		e.LogicalID = "VpcFn"
		inv := investigate(t, x, nil, e)
		wantErrors(t, inv, "VpcFnRole", `CreateNetworkInterface`)
		if len(inv.notes) != 0 {
			t.Errorf("notes = %q, want none", inv.notes)
		}
	})
	t.Run("skips the sweep when no failure has a timestamp to bound the window", func(t *testing.T) {
		f, x, rec := newTrail(t)
		if inv := investigate(t, x, nil, trailError(time.Time{})); inv != nil {
			t.Errorf("investigation = %+v, want none", inv)
		}
		if got := len(f.CallsTo("LookupEvents")); got != 0 {
			t.Errorf("LookupEvents called %d times, want none", got)
		}
		if got, want := debugs(rec), []string{"CloudTrail investigation: no failure timestamps to bound the window"}; !slices.Equal(got, want) {
			t.Errorf("debug messages = %q, want %q", got, want)
		}
	})
	t.Run("skips the sweep when the stack has no roles or functions", func(t *testing.T) {
		f, x, rec := newTrail(t)
		listedResources(f, []types.StackResourceSummary{summary("Bucket", "AWS::S3::Bucket", "my-bucket")})
		if inv := investigate(t, x, nil, trailError(anHourAgo())); inv != nil {
			t.Errorf("investigation = %+v, want none", inv)
		}
		if got, want := debugs(rec), []string{"CloudTrail investigation: no stack identities to correlate against"}; !slices.Equal(got, want) {
			t.Errorf("debug messages = %q, want %q", got, want)
		}
	})
	t.Run("hints at delivery latency when the failure is recent", func(t *testing.T) {
		_, x, _ := newTrail(t)
		inv := investigate(t, x, nil, trailError(time.Now().Add(-3*time.Minute)))
		wantErrors(t, inv)
		wantNote(t, inv, "can lag up to 15 minutes")
		wantNote(t, inv, "cdk diagnose")
	})
	t.Run("hints at delivery latency even when some events already correlated", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", handlerEvent(nil)), lookupResponse(""))
		inv := investigate(t, x, nil, trailError(time.Now().Add(-3*time.Minute)))
		wantErrors(t, inv, "CrHandler", `AccessDenied`)
		wantNote(t, inv, "can lag up to 15 minutes")
	})
	t.Run("drops the delivery-latency hint once CloudTrail has delivered events from after the window", func(t *testing.T) {
		f, x, _ := newTrail(t)
		lookups(t, f, lookupResponse("", handlerEvent(nil)), lookupResponse("", unrelatedEvent()))
		failed := time.Now().Add(-10 * time.Minute).Truncate(time.Second)
		inv := investigate(t, x, nil, trailError(failed))
		wantErrors(t, inv, "CrHandler", `AccessDenied`)
		if len(inv.notes) != 0 {
			t.Errorf("notes = %q, want none", inv.notes)
		}
		// The probe starts where the sweep's window ends.
		calls := f.CallsTo("LookupEvents")
		if len(calls) != 2 {
			t.Fatalf("LookupEvents called %d times, want the sweep and the probe", len(calls))
		}
		wantJSONParams(t, calls[1], map[string]any{"StartTime": seconds(failed.Add(2 * time.Minute)), "MaxResults": 1})
	})
	t.Run("probes for delivery when the last failure is recent, however old the first", func(t *testing.T) {
		f, x, _ := newTrail(t)
		inv := investigate(t, x, nil, trailError(anHourAgo()), trailError(time.Now().Add(-3*time.Minute)))
		wantNote(t, inv, "can lag up to 15 minutes")
		if got := len(f.CallsTo("LookupEvents")); got != 2 {
			t.Errorf("LookupEvents called %d times, want the sweep and the probe", got)
		}
	})
	t.Run("ends with the context's error when it is cancelled during the delivery probe", func(t *testing.T) {
		f, x, rec := newTrail(t)
		ctx, cancel := context.WithCancel(t.Context())
		f.Handle("LookupEvents", func(c awsfake.Call) awsfake.Response {
			if params(t, c)["MaxResults"] == float64(1) {
				cancel()
			}
			return lookupResponse("")
		})
		if inv, err := x.cloudTrail(ctx, []resourceError{trailError(time.Now().Add(-3 * time.Minute))}, nil); inv != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("cloudTrail = %+v, %v, want the context's error", inv, err)
		}
		if got := debugs(rec); len(got) != 0 {
			t.Errorf("debug messages = %q, want none for a cancellation", got)
		}
	})
	t.Run("keeps the delivery-latency hint when the delivery probe fails", func(t *testing.T) {
		f, x, rec := newTrail(t)
		lookups(t, f, lookupResponse(""), awsfake.Response{Status: http.StatusBadRequest, Body: `{"__type":"ThrottlingException","message":"rate exceeded"}`})
		inv := investigate(t, x, nil, trailError(time.Now().Add(-3*time.Minute)))
		wantNote(t, inv, "can lag up to 15 minutes")
		if got, want := debugs(rec), []string{"CloudTrail investigation: delivery probe failed: rate exceeded"}; !slices.Equal(got, want) {
			t.Errorf("debug messages = %q, want %q", got, want)
		}
	})
	t.Run("stays quiet when nothing correlates and the failure is old", func(t *testing.T) {
		f, x, _ := newTrail(t)
		inv := investigate(t, x, nil, trailError(anHourAgo()))
		wantErrors(t, inv)
		if len(inv.notes) != 0 {
			t.Errorf("notes = %q, want none", inv.notes)
		}
		if got := len(f.CallsTo("LookupEvents")); got != 1 {
			t.Errorf("LookupEvents called %d times, want once, with no probe", got)
		}
	})
	t.Run("reads every page of the stack's resources", func(t *testing.T) {
		f, x, _ := newTrail(t)
		page := make([]types.StackResourceSummary, 100)
		for i := range page {
			page[i] = summary(fmt.Sprint("Bucket", i), "AWS::S3::Bucket", fmt.Sprint("bucket-", i))
		}
		listedResources(f, page, []types.StackResourceSummary{summary("VpcFnRole", "AWS::IAM::Role", vpcRoleName)})
		lookups(t, f, lookupResponse("", serviceOnBehalfEvent(nil)), lookupResponse(""))
		wantErrors(t, investigate(t, x, nil, trailError(anHourAgo())), "VpcFnRole", `CreateNetworkInterface`)
		if got := len(f.CallsTo("ListStackResources")); got != 2 {
			t.Errorf("ListStackResources called %d times, want both pages", got)
		}
	})
	t.Run("ends once ctx is done", func(t *testing.T) {
		_, x, rec := newTrail(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if inv, err := x.cloudTrail(ctx, []resourceError{trailError(anHourAgo())}, nil); inv != nil || !errors.Is(err, context.Canceled) {
			t.Errorf("cloudTrail = %+v, %v, want the context's error", inv, err)
		}
		if got := debugs(rec); len(got) != 0 {
			t.Errorf("debug messages = %q, want none for a cancellation", got)
		}
	})
}

func TestCloudTrailLookupFailures(t *testing.T) {
	// A failed lookup is a problem of the tooling, not a finding.
	t.Run("a denied LookupEvents emits an actionable warning and returns no investigation", func(t *testing.T) {
		f, x, rec := newTrail(t)
		lookups(t, f, awsfake.Response{Status: http.StatusBadRequest, Body: `{"__type":"AccessDeniedException","message":"User is not authorized to perform: cloudtrail:LookupEvents"}`}, lookupResponse(""))
		if inv := investigate(t, x, nil, trailError(anHourAgo())); inv != nil {
			t.Errorf("investigation = %+v, want none", inv)
		}
		var warnings []string
		for _, m := range rec.Messages() {
			if m.Level == iohost.LevelWarn {
				warnings = append(warnings, m.Text)
			}
		}
		if want := []string{"Could not query CloudTrail for control-plane errors: the lookup role is missing the `cloudtrail:LookupEvents` permission. Grant it to surface errors (e.g. AccessDenied) that resource logs may not show."}; !slices.Equal(warnings, want) {
			t.Errorf("warnings = %q, want %q", warnings, want)
		}
	})
	t.Run("other lookup failures degrade silently to debug", func(t *testing.T) {
		f, x, rec := newTrail(t)
		lookups(t, f, awsfake.Response{Status: http.StatusBadRequest, Body: `{"__type":"ThrottlingException","message":"rate exceeded"}`}, lookupResponse(""))
		if inv := investigate(t, x, nil, trailError(anHourAgo())); inv != nil {
			t.Errorf("investigation = %+v, want none", inv)
		}
		for _, m := range rec.Messages() {
			if m.Level == iohost.LevelWarn {
				t.Errorf("warning %q, want none", m.Text)
			}
		}
		if got, want := debugs(rec), []string{"CloudTrail investigation: lookup failed: rate exceeded"}; !slices.Equal(got, want) {
			t.Errorf("debug messages = %q, want %q", got, want)
		}
	})
}
