// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

const (
	fooDeployed = `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket"},"Queue":{"Type":"AWS::SQS::Queue"}}}`
	fooLocal    = `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue"}}}`
	barDeployed = `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"}}}`
	barLocal    = `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"},"Moved":{"Type":"AWS::S3::Bucket"}}}`
	bazDeployed = `{"Description":"old","Resources":{"Topic":{"Type":"AWS::SNS::Topic","Properties":{"DisplayName":"Baz"}}}}`
	bazLocal    = `{"Description":"new","Resources":{"Topic":{"Type":"AWS::SNS::Topic","Properties":{"DisplayName":"Baz"}}}}`

	deployRole = "arn:aws:iam::123456789012:role/deployment-role"
)

// execution is a refactor that moves a bucket from Foo to Bar, and updates Baz, from which nothing moves.
type execution struct {
	*Executor
	f   *awsfake.Server
	m   *awsfake.CloudFormation
	rec *toolkittest.Recorder
	c   *Context
}

// newExecution returns the execution on a new fake whose environment is bootstrapped at version, or not when it is empty, with roles the deploy roles of Foo, Bar and Baz's local stacks.
func newExecution(t *testing.T, version string, roles ...string) *execution {
	t.Helper()
	x, f, m, rec := newExecutor(t, "")
	if version != "" {
		givenToolkit(m, "CDKToolkit", version)
	}
	e := &execution{Executor: x, f: f, m: m, rec: rec}
	var deployed, local []*Stack
	for i, s := range []struct{ name, deployed, local string }{{"Foo", fooDeployed, fooLocal}, {"Bar", barDeployed, barLocal}, {"Baz", bazDeployed, bazLocal}} {
		id := m.CreateStackSync(awsfake.StackSetup{Name: s.name, TemplateBody: s.deployed})
		d, l := stack(t, s.name, s.deployed), stack(t, s.name, s.local)
		d.ID = id
		if i < len(roles) {
			l.AssumeRoleARN = roles[i]
		}
		deployed, local = append(deployed, d), append(local, l)
	}
	var err error
	if e.c, err = NewContext(testEnv, deployed, local, nil, false); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *execution) execute(ctx context.Context, t *testing.T) error {
	t.Helper()
	defs, err := e.StackDefinitions(ctx, testEnv, e.c.Mappings(), e.c.deployed, e.c.local)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := e.Execute(ctx, e.c, defs)
	if err == nil && !moved {
		t.Error("Execute() succeeded without having moved the resources")
	}
	return err
}

func TestExecute(t *testing.T) {
	e := newExecution(t, "28")
	synctest.Test(t, func(t *testing.T) {
		if err := e.execute(t.Context(), t); err != nil {
			t.Fatal(err)
		}
		creates := e.f.CallsTo("CreateStackRefactor")
		if len(creates) != 1 || len(e.f.CallsTo("ExecuteStackRefactor")) != 1 {
			t.Fatalf("%d creations, %d executions, want one of each", len(creates), len(e.f.CallsTo("ExecuteStackRefactor")))
		}
		awsfake.WantParams(t, creates[0], map[string]string{
			"ResourceMappings.member.1.Source.StackName":              "Foo",
			"ResourceMappings.member.1.Source.LogicalResourceId":      "Bucket",
			"ResourceMappings.member.1.Destination.StackName":         "Bar",
			"ResourceMappings.member.1.Destination.LogicalResourceId": "Moved",
			"StackDefinitions.member.1.StackName":                     "Foo",
			"StackDefinitions.member.1.TemplateBody":                  fooLocal,
			"StackDefinitions.member.2.StackName":                     "Bar",
			"StackDefinitions.member.3.StackName":                     "Baz",
		})
		if creates[0].Params.Has("EnableStackCreation") {
			t.Error("CreateStackRefactor was sent EnableStackCreation, want it left out")
		}
		if bar, _ := e.m.Stack("Bar"); bar.PhysicalIDs["Moved"] == "" {
			t.Errorf("Bar's physical IDs = %v, want the moved bucket's", bar.PhysicalIDs)
		}
	})
}

