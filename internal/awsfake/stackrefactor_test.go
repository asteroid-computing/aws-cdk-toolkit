// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// Tests of the model's stack refactors, which upstream's fake doesn't have.

const (
	refactorFrom = `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","DeletionPolicy":"Retain"},"Queue":{"Type":"AWS::SQS::Queue"}},"Outputs":{"Name":{"Value":{"Ref":"Bucket"}}}}`
	refactorTo   = `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"}}}`
)

func definition(name, body string) types.StackDefinition {
	return types.StackDefinition{StackName: aws.String(name), TemplateBody: aws.String(body)}
}

func mapping(fromStack, fromID, toStack, toID string) types.ResourceMapping {
	return types.ResourceMapping{
		Source:      &types.ResourceLocation{StackName: aws.String(fromStack), LogicalResourceId: aws.String(fromID)},
		Destination: &types.ResourceLocation{StackName: aws.String(toStack), LogicalResourceId: aws.String(toID)},
	}
}

// moveBucket is a refactor that moves From's Bucket to To's Moved.
func moveBucket() *cloudformation.CreateStackRefactorInput {
	return &cloudformation.CreateStackRefactorInput{
		StackDefinitions: []types.StackDefinition{
			definition("From", `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue"}}}`),
			definition("To", `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"},"Moved":{"Type":"AWS::S3::Bucket"}},"Outputs":{"Name":{"Value":{"Ref":"Moved"}}}}`),
		},
		ResourceMappings: []types.ResourceMapping{mapping("From", "Bucket", "To", "Moved")},
	}
}

func givenRefactorStacks(m *awsfake.CloudFormation) {
	m.CreateStackSync(awsfake.StackSetup{Name: "From", TemplateBody: refactorFrom, PhysicalIDs: map[string]string{"Bucket": "the-bucket"}})
	m.CreateStackSync(awsfake.StackSetup{Name: "To", TemplateBody: refactorTo})
}

func createRefactor(t *testing.T, cfn *cloudformation.Client, in *cloudformation.CreateStackRefactorInput) *string {
	t.Helper()
	out, err := cfn.CreateStackRefactor(t.Context(), in)
	if err != nil {
		t.Fatalf("CreateStackRefactor: %v", err)
	}
	return out.StackRefactorId
}

func wantRefactor(t *testing.T, cfn *cloudformation.Client, id *string, status types.StackRefactorStatus, execution types.StackRefactorExecutionStatus) *cloudformation.DescribeStackRefactorOutput {
	t.Helper()
	out, err := cfn.DescribeStackRefactor(t.Context(), &cloudformation.DescribeStackRefactorInput{StackRefactorId: id})
	if err != nil {
		t.Fatalf("DescribeStackRefactor: %v", err)
	}
	if out.Status != status || out.ExecutionStatus != execution {
		t.Errorf("refactor is %s and %s, want %s and %s", out.Status, out.ExecutionStatus, status, execution)
	}
	return out
}

func wantStackStatus(t *testing.T, m *awsfake.CloudFormation, status string, names ...string) {
	t.Helper()
	for _, n := range names {
		if st, _ := m.Stack(n); st.Status != status {
			t.Errorf("stack %s is %s, want %s", n, st.Status, status)
		}
	}
}

