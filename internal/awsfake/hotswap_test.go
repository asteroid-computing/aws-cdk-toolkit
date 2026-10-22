// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake_test

import (
	"errors"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	cctypes "github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// Tests of what hotswap deployments read and call besides the stacks (M.1).

func TestDescribeType(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		m.SetResourceSchema("AWS::SQS::Queue", `{"createOnlyProperties": ["/properties/QueueName"]}`)
		out, err := cfn.DescribeType(t.Context(), &cloudformation.DescribeTypeInput{Type: types.RegistryTypeResource, TypeName: aws.String("AWS::SQS::Queue")})
		if err != nil {
			t.Fatal(err)
		}
		if aws.ToString(out.Schema) != `{"createOnlyProperties": ["/properties/QueueName"]}` || out.Type != types.RegistryTypeResource {
			t.Errorf("DescribeType = %+v", out)
		}
		_, err = cfn.DescribeType(t.Context(), &cloudformation.DescribeTypeInput{Type: types.RegistryTypeResource, TypeName: aws.String("AWS::No::Such")})
		if _, ok := errors.AsType[*types.TypeNotFoundException](err); !ok {
			t.Errorf("DescribeType of an unknown type = %v, want TypeNotFoundException", err)
		}
	})
}

func TestListExports(t *testing.T) {
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		var outputs []types.Output
		for i := range 7 {
			name := string(rune('a' + i))
			outputs = append(outputs, types.Output{OutputKey: aws.String(name), OutputValue: aws.String("value-" + name), ExportName: aws.String("export-" + name)})
		}
		// An output without an export name isn't exported.
		outputs = append(outputs, types.Output{OutputKey: aws.String("plain"), OutputValue: aws.String("v")})
		id := m.CreateStackSync(awsfake.StackSetup{Name: "Exporter", Outputs: outputs})
		m.CreateStackSync(awsfake.StackSetup{Name: "Gone", Status: "DELETE_COMPLETE", Outputs: []types.Output{{OutputKey: aws.String("x"), OutputValue: aws.String("x"), ExportName: aws.String("gone")}}})
		var names []string
		pages := 0
		p := cloudformation.NewListExportsPaginator(cfn, &cloudformation.ListExportsInput{})
		for p.HasMorePages() {
			page, err := p.NextPage(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			pages++
			for _, e := range page.Exports {
				names = append(names, aws.ToString(e.Name))
				if aws.ToString(e.ExportingStackId) != id || aws.ToString(e.Value) != "value-"+aws.ToString(e.Name)[len("export-"):] {
					t.Errorf("export = %+v", e)
				}
			}
		}
		if len(names) != 7 || pages != 2 {
			t.Errorf("exports = %v in %d pages, want 7 in 2", names, pages)
		}
	})
}

func TestCloudControl(t *testing.T) {
	runCC := func(t *testing.T, test func(t *testing.T, m *awsfake.CloudControl, cc *cloudcontrol.Client)) {
		f := awsfake.New(t)
		m := awsfake.NewCloudControl(f, 0)
		cc := cloudcontrol.NewFromConfig(f.ConfigFor("us-east-1"))
		synctest.Test(t, func(t *testing.T) { test(t, m, cc) })
	}
	status := func(t *testing.T, cc *cloudcontrol.Client, token string) *cctypes.ProgressEvent {
		t.Helper()
		out, err := cc.GetResourceRequestStatus(t.Context(), &cloudcontrol.GetResourceRequestStatusInput{RequestToken: aws.String(token)})
		if err != nil {
			t.Fatal(err)
		}
		return out.ProgressEvent
	}
	update := func(t *testing.T, cc *cloudcontrol.Client) *cctypes.ProgressEvent {
		t.Helper()
		out, err := cc.UpdateResource(t.Context(), &cloudcontrol.UpdateResourceInput{TypeName: aws.String("AWS::SQS::Queue"), Identifier: aws.String("q"), PatchDocument: aws.String(`[]`)})
		if err != nil {
			t.Fatal(err)
		}
		return out.ProgressEvent
	}
	t.Run("an update succeeds after the delay", func(t *testing.T) {
		runCC(t, func(t *testing.T, m *awsfake.CloudControl, cc *cloudcontrol.Client) {
			ev := update(t, cc)
			if ev.OperationStatus != cctypes.OperationStatusInProgress || aws.ToString(ev.RequestToken) == "" || aws.ToString(ev.Identifier) != "q" || ev.Operation != cctypes.OperationUpdate {
				t.Fatalf("UpdateResource = %+v, want IN_PROGRESS with a token", ev)
			}
			if s := status(t, cc, aws.ToString(ev.RequestToken)); s.OperationStatus != cctypes.OperationStatusInProgress {
				t.Errorf("status before the delay = %s", s.OperationStatus)
			}
			flush()
			if s := status(t, cc, aws.ToString(ev.RequestToken)); s.OperationStatus != cctypes.OperationStatusSuccess || s.EventTime == nil {
				t.Errorf("status after the delay = %+v, want SUCCESS", s)
			}
		})
	})
	t.Run("an update set to fail fails after the delay, and the next succeeds", func(t *testing.T) {
		runCC(t, func(t *testing.T, m *awsfake.CloudControl, cc *cloudcontrol.Client) {
			m.FailNextUpdate("InvalidRequest", "Bad property")
			failed, ok := update(t, cc), update(t, cc)
			flush()
			if s := status(t, cc, aws.ToString(failed.RequestToken)); s.OperationStatus != cctypes.OperationStatusFailed || s.ErrorCode != cctypes.HandlerErrorCodeInvalidRequest || aws.ToString(s.StatusMessage) != "Bad property" {
				t.Errorf("failed status = %+v", s)
			}
			if s := status(t, cc, aws.ToString(ok.RequestToken)); s.OperationStatus != cctypes.OperationStatusSuccess {
				t.Errorf("second status = %+v, want SUCCESS", s)
			}
		})
	})
	t.Run("an unknown token and an unknown resource fail", func(t *testing.T) {
		runCC(t, func(t *testing.T, m *awsfake.CloudControl, cc *cloudcontrol.Client) {
			_, err := cc.GetResourceRequestStatus(t.Context(), &cloudcontrol.GetResourceRequestStatusInput{RequestToken: aws.String("nope")})
			if _, ok := errors.AsType[*cctypes.RequestTokenNotFoundException](err); !ok {
				t.Errorf("GetResourceRequestStatus = %v, want RequestTokenNotFoundException", err)
			}
			_, err = cc.GetResource(t.Context(), &cloudcontrol.GetResourceInput{TypeName: aws.String("AWS::SQS::Queue"), Identifier: aws.String("q")})
			if e, ok := errors.AsType[smithy.APIError](err); !ok || e.ErrorCode() != "ResourceNotFoundException" {
				t.Errorf("GetResource = %v, want ResourceNotFoundException", err)
			}
		})
	})
	t.Run("GetResource answers with the properties set", func(t *testing.T) {
		runCC(t, func(t *testing.T, m *awsfake.CloudControl, cc *cloudcontrol.Client) {
			m.SetResource("AWS::SQS::Queue", "q", `{"Tags": []}`)
			out, err := cc.GetResource(t.Context(), &cloudcontrol.GetResourceInput{TypeName: aws.String("AWS::SQS::Queue"), Identifier: aws.String("q")})
			if err != nil {
				t.Fatal(err)
			}
			if aws.ToString(out.ResourceDescription.Properties) != `{"Tags": []}` || aws.ToString(out.ResourceDescription.Identifier) != "q" {
				t.Errorf("GetResource = %+v", out.ResourceDescription)
			}
		})
	})
}