func TestExecuteWithoutMappings(t *testing.T) {
	x, f, _, _ := newExecutor(t, "")
	same := []*Stack{stack(t, "Foo", fooDeployed)}
	c, err := NewContext(testEnv, same, same, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if moved, err := x.Execute(t.Context(), c, nil); moved || err != nil || len(f.Calls()) != 0 {
		t.Errorf("Execute() = %t, %v with %d calls, want nothing done", moved, err, len(f.Calls()))
	}
}

// Upstream's context-execute-stabilization.test.ts: the refactor is complete before its stacks are, and every stack of the definitions is waited for, by its ARN when it has one, else by its name.
func TestExecuteWaitsForStacks(t *testing.T) {
	for _, tt := range []struct {
		name  string
		byARN bool
	}{
		{"waits for the affected stacks to stabilize after the refactor is complete", true},
		{"waits for every stack in the stack definitions, even without mapped resources of its own", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newExecution(t, "28")
			synctest.Test(t, func(t *testing.T) {
				want := map[string]string{}
				for _, d := range e.c.deployed {
					want[d.Name] = d.ID
					if !tt.byARN {
						d.ID, want[d.Name] = "", d.Name
					}
				}
				if err := e.execute(t.Context(), t); err != nil {
					t.Fatal(err)
				}
				calls := e.f.Calls()
				last := len(calls) - 1
				for calls[last].Op != "DescribeStackRefactor" {
					last--
				}
				for name, id := range want {
					if st, _ := e.m.Stack(name); st.Status != "UPDATE_COMPLETE" {
						t.Errorf("Execute() returned while %s was %s", name, st.Status)
					}
					if !slices.ContainsFunc(calls[last:], func(c awsfake.Call) bool { return c.Op == "DescribeStacks" && c.Params.Get("StackName") == id }) {
						t.Errorf("%s wasn't read as %q once the refactor was complete", name, id)
					}
				}
			})
		})
	}
}

// The waits read the refactor's status at once, then every 6 seconds.
func TestExecutePollsEverySixSeconds(t *testing.T) {
	e := newExecution(t, "28")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var reads []time.Duration
		e.f.Handle("DescribeStackRefactor", func(c awsfake.Call) awsfake.Response {
			reads = append(reads, time.Since(start))
			return e.m.Serve(c)
		})
		if err := e.execute(t.Context(), t); err != nil {
			t.Fatal(err)
		}
		if want := []time.Duration{0, 6 * time.Second, 6 * time.Second, 12 * time.Second}; !slices.Equal(reads, want) {
			t.Errorf("DescribeStackRefactor was called at %v, want %v", reads, want)
		}
	})
}

// The waits go on for as long as the context allows, past the 600 seconds after which upstream's stop.
func TestExecuteWaitsPastTenMinutes(t *testing.T) {
	e := newExecution(t, "28")
	synctest.Test(t, func(t *testing.T) {
		e.m.Reset(awsfake.CloudFormationOptions{Delay: 20 * time.Minute})
		for _, d := range e.c.deployed {
			b := map[string]string{"Foo": fooDeployed, "Bar": barDeployed, "Baz": bazDeployed}[d.Name]
			d.ID = e.m.CreateStackSync(awsfake.StackSetup{Name: d.Name, TemplateBody: b})
		}
		if err := e.execute(t.Context(), t); err != nil {
			t.Fatal(err)
		}
	})
}

func TestExecuteFailures(t *testing.T) {
	tests := []struct {
		name  string
		given func(e *execution)
		want  string
	}{
		{
			name:  "the creation",
			given: func(e *execution) { e.m.Reset(awsfake.CloudFormationOptions{}) },
			want:  "Refactor creation: [CREATE_FAILED] Stack Foo does not exist",
		},
		{
			name: "the execution",
			given: func(e *execution) {
				e.m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusExecuteFailed, "Bucket is busy")
			},
			want: "Refactor execution: [EXECUTE_FAILED] Bucket is busy",
		},
		{
			name: "the execution, rolled back",
			given: func(e *execution) {
				e.m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusRollbackComplete, "Bucket is busy")
			},
			want: "Refactor execution: [ROLLBACK_COMPLETE] Bucket is busy",
		},
		{
			name: "the execution, whose rollback failed",
			given: func(e *execution) {
				e.m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusRollbackFailed, "Bucket is stuck")
			},
			want: "Refactor execution: [ROLLBACK_FAILED] Bucket is stuck",
		},
		{
			name:  "the execution, without a reason",
			given: func(e *execution) { e.m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusObsolete, "") },
			want:  "Refactor execution: [OBSOLETE] Unknown error (Stack refactor ID: ",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newExecution(t, "")
			synctest.Test(t, func(t *testing.T) {
				tt.given(e)
				err := e.execute(t.Context(), t)
				if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
					t.Fatalf("Execute() = %v, want %q", err, tt.want)
				}
				wantCode(t, err, "", err.Error())
			})
		})
	}
}

