// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake_test

import (
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The tests from upstream's fake-cloudformation.test.ts, against the model through a real SDK client, then tests of what the port adds.

const (
	templateWithResource        = `{"Resources":{"Res":{"Type":"Test::Fake::Resource"}}}`
	templateWithTwoResources    = `{"Resources":{"First":{"Type":"Test::Fake::Resource"},"Second":{"Type":"Test::Fake::Resource"}}}`
	templateWithFailingResource = `{"Resources":{"Good":{"Type":"Test::Fake::Resource"},"Bad":{"Type":"Test::Fake::Resource","Properties":{"Fail":true}}}}`
)

// run runs test in a synctest bubble, with a model and a client of it; the fake starts outside the bubble, so that its server isn't part of it.
func run(t *testing.T, test func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client)) {
	t.Helper()
	runWith(t, awsfake.CloudFormationOptions{}, test)
}

func runWith(t *testing.T, opts awsfake.CloudFormationOptions, test func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client)) {
	t.Helper()
	f := awsfake.New(t)
	m := awsfake.NewCloudFormation(f, opts)
	cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
	synctest.Test(t, func(t *testing.T) { test(t, m, cfn) })
}

// flush lets every pending step finish: upstream's flush.
func flush() {
	time.Sleep(100 * time.Millisecond)
}

func createStack(t *testing.T, cfn *cloudformation.Client, name, template string) *cloudformation.CreateStackOutput {
	t.Helper()
	out, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String(name), TemplateBody: aws.String(template)})
	if err != nil {
		t.Fatalf("CreateStack: %v", err)
	}
	flush()
	return out
}

func describeStack(t *testing.T, cfn *cloudformation.Client, name string) types.Stack {
	t.Helper()
	out, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String(name)})
	if err != nil {
		t.Fatalf("DescribeStacks: %v", err)
	}
	if len(out.Stacks) != 1 {
		t.Fatalf("DescribeStacks returned %d stacks, want 1", len(out.Stacks))
	}
	return out.Stacks[0]
}

// stackID returns the ID of the named stack, by which it can still be described once deleted.
func stackID(t *testing.T, cfn *cloudformation.Client, name string) string {
	t.Helper()
	out, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String(name)})
	if err != nil {
		t.Fatal(err)
	}
	return aws.ToString(out.Stacks[0].StackId)
}

func wantStatus(t *testing.T, cfn *cloudformation.Client, name string, want types.StackStatus) {
	t.Helper()
	if got := describeStack(t, cfn, name).StackStatus; got != want {
		t.Errorf("stack %s status = %s, want %s", name, got, want)
	}
}

func describeChangeSet(t *testing.T, cfn *cloudformation.Client, stack, name string) *cloudformation.DescribeChangeSetOutput {
	t.Helper()
	out, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{StackName: aws.String(stack), ChangeSetName: aws.String(name)})
	if err != nil {
		t.Fatalf("DescribeChangeSet: %v", err)
	}
	return out
}

func createChangeSet(t *testing.T, cfn *cloudformation.Client, in *cloudformation.CreateChangeSetInput) *cloudformation.CreateChangeSetOutput {
	t.Helper()
	out, err := cfn.CreateChangeSet(t.Context(), in)
	if err != nil {
		t.Fatalf("CreateChangeSet: %v", err)
	}
	return out
}

func executeChangeSet(t *testing.T, cfn *cloudformation.Client, in *cloudformation.ExecuteChangeSetInput) {
	t.Helper()
	if _, err := cfn.ExecuteChangeSet(t.Context(), in); err != nil {
		t.Fatalf("ExecuteChangeSet: %v", err)
	}
}

func deleteStack(t *testing.T, cfn *cloudformation.Client, name string) {
	t.Helper()
	if _, err := cfn.DeleteStack(t.Context(), &cloudformation.DeleteStackInput{StackName: aws.String(name)}); err != nil {
		t.Fatalf("DeleteStack: %v", err)
	}
}

func stackEvents(t *testing.T, cfn *cloudformation.Client, in *cloudformation.DescribeStackEventsInput) *cloudformation.DescribeStackEventsOutput {
	t.Helper()
	out, err := cfn.DescribeStackEvents(t.Context(), in)
	if err != nil {
		t.Fatalf("DescribeStackEvents: %v", err)
	}
	return out
}

func getTemplate(t *testing.T, cfn *cloudformation.Client, in *cloudformation.GetTemplateInput) string {
	t.Helper()
	out, err := cfn.GetTemplate(t.Context(), in)
	if err != nil {
		t.Fatalf("GetTemplate: %v", err)
	}
	return aws.ToString(out.TemplateBody)
}

// wantAPIError checks that err is the error CloudFormation sends with code, with a message containing msg.
func wantAPIError(t *testing.T, err error, code, msg string) {
	t.Helper()
	apiErr, ok := errors.AsType[smithy.APIError](err)
	if !ok {
		t.Fatalf("error = %v, want a %s error", err, code)
	}
	if apiErr.ErrorCode() != code || !strings.Contains(apiErr.ErrorMessage(), msg) {
		t.Errorf("error = %s %q, want %s containing %q", apiErr.ErrorCode(), apiErr.ErrorMessage(), code, msg)
	}
}

func mustTemplate(t *testing.T, body string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

func TestCreateStack(t *testing.T) {
	t.Run("returns StackId immediately", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			out, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(aws.ToString(out.StackId), "arn:aws:cloudformation") {
				t.Errorf("StackId = %q, want an ARN", aws.ToString(out.StackId))
			}
		})
	})
	t.Run("stack is CREATE_IN_PROGRESS before timer fires", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)}); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, cfn, "S", types.StackStatusCreateInProgress)
		})
	})
	t.Run("stack reaches CREATE_COMPLETE after timer", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			wantStatus(t, cfn, "S", types.StackStatusCreateComplete)
		})
	})
	t.Run("generates per-resource events on success", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithTwoResources)
			events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents
			resourceEvents := slices.DeleteFunc(events, func(e types.StackEvent) bool { return aws.ToString(e.ResourceType) == "AWS::CloudFormation::Stack" })
			// Two resources, with CREATE_IN_PROGRESS and CREATE_COMPLETE each.
			if len(resourceEvents) != 4 {
				t.Errorf("got %d resource events, want 4", len(resourceEvents))
			}
		})
	})
	t.Run("failing resource causes ROLLBACK_COMPLETE with rollback events", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithFailingResource)
			// Good succeeds and Bad fails, so the stack rolls back.
			wantStatus(t, cfn, "S", types.StackStatusRollbackComplete)
			events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents
			var deleted []string
			for _, e := range events {
				if aws.ToString(e.ResourceType) != "AWS::CloudFormation::Stack" && e.ResourceStatus == types.ResourceStatusDeleteComplete {
					deleted = append(deleted, aws.ToString(e.LogicalResourceId))
				}
			}
			if !slices.Equal(deleted, []string{"Good"}) {
				t.Errorf("deleted resources = %q, want [Good]", deleted)
			}
		})
	})
	t.Run("failing resource with DisableRollback causes CREATE_FAILED", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithFailingResource), DisableRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusCreateFailed)
		})
	})
	t.Run("throws AlreadyExistsException if stack exists", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			_, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)})
			wantAPIError(t, err, "AlreadyExistsException", "already exists")
		})
	})
	t.Run("can recreate a DELETE_COMPLETE stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			deleteStack(t, cfn, "S")
			flush()
			createStack(t, cfn, "S", templateWithResource)
			wantStatus(t, cfn, "S", types.StackStatusCreateComplete)
		})
	})
}

func TestUpdateStack(t *testing.T) {
	t.Run("updates stack to UPDATE_COMPLETE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithTwoResources)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateComplete)
		})
	})
	t.Run("throws ValidationError if stack does not exist", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("Nope"), TemplateBody: aws.String(templateWithResource)})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})
	t.Run("throws ValidationError if stack is in progress", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)}); err != nil {
				t.Fatal(err)
			}
			// No flush, so the stack is still CREATE_IN_PROGRESS.
			_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithTwoResources)})
			wantAPIError(t, err, "ValidationError", "IN_PROGRESS")
		})
	})
	t.Run("throws ValidationError if template and params unchanged", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "No updates are to be performed")
		})
	})
	t.Run("proceeds if parameters differ even with same template", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), Parameters: []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("V")}}}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateComplete)
		})
	})
	t.Run("failing resource with rollback reaches UPDATE_ROLLBACK_COMPLETE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithFailingResource)}); err != nil {
				t.Fatal(err)
			}
			flush() // UPDATE_ROLLBACK_IN_PROGRESS
			flush() // UPDATE_ROLLBACK_COMPLETE
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
		})
	})
	t.Run("failing resource with DisableRollback reaches UPDATE_FAILED", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithFailingResource), DisableRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateFailed)
		})
	})
}

