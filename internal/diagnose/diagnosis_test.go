// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests from upstream's diagnosis-formatting.test.ts, comparing the formatted diagnosis without the "❌ Stack MyStack:" line the diagnose action adds; the action's messages for a stack with no problem and one that couldn't be diagnosed are M.9's (G.9-D3).

func tracedError(edit func(*cdkerr.ResourceProblem)) cdkerr.ResourceProblem {
	p := cdkerr.ResourceProblem{StackARN: "arn:aws:cloudformation:us-east-1:123456789012:stack/MyStack/guid", TopLevelStackHierarchicalID: "MyStack", LogicalID: "MyBucket", ResourceType: "AWS::S3::Bucket", Message: "Access Denied"}
	if edit != nil {
		edit(&p)
	}
	return p
}

func deploymentSource(status, reason string) cdkerr.ProblemSource {
	return cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceDeployment, StackStatus: status, StatusReason: reason}
}

func TestFormat(t *testing.T) {
	tests := []struct {
		name string
		d    *cdkerr.Diagnosis
		want string
	}{
		{
			name: "deployment failure with resource errors",
			d: &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "Resource update failed"), Problems: []cdkerr.ResourceProblem{
				tracedError(nil),
				tracedError(func(p *cdkerr.ResourceProblem) {
					p.LogicalID, p.Message, p.ResourceType = "MyFunc", "Handler error: timeout", "AWS::Lambda::Function"
				}),
			}},
			want: "Resource updates failed:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Access Denied\n\nMyStack/MyFunc  (AWS::Lambda::Function MyFunc)\n  Handler error: timeout",
		},
		{
			name: "deployment failure with additional diagnostic context",
			d: &cdkerr.Diagnosis{Source: deploymentSource("CREATE_FAILED", "Resource creation failed"), Problems: []cdkerr.ResourceProblem{tracedError(func(p *cdkerr.ResourceProblem) {
				p.LogicalID, p.ResourceType, p.Message = "Service", "AWS::ECS::Service", "Error occurred during operation 'ECS Deployment Circuit Breaker was triggered'."
				p.AdditionalContext = []cdkerr.DiagnosticContext{
					{Source: "ECS Stopped Tasks", Messages: []string{"Task stopped: CannotPullContainerError: image not found", "(2 other failed task(s) not shown)"}, Link: "https://us-east-1.console.aws.amazon.com/ecs/v2/clusters/c/services/s/tasks", LinkLabel: "Tasks"},
					{Source: "CloudWatch Logs", Messages: []string{"No CloudWatch Logs found."}},
				}
			})}},
			want: "Resource updates failed:\nMyStack/Service  (AWS::ECS::Service Service)\n  Error occurred during operation 'ECS Deployment Circuit Breaker was triggered'.\n\n   Task stopped: CannotPullContainerError: image not found\n   (2 other failed task(s) not shown)\n   Tasks: https://us-east-1.console.aws.amazon.com/ecs/v2/clusters/c/services/s/tasks\n\n   No CloudWatch Logs found.",
		},
		{
			name: "deployment failure without resource errors",
			d:    &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "Resource update failed")},
			want: "Resource updates failed (UPDATE_FAILED): Resource update failed",
		},
		{
			name: "change set failure with resource errors",
			d: &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: "cdk-deploy-cs", ChangeSetStatus: "FAILED", StatusReason: "Template error"}, Problems: []cdkerr.ResourceProblem{
				tracedError(func(p *cdkerr.ResourceProblem) { p.Message = "Invalid property" }),
			}},
			want: "Failed to create change set cdk-deploy-cs:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Invalid property",
		},
		{
			name: "change set failure with multiple errors for the same resource",
			d: &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: "my-cs"}, Problems: []cdkerr.ResourceProblem{
				{ErrorCode: "PROPERTY_VALIDATION_VALIDATION_ERROR", LogicalID: "BadPolicy", Message: "Required property [PolicyDocument] not found (at /Resources/BadPolicy/Properties)", ResourceType: "AWS::IAM::Policy", TopLevelStackHierarchicalID: "TestStack"},
				{ErrorCode: "PROPERTY_VALIDATION_VALIDATION_ERROR", LogicalID: "BadPolicy", Message: "Required property [PolicyName] not found (at /Resources/BadPolicy/Properties)", ResourceType: "AWS::IAM::Policy", TopLevelStackHierarchicalID: "TestStack"},
			}},
			want: "Early validation failed for change set my-cs:\nTestStack/BadPolicy  (AWS::IAM::Policy BadPolicy)\n  Required property [PolicyDocument] not found (at /Resources/BadPolicy/Properties)\n  Required property [PolicyName] not found (at /Resources/BadPolicy/Properties)",
		},
		{
			name: "change set failure without resource errors",
			d:    &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: "cdk-deploy-cs", ChangeSetStatus: "FAILED", StatusReason: "Template format error"}},
			want: "Failed to create change set cdk-deploy-cs: Template format error",
		},
		{
			name: "early validation failure with resource errors",
			d: &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: "cdk-deploy-cs"}, Problems: []cdkerr.ResourceProblem{
				tracedError(func(p *cdkerr.ResourceProblem) { p.Message = "Resource already exists (at /Resources/MyBucket)" }),
			}},
			want: "Early validation failed for change set cdk-deploy-cs:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  Resource already exists (at /Resources/MyBucket)",
		},
		{
			name: "resource error with source trace",
			d: &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "failed"), Problems: []cdkerr.ResourceProblem{tracedError(func(p *cdkerr.ResourceProblem) {
				p.SourceTrace = &cdkerr.SourceTrace{ConstructPath: "MyStack/MyBucket/Resource", CreationStackTrace: []string{"at new Bucket (lib/bucket.ts:42)", "at new MyStack (lib/stack.ts:10)"}}
			})}},
			want: "Resource updates failed:\nMyStack/MyBucket/Resource  (AWS::S3::Bucket MyBucket)\n  Access Denied\nSource Location: at new Bucket (lib/bucket.ts:42)\n                 at new MyStack (lib/stack.ts:10)",
		},
		{
			name: "resource error in nested stack without source trace",
			d: &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "failed"), Problems: []cdkerr.ResourceProblem{tracedError(func(p *cdkerr.ResourceProblem) {
				p.ParentStackLogicalIDs = []string{"NestedStackA"}
			})}},
			want: "Resource updates failed:\nMyStack/Nested stack NestedStackA/MyBucket  (AWS::S3::Bucket MyBucket)\n  Access Denied",
		},

		// The port's own cases.
		{
			name: "a change set not ready",
			d:    &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSetNotReady, ChangeSetName: "cs", ChangeSetStatus: "CREATE_IN_PROGRESS"}},
			want: "Change set cs is still being created (CREATE_IN_PROGRESS). Try again when it's finished.",
		},
		{
			name: "a change set that can't be executed",
			d:    &cdkerr.Diagnosis{Source: cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSetNotReady, ChangeSetName: "cs", ChangeSetStatus: "FAILED", StatusReason: "The submitted information didn't contain changes."}},
			want: "Change set cs cannot be executed (FAILED): The submitted information didn't contain changes.",
		},
		{
			// Upstream writes "MyStack/" here, and joins nested stacks with commas (G.9-D4).
			name: "a stack's own problem without a construct path",
			d: &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "failed"), Problems: []cdkerr.ResourceProblem{
				tracedError(func(p *cdkerr.ResourceProblem) {
					p.LogicalID, p.ResourceType, p.Message = "", "AWS::CloudFormation::Stack", "stack failed"
				}),
				tracedError(func(p *cdkerr.ResourceProblem) {
					p.LogicalID, p.ResourceType, p.Message, p.ParentStackLogicalIDs = "", "AWS::CloudFormation::Stack", "nested failed", []string{"A", "B"}
				}),
			}},
			want: "Resource updates failed:\nMyStack  (AWS::CloudFormation::Stack)\n  stack failed\n\nMyStack/Nested stack A/Nested stack B  (AWS::CloudFormation::Stack)\n  nested failed",
		},
		{
			name: "a long message is wrapped at 120 characters",
			d: &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "failed"), Problems: []cdkerr.ResourceProblem{tracedError(func(p *cdkerr.ResourceProblem) {
				p.Message = strings.Repeat("word ", 30) + strings.Repeat("x", 130)
			})}},
			want: "Resource updates failed:\nMyStack/MyBucket  (AWS::S3::Bucket MyBucket)\n  " + strings.TrimSpace(strings.Repeat("word ", 24)) + "\n  " + strings.TrimSpace(strings.Repeat("word ", 6)) + "\n  " + strings.Repeat("x", 130),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Format(tt.d); got != tt.want {
				t.Errorf("Format() =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestFormatKeepsTheProblemsInOrder(t *testing.T) {
	d := &cdkerr.Diagnosis{Source: deploymentSource("UPDATE_FAILED", "failed"), Problems: []cdkerr.ResourceProblem{
		tracedError(func(p *cdkerr.ResourceProblem) { p.LogicalID = "Second" }),
		tracedError(func(p *cdkerr.ResourceProblem) { p.LogicalID = "First" }),
	}}
	Format(d)
	if d.Problems[0].LogicalID != "Second" {
		t.Errorf("Format reordered the problems: %+v", d.Problems)
	}
}

// The throwOnError tests from upstream's diagnosis-formatting.test.ts.
func TestErr(t *testing.T) {
	t.Run("does not throw for no-problem", func(t *testing.T) {
		if err := noProblem().Err(); err != nil {
			t.Errorf("Err() = %v, want nil", err)
		}
	})
	t.Run("throws DeploymentError for error-diagnosing", func(t *testing.T) {
		if !errors.Is(errorDiagnosing("Could not diagnose").Err(), cdkerr.ErrDeployment) {
			t.Error("Err() isn't a deployment error")
		}
	})
	code := func(d Diagnosis) string {
		e, _ := errors.AsType[*cdkerr.Error](d.Err())
		return e.DeploymentCode
	}
	t.Run("throws DeploymentError with correct error code for deployment failure", func(t *testing.T) {
		d := problem(deploymentSource("UPDATE_FAILED", "failed"), []cdkerr.ResourceProblem{tracedError(func(p *cdkerr.ResourceProblem) { p.ErrorCode = "S3:AccessDenied" })})
		if got := code(d); got != "S3:AccessDenied" {
			t.Errorf("code = %q, want S3:AccessDenied", got)
		}
	})
	t.Run("throws DeploymentError with default error code for change set failure", func(t *testing.T) {
		d := problem(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceChangeSet, ChangeSetName: "cs", ChangeSetStatus: "FAILED", StatusReason: "err"}, []cdkerr.ResourceProblem{tracedError(nil)})
		if got := code(d); got != "ChangeSetCreationFailed" {
			t.Errorf("code = %q, want ChangeSetCreationFailed", got)
		}
	})
	t.Run("throws DeploymentError with default error code for early validation failure", func(t *testing.T) {
		d := problem(cdkerr.ProblemSource{Kind: cdkerr.ProblemSourceEarlyValidation, ChangeSetName: "cs"}, []cdkerr.ResourceProblem{tracedError(nil)})
		if got := code(d); got != "EarlyValidationFailure" {
			t.Errorf("code = %q, want EarlyValidationFailure", got)
		}
	})
	t.Run("the other default codes", func(t *testing.T) {
		for kind, want := range map[cdkerr.ProblemSourceKind]string{cdkerr.ProblemSourceDeployment: "StackDeployFailed", cdkerr.ProblemSourceChangeSetNotReady: "ChangeSetNotReady"} {
			if got := code(problem(cdkerr.ProblemSource{Kind: kind}, nil)); got != want {
				t.Errorf("code for %s = %q, want %q", kind, got, want)
			}
		}
		if got := code(errorDiagnosing("x")); got != "ErrorDiagnosisFailed" {
			t.Errorf("code for an error diagnosing = %q, want ErrorDiagnosisFailed", got)
		}
	})
}

