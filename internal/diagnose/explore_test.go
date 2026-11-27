// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package diagnose_test

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/stackevents"
)

// exploring gives the diagnoser exploration access to the env's fake.
func (e *env) exploring(o *diagnose.Options) {
	o.Exploration = func(context.Context) (aws.Config, error) { return e.f.ConfigFor("us-east-1"), nil }
}

// sources returns the sources of each problem's contexts.
func sources(d *cdkerr.Diagnosis) [][]string {
	var out [][]string
	for _, p := range d.Problems {
		var s []string
		for _, c := range p.AdditionalContext {
			s = append(s, c.Source)
		}
		out = append(out, s)
	}
	return out
}

func TestDiagnoserInvestigates(t *testing.T) {
	// Two failed ECS services: Gone, whose service the rollback deleted, and which a hook also failed, and Live, which failed to launch a task.
	errs := []stackevents.ResourceError{
		{StackARN: "arn:stack", LogicalID: "Gone", ResourceType: "AWS::ECS::Service", PhysicalID: "my-cluster/gone-service", Message: "The following hook(s) failed: [Private::Guard::TestHook]", HookFailures: []stackevents.HookFailure{{HookType: "Private::Guard::TestHook", HookInvocationID: "hook-invocation-1", HookStatusReason: "terse reason"}}},
		{StackARN: "arn:stack", LogicalID: "Live", ResourceType: "AWS::ECS::Service", PhysicalID: "my-cluster/live-service", Message: "Resource handler returned message: failed"},
	}
	services := func(e *env) {
		e.f.Handle("DescribeServices", func(c awsfake.Call) awsfake.Response {
			var in struct {
				Services []string `json:"services"`
			}
			if err := json.Unmarshal([]byte(c.Body), &in); err != nil {
				t.Error(err)
			}
			if slices.Contains(in.Services, "gone-service") {
				// Gone's investigation finishes last, so that its contexts can't be in problem order by chance.
				time.Sleep(50 * time.Millisecond)
				return awsfake.Response{Status: http.StatusOK, Body: `{"services": []}`}
			}
			return awsfake.Response{Status: http.StatusOK, Body: `{"services": [{"serviceName": "live-service", "events": [{"message": "(service live-service) failed to launch a task."}]}]}`}
		})
		e.f.Handle("ListTasks", func(awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusOK, Body: `{"taskArns": []}`}
		})
		e.f.On("GetHookResult", awsfake.QueryResponse("GetHookResult", guardHookResult))
	}
	t.Run("adds each problem's investigations after its hooks, in problem order", func(t *testing.T) {
		e := newEnv(t)
		services(e)
		p := wantProblem(t, e.diagnoser(e.exploring, fetchingHooks).FromErrors(t.Context(), errs, updateFailed, diagnose.ErrorsOptions{RollbackEnabled: true}), cdkerr.ProblemSourceDeployment)
		want := [][]string{{"CloudFormation Hook (Private::Guard::TestHook)", "ECS Service"}, {"ECS Stopped Tasks"}}
		if got := sources(p); !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("context sources = %q, want %q", got, want)
		}
	})
	t.Run("passes on whether the deployment rolls back", func(t *testing.T) {
		// Without rollback, the gone service wasn't deleted by one, so there is no hint to deploy without it.
		e := newEnv(t)
		services(e)
		p := wantProblem(t, e.diagnoser(e.exploring, fetchingHooks).FromErrors(t.Context(), errs, updateFailed, diagnose.ErrorsOptions{}), cdkerr.ProblemSourceDeployment)
		want := [][]string{{"CloudFormation Hook (Private::Guard::TestHook)"}, {"ECS Stopped Tasks"}}
		if got := sources(p); !slices.EqualFunc(got, want, slices.Equal) {
			t.Errorf("context sources = %q, want %q", got, want)
		}
	})
	t.Run("a nested change set's diagnoser explores with the parent's access, made once", func(t *testing.T) {
		e := newEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "ParentStack", Status: "CREATE_COMPLETE"})
		e.m.CreateStackSync(awsfake.StackSetup{Name: "NestedStack", Status: "CREATE_COMPLETE"})
		nestedID := e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "NestedStack", Name: "nested-cs", Status: "FAILED", StatusReason: "Some nested error"})
		e.m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "ParentStack", Name: "parent-cs", Status: "FAILED", StatusReason: "Nested change set " + nestedID + " failed", Changes: []types.Change{nestedStackChange(nestedID)}})
		calls := 0
		counting := func(o *diagnose.Options) {
			o.Exploration = func(context.Context) (aws.Config, error) { calls++; return e.f.ConfigFor("us-east-1"), nil }
		}
		wantProblem(t, e.diagnoser(counting).FromFresh(t.Context(), "ParentStack"), cdkerr.ProblemSourceChangeSet)
		if calls != 1 {
			t.Errorf("exploration called %d times, want once, for the nested change set's problem", calls)
		}
	})
}