func TestDeleteStack(t *testing.T) {
	t.Run("transitions to DELETE_COMPLETE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			deleteStack(t, cfn, "S")
			flush()
			// A deleted stack isn't found by name.
			_, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})
	t.Run("is a no-op if stack does not exist", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			deleteStack(t, cfn, "Nope")
		})
	})
	t.Run("is a no-op if stack is already DELETE_COMPLETE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			deleteStack(t, cfn, "S")
			flush()
			list, err := cfn.ListStacks(t.Context(), &cloudformation.ListStacksInput{})
			if err != nil {
				t.Fatal(err)
			}
			deleteStack(t, cfn, aws.ToString(list.StackSummaries[0].StackId))
		})
	})
	// resourceStatuses returns the stack's resource deletion events, oldest first, from the model, since DescribeStackEvents pages them.
	resourceStatuses := func(t *testing.T, m *awsfake.CloudFormation, stack string) []string {
		st, ok := m.Stack(stack)
		if !ok {
			t.Fatalf("no stack %s", stack)
		}
		var out []string
		for _, e := range slices.Backward(st.Events) {
			if aws.ToString(e.LogicalResourceId) != "S" && strings.HasPrefix(string(e.ResourceStatus), "DELETE") {
				out = append(out, aws.ToString(e.LogicalResourceId)+" "+string(e.ResourceStatus))
			}
		}
		return out
	}
	t.Run("deletes each resource in reverse order, with events", func(t *testing.T) {
		// G.8-D7: so that a destroy's monitor has resources to report.
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", `{"Resources":{"A":{"Type":"Test::Fake::Resource"},"B":{"Type":"Test::Fake::Resource"}}}`)
			id := stackID(t, cfn, "S")
			deleteStack(t, cfn, "S")
			flush()
			want := []string{"B DELETE_IN_PROGRESS", "B DELETE_COMPLETE", "A DELETE_IN_PROGRESS", "A DELETE_COMPLETE"}
			if got := resourceStatuses(t, m, id); !slices.Equal(got, want) {
				t.Errorf("resource events = %v, want %v", got, want)
			}
		})
	})
	t.Run("a resource with FailDelete leaves the stack DELETE_FAILED, holding it", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", `{"Resources":{"A":{"Type":"Test::Fake::Resource","Properties":{"FailDelete":true}},"B":{"Type":"Test::Fake::Resource"}}}`)
			deleteStack(t, cfn, "S")
			flush()
			wantStatus(t, cfn, "S", types.StackStatusDeleteFailed)
			want := []string{"B DELETE_IN_PROGRESS", "B DELETE_COMPLETE", "A DELETE_IN_PROGRESS", "A DELETE_FAILED"}
			if got := resourceStatuses(t, m, "S"); !slices.Equal(got, want) {
				t.Errorf("resource events = %v, want %v", got, want)
			}
			out, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("S")})
			if err != nil {
				t.Fatal(err)
			}
			if got := aws.ToString(out.Stacks[0].StackStatusReason); got != "The following resource(s) failed to delete: [A]." {
				t.Errorf("reason = %q, want A named", got)
			}
			// A second deletion tries only what is left.
			deleteStack(t, cfn, "S")
			flush()
			if got := resourceStatuses(t, m, "S"); len(got) != 6 || got[4] != "A DELETE_IN_PROGRESS" || got[5] != "A DELETE_FAILED" {
				t.Errorf("resource events = %v, want A tried again, alone", got)
			}
		})
	})
	t.Run("a stack whose creation rolled back has nothing to delete", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithFailingResource)}); err != nil {
				t.Fatal(err)
			}
			flush()
			id := stackID(t, cfn, "S")
			before := len(resourceStatuses(t, m, id))
			deleteStack(t, cfn, "S")
			flush()
			if got := resourceStatuses(t, m, id); len(got) != before {
				t.Errorf("resource events = %v, want no deletion events", got[before:])
			}
		})
	})
	t.Run("throws ValidationError if termination protection is enabled", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateTerminationProtection(t.Context(), &cloudformation.UpdateTerminationProtectionInput{StackName: aws.String("S"), EnableTerminationProtection: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			_, err := cfn.DeleteStack(t.Context(), &cloudformation.DeleteStackInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "TerminationProtection")
		})
	})
}

func TestContinueUpdateRollback(t *testing.T) {
	t.Run("transitions from UPDATE_ROLLBACK_FAILED to UPDATE_ROLLBACK_COMPLETE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", Status: "UPDATE_ROLLBACK_FAILED"})
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S")}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
		})
	})
	t.Run("throws if stack is not in UPDATE_ROLLBACK_FAILED", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			_, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "can not be continued")
		})
	})
}

// The extensions G.7-D8 made, for rollback.
func TestRollbackExtensions(t *testing.T) {
	const failsRollback = `{"Resources":{"Res":{"Type":"Test::Fake::Resource","Properties":{"FailRollback":true}},"Bad":{"Type":"Test::Fake::Resource","Properties":{"Fail":true}}}}`
	failedUpdate := func(t *testing.T, cfn *cloudformation.Client, template string) {
		t.Helper()
		if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(template), DisableRollback: aws.Bool(true)}); err != nil {
			t.Fatal(err)
		}
		flush()
		wantStatus(t, cfn, "S", types.StackStatusUpdateFailed)
	}
	resourceStatuses := func(t *testing.T, cfn *cloudformation.Client) []string {
		var out []string
		for _, e := range stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents {
			if aws.ToString(e.LogicalResourceId) != "S" {
				out = append(out, aws.ToString(e.LogicalResourceId)+" "+string(e.ResourceStatus))
			}
		}
		return out
	}
	t.Run("RollbackStack from CREATE_FAILED deletes what the creation made", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithFailingResource), DisableRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			out, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")})
			if err != nil {
				t.Fatal(err)
			}
			if aws.ToString(out.StackId) == "" || aws.ToString(out.OperationId) == "" {
				t.Errorf("RollbackStack() = %+v, want the stack's and the operation's IDs", out)
			}
			wantStatus(t, cfn, "S", types.StackStatusRollbackInProgress)
			flush()
			wantStatus(t, cfn, "S", types.StackStatusRollbackComplete)
			if got := resourceStatuses(t, cfn); got[0] != "Good DELETE_COMPLETE" {
				t.Errorf("resource events = %v, want Good deleted last", got)
			}
		})
	})
	t.Run("RollbackStack from UPDATE_FAILED restores the stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			failedUpdate(t, cfn, templateWithFailingResource)
			if _, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want %s", got, templateWithResource)
			}
		})
	})
	t.Run("a failed change set execution with rollback disabled keeps what it rolls back to", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithFailingResource)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), DisableRollback: aws.Bool(true)})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateFailed)
			if _, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")}); err != nil {
				t.Fatal(err)
			}
			flush()
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want the one before the change set, %s", got, templateWithResource)
			}
		})
	})
	t.Run("RollbackStack refuses any other status", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			_, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "can not be rolled back")
		})
	})
	t.Run("a resource that fails rollback fails the automatic rollback", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(failsRollback)}); err != nil {
				t.Fatal(err)
			}
			flush()
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackFailed)
			if got := resourceStatuses(t, cfn); got[0] != "Res UPDATE_FAILED" {
				t.Errorf("resource events = %v, want Res's rollback failed", got)
			}
		})
	})
	t.Run("ContinueUpdateRollback fails again unless the resource is skipped", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			failedUpdate(t, cfn, failsRollback)
			if _, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackFailed)
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S")}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackFailed)
			_, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ResourcesToSkip: []string{"Other"}})
			wantAPIError(t, err, "ValidationError", "can not be skipped")
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ResourcesToSkip: []string{"Res", "Nested-Stack.Inner"}}); err != nil {
				t.Fatalf("ContinueUpdateRollback() skipping the failed and a nested resource = %v", err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want %s", got, templateWithResource)
			}
		})
	})
	skippedEvents := func(t *testing.T, cfn *cloudformation.Client) []string {
		var out []string
		p := cloudformation.NewDescribeStackEventsPaginator(cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")})
		for p.HasMorePages() {
			page, err := p.NextPage(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range page.StackEvents {
				if aws.ToString(e.ResourceStatusReason) == "Resource skipped during UpdateRollback" {
					out = append(out, aws.ToString(e.LogicalResourceId)+" "+string(e.ResourceStatus))
				}
			}
		}
		return out
	}
	rollbackFailed := func(t *testing.T, cfn *cloudformation.Client) {
		t.Helper()
		createStack(t, cfn, "S", templateWithResource)
		failedUpdate(t, cfn, failsRollback)
		if _, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")}); err != nil {
			t.Fatal(err)
		}
		flush()
		wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackFailed)
	}
	t.Run("a resource skipped by name is reported skipped", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			rollbackFailed(t, cfn)
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ResourcesToSkip: []string{"Res"}}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if got := skippedEvents(t, cfn); !slices.Equal(got, []string{"Res UPDATE_COMPLETE"}) {
				t.Errorf("skipped events = %v, want Res's", got)
			}
		})
	})
	t.Run("ForceRollback skips the resources the last rollback failed on, reporting each", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			rollbackFailed(t, cfn)
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ForceRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if got := skippedEvents(t, cfn); !slices.Equal(got, []string{"Res UPDATE_COMPLETE"}) {
				t.Errorf("skipped events = %v, want Res's", got)
			}
		})
	})
	t.Run("ForceRollback skips nothing that didn't fail the last rollback", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			// Set up directly, the stack has no resource in UPDATE_FAILED, so the resource fails this rollback too.
			m.CreateStackSync(awsfake.StackSetup{Name: "S", Status: "UPDATE_ROLLBACK_FAILED", TemplateBody: failsRollback})
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ForceRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackFailed)
			if got := skippedEvents(t, cfn); len(got) != 0 {
				t.Errorf("skipped events = %v, want none", got)
			}
		})
	})
	t.Run("a resource skipped by one pass is left alone by the next", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			failedUpdate(t, cfn, `{"Resources":{"Res":{"Type":"Test::Fake::Resource","Properties":{"FailRollback":true}},"Other":{"Type":"Test::Fake::Resource","Properties":{"FailRollback":true}},"Bad":{"Type":"Test::Fake::Resource","Properties":{"Fail":true}}}}`)
			if _, err := cfn.RollbackStack(t.Context(), &cloudformation.RollbackStackInput{StackName: aws.String("S")}); err != nil {
				t.Fatal(err)
			}
			flush()
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ResourcesToSkip: []string{"Res"}}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackFailed)
			if _, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ForceRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if got := skippedEvents(t, cfn); !slices.Equal(got, []string{"Other UPDATE_COMPLETE", "Res UPDATE_COMPLETE"}) {
				t.Errorf("skipped events = %v, want Res's, then Other's", got)
			}
		})
	})
	t.Run("ForceRollback with ResourcesToSkip is refused", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			rollbackFailed(t, cfn)
			_, err := cfn.ContinueUpdateRollback(t.Context(), &cloudformation.ContinueUpdateRollbackInput{StackName: aws.String("S"), ForceRollback: aws.Bool(true), ResourcesToSkip: []string{"Res"}})
			wantAPIError(t, err, "ValidationError", "mutually exclusive")
		})
	})
	t.Run("a creation whose rollback fails ends ROLLBACK_FAILED", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(failsRollback)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusRollbackFailed)
			if got := resourceStatuses(t, cfn); got[0] != "Res DELETE_FAILED" {
				t.Errorf("resource events = %v, want Res's deletion failed", got)
			}
		})
	})
}