func TestExecuteReadFails(t *testing.T) {
	e := newExecution(t, "28")
	synctest.Test(t, func(t *testing.T) {
		e.f.OnError("DescribeStackRefactor", http.StatusBadRequest, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>not allowed</Message></Error></ErrorResponse>`)
		err := e.execute(t.Context(), t)
		if err == nil || !strings.Contains(err.Error(), "not allowed") || !strings.Contains(err.Error(), "00000000-0000-4000-8000-") {
			t.Errorf("Execute() = %v, want the read's failure, naming the refactor", err)
		}
		if n := len(e.f.CallsTo("ExecuteStackRefactor")); n != 0 {
			t.Errorf("the refactor was executed %d times, want none", n)
		}
	})
}

// A context done during a wait ends it, saying what was left running.
func TestExecuteCancelled(t *testing.T) {
	tests := []struct {
		name string
		op   string // the call the context is cancelled during
		want string
	}{
		{"during the creation's request", "CreateStackRefactor", "not yet read; it continues in CloudFormation"},
		{"during the creation", "DescribeStackRefactor", "last seen CREATE_IN_PROGRESS; it continues in CloudFormation"},
		{"during the execution's request", "ExecuteStackRefactor", "not yet read; it continues in CloudFormation"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newExecution(t, "28")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				e.f.Handle(tt.op, func(c awsfake.Call) awsfake.Response {
					if tt.op == "DescribeStackRefactor" {
						time.AfterFunc(time.Second, cancel)
					} else {
						cancel()
					}
					return e.m.Serve(c)
				})
				err := e.execute(ctx, t)
				if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), "stack refactor 00000000-") {
					t.Errorf("Execute() = %v, want a cancellation saying %q", err, tt.want)
				}
			})
		})
	}
}

// Upstream's find-role-to-assume.test.ts, then the port's own.
func TestExecuteRole(t *testing.T) {
	const template = "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/deployment-role"
	tests := []struct {
		name    string
		roles   []string
		roleARN string
		want    []string
	}{
		{name: "resolves the deployment role's partition", roles: slices.Repeat([]string{"arn:${AWS::Partition}:iam::123456789012:role/deployment-role"}, 3), want: []string{deployRole}},
		{name: "resolves the ${AWS::AccountId} placeholder directly from the environment", roles: slices.Repeat([]string{"arn:aws:iam::${AWS::AccountId}:role/deployment-role"}, 3), want: []string{deployRole}},
		{name: "proceeds without a role when no stacks declare one"},
		{name: "a given role wins over the stacks', whatever theirs", roles: []string{template, "arn:aws:iam::123456789012:role/other"}, roleARN: deployRole, want: []string{deployRole}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newExecution(t, "28", tt.roles...)
			synctest.Test(t, func(t *testing.T) {
				e.f.RegisterRole(account, deployRole)
				e.RoleARN = tt.roleARN
				if err := e.execute(t.Context(), t); err != nil {
					t.Fatal(err)
				}
				var assumed []string
				for _, r := range e.f.AssumedRoles() {
					assumed = append(assumed, r.RoleARN)
				}
				if !slices.Equal(assumed, tt.want) {
					t.Errorf("assumed %q, want %q", assumed, tt.want)
				}
				create := e.f.CallsTo("CreateStackRefactor")[0].Header.Get("Authorization")
				if usedBase := strings.Contains(create, "Credential=AKIDEXAMPLE/"); usedBase != (len(tt.want) == 0) {
					t.Errorf("CreateStackRefactor was signed with %q", create)
				}
			})
		})
	}
}

func TestExecuteDifferentRoles(t *testing.T) {
	for _, roles := range [][]string{{deployRole, "arn:aws:iam::123456789012:role/other", deployRole}, {deployRole, deployRole}} {
		e := newExecution(t, "28", roles...)
		wantCode(t, e.execute(t.Context(), t), "MultipleDeploymentRoles", "Multiple stacks in environment aws://123456789012/us-east-1 have different deployment role ARNs. Cannot proceed.")
		if n := len(e.f.CallsTo("CreateStackRefactor")); n != 0 {
			t.Errorf("%d refactors created, want none", n)
		}
	}
}

func TestExecuteBootstrapVersion(t *testing.T) {
	for _, tt := range []struct {
		version string
		refused bool
	}{{"27", true}, {"28", false}, {"not a number", false}, {"", false}} {
		t.Run(tt.version, func(t *testing.T) {
			e := newExecution(t, tt.version)
			synctest.Test(t, func(t *testing.T) {
				err := e.execute(t.Context(), t)
				if !tt.refused {
					if err != nil {
						t.Errorf("Execute() = %v, want success", err)
					}
					return
				}
				wantCode(t, err, "BootstrapVersionTooLow", "The CDK toolkit stack in environment aws://123456789012/us-east-1 doesn't support refactoring. Please run 'cdk bootstrap aws://123456789012/us-east-1' to update it.")
				if n := len(e.f.CallsTo("CreateStackRefactor")); n != 0 {
					t.Errorf("%d refactors created, want none", n)
				}
			})
		})
	}
}

func TestOverrides(t *testing.T) {
	deployed := []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{},"Metadata":{"aws:cdk:path":"Foo/One/Resource"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{}}}}`)}
	local := []*Stack{stack(t, "Bar", `{"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket","Properties":{}},"Bucket4":{"Type":"AWS::S3::Bucket","Properties":{},"Metadata":{"aws:cdk:path":"Bar/Four/Resource"}}}}`)}
	overrides, err := Overrides(map[string]string{"Foo/One/Resource": "Bar/Four/Resource", "Foo.Bucket2": "Bar.Bucket3"}, deployed, local)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := mappingStrings(overrides), []string{"Foo.Bucket2 -> Bar.Bucket3", "Foo.Bucket1 -> Bar.Bucket4"}; !slices.Equal(got, want) {
		t.Errorf("Overrides() = %q, want %q", got, want)
	}
	c, err := NewContext(testEnv, deployed, local, overrides, false)
	if err != nil {
		t.Fatal(err)
	}
	got := mappingStrings(c.Mappings())
	slices.Sort(got)
	if want := []string{"Foo.Bucket1 -> Bar.Bucket4", "Foo.Bucket2 -> Bar.Bucket3"}; !slices.Equal(got, want) || len(c.Ambiguous()) != 0 {
		t.Errorf("NewContext() has mappings %q and ambiguous moves %v, want %q alone", got, c.Ambiguous(), want)
	}

	for location, resources := range map[string]map[string]string{
		"Foo.Missing": {"Foo.Missing": "Bar.Bucket3"},
		"Bar.Missing": {"Foo.Bucket1": "Bar.Missing"},
		"Bar.Bucket3": {"Bar.Bucket3": "Bar.Bucket4"},
		"nowhere":     {"nowhere": "Bar.Bucket4"},
	} {
		_, err := Overrides(resources, deployed, local)
		wantCode(t, err, "ResourceLocationNotFound", "Cannot find resource in location "+location)
	}
}

func TestTyped(t *testing.T) {
	from := stack(t, "Foo", `{"Resources":{"A":{"Type":"AWS::S3::Bucket","Metadata":{"aws:cdk:path":"Foo/A/Resource"}},"B":{}}}`)
	to := stack(t, "Bar", `{"Resources":{"C":{"Type":"AWS::S3::Bucket"}}}`)
	if got := moveOf(from, "A", to, "C").Typed(); got.Type != "AWS::S3::Bucket" || got.SourcePath != "Foo/A/Resource" || got.DestinationPath != "Bar.C" {
		t.Errorf("Typed() = %+v", got)
	}
	if got := moveOf(from, "B", to, "C").Typed(); got.Type != "Unknown" {
		t.Errorf("Typed() of a resource without a type = %+v, want Unknown", got)
	}
}

// Execute says that the resources moved when a stack can't be read once the refactor is complete.
func TestExecuteMovedThenFailed(t *testing.T) {
	e := newExecution(t, "28")
	defs, err := e.StackDefinitions(t.Context(), testEnv, e.c.Mappings(), e.c.deployed, e.c.local)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		e.f.Handle("ExecuteStackRefactor", func(c awsfake.Call) awsfake.Response {
			e.f.OnError("DescribeStacks", http.StatusBadRequest, `<ErrorResponse><Error><Code>AccessDenied</Code><Message>not allowed</Message></Error></ErrorResponse>`)
			return e.m.Serve(c)
		})
		moved, err := e.Execute(t.Context(), e.c, defs)
		if !moved || err == nil || !strings.Contains(err.Error(), "waiting for refactored stack Foo: ") || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("Execute() = %t, %v, want true and the failure to read Foo", moved, err)
		}
	})
}
