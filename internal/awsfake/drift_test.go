// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// Tests of the model's drift detection, which upstream's fake doesn't have (K.5).

// drift returns a drift record of the logical ID with status.
func drift(logicalID string, status types.StackResourceDriftStatus) types.StackResourceDrift {
	return types.StackResourceDrift{LogicalResourceId: aws.String(logicalID), ResourceType: aws.String("Test::Fake::Resource"), StackResourceDriftStatus: status}
}

// detect starts a drift detection of the stack and returns its ID.
func detect(t *testing.T, cfn *cloudformation.Client, name string) string {
	t.Helper()
	out, err := cfn.DetectStackDrift(t.Context(), &cloudformation.DetectStackDriftInput{StackName: aws.String(name)})
	if err != nil {
		t.Fatalf("DetectStackDrift: %v", err)
	}
	return aws.ToString(out.StackDriftDetectionId)
}

func detectionStatus(t *testing.T, cfn *cloudformation.Client, id string) *cloudformation.DescribeStackDriftDetectionStatusOutput {
	t.Helper()
	out, err := cfn.DescribeStackDriftDetectionStatus(t.Context(), &cloudformation.DescribeStackDriftDetectionStatusInput{StackDriftDetectionId: aws.String(id)})
	if err != nil {
		t.Fatalf("DescribeStackDriftDetectionStatus: %v", err)
	}
	return out
}