func TestCreateChangeSet(t *testing.T) {
	t.Run("CREATE type creates stack in REVIEW_IN_PROGRESS", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), ChangeSetType: types.ChangeSetTypeCreate, TemplateBody: aws.String(templateWithResource)})
			wantStatus(t, cfn, "S", types.StackStatusReviewInProgress)
		})
	})
	t.Run("UPDATE type requires existing stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.CreateChangeSet(t.Context(), &cloudformation.CreateChangeSetInput{StackName: aws.String("Nope"), ChangeSetName: aws.String("CS"), ChangeSetType: types.ChangeSetTypeUpdate, TemplateBody: aws.String(templateWithResource)})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})
	t.Run("starts in CREATE_PENDING, transitions through CREATE_IN_PROGRESS to CREATE_COMPLETE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			if got := describeChangeSet(t, cfn, "S", "CS").Status; got != types.ChangeSetStatusCreatePending {
				t.Errorf("status before the timer = %s, want CREATE_PENDING", got)
			}
			flush()
			cs := describeChangeSet(t, cfn, "S", "CS")
			if cs.Status != types.ChangeSetStatusCreateComplete || cs.ExecutionStatus != types.ExecutionStatusAvailable {
				t.Errorf("status after the timer = %s, %s, want CREATE_COMPLETE, AVAILABLE", cs.Status, cs.ExecutionStatus)
			}
		})
	})
	t.Run("computes Add/Remove/Modify changes", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.EditStack("S", func(st *awsfake.FakeStack) {
				st.Template = mustTemplate(t, `{"Resources":{"Keep":{"Type":"Test::Fake::Resource","Properties":{"Id":"old"}},"Remove":{"Type":"Test::Fake::Resource"}}}`)
			})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(`{"Resources":{"Keep":{"Type":"Test::Fake::Resource","Properties":{"Id":"new"}},"Added":{"Type":"Test::Fake::Resource"}}}`)})
			flush()
			var actions []string
			for _, c := range describeChangeSet(t, cfn, "S", "CS").Changes {
				actions = append(actions, string(c.ResourceChange.Action)+":"+aws.ToString(c.ResourceChange.LogicalResourceId))
			}
			slices.Sort(actions)
			if want := []string{"Add:Added", "Modify:Keep", "Remove:Remove"}; !slices.Equal(actions, want) {
				t.Errorf("changes = %q, want %q", actions, want)
			}
		})
	})
	t.Run("no-changes change set ends in FAILED", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.EditStack("S", func(st *awsfake.FakeStack) { st.Template = mustTemplate(t, `{"Resources":{"R":{"Type":"T"}}}`) })
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(`{"Resources":{"R":{"Type":"T"}}}`)})
			flush()
			cs := describeChangeSet(t, cfn, "S", "CS")
			if cs.Status != types.ChangeSetStatusFailed || !strings.Contains(aws.ToString(cs.StatusReason), "didn't contain changes") || cs.ExecutionStatus != types.ExecutionStatusUnavailable {
				t.Errorf("change set = %s %q %s, want FAILED, no changes, UNAVAILABLE", cs.Status, aws.ToString(cs.StatusReason), cs.ExecutionStatus)
			}
		})
	})
	t.Run("throws AlreadyExistsException for duplicate change set name", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			in := &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)}
			createChangeSet(t, cfn, in)
			_, err := cfn.CreateChangeSet(t.Context(), in)
			wantAPIError(t, err, "AlreadyExistsException", "already exists")
		})
	})
	t.Run("CREATE type on REVIEW_IN_PROGRESS stack reuses the stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS1"), ChangeSetType: types.ChangeSetTypeCreate, TemplateBody: aws.String(templateWithResource)})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS2"), ChangeSetType: types.ChangeSetTypeCreate, TemplateBody: aws.String(templateWithTwoResources)})
			wantStatus(t, cfn, "S", types.StackStatusReviewInProgress)
		})
	})
}

func TestDescribeChangeSet(t *testing.T) {
	t.Run("throws ChangeSetNotFoundException if not found", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			_, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("Nope")})
			wantAPIError(t, err, "ChangeSetNotFound", "does not exist")
		})
	})
	t.Run("can resolve change set by ARN without StackName", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			created := createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			out, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{ChangeSetName: created.Id})
			if err != nil {
				t.Fatal(err)
			}
			if aws.ToString(out.ChangeSetName) != "CS" || aws.ToString(out.StackName) != "S" {
				t.Errorf("got change set %s of stack %s, want CS of S", aws.ToString(out.ChangeSetName), aws.ToString(out.StackName))
			}
		})
	})
	t.Run("returns the DeploymentConfig the change set was created with, with CloudFormation's defaults", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			sent *types.DeploymentConfig
			want types.DeploymentConfig
		}{
			{"none", nil, types.DeploymentConfig{Mode: types.DeploymentConfigModeStandard, DisableRollback: aws.Bool(false)}},
			{"standard", &types.DeploymentConfig{Mode: types.DeploymentConfigModeStandard}, types.DeploymentConfig{Mode: types.DeploymentConfigModeStandard, DisableRollback: aws.Bool(false)}},
			{"express", &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress}, types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress, DisableRollback: aws.Bool(true)}},
			{"express with rollback", &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress, DisableRollback: aws.Bool(false)}, types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress, DisableRollback: aws.Bool(false)}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
					m.CreateStackSync(awsfake.StackSetup{Name: "S"})
					createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource), DeploymentConfig: tc.sent})
					flush()
					got := describeChangeSet(t, cfn, "S", "CS").DeploymentConfig
					if got == nil || got.Mode != tc.want.Mode || aws.ToBool(got.DisableRollback) != aws.ToBool(tc.want.DisableRollback) || got.DisableRollback == nil {
						t.Errorf("DeploymentConfig = %+v, want %+v", got, tc.want)
					}
				})
			})
		}
	})
}

func TestExecuteChangeSet(t *testing.T) {
	t.Run("applies template and transitions to CREATE_COMPLETE for CREATE type", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), ChangeSetType: types.ChangeSetTypeCreate, TemplateBody: aws.String(templateWithResource)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusCreateComplete)
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want %s", got, templateWithResource)
			}
		})
	})
	t.Run("transitions to UPDATE_COMPLETE for UPDATE type", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithTwoResources)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateComplete)
		})
	})
	t.Run("throws InvalidChangeSetStatus if not AVAILABLE", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			// No flush, so the change set is still CREATE_PENDING.
			_, err := cfn.ExecuteChangeSet(t.Context(), &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			wantAPIError(t, err, "InvalidChangeSetStatus", "cannot be executed")
		})
	})
	t.Run("removes executed change set from stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			_, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			wantAPIError(t, err, "ChangeSetNotFound", "does not exist")
		})
	})
	t.Run("can resolve by ARN without StackName", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			created := createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{ChangeSetName: created.Id})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateComplete)
		})
	})
}

func TestDeleteChangeSet(t *testing.T) {
	t.Run("removes change set from stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			if _, err := cfn.DeleteChangeSet(t.Context(), &cloudformation.DeleteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")}); err != nil {
				t.Fatal(err)
			}
			_, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			wantAPIError(t, err, "ChangeSetNotFound", "does not exist")
		})
	})
	t.Run("is a no-op if change set does not exist but stack does", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			if _, err := cfn.DeleteChangeSet(t.Context(), &cloudformation.DeleteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("Nope")}); err != nil {
				t.Fatal(err)
			}
		})
	})
	t.Run("REVIEW_IN_PROGRESS stack remains after deleting its only change set", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), ChangeSetType: types.ChangeSetTypeCreate, TemplateBody: aws.String(templateWithResource)})
			flush()
			if _, err := cfn.DeleteChangeSet(t.Context(), &cloudformation.DeleteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")}); err != nil {
				t.Fatal(err)
			}
			wantStatus(t, cfn, "S", types.StackStatusReviewInProgress)
		})
	})
}

func TestDescribeStacksDeploymentConfig(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		m.CreateStackSync(awsfake.StackSetup{Name: "S", DeploymentConfig: &types.DeploymentConfig{Mode: types.DeploymentConfigModeExpress}})
		out, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("S")})
		if err != nil {
			t.Fatal(err)
		}
		if dc := out.Stacks[0].DeploymentConfig; dc == nil || dc.Mode != types.DeploymentConfigModeExpress {
			t.Errorf("DeploymentConfig = %+v, want the one set up", dc)
		}
	})
}

func TestDescribeStacks(t *testing.T) {
	t.Run("throws ValidationError for non-existent stack", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("Nope")})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})
	t.Run("returns stack by name", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if got := aws.ToString(describeStack(t, cfn, "S").StackName); got != "S" {
				t.Errorf("StackName = %q, want S", got)
			}
		})
	})
	t.Run("returns stack by stack ID (ARN)", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			out := createStack(t, cfn, "S", templateWithResource)
			if got := aws.ToString(describeStack(t, cfn, aws.ToString(out.StackId)).StackName); got != "S" {
				t.Errorf("StackName = %q, want S", got)
			}
		})
	})
	t.Run("DELETE_COMPLETE stack is only findable by ARN", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			out := createStack(t, cfn, "S", templateWithResource)
			deleteStack(t, cfn, "S")
			flush()
			_, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "does not exist")
			wantStatus(t, cfn, aws.ToString(out.StackId), types.StackStatusDeleteComplete)
		})
	})
	t.Run("without StackName returns all non-deleted stacks", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "A", templateWithResource)
			createStack(t, cfn, "B", templateWithResource)
			createStack(t, cfn, "C", templateWithResource)
			deleteStack(t, cfn, "B")
			flush()
			out, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{})
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, s := range out.Stacks {
				names = append(names, aws.ToString(s.StackName))
			}
			slices.Sort(names)
			if !slices.Equal(names, []string{"A", "C"}) {
				t.Errorf("stacks = %q, want [A C]", names)
			}
		})
	})
}

func TestListStacks(t *testing.T) {
	t.Run("returns all stacks including deleted", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "A", templateWithResource)
			createStack(t, cfn, "B", templateWithResource)
			deleteStack(t, cfn, "A")
			flush()
			out, err := cfn.ListStacks(t.Context(), &cloudformation.ListStacksInput{})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.StackSummaries) != 2 {
				t.Errorf("got %d stacks, want 2", len(out.StackSummaries))
			}
		})
	})
	t.Run("filters by StackStatusFilter", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "A", templateWithResource)
			createStack(t, cfn, "B", templateWithResource)
			deleteStack(t, cfn, "A")
			flush()
			out, err := cfn.ListStacks(t.Context(), &cloudformation.ListStacksInput{StackStatusFilter: []types.StackStatus{types.StackStatusDeleteComplete}})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.StackSummaries) != 1 || aws.ToString(out.StackSummaries[0].StackName) != "A" {
				t.Errorf("got %d stacks, want only A", len(out.StackSummaries))
			}
		})
	})
}