func TestStackDiagnosis(t *testing.T) {
	cause := errors.New("access denied")
	p := problem(deploymentSource("UPDATE_FAILED", "failed"), []cdkerr.ResourceProblem{tracedError(nil)})
	for _, tt := range []struct {
		name string
		d    Diagnosis
		want iohost.StackDiagnosis
	}{
		{"no problem", noProblem(), iohost.StackDiagnosis{Kind: iohost.DiagnosisNoProblem}},
		{"a problem", p, iohost.StackDiagnosis{Kind: iohost.DiagnosisProblem, Problem: p.Problem}},
		{"an error diagnosing", errorDiagnosingErr(cause), iohost.StackDiagnosis{Kind: iohost.DiagnosisError, Message: "access denied", Err: cause}},
		{"an error diagnosing without a cause", errorDiagnosing("not found"), iohost.StackDiagnosis{Kind: iohost.DiagnosisError, Message: "not found"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.d.StackDiagnosis(); got != tt.want {
				t.Errorf("StackDiagnosis() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestCompareLocale(t *testing.T) {
	// In the order JavaScript's localeCompare puts them, as Node 24 sorts them.
	want := []string{"a b", "a_b", "a-b", "a.b", "a/b", "ab", "aB", "Ab", "AB", "MyStack/Nested stack A/X", "MyStack/NestedStack/X", "Stack/_x", "Stack/-x", "Stack/1", "Stack/9", "Stack/a", "Stack/A", "Stack/bucket", "Stack/Bucket", "Stack/BucketB", "Stack/Queue", "Stack/queue2"}
	got := slices.Clone(want)
	slices.Reverse(got)
	slices.SortFunc(got, compareLocale)
	if !slices.Equal(got, want) {
		t.Errorf("sorted = %q, want %q", got, want)
	}
}

func TestWrapText(t *testing.T) {
	tests := []struct {
		n    int
		text string
		want []string
	}{
		{10, "", nil},
		{10, "short", []string{"short"}},
		{10, "one two three four", []string{"one two", "three four"}},
		{5, "abcdefgh ij", []string{"abcdefgh", "ij"}},
		// Like upstream, a line break is a place to break, not a break.
		{10, "line\nbreak here", []string{"line\nbreak", "here"}},
		// Counted in UTF-16 code units: each emoji is two.
		{5, "😀😀😀 x", []string{"😀😀😀", "x"}},
	}
	for _, tt := range tests {
		if got := wrapText(tt.n, tt.text); !slices.Equal(got, tt.want) {
			t.Errorf("wrapText(%d, %q) = %q, want %q", tt.n, tt.text, got, tt.want)
		}
	}
}