func TestStackRefactor(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		givenRefactorStacks(m)
		id := createRefactor(t, cfn, moveBucket())
		wantRefactor(t, cfn, id, types.StackRefactorStatusCreateInProgress, types.StackRefactorExecutionStatusUnavailable)
		if _, err := cfn.ExecuteStackRefactor(t.Context(), &cloudformation.ExecuteStackRefactorInput{StackRefactorId: id}); err == nil {
			t.Error("executing a refactor still being created succeeded")
		}
		flush()
		out := wantRefactor(t, cfn, id, types.StackRefactorStatusCreateComplete, types.StackRefactorExecutionStatusAvailable)
		from, _ := m.Stack("From")
		to, _ := m.Stack("To")
		if !slices.Equal(out.StackIds, []string{from.ID, to.ID}) {
			t.Errorf("stack IDs = %q, want both stacks'", out.StackIds)
		}

		if _, err := cfn.ExecuteStackRefactor(t.Context(), &cloudformation.ExecuteStackRefactorInput{StackRefactorId: id}); err != nil {
			t.Fatal(err)
		}
		wantRefactor(t, cfn, id, types.StackRefactorStatusCreateComplete, types.StackRefactorExecutionStatusExecuteInProgress)
		wantStackStatus(t, m, "UPDATE_IN_PROGRESS", "From", "To")
		time.Sleep(30 * time.Millisecond)
		wantRefactor(t, cfn, id, types.StackRefactorStatusCreateComplete, types.StackRefactorExecutionStatusExecuteComplete)
		wantStackStatus(t, m, "UPDATE_IN_PROGRESS", "From", "To")
		flush()
		wantStackStatus(t, m, "UPDATE_COMPLETE", "From", "To")

		from, _ = m.Stack("From")
		to, _ = m.Stack("To")
		if _, ok := from.PhysicalIDs["Bucket"]; ok || to.PhysicalIDs["Moved"] != "the-bucket" {
			t.Errorf("physical IDs = %v and %v, want the bucket's moved", from.PhysicalIDs, to.PhysicalIDs)
		}
		if len(from.Outputs) != 0 || len(to.Outputs) != 1 || aws.ToString(to.Outputs[0].OutputValue) != "the-bucket" {
			t.Errorf("outputs = %+v and %+v, want the moved bucket's name from To alone", from.Outputs, to.Outputs)
		}
		if r := m.RetainedResources(); len(r) != 0 {
			t.Errorf("retained resources = %+v, want none, since the bucket moved", r)
		}
	})
}

// Two resources of one stack can swap their logical IDs.
func TestStackRefactorSwap(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		const body = `{"Resources":{"A":{"Type":"AWS::S3::Bucket"},"B":{"Type":"AWS::S3::Bucket"}}}`
		m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: body, PhysicalIDs: map[string]string{"A": "a", "B": "b"}})
		id := createRefactor(t, cfn, &cloudformation.CreateStackRefactorInput{
			StackDefinitions: []types.StackDefinition{definition("S", body)},
			ResourceMappings: []types.ResourceMapping{mapping("S", "A", "S", "B"), mapping("S", "B", "S", "A")},
		})
		flush()
		if _, err := cfn.ExecuteStackRefactor(t.Context(), &cloudformation.ExecuteStackRefactorInput{StackRefactorId: id}); err != nil {
			t.Fatal(err)
		}
		flush()
		if st, _ := m.Stack("S"); st.PhysicalIDs["A"] != "b" || st.PhysicalIDs["B"] != "a" {
			t.Errorf("physical IDs = %v, want them swapped", st.PhysicalIDs)
		}
	})
}

// A template URL, which the model can't read, stands for the stack's template with the mappings applied.
func TestStackRefactorTemplateURL(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		givenRefactorStacks(m)
		in := moveBucket()
		in.StackDefinitions[1] = types.StackDefinition{StackName: aws.String("To"), TemplateURL: aws.String("https://bucket/key")}
		id := createRefactor(t, cfn, in)
		flush()
		if _, err := cfn.ExecuteStackRefactor(t.Context(), &cloudformation.ExecuteStackRefactorInput{StackRefactorId: id}); err != nil {
			t.Fatal(err)
		}
		flush()
		to, _ := m.Stack("To")
		if _, ok := to.Template.Get("Resources"); !ok || to.PhysicalIDs["Moved"] != "the-bucket" {
			t.Errorf("To = %+v, want the bucket moved to it", to)
		}
	})
}