func TestGetTemplate(t *testing.T) {
	t.Run("returns stack template as JSON string", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want %s", got, templateWithResource)
			}
		})
	})
	t.Run("throws if stack does not exist", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.GetTemplate(t.Context(), &cloudformation.GetTemplateInput{StackName: aws.String("Nope")})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})
	t.Run("returns change set template when ChangeSetName is provided", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithTwoResources)})
			flush()
			// Byte for byte, so the resources keep their order.
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")}); got != templateWithTwoResources {
				t.Errorf("template = %s, want %s", got, templateWithTwoResources)
			}
		})
	})
	t.Run("resolves change set by ARN without StackName", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			created := createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{ChangeSetName: created.Id}); got != templateWithResource {
				t.Errorf("template = %s, want %s", got, templateWithResource)
			}
		})
	})
}

func TestGetTemplateSummary(t *testing.T) {
	t.Run("returns parameters and resource types from TemplateBody", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			out, err := cfn.GetTemplateSummary(t.Context(), &cloudformation.GetTemplateSummaryInput{TemplateBody: aws.String(`{"Parameters":{"P":{"Type":"String","Default":"x"}},"Resources":{"R":{"Type":"AWS::S3::Bucket"}}}`)})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.Parameters) == 0 || aws.ToString(out.Parameters[0].ParameterKey) != "P" {
				t.Errorf("parameters = %v, want P first", out.Parameters)
			}
			if !slices.Equal(out.ResourceTypes, []string{"AWS::S3::Bucket"}) {
				t.Errorf("resource types = %q, want [AWS::S3::Bucket]", out.ResourceTypes)
			}
		})
	})
	t.Run("uses stack template when StackName is provided", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			out, err := cfn.GetTemplateSummary(t.Context(), &cloudformation.GetTemplateSummaryInput{StackName: aws.String("S")})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(out.ResourceTypes, []string{"Test::Fake::Resource"}) {
				t.Errorf("resource types = %q, want [Test::Fake::Resource]", out.ResourceTypes)
			}
		})
	})
}

func TestDescribeStackEvents(t *testing.T) {
	t.Run("returns events in reverse chronological order", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents
			if first, last := events[0].ResourceStatus, events[len(events)-1].ResourceStatus; first != types.ResourceStatusCreateComplete || last != types.ResourceStatusCreateInProgress {
				t.Errorf("newest and oldest events = %s, %s, want CREATE_COMPLETE, CREATE_IN_PROGRESS", first, last)
			}
		})
	})
	t.Run("includes stack-level and resource-level events", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents
			var resourceTypes []string
			for _, e := range events {
				resourceTypes = append(resourceTypes, aws.ToString(e.ResourceType))
			}
			if !slices.Contains(resourceTypes, "AWS::CloudFormation::Stack") || !slices.Contains(resourceTypes, "Test::Fake::Resource") {
				t.Errorf("event resource types = %q, want the stack's and the resource's", resourceTypes)
			}
		})
	})
}

func TestUpdateTerminationProtection(t *testing.T) {
	t.Run("sets and returns StackId", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			created := createStack(t, cfn, "S", templateWithResource)
			out, err := cfn.UpdateTerminationProtection(t.Context(), &cloudformation.UpdateTerminationProtectionInput{StackName: aws.String("S"), EnableTerminationProtection: aws.Bool(true)})
			if err != nil {
				t.Fatal(err)
			}
			if aws.ToString(out.StackId) != aws.ToString(created.StackId) {
				t.Errorf("StackId = %q, want %q", aws.ToString(out.StackId), aws.ToString(created.StackId))
			}
			if !aws.ToBool(describeStack(t, cfn, "S").EnableTerminationProtection) {
				t.Error("EnableTerminationProtection = false, want true")
			}
		})
	})
}

func TestPagination(t *testing.T) {
	t.Run("DescribeStacks paginates", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.Reset(awsfake.CloudFormationOptions{PageSize: 2})
			for _, name := range []string{"S0", "S1", "S2", "S3", "S4"} {
				createStack(t, cfn, name, templateWithResource)
			}
			var sizes []int
			var token *string
			for range 3 {
				page, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{NextToken: token})
				if err != nil {
					t.Fatal(err)
				}
				sizes, token = append(sizes, len(page.Stacks)), page.NextToken
			}
			if !slices.Equal(sizes, []int{2, 2, 1}) || token != nil {
				t.Errorf("page sizes = %v, last token %v, want [2 2 1] and none", sizes, aws.ToString(token))
			}
		})
	})
	t.Run("ListStacks paginates", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.Reset(awsfake.CloudFormationOptions{PageSize: 2})
			for _, name := range []string{"S0", "S1", "S2"} {
				createStack(t, cfn, name, templateWithResource)
			}
			page1, err := cfn.ListStacks(t.Context(), &cloudformation.ListStacksInput{})
			if err != nil {
				t.Fatal(err)
			}
			page2, err := cfn.ListStacks(t.Context(), &cloudformation.ListStacksInput{NextToken: page1.NextToken})
			if err != nil {
				t.Fatal(err)
			}
			if len(page1.StackSummaries) != 2 || page1.NextToken == nil || len(page2.StackSummaries) != 1 || page2.NextToken != nil {
				t.Errorf("pages of %d and %d stacks, tokens %q and %q, want 2 with a token and 1 without", len(page1.StackSummaries), len(page2.StackSummaries), aws.ToString(page1.NextToken), aws.ToString(page2.NextToken))
			}
		})
	})
	t.Run("DescribeStackEvents paginates", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.Reset(awsfake.CloudFormationOptions{PageSize: 2})
			createStack(t, cfn, "S", templateWithTwoResources)
			page := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")})
			if len(page.StackEvents) != 2 || page.NextToken == nil {
				t.Errorf("first page has %d events and token %q, want 2 and a token", len(page.StackEvents), aws.ToString(page.NextToken))
			}
		})
	})
	t.Run("DescribeChangeSet paginates over Changes", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.Reset(awsfake.CloudFormationOptions{PageSize: 1})
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithTwoResources)})
			flush()
			page1 := describeChangeSet(t, cfn, "S", "CS")
			page2, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), NextToken: page1.NextToken})
			if err != nil {
				t.Fatal(err)
			}
			if len(page1.Changes) != 1 || page1.NextToken == nil || len(page2.Changes) != 1 || page2.NextToken != nil {
				t.Errorf("pages of %d and %d changes, tokens %q and %q, want 1 with a token and 1 without", len(page1.Changes), len(page2.Changes), aws.ToString(page1.NextToken), aws.ToString(page2.NextToken))
			}
		})
	})
}

// The SDK's typed errors replace upstream's checks of the error's name (L.1-D8).
func TestErrorBehavior(t *testing.T) {
	t.Run("errors have .name matching AWS error code", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("Nope")})
			wantAPIError(t, err, "ValidationError", "")
		})
	})
	t.Run("ChangeSetNotFoundException has correct name", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			_, err := cfn.DescribeChangeSet(t.Context(), &cloudformation.DescribeChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("Nope")})
			if _, ok := errors.AsType[*types.ChangeSetNotFoundException](err); !ok {
				t.Errorf("error = %v, want a ChangeSetNotFoundException", err)
			}
		})
	})
	t.Run("AlreadyExistsException has correct name", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			_, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)})
			if _, ok := errors.AsType[*types.AlreadyExistsException](err); !ok {
				t.Errorf("error = %v, want an AlreadyExistsException", err)
			}
		})
	})
}

func TestTestControl(t *testing.T) {
	t.Run("reset clears all state", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			m.Reset(awsfake.CloudFormationOptions{})
			_, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})
	t.Run("alwaysFailResources causes all deploys to fail", func(t *testing.T) {
		runWith(t, awsfake.CloudFormationOptions{AlwaysFailResources: true}, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			wantStatus(t, cfn, "S", types.StackStatusRollbackComplete)
		})
	})
	t.Run("failFirstDeploy fails first deploy then auto-clears", func(t *testing.T) {
		runWith(t, awsfake.CloudFormationOptions{FailFirstDeploy: true}, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S1", templateWithResource)
			wantStatus(t, cfn, "S1", types.StackStatusRollbackComplete)
			createStack(t, cfn, "S2", templateWithResource)
			wantStatus(t, cfn, "S2", types.StackStatusCreateComplete)
		})
	})
	t.Run("overrideChangeSetChanges overrides computed changes", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.OverrideNextChangeSetChanges([]types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionAdd, LogicalResourceId: aws.String("Custom")}}})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			changes := describeChangeSet(t, cfn, "S", "CS").Changes
			if len(changes) != 1 || aws.ToString(changes[0].ResourceChange.LogicalResourceId) != "Custom" {
				t.Errorf("changes = %v, want only Custom", changes)
			}
			if m.PendingOverrides() {
				t.Error("the override is still pending, want it used up")
			}
		})
	})
	t.Run("overrideChangeSetChanges=[] forces FAILED status", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.OverrideNextChangeSetChanges([]types.Change{})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			if got := describeChangeSet(t, cfn, "S", "CS").Status; got != types.ChangeSetStatusFailed {
				t.Errorf("status = %s, want FAILED", got)
			}
		})
	})
	t.Run("overrideChangeSetStatus overrides entire status", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.OverrideNextChangeSetStatus("FAILED", "Custom reason", "UNAVAILABLE")
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			cs := describeChangeSet(t, cfn, "S", "CS")
			if cs.Status != types.ChangeSetStatusFailed || aws.ToString(cs.StatusReason) != "Custom reason" {
				t.Errorf("change set = %s %q, want FAILED \"Custom reason\"", cs.Status, aws.ToString(cs.StatusReason))
			}
			if m.PendingOverrides() {
				t.Error("the override is still pending, want it used up")
			}
		})
	})
}