func TestDriftDetection(t *testing.T) {
	t.Run("a detection completes after the delay, finding the stack's records", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			id := m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithTwoResources})
			m.EditStack("S", func(st *awsfake.FakeStack) {
				st.ResourceDrifts = []types.StackResourceDrift{drift("First", types.StackResourceDriftStatusInSync), drift("Second", types.StackResourceDriftStatusModified)}
			})
			detection := detect(t, cfn, "S")
			if s := detectionStatus(t, cfn, detection); s.DetectionStatus != types.StackDriftDetectionStatusDetectionInProgress || s.StackDriftStatus != "" || s.DriftedStackResourceCount != nil || aws.ToString(s.StackId) != id {
				t.Errorf("status before the delay = %+v, want DETECTION_IN_PROGRESS of %s", s, id)
			}
			flush()
			if s := detectionStatus(t, cfn, detection); s.DetectionStatus != types.StackDriftDetectionStatusDetectionComplete || s.StackDriftStatus != types.StackDriftStatusDrifted || aws.ToInt32(s.DriftedStackResourceCount) != 1 || aws.ToString(s.StackDriftDetectionId) != detection {
				t.Errorf("status after the delay = %+v, want DETECTION_COMPLETE, DRIFTED, 1", s)
			}
			out, err := cfn.DescribeStackResourceDrifts(t.Context(), &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String("S")})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.StackResourceDrifts) != 2 || aws.ToString(out.StackResourceDrifts[1].LogicalResourceId) != "Second" || aws.ToString(out.StackResourceDrifts[0].StackId) != id || out.StackResourceDrifts[0].Timestamp == nil || out.NextToken != nil {
				t.Errorf("records = %+v, want both, with the stack's ID and a timestamp", out)
			}
		})
	})
	t.Run("the stack's drift status", func(t *testing.T) {
		for _, tt := range []struct {
			statuses []types.StackResourceDriftStatus
			want     types.StackDriftStatus
			drifted  int32
		}{
			{nil, types.StackDriftStatusInSync, 0},
			{[]types.StackResourceDriftStatus{types.StackResourceDriftStatusInSync, types.StackResourceDriftStatusNotChecked}, types.StackDriftStatusInSync, 0},
			{[]types.StackResourceDriftStatus{types.StackResourceDriftStatusInSync, types.StackResourceDriftStatusUnknown}, types.StackDriftStatusUnknown, 0},
			{[]types.StackResourceDriftStatus{types.StackResourceDriftStatusDeleted, types.StackResourceDriftStatusUnknown}, types.StackDriftStatusDrifted, 1},
			{[]types.StackResourceDriftStatus{types.StackResourceDriftStatusUnknown, types.StackResourceDriftStatusModified, types.StackResourceDriftStatusDeleted}, types.StackDriftStatusDrifted, 2},
		} {
			run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
				m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource})
				m.EditStack("S", func(st *awsfake.FakeStack) {
					for i, s := range tt.statuses {
						st.ResourceDrifts = append(st.ResourceDrifts, drift(string(rune('A'+i)), s))
					}
				})
				id := detect(t, cfn, "S")
				flush()
				if s := detectionStatus(t, cfn, id); s.StackDriftStatus != tt.want || aws.ToInt32(s.DriftedStackResourceCount) != tt.drifted {
					t.Errorf("%v: status = %s with %d drifted, want %s with %d", tt.statuses, s.StackDriftStatus, aws.ToInt32(s.DriftedStackResourceCount), tt.want, tt.drifted)
				}
			})
		}
	})
	t.Run("the records are those of the last completed detection", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource})
			m.EditStack("S", func(st *awsfake.FakeStack) {
				st.ResourceDrifts = []types.StackResourceDrift{drift("Res", types.StackResourceDriftStatusInSync)}
			})
			records := func() []types.StackResourceDrift {
				out, err := cfn.DescribeStackResourceDrifts(t.Context(), &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String("S")})
				if err != nil {
					t.Fatal(err)
				}
				return out.StackResourceDrifts
			}
			if got := records(); got == nil || len(got) != 0 {
				t.Errorf("records before a detection = %#v, want the member, empty", got)
			}
			detect(t, cfn, "S")
			if got := records(); len(got) != 0 {
				t.Errorf("records while detecting = %+v, want none", got)
			}
			flush()
			if got := records(); len(got) != 1 {
				t.Errorf("records after the detection = %+v, want one", got)
			}
		})
	})
	t.Run("pages and filters", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource})
			m.EditStack("S", func(st *awsfake.FakeStack) {
				for i := range 7 {
					status := types.StackResourceDriftStatusInSync
					if i%3 == 0 {
						status = types.StackResourceDriftStatusModified
					}
					st.ResourceDrifts = append(st.ResourceDrifts, drift(string(rune('A'+i)), status))
				}
			})
			detect(t, cfn, "S")
			flush()
			var ids []string
			pages := 0
			p := cloudformation.NewDescribeStackResourceDriftsPaginator(cfn, &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String("S")})
			for p.HasMorePages() {
				out, err := p.NextPage(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				pages++
				for _, rd := range out.StackResourceDrifts {
					ids = append(ids, aws.ToString(rd.LogicalResourceId))
				}
			}
			if pages != 2 || len(ids) != 7 || ids[5] != "F" {
				t.Errorf("%d pages of %v, want 2 pages of the 7 records, 5 by default", pages, ids)
			}
			out, err := cfn.DescribeStackResourceDrifts(t.Context(), &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String("S"), MaxResults: aws.Int32(2), StackResourceDriftStatusFilters: []types.StackResourceDriftStatus{types.StackResourceDriftStatusModified}})
			if err != nil {
				t.Fatal(err)
			}
			if len(out.StackResourceDrifts) != 2 || aws.ToString(out.StackResourceDrifts[1].LogicalResourceId) != "D" || aws.ToString(out.NextToken) == "" {
				t.Errorf("filtered page = %+v, want A and D, and a next page with G", out)
			}
		})
	})
	t.Run("errors", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			_, err := cfn.DetectStackDrift(t.Context(), &cloudformation.DetectStackDriftInput{StackName: aws.String("Nope")})
			if ae, ok := errors.AsType[smithy.APIError](err); !ok || ae.ErrorCode() != "ValidationError" {
				t.Errorf("DetectStackDrift of a missing stack = %v, want ValidationError", err)
			}
			_, err = cfn.DescribeStackResourceDrifts(t.Context(), &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String("Nope")})
			if ae, ok := errors.AsType[smithy.APIError](err); !ok || ae.ErrorCode() != "ValidationError" {
				t.Errorf("DescribeStackResourceDrifts of a missing stack = %v, want ValidationError", err)
			}
			_, err = cfn.DescribeStackDriftDetectionStatus(t.Context(), &cloudformation.DescribeStackDriftDetectionStatusInput{StackDriftDetectionId: aws.String("nope")})
			if ae, ok := errors.AsType[smithy.APIError](err); !ok || ae.ErrorCode() != "ValidationError" {
				t.Errorf("DescribeStackDriftDetectionStatus of an unknown detection = %v, want ValidationError", err)
			}
		})
	})
	t.Run("Reset forgets the detections", func(t *testing.T) {
		run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
			m.CreateStackSync(awsfake.StackSetup{Name: "S", TemplateBody: templateWithResource})
			id := detect(t, cfn, "S")
			time.Sleep(time.Second)
			m.Reset(awsfake.CloudFormationOptions{})
			if _, err := cfn.DescribeStackDriftDetectionStatus(t.Context(), &cloudformation.DescribeStackDriftDetectionStatusInput{StackDriftDetectionId: aws.String(id)}); err == nil {
				t.Error("the detection outlived Reset")
			}
		})
	})
}

// The SDK keeps an absent StackResourceDrifts member apart from an empty one, which the drift action's "No drift results available" depends on, as upstream's does (K.5-D1).
func TestResourceDriftsMemberAbsentOrEmpty(t *testing.T) {
	f := awsfake.New(t)
	cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
	f.On("DescribeStackResourceDrifts", awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{}), awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{}}))
	in := &cloudformation.DescribeStackResourceDriftsInput{StackName: aws.String("S")}
	absent, err := cfn.DescribeStackResourceDrifts(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	empty, err := cfn.DescribeStackResourceDrifts(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if absent.StackResourceDrifts != nil {
		t.Errorf("an absent member decoded to %#v, want nil", absent.StackResourceDrifts)
	}
	if empty.StackResourceDrifts == nil || len(empty.StackResourceDrifts) != 0 {
		t.Errorf("an empty member decoded to %#v, want an empty slice", empty.StackResourceDrifts)
	}
}