func TestStackRefactorExecutionFails(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		givenRefactorStacks(m)
		m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusExecuteFailed, "no luck")
		id := createRefactor(t, cfn, moveBucket())
		flush()
		if _, err := cfn.ExecuteStackRefactor(t.Context(), &cloudformation.ExecuteStackRefactorInput{StackRefactorId: id}); err != nil {
			t.Fatal(err)
		}
		flush()
		if out := wantRefactor(t, cfn, id, types.StackRefactorStatusCreateComplete, types.StackRefactorExecutionStatusExecuteFailed); aws.ToString(out.ExecutionStatusReason) != "no luck" {
			t.Errorf("reason = %q, want the one given", aws.ToString(out.ExecutionStatusReason))
		}
		wantStackStatus(t, m, "UPDATE_ROLLBACK_COMPLETE", "From", "To")
		if from, _ := m.Stack("From"); from.PhysicalIDs["Bucket"] != "the-bucket" {
			t.Errorf("From's physical IDs = %v, want them unchanged", from.PhysicalIDs)
		}
	})
}

func TestStackRefactorCreationFails(t *testing.T) {
	const queue = `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue"}}}`
	tests := []struct {
		name   string
		change func(in *cloudformation.CreateStackRefactorInput)
		want   string
	}{
		{"missing stack", func(in *cloudformation.CreateStackRefactorInput) {
			in.StackDefinitions = append(in.StackDefinitions, definition("Nope", queue))
		}, "Stack Nope does not exist"},
		{"missing resource", func(in *cloudformation.CreateStackRefactorInput) {
			in.ResourceMappings[0].Source.LogicalResourceId = aws.String("Nope")
		}, "Resource Nope does not exist"},
		{"stack without a definition", func(in *cloudformation.CreateStackRefactorInput) {
			in.StackDefinitions = in.StackDefinitions[:1]
		}, "has no stack definition"},
		{"empty stack", func(in *cloudformation.CreateStackRefactorInput) {
			in.ResourceMappings = append(in.ResourceMappings, mapping("From", "Queue", "To", "Queue"))
		}, "Stack From would have no resources"},
		{"added resource", func(in *cloudformation.CreateStackRefactorInput) {
			in.StackDefinitions[0] = definition("From", `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue"},"New":{"Type":"AWS::SQS::Queue"}}}`)
		}, "does not support creating resources: New"},
		{"removed resource", func(in *cloudformation.CreateStackRefactorInput) {
			in.StackDefinitions[1] = definition("To", `{"Resources":{"Moved":{"Type":"AWS::S3::Bucket"}}}`)
		}, "does not support deleting resources: Topic"},
		{"changed type", func(in *cloudformation.CreateStackRefactorInput) {
			in.StackDefinitions[0] = definition("From", `{"Resources":{"Queue":{"Type":"AWS::SNS::Topic"}}}`)
		}, "does not support creating resources: Queue"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
				givenRefactorStacks(m)
				in := moveBucket()
				tt.change(in)
				id := createRefactor(t, cfn, in)
				flush()
				if out := wantRefactor(t, cfn, id, types.StackRefactorStatusCreateFailed, types.StackRefactorExecutionStatusUnavailable); !strings.Contains(aws.ToString(out.StatusReason), tt.want) {
					t.Errorf("reason = %q, want one containing %q", aws.ToString(out.StatusReason), tt.want)
				}
				wantStackStatus(t, m, "CREATE_COMPLETE", "From", "To")
			})
		})
	}
}

func TestStackRefactorNotFound(t *testing.T) {
	run(t, func(t *testing.T, _ *awsfake.CloudFormation, cfn *cloudformation.Client) {
		_, err := cfn.DescribeStackRefactor(t.Context(), &cloudformation.DescribeStackRefactorInput{StackRefactorId: aws.String("nope")})
		if _, ok := errors.AsType[*types.StackRefactorNotFoundException](err); !ok {
			t.Errorf("DescribeStackRefactor of an unknown refactor: %v, want StackRefactorNotFoundException", err)
		}
	})
}