func TestOperationID(t *testing.T) {
	t.Run("all events from createStack share the same OperationId", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithTwoResources)
			events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents
			for _, e := range events {
				if e.OperationId == nil || aws.ToString(e.OperationId) != aws.ToString(events[0].OperationId) {
					t.Errorf("event %s has OperationId %q, want %q", aws.ToString(e.EventId), aws.ToString(e.OperationId), aws.ToString(events[0].OperationId))
				}
			}
		})
	})
	t.Run("different operations get different OperationIds", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			createOp := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents[0].OperationId
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithTwoResources)}); err != nil {
				t.Fatal(err)
			}
			flush()
			updateOp := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents[0].OperationId
			if createOp == nil || updateOp == nil || *createOp == *updateOp {
				t.Errorf("OperationIds %q and %q, want two different ones", aws.ToString(createOp), aws.ToString(updateOp))
			}
		})
	})
	t.Run("executeChangeSet events have OperationId", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithTwoResources)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			if events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents; events[0].OperationId == nil {
				t.Error("the newest event has no OperationId")
			}
		})
	})
}

func TestDescribeEvents(t *testing.T) {
	failedEvents := func(cfn *cloudformation.Client, t *testing.T, changeSet string) []types.OperationEvent {
		t.Helper()
		out, err := cfn.DescribeEvents(t.Context(), &cloudformation.DescribeEventsInput{StackName: aws.String("S"), ChangeSetName: aws.String(changeSet), Filters: &types.EventFilter{FailedEvents: aws.Bool(true)}})
		if err != nil {
			t.Fatal(err)
		}
		return out.OperationEvents
	}
	t.Run("returns primed early validation errors", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.OverrideNextEarlyValidationErrors(awsfake.EarlyValidationError{LogicalID: "MyBucket", ResourceType: "AWS::S3::Bucket", StatusReason: "Resource already exists", Path: "/Resources/MyBucket", Name: "NAME_CONFLICT_VALIDATION"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			cs := describeChangeSet(t, cfn, "S", "CS")
			if cs.Status != types.ChangeSetStatusFailed || !strings.Contains(aws.ToString(cs.StatusReason), "EarlyValidation") {
				t.Errorf("change set = %s %q, want FAILED for early validation", cs.Status, aws.ToString(cs.StatusReason))
			}
			events := failedEvents(cfn, t, "CS")
			if len(events) != 1 {
				t.Fatalf("got %d events, want 1", len(events))
			}
			if e := events[0]; aws.ToString(e.LogicalResourceId) != "MyBucket" || aws.ToString(e.ValidationStatusReason) != "Resource already exists" || aws.ToString(e.ValidationPath) != "/Resources/MyBucket" {
				t.Errorf("event = %s %q %s, want MyBucket's validation error", aws.ToString(e.LogicalResourceId), aws.ToString(e.ValidationStatusReason), aws.ToString(e.ValidationPath))
			}
		})
	})
	t.Run("auto-clears overrideEarlyValidationErrors after use", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.OverrideNextEarlyValidationErrors(awsfake.EarlyValidationError{LogicalID: "X", StatusReason: "err", Path: "/Resources/X"})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS1"), TemplateBody: aws.String(templateWithResource)})
			flush()
			if m.PendingOverrides() {
				t.Error("the override is still pending, want it used up")
			}
		})
	})
	t.Run("throws on unsupported query (no ChangeSetName)", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			_, err := cfn.DescribeEvents(t.Context(), &cloudformation.DescribeEventsInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "only supports")
		})
	})
	t.Run("throws on unsupported query (no FailedEvents filter)", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			_, err := cfn.DescribeEvents(t.Context(), &cloudformation.DescribeEventsInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			wantAPIError(t, err, "ValidationError", "only supports")
		})
	})
	t.Run("returns a stack's operation events by the operation's ID", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.EditStack("S", func(st *awsfake.FakeStack) {
				st.OperationEvents = []types.OperationEvent{{EventId: aws.String("e1"), OperationId: aws.String("op-1")}, {EventId: aws.String("e2"), OperationId: aws.String("op-2")}}
			})
			out, err := cfn.DescribeEvents(t.Context(), &cloudformation.DescribeEventsInput{StackName: aws.String("S"), OperationId: aws.String("op-2"), Filters: &types.EventFilter{FailedEvents: aws.Bool(true)}})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.OperationEvents) != 1 || aws.ToString(out.OperationEvents[0].EventId) != "e2" {
				t.Errorf("events = %v, want e2", out.OperationEvents)
			}
			_, err = cfn.DescribeEvents(t.Context(), &cloudformation.DescribeEventsInput{StackName: aws.String("Missing"), OperationId: aws.String("op-2"), Filters: &types.EventFilter{FailedEvents: aws.Bool(true)}})
			wantAPIError(t, err, "ValidationError", "does not exist")
		})
	})

	// Upstream's override sets the failure, then lets the computed status replace it (L.1-D5).
	t.Run("a failure-events override keeps the change set FAILED", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S"})
			m.OverrideNextChangeSetFailureEvents(types.OperationEvent{EventId: aws.String("e1"), LogicalResourceId: aws.String("Res"), ResourceStatusReason: aws.String("boom")})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource)})
			flush()
			if cs := describeChangeSet(t, cfn, "S", "CS"); cs.Status != types.ChangeSetStatusFailed || cs.ExecutionStatus != types.ExecutionStatusUnavailable {
				t.Errorf("change set = %s, %s, want FAILED, UNAVAILABLE", cs.Status, cs.ExecutionStatus)
			}
			if events := failedEvents(cfn, t, "CS"); len(events) != 1 || aws.ToString(events[0].EventId) != "e1" {
				t.Errorf("events = %v, want e1", events)
			}
		})
	})
}

// Tests of the fixes L.1-D5 made to upstream's model, and of what the port adds.
func TestModelFixes(t *testing.T) {
	t.Run("a rolled-back change set execution restores the template", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithFailingResource), Tags: []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}}})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want the one before the update, %s", got, templateWithResource)
			}
			if tags := describeStack(t, cfn, "S").Tags; len(tags) != 0 {
				t.Errorf("tags = %v, want none", tags)
			}
		})
	})
	t.Run("event pages don't shift as events arrive", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.Reset(awsfake.CloudFormationOptions{PageSize: 2})
			createStack(t, cfn, "S", templateWithTwoResources)
			before, _ := m.Stack("S")
			page1 := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")})
			// A new event arrives at the front between pages.
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)}); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range page1.StackEvents {
				got = append(got, aws.ToString(e.EventId))
			}
			for token := page1.NextToken; token != nil; {
				page := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S"), NextToken: token})
				for _, e := range page.StackEvents {
					got = append(got, aws.ToString(e.EventId))
				}
				token = page.NextToken
			}
			var want []string
			for _, e := range before.Events {
				want = append(want, aws.ToString(e.EventId))
			}
			if !slices.Equal(got, want) {
				t.Errorf("paged events = %q, want each event before the update once, %q", got, want)
			}
		})
	})
	t.Run("a recreated stack leaves the deleted one findable by ID", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			first := createStack(t, cfn, "S", templateWithResource)
			deleteStack(t, cfn, "S")
			flush()
			second := createStack(t, cfn, "S", templateWithTwoResources)
			wantStatus(t, cfn, aws.ToString(first.StackId), types.StackStatusDeleteComplete)
			if got := describeStack(t, cfn, "S").StackId; aws.ToString(got) != aws.ToString(second.StackId) {
				t.Errorf("stack S has ID %q, want the new stack's, %q", aws.ToString(got), aws.ToString(second.StackId))
			}
		})
	})
	t.Run("IDs are deterministic and ARNs name the call's region", func(t *testing.T) {
		var ids []string
		for range 2 {
			f := awsfake.New(t)
			awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
			cfn := cloudformation.NewFromConfig(f.ConfigFor("eu-west-2"))
			out, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)})
			if err != nil {
				t.Fatal(err)
			}
			ids = append(ids, aws.ToString(out.StackId))
		}
		if ids[0] != ids[1] || !strings.HasPrefix(ids[0], "arn:aws:cloudformation:eu-west-2:123456789012:stack/S/") {
			t.Errorf("stack IDs = %q, want two equal IDs in eu-west-2", ids)
		}
	})
	t.Run("setup can give a stack outputs", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			outputs := []types.Output{{OutputKey: aws.String("Url"), OutputValue: aws.String("https://example.com"), Description: aws.String("The URL")}}
			m.CreateStackSync(awsfake.StackSetup{Name: "S", Outputs: outputs})
			got := describeStack(t, cfn, "S").Outputs
			if len(got) != 1 || aws.ToString(got[0].OutputKey) != "Url" || aws.ToString(got[0].OutputValue) != "https://example.com" || aws.ToString(got[0].Description) != "The URL" {
				t.Errorf("outputs = %v, want Url", got)
			}
		})
	})
	t.Run("responses round-trip through the SDK", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			created := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
			want := awsfake.StackSetup{
				Name:                  "S",
				Status:                "UPDATE_COMPLETE",
				StatusReason:          "a <reason> & more",
				TemplateBody:          templateWithResource,
				Parameters:            []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("")}},
				Tags:                  []types.Tag{{Key: aws.String("k"), Value: aws.String("v")}},
				Capabilities:          []string{"CAPABILITY_IAM"},
				NotificationARNs:      []string{"arn:aws:sns:us-east-1:123456789012:topic"},
				TerminationProtection: true,
				RoleARN:               "arn:aws:iam::123456789012:role/r",
				CreationTime:          created,
			}
			id := m.CreateStackSync(want)
			got := describeStack(t, cfn, "S")
			if aws.ToString(got.StackId) != id || got.StackStatus != types.StackStatusUpdateComplete || aws.ToString(got.StackStatusReason) != want.StatusReason || !got.CreationTime.Equal(created) || got.LastUpdatedTime != nil {
				t.Errorf("stack = %s %s %q %v %v, want %s UPDATE_COMPLETE %q %v and no update time", aws.ToString(got.StackId), got.StackStatus, aws.ToString(got.StackStatusReason), got.CreationTime, got.LastUpdatedTime, id, want.StatusReason, created)
			}
			if !reflect.DeepEqual(got.Parameters, want.Parameters) || !reflect.DeepEqual(got.Tags, want.Tags) || !slices.Equal(got.Capabilities, []types.Capability{types.CapabilityCapabilityIam}) || !slices.Equal(got.NotificationARNs, want.NotificationARNs) {
				t.Errorf("stack = %v %v %v %v, want %v %v %v %v", got.Parameters, got.Tags, got.Capabilities, got.NotificationARNs, want.Parameters, want.Tags, want.Capabilities, want.NotificationARNs)
			}
			if !aws.ToBool(got.EnableTerminationProtection) || aws.ToString(got.RoleARN) != want.RoleARN {
				t.Errorf("termination protection %v and role %q, want true and %q", aws.ToBool(got.EnableTerminationProtection), aws.ToString(got.RoleARN), want.RoleARN)
			}
		})
	})
	t.Run("a YAML template body is read as YAML", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", "Resources:\n  Res:\n    Type: Test::Fake::Resource\n")
			if got := getTemplate(t, cfn, &cloudformation.GetTemplateInput{StackName: aws.String("S")}); got != templateWithResource {
				t.Errorf("template = %s, want %s", got, templateWithResource)
			}
		})
	})
}

// The extensions G.2-D6 made, for direct deployment.
func TestDirectDeploymentExtensions(t *testing.T) {
	param := func(k, v string) types.Parameter {
		return types.Parameter{ParameterKey: aws.String(k), ParameterValue: aws.String(v)}
	}
	previous := types.Parameter{ParameterKey: aws.String("P"), UsePreviousValue: aws.Bool(true)}
	t.Run("an update with only a template URL counts as a change", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateURL: aws.String("https://bucket.s3.amazonaws.com/t.json")}); err != nil {
				t.Fatalf("UpdateStack() = %v, want it to go ahead", err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateComplete)
		})
	})
	t.Run("an update keeping a parameter's previous value changes nothing", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, Parameters: []types.Parameter{param("P", "v")}})
			_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource), Parameters: []types.Parameter{previous}})
			wantAPIError(t, err, "ValidationError", "No updates are to be performed")
		})
	})
	t.Run("an update keeping a parameter's previous value applies the value", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, Parameters: []types.Parameter{param("P", "v")}})
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithTwoResources), Parameters: []types.Parameter{previous}}); err != nil {
				t.Fatal(err)
			}
			flush()
			if got := describeStack(t, cfn, "S").Parameters; len(got) != 1 || aws.ToString(got[0].ParameterValue) != "v" || got[0].UsePreviousValue != nil {
				t.Errorf("parameters = %+v, want P=v", got)
			}
		})
	})
	t.Run("a change set keeping a parameter's previous value has no changes", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, Parameters: []types.Parameter{param("P", "v")}})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource), Parameters: []types.Parameter{previous}})
			flush()
			if got := describeChangeSet(t, cfn, "S", "CS"); got.Status != types.ChangeSetStatusFailed {
				t.Errorf("change set status = %s, want FAILED for no changes", got.Status)
			}
		})
	})
	for _, status := range []string{"CREATE_FAILED", "UPDATE_FAILED"} {
		t.Run("a "+status+" stack is updated only with rollback disabled", func(t *testing.T) {
			run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
				m.CreateStackSync(awsfake.StackSetup{Name: "S", Status: status, TemplateBody: templateWithResource})
				_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithTwoResources)})
				wantAPIError(t, err, "ValidationError", status+" state and can not be updated")
				if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithTwoResources), DisableRollback: aws.Bool(true)}); err != nil {
					t.Errorf("UpdateStack() with rollback disabled = %v, want it to go ahead", err)
				}
			})
		})
	}
}

// The parameters a stack records, as G.6's skip check reads them.
func TestStackParameters(t *testing.T) {
	const withDefaults = `{"Parameters": {"A": {"Type": "String"}, "B": {"Type": "String", "Default": "b"}, "N": {"Type": "Number", "Default": 5}}, "Resources": {"Res": {"Type": "Test::Fake::Resource"}}}`
	t.Run("a stack records the defaults of the parameters not sent", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(withDefaults), Parameters: []types.Parameter{{ParameterKey: aws.String("A"), ParameterValue: aws.String("a")}}}); err != nil {
				t.Fatal(err)
			}
			flush()
			got := map[string]string{}
			for _, p := range describeStack(t, cfn, "S").Parameters {
				got[aws.ToString(p.ParameterKey)] = aws.ToString(p.ParameterValue)
			}
			if len(got) != 3 || got["A"] != "a" || got["B"] != "b" || got["N"] != "5" {
				t.Errorf("parameters = %v, want A=a, B=b and N=5", got)
			}
		})
	})
	t.Run("parameters sent in another order change nothing", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(withDefaults), Parameters: []types.Parameter{{ParameterKey: aws.String("A"), ParameterValue: aws.String("a")}}}); err != nil {
				t.Fatal(err)
			}
			flush()
			previous := func(k string) types.Parameter {
				return types.Parameter{ParameterKey: aws.String(k), UsePreviousValue: aws.Bool(true)}
			}
			_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(withDefaults), Parameters: []types.Parameter{previous("N"), previous("B"), previous("A")}})
			wantAPIError(t, err, "ValidationError", "No updates are to be performed")
		})
	})
}

func TestHandle(t *testing.T) {
	t.Run("a handler answers an operation", func(t *testing.T) {
		f := awsfake.New(t)
		f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			name := c.Params.Get("StackName")
			return awsfake.Response{Status: http.StatusOK, Body: "<DescribeStacksResponse><DescribeStacksResult><Stacks><member><StackName>" + name + "</StackName><StackStatus>CREATE_COMPLETE</StackStatus></member></Stacks></DescribeStacksResult></DescribeStacksResponse>"}
		})
		cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
		got := describeStack(t, cfn, "Mine")
		if aws.ToString(got.StackName) != "Mine" || got.StackStatus != types.StackStatusCreateComplete {
			t.Errorf("stack = %s %s, want Mine CREATE_COMPLETE", aws.ToString(got.StackName), got.StackStatus)
		}
	})
	t.Run("responses set with On win over the model", func(t *testing.T) {
		f := awsfake.New(t)
		m := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
		m.CreateStackSync(awsfake.StackSetup{Name: "S"})
		f.On("DescribeStacks", "<DescribeStacksResponse><DescribeStacksResult><Stacks><member><StackName>S</StackName><StackStatus>UPDATE_FAILED</StackStatus></member></Stacks></DescribeStacksResult></DescribeStacksResponse>")
		cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
		wantStatus(t, cfn, "S", types.StackStatusUpdateFailed)
	})
	t.Run("a wrapped operation fails once, then reaches the model", func(t *testing.T) {
		f := awsfake.New(t)
		m := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
		m.CreateStackSync(awsfake.StackSetup{Name: "S"})
		failed := false
		f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			if !failed {
				failed = true
				return awsfake.Response{Status: http.StatusBadRequest, Body: "<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error><RequestId>1</RequestId></ErrorResponse>"}
			}
			return m.Serve(c)
		})
		cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
		_, err := cfn.DescribeStacks(t.Context(), &cloudformation.DescribeStacksInput{StackName: aws.String("S")})
		wantAPIError(t, err, "Throttling", "Rate exceeded")
		wantStatus(t, cfn, "S", types.StackStatusCreateComplete)
		if got := len(f.CallsTo("DescribeStacks")); got != 2 {
			t.Errorf("got %d calls to DescribeStacks, want 2", got)
		}
	})
	t.Run("the model's steps run on the caller's bubble clock", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			start := time.Now()
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)}); err != nil {
				t.Fatal(err)
			}
			time.Sleep(19 * time.Millisecond)
			wantStatus(t, cfn, "S", types.StackStatusCreateInProgress)
			time.Sleep(2 * time.Millisecond)
			wantStatus(t, cfn, "S", types.StackStatusCreateComplete)
			if events := stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String("S")}).StackEvents; !events[0].Timestamp.Equal(start.Add(20 * time.Millisecond)) {
				t.Errorf("the stack completed at %v, want 20ms after %v", events[0].Timestamp, start)
			}
		})
	})
}

// listResources returns every page of the stack's resources, as logical ID to physical ID, and their logical IDs in order.
func listResources(t *testing.T, cfn *cloudformation.Client, name string) (map[string]string, []string) {
	t.Helper()
	ids := map[string]string{}
	var order []string
	p := cloudformation.NewListStackResourcesPaginator(cfn, &cloudformation.ListStackResourcesInput{StackName: aws.String(name)})
	for p.HasMorePages() {
		page, err := p.NextPage(t.Context())
		if err != nil {
			t.Fatalf("ListStackResources: %v", err)
		}
		for _, r := range page.StackResourceSummaries {
			if r.ResourceStatus != types.ResourceStatusCreateComplete || r.LastUpdatedTimestamp == nil || aws.ToString(r.ResourceType) == "" {
				t.Errorf("resource summary %+v, want a type, CREATE_COMPLETE and a timestamp", r)
			}
			ids[aws.ToString(r.LogicalResourceId)] = aws.ToString(r.PhysicalResourceId)
			order = append(order, aws.ToString(r.LogicalResourceId))
		}
	}
	return ids, order
}

// deployBody executes a change set of the stack named name, which exists, with body, and lets it finish.
func deployBody(t *testing.T, cfn *cloudformation.Client, name, body string) {
	t.Helper()
	createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String(name), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(body)})
	flush()
	executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String(name), ChangeSetName: aws.String("CS")})
	flush()
}

// stackOutputs returns the stack's outputs, as key to value.
func stackOutputs(t *testing.T, cfn *cloudformation.Client, name string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, o := range describeStack(t, cfn, name).Outputs {
		out[aws.ToString(o.OutputKey)] = aws.ToString(o.OutputValue)
	}
	return out
}

// Tests of the physical IDs, outputs and retained resources the model adds for orphaning (M.5-D10).
func TestResourcesOutputsAndRetention(t *testing.T) {
	t.Run("a created stack's resources have physical IDs, every page of them", func(t *testing.T) {
		runWith(t, awsfake.CloudFormationOptions{PageSize: 1}, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithTwoResources)
			ids, order := listResources(t, cfn, "S")
			if !slices.Equal(order, []string{"First", "Second"}) || !strings.HasPrefix(ids["First"], "s-first-") || !strings.HasPrefix(ids["Second"], "s-second-") || ids["First"] == ids["Second"] {
				t.Errorf("resources %v in order %q, want First and Second with distinct physical IDs", ids, order)
			}
			if st, _ := m.Stack("S"); st.PhysicalIDs["First"] != ids["First"] {
				t.Errorf("the model's physical IDs %v, want those listed, %v", st.PhysicalIDs, ids)
			}
		})
	})
	t.Run("setup keeps the physical IDs given and gives the others theirs", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			given := map[string]string{"First": "my-first"}
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithTwoResources, PhysicalIDs: given})
			given["First"] = "changed"
			ids, _ := listResources(t, cfn, "S")
			if ids["First"] != "my-first" || !strings.HasPrefix(ids["Second"], "s-second-") {
				t.Errorf("resources %v, want First's given ID and one for Second", ids)
			}
			st, _ := m.Stack("S")
			st.PhysicalIDs["First"] = "edited"
			if again, _ := m.Stack("S"); again.PhysicalIDs["First"] != "my-first" {
				t.Errorf("Stack's copy shares the model's physical IDs")
			}
		})
	})
	t.Run("an update keeps the physical IDs of the resources it keeps and forgets the others", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithTwoResources)
			before, _ := listResources(t, cfn, "S")
			deployBody(t, cfn, "S", `{"Resources":{"First":{"Type":"Test::Fake::Resource"},"Third":{"Type":"Test::Fake::Resource"}}}`)
			after, order := listResources(t, cfn, "S")
			if !slices.Equal(order, []string{"First", "Third"}) || after["First"] != before["First"] || !strings.HasPrefix(after["Third"], "s-third-") {
				t.Errorf("resources %v after the update, want First's %s kept and Third given one", after, before["First"])
			}
			if st, _ := m.Stack("S"); len(st.PhysicalIDs) != 2 {
				t.Errorf("physical IDs %v, want Second's forgotten", st.PhysicalIDs)
			}
			if r := m.RetainedResources(); len(r) != 0 {
				t.Errorf("retained %+v, want none: Second wasn't retained", r)
			}
		})
	})
	t.Run("a creation that failed without rollback holds the resources it created, with their physical IDs", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithFailingResource), DisableRollback: aws.Bool(true)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantStatus(t, cfn, "S", types.StackStatusCreateFailed)
			if ids, order := listResources(t, cfn, "S"); !slices.Equal(order, []string{"Good"}) || !strings.HasPrefix(ids["Good"], "s-good-") {
				t.Errorf("resources %v, want Good with its physical ID", ids)
			}
		})
	})
	t.Run("a stack created again under its name gets new physical IDs", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", templateWithResource)
			first, _ := listResources(t, cfn, "S")
			deleteStack(t, cfn, "S")
			flush()
			createStack(t, cfn, "S", templateWithResource)
			if second, _ := listResources(t, cfn, "S"); second["Res"] == first["Res"] {
				t.Errorf("the new stack's resource has the deleted one's physical ID, %s", first["Res"])
			}
		})
	})
	t.Run("a stack that doesn't exist has no resources to list", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.ListStackResources(t.Context(), &cloudformation.ListStackResourcesInput{StackName: aws.String("S")})
			wantAPIError(t, err, "ValidationError", "Stack with id S does not exist")
		})
	})
	t.Run("a stack whose creation rolled back holds no resources", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", Status: "ROLLBACK_COMPLETE", TemplateBody: templateWithResource})
			if ids, _ := listResources(t, cfn, "S"); len(ids) != 0 {
				t.Errorf("resources %v, want none", ids)
			}
		})
	})
	t.Run("a deployment resolves the outputs of its template", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, PhysicalIDs: map[string]string{"Res": "res-1"}, Parameters: []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("pv")}}})
			deployBody(t, cfn, "S", `{"Parameters":{"P":{"Type":"String"}},"Resources":{"Res":{"Type":"Test::Fake::Resource"}},"Outputs":{
				"Lit":{"Value":"literal","Description":"a literal"},
				"Ref":{"Value":{"Ref":"Res"}},
				"Param":{"Value":{"Ref":"P"}},
				"Att":{"Value":{"Fn::GetAtt":["Res","Arn"]}},
				"Other":{"Value":{"Fn::Join":["-",["a","b"]]}},
				"Unknown":{"Value":{"Ref":"AWS::Region"}},
				"Two":{"Value":{"Ref":"Res","Extra":1}},
				"OddAtt":{"Value":{"Fn::GetAtt":["Missing","Arn"]}}}}`)
			want := map[string]string{"Lit": "literal", "Ref": "res-1", "Param": "pv", "Att": "res-1.Arn", "Other": `{"Fn::Join":["-",["a","b"]]}`, "Unknown": `{"Ref":"AWS::Region"}`, "Two": `{"Ref":"Res","Extra":1}`, "OddAtt": `{"Fn::GetAtt":["Missing","Arn"]}`}
			if got := stackOutputs(t, cfn, "S"); !reflect.DeepEqual(got, want) {
				t.Errorf("outputs = %v, want %v", got, want)
			}
			if d := describeStack(t, cfn, "S").Outputs[0]; aws.ToString(d.OutputKey) != "Lit" || aws.ToString(d.Description) != "a literal" {
				t.Errorf("first output %+v, want Lit with its description", d)
			}
		})
	})
	t.Run("a created stack and an updated one resolve their outputs", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", `{"Resources":{"Res":{"Type":"Test::Fake::Resource"}},"Outputs":{"O":{"Value":{"Ref":"Res"}}}}`)
			ids, _ := listResources(t, cfn, "S")
			if got := stackOutputs(t, cfn, "S"); got["O"] != ids["Res"] {
				t.Errorf("outputs after CreateStack = %v, want O = %s", got, ids["Res"])
			}
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(`{"Resources":{"Res":{"Type":"Test::Fake::Resource"}},"Outputs":{"O":{"Value":"x"}}}`)}); err != nil {
				t.Fatal(err)
			}
			flush()
			if got := stackOutputs(t, cfn, "S"); got["O"] != "x" {
				t.Errorf("outputs after UpdateStack = %v, want O = x", got)
			}
		})
	})
	t.Run("outputs set up stay unless a template has outputs, and go with the template's", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, Outputs: []types.Output{{OutputKey: aws.String("Set"), OutputValue: aws.String("up")}}})
			deployBody(t, cfn, "S", templateWithTwoResources)
			if got := stackOutputs(t, cfn, "S"); got["Set"] != "up" || len(got) != 1 {
				t.Errorf("outputs = %v, want those set up", got)
			}
			deployBody(t, cfn, "S", `{"Resources":{"First":{"Type":"Test::Fake::Resource"}},"Outputs":{"O":{"Value":"v"}}}`)
			if got := stackOutputs(t, cfn, "S"); got["O"] != "v" || len(got) != 1 {
				t.Errorf("outputs = %v, want the template's", got)
			}
			deployBody(t, cfn, "S", templateWithResource)
			if got := stackOutputs(t, cfn, "S"); len(got) != 0 {
				t.Errorf("outputs = %v, want none once the template has none", got)
			}
		})
	})
	t.Run("a failed update changes no physical IDs or outputs and retains nothing", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", `{"Resources":{"Keep":{"Type":"Test::Fake::Resource","DeletionPolicy":"Retain"}},"Outputs":{"O":{"Value":"before"}}}`)
			before, _ := listResources(t, cfn, "S")
			deployBody(t, cfn, "S", `{"Resources":{"New":{"Type":"Test::Fake::Resource","Properties":{"Fail":true}}},"Outputs":{"O":{"Value":"after"}}}`)
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			if after, _ := listResources(t, cfn, "S"); !reflect.DeepEqual(after, before) {
				t.Errorf("resources %v after a failed update, want %v", after, before)
			}
			if got := stackOutputs(t, cfn, "S"); got["O"] != "before" {
				t.Errorf("outputs = %v, want those from before", got)
			}
			if r := m.RetainedResources(); len(r) != 0 {
				t.Errorf("retained %+v, want none", r)
			}
		})
	})
	t.Run("an update that leaves out a resource with DeletionPolicy Retain retains it", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", `{"Resources":{"Kept":{"Type":"AWS::S3::Bucket","DeletionPolicy":"Retain"},"Gone":{"Type":"Test::Fake::Resource","DeletionPolicy":"Delete"},"Stay":{"Type":"Test::Fake::Resource"}}}`)
			ids, _ := listResources(t, cfn, "S")
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(`{"Resources":{"Stay":{"Type":"Test::Fake::Resource"}}}`)}); err != nil {
				t.Fatal(err)
			}
			flush()
			want := []awsfake.RetainedResource{{StackName: "S", StackID: stackID(t, cfn, "S"), LogicalID: "Kept", Type: "AWS::S3::Bucket", PhysicalID: ids["Kept"]}}
			if got := m.RetainedResources(); !reflect.DeepEqual(got, want) {
				t.Errorf("retained %+v, want %+v", got, want)
			}
			if got, _ := listResources(t, cfn, "S"); len(got) != 1 {
				t.Errorf("resources %v, want Stay alone", got)
			}
		})
	})
	t.Run("deleting a stack skips and retains its resources with DeletionPolicy Retain", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			createStack(t, cfn, "S", `{"Resources":{"Kept":{"Type":"AWS::S3::Bucket","DeletionPolicy":"Retain"},"Gone":{"Type":"Test::Fake::Resource"}}}`)
			ids, _ := listResources(t, cfn, "S")
			id := stackID(t, cfn, "S")
			deleteStack(t, cfn, "S")
			flush()
			wantStatus(t, cfn, id, types.StackStatusDeleteComplete)
			want := []awsfake.RetainedResource{{StackName: "S", StackID: id, LogicalID: "Kept", Type: "AWS::S3::Bucket", PhysicalID: ids["Kept"]}}
			if got := m.RetainedResources(); !reflect.DeepEqual(got, want) {
				t.Errorf("retained %+v, want %+v", got, want)
			}
			var statuses []string
			for _, e := range stackEvents(t, cfn, &cloudformation.DescribeStackEventsInput{StackName: aws.String(id)}).StackEvents {
				if aws.ToString(e.LogicalResourceId) == "Kept" {
					statuses = append(statuses, string(e.ResourceStatus))
				}
			}
			if !slices.Contains(statuses, "DELETE_SKIPPED") || slices.Contains(statuses, "DELETE_COMPLETE") {
				t.Errorf("Kept's events %q, want DELETE_SKIPPED and no deletion", statuses)
			}
			m.Reset(awsfake.CloudFormationOptions{})
			if got := m.RetainedResources(); len(got) != 0 {
				t.Errorf("retained %+v after Reset, want none", got)
			}
		})
	})
	t.Run("the template summary has the import identifiers of the types the model knows", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			out, err := cfn.GetTemplateSummary(t.Context(), &cloudformation.GetTemplateSummaryInput{TemplateBody: aws.String(`{"Resources":{"B1":{"Type":"AWS::S3::Bucket"},"X":{"Type":"Test::Fake::Resource"},"P":{"Type":"AWS::IAM::RolePolicy"},"B2":{"Type":"AWS::S3::Bucket"}}}`)})
			if err != nil {
				t.Fatal(err)
			}
			want := []types.ResourceIdentifierSummary{
				{ResourceType: aws.String("AWS::S3::Bucket"), LogicalResourceIds: []string{"B1", "B2"}, ResourceIdentifiers: []string{"BucketName"}},
				{ResourceType: aws.String("AWS::IAM::RolePolicy"), LogicalResourceIds: []string{"P"}, ResourceIdentifiers: []string{"PolicyName", "RoleName"}},
			}
			if len(out.ResourceIdentifierSummaries) != len(want) {
				t.Fatalf("summaries %+v, want %+v", out.ResourceIdentifierSummaries, want)
			}
			for i, s := range out.ResourceIdentifierSummaries {
				if aws.ToString(s.ResourceType) != aws.ToString(want[i].ResourceType) || !slices.Equal(s.LogicalResourceIds, want[i].LogicalResourceIds) || !slices.Equal(s.ResourceIdentifiers, want[i].ResourceIdentifiers) {
					t.Errorf("summary %d = %+v, want %+v", i, s, want[i])
				}
			}
		})
	})
}

func TestRollbackConfiguration(t *testing.T) {
	const alarm = "arn:aws:cloudwatch:us-east-1:123456789012:alarm:A"
	conf := func(minutes int32, arns ...string) *types.RollbackConfiguration {
		rc := &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{}, MonitoringTimeInMinutes: aws.Int32(minutes)}
		for _, arn := range arns {
			rc.RollbackTriggers = append(rc.RollbackTriggers, types.RollbackTrigger{Arn: aws.String(arn), Type: aws.String("AWS::CloudWatch::Alarm")})
		}
		return rc
	}
	wantConf := func(t *testing.T, cfn *cloudformation.Client, minutes int32, triggers int) {
		t.Helper()
		rc := describeStack(t, cfn, "S").RollbackConfiguration
		if rc == nil || aws.ToInt32(rc.MonitoringTimeInMinutes) != minutes || len(rc.RollbackTriggers) != triggers {
			t.Errorf("RollbackConfiguration = %+v, want %d minutes and %d triggers", rc, minutes, triggers)
		}
	}
	t.Run("CreateStack sets it", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			if _, err := cfn.CreateStack(t.Context(), &cloudformation.CreateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource), RollbackConfiguration: conf(5, alarm)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantConf(t, cfn, 5, 1)
		})
	})
	t.Run("UpdateStack with only a new configuration is an update, and one without keeps the stack's", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, RollbackConfiguration: conf(5, alarm)})
			if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource), RollbackConfiguration: conf(0)}); err != nil {
				t.Fatal(err)
			}
			flush()
			wantConf(t, cfn, 0, 0)
			_, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource)})
			wantAPIError(t, err, "ValidationError", "No updates are to be performed.")
			_, err = cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), TemplateBody: aws.String(templateWithResource), RollbackConfiguration: conf(0)})
			wantAPIError(t, err, "ValidationError", "No updates are to be performed.")
		})
	})
	t.Run("a change set with only a new configuration has changes, and its execution sets it", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithResource), RollbackConfiguration: conf(30, alarm)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			wantConf(t, cfn, 30, 1)
		})
	})
	t.Run("a failed update rolls it back", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource, RollbackConfiguration: conf(5, alarm)})
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), TemplateBody: aws.String(templateWithFailingResource), RollbackConfiguration: conf(0)})
			flush()
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusUpdateRollbackComplete)
			wantConf(t, cfn, 5, 1)
		})
	})
}

func TestImportChangeSet(t *testing.T) {
	const queue = `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue","DeletionPolicy":"Retain"}}}`
	importQueue := func(url string) []types.ResourceToImport {
		return []types.ResourceToImport{{LogicalResourceId: aws.String("Queue"), ResourceType: aws.String("AWS::SQS::Queue"), ResourceIdentifier: map[string]string{"QueueUrl": url}}}
	}
	importInto := func(t *testing.T, cfn *cloudformation.Client, template string, resources []types.ResourceToImport) *cloudformation.DescribeChangeSetOutput {
		t.Helper()
		createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS"), ChangeSetType: types.ChangeSetTypeImport, TemplateBody: aws.String(template), ResourcesToImport: resources})
		flush()
		return describeChangeSet(t, cfn, "S", "CS")
	}
	t.Run("an import creates a stack that doesn't exist, and imports the resource", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueUrl": "url"})
			cs := importInto(t, cfn, queue, importQueue("url"))
			if cs.Status != types.ChangeSetStatusCreateComplete || len(cs.Changes) != 1 || cs.Changes[0].ResourceChange.Action != types.ChangeActionImport {
				t.Fatalf("change set = %s %v, want one Import", cs.Status, cs.Changes)
			}
			wantStatus(t, cfn, "S", types.StackStatusReviewInProgress)
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusImportComplete)
			if st, _ := m.Stack("S"); st.PhysicalIDs["Queue"] != "url" {
				t.Errorf("physical IDs = %v, want the queue's URL", st.PhysicalIDs)
			}
			createChangeSet(t, cfn, &cloudformation.CreateChangeSetInput{StackName: aws.String("T"), ChangeSetName: aws.String("CS"), ChangeSetType: types.ChangeSetTypeImport, TemplateBody: aws.String(queue), ResourcesToImport: importQueue("url")})
			flush()
			if cs := describeChangeSet(t, cfn, "T", "CS"); cs.Status != types.ChangeSetStatusFailed {
				t.Errorf("second import = %s, want FAILED, since the queue is in a stack", cs.Status)
			}
		})
	})
	t.Run("a resource a stack retained can be imported", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "Old", TemplateBody: queue, PhysicalIDs: map[string]string{"Queue": "retained-url"}})
			deleteStack(t, cfn, "Old")
			flush()
			if cs := importInto(t, cfn, queue, importQueue("retained-url")); cs.Status != types.ChangeSetStatusCreateComplete {
				t.Errorf("change set = %s (%s), want it ready", cs.Status, aws.ToString(cs.StatusReason))
			}
		})
	})
	refused := map[string]struct {
		template  string
		resources []types.ResourceToImport
		reason    string
	}{
		"no resources to import":              {queue, nil, "ResourcesToImport must be specified"},
		"a resource added but not imported":   {`{"Resources":{"Queue":{"Type":"AWS::SQS::Queue","DeletionPolicy":"Retain"},"CDKMetadata":{"Type":"AWS::CDK::Metadata"}}}`, importQueue("url"), "Resource CDKMetadata is not imported"},
		"a resource without a DeletionPolicy": {`{"Resources":{"Queue":{"Type":"AWS::SQS::Queue"}}}`, importQueue("url"), "must have a DeletionPolicy"},
		"a resource that doesn't exist":       {queue, importQueue("elsewhere"), "does not exist"},
		"a resource not in the template":      {`{"Resources":{"Other":{"Type":"AWS::SQS::Queue","DeletionPolicy":"Retain"}}}`, append(importQueue("url"), types.ResourceToImport{LogicalResourceId: aws.String("Other"), ResourceType: aws.String("AWS::SQS::Queue"), ResourceIdentifier: map[string]string{"QueueUrl": "url"}}), "Resource Queue to import is not in the template"},
		"a resource already in the stack":     {queue, importQueue("url"), "already in the stack"},
		"a resource of another type":          {`{"Resources":{"Queue":{"Type":"AWS::SNS::Topic","DeletionPolicy":"Retain"}}}`, importQueue("url"), "of type AWS::SNS::Topic in the template"},
	}
	for name, tt := range refused {
		t.Run("an import is refused for "+name, func(t *testing.T) {
			run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
				m.AddImportable("AWS::SQS::Queue", map[string]string{"QueueUrl": "url"})
				if tt.reason == "already in the stack" {
					m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: queue})
				}
				if cs := importInto(t, cfn, tt.template, tt.resources); cs.Status != types.ChangeSetStatusFailed || !strings.Contains(aws.ToString(cs.StatusReason), tt.reason) {
					t.Errorf("change set = %s (%s), want FAILED with %q", cs.Status, aws.ToString(cs.StatusReason), tt.reason)
				}
			})
		})
	}
	t.Run("a failed import rolls back to the stack as it was", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: `{"Resources":{"Good":{"Type":"Test::Fake::Resource"}}}`})
			m.AddImportable("Test::Fake::Resource", map[string]string{"Id": "bad"})
			resources := []types.ResourceToImport{{LogicalResourceId: aws.String("Bad"), ResourceType: aws.String("Test::Fake::Resource"), ResourceIdentifier: map[string]string{"Id": "bad"}}}
			importInto(t, cfn, `{"Resources":{"Good":{"Type":"Test::Fake::Resource"},"Bad":{"Type":"Test::Fake::Resource","DeletionPolicy":"Retain","Properties":{"Fail":true}}}}`, resources)
			executeChangeSet(t, cfn, &cloudformation.ExecuteChangeSetInput{StackName: aws.String("S"), ChangeSetName: aws.String("CS")})
			flush()
			wantStatus(t, cfn, "S", types.StackStatusImportRollbackComplete)
			if st, _ := m.Stack("S"); st.PhysicalIDs["Bad"] != "" || !strings.Contains(templateJSONOf(t, st), "Good") || strings.Contains(templateJSONOf(t, st), "Bad") {
				t.Errorf("stack = %v, want it as it was", st.PhysicalIDs)
			}
		})
	})
}

func templateJSONOf(t *testing.T, st awsfake.FakeStack) string {
	t.Helper()
	b, err := cfntemplate.FormatJSON(st.Template, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
