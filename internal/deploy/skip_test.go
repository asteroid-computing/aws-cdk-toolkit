// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The skip tests of upstream's deploy-stack.test.ts, on the harness of changeset_test.go, through deployments that run the steps in the order K.3 will; then tests of G.6's fixes.

// skipOptions are a deployment's options, with the parameter values and tags it sets.
type skipOptions struct {
	options
	values map[string]string
	tags   []types.Tag
	skip   SkipOptions
}

// deployOrSkip deploys the stack as K.3 will: Lookup, resolve the parameters, CanSkip, and only then build the body, Prepare and Execute, cleaning up a change set left unexecuted.
func (e *env) deployOrSkip(t *testing.T, o skipOptions) (Result, error) {
	t.Helper()
	ctx := t.Context()
	stack := o.stack
	if stack == nil {
		stack = fakeStack(t)
	}
	target, err := e.target(t, ctx, o.options, stack)
	if err != nil {
		return nil, err
	}
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		t.Fatal(err)
	}
	params, err := StackParameters{Values: o.values}.Resolve(NewTemplateParameters(template), stack.StackName, nil, target.Deployed.Parameters())
	if err != nil {
		return nil, err
	}
	arns, err := NotificationARNs(o.notificationARNs, false, stack.NotificationARNs)
	if err != nil {
		return nil, err
	}
	opts := PrepareOptions{Target: target, StackInputs: StackInputs{Parameters: params.API, Tags: StackTags(o.tags, stack.Tags), NotificationARNs: arns, RollbackConfiguration: o.rollbackConf}, ChangeSet: o.changeSet, NoExecute: o.noExecute, Force: o.force}
	if d, err := CanSkip(ctx, opts, template, params, o.skip); d != nil || err != nil {
		return d, err
	}
	if opts.Template, err = cfnstack.BodyParameter(ctx, e.io, stack, testEnvironment, nil, nil, nil); err != nil {
		return nil, err
	}
	cs, err := Prepare(ctx, opts)
	if err != nil {
		return nil, err
	}
	if o.noExecute {
		return cs.Unexecuted(), nil
	}
	res, err := cs.Execute(ctx)
	if _, ok := res.(*Deployed); !ok {
		if err := cs.Cleanup(ctx); err != nil {
			t.Errorf("Cleanup() = %v", err)
		}
	}
	return res, err
}

// wantSkipped checks that the deployment was skipped: a no-op, with no change set.
func (e *env) wantSkipped(t *testing.T, res Result, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("deployment failed: %v", err)
	}
	if d, ok := res.(*Deployed); !ok || !d.NoOp {
		t.Errorf("result = %#v, want a no-op", res)
	}
	e.wantCalls(t, "CreateChangeSet", 0)
	e.wantCalls(t, "ExecuteChangeSet", 0)
	if !e.hasMessage(iohost.LevelDebug, "skipping deployment (use --force to override)") {
		t.Errorf("messages = %+v, want the skip announced", e.rec.Messages())
	}
}

// wantNotSkipped checks that a change set was created, after the reason was given.
func (e *env) wantNotSkipped(t *testing.T, reason string) {
	t.Helper()
	e.wantCalls(t, "CreateChangeSet", 1)
	if !e.hasMessage(iohost.LevelDebug, reason) {
		t.Errorf("messages = %+v, want %q", e.rec.Messages(), reason)
	}
}

const withParametersTemplate = `{"Parameters": {"HasValue": {"Type": "String"}, "HasDefault": {"Type": "String", "Default": "TheDefault"}, "OtherParameter": {"Type": "String"}}}`

func givenWithParameters(e *env) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: "withparameters", TemplateBody: withParametersTemplate, Parameters: []types.Parameter{
		{ParameterKey: aws.String("HasValue"), ParameterValue: aws.String("TheValue")},
		{ParameterKey: aws.String("HasDefault"), ParameterValue: aws.String("TheOldValue")},
		{ParameterKey: aws.String("OtherParameter"), ParameterValue: aws.String("OtherParameter")},
	}})
}

func tags(kv ...string) []types.Tag {
	var out []types.Tag
	for i := 0; i < len(kv); i += 2 {
		out = append(out, types.Tag{Key: aws.String(kv[i]), Value: aws.String(kv[i+1])})
	}
	return out
}

const topic = "arn:aws:sns:bermuda-triangle-1337:123456789012:TestTopic"

func TestCanSkip(t *testing.T) {
	run(t, "deploy is skipped if template did not change", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		res, err := e.deployOrSkip(t, skipOptions{})
		e.wantSkipped(t, res, err)
	})
	run(t, "deploy is skipped if parameters are the same", func(t *testing.T, e *env) {
		givenWithParameters(e)
		res, err := e.deployOrSkip(t, skipOptions{options: options{stack: writeStack(t, "withparameters", withParametersTemplate, "")}})
		e.wantSkipped(t, res, err)
	})
	run(t, "deploy is not skipped if parameters are different", func(t *testing.T, e *env) {
		givenWithParameters(e)
		if _, err := e.deployOrSkip(t, skipOptions{options: options{stack: writeStack(t, "withparameters", withParametersTemplate, "")}, values: map[string]string{"HasValue": "NewValue"}}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "parameters have changed")
		awsfake.WantParams(t, e.calls("CreateChangeSet")[0], map[string]string{
			"ChangeSetType":                        "UPDATE",
			"Parameters.member.1.ParameterKey":     "HasValue",
			"Parameters.member.1.ParameterValue":   "NewValue",
			"Parameters.member.2.ParameterKey":     "HasDefault",
			"Parameters.member.2.UsePreviousValue": "true",
			"Parameters.member.3.ParameterKey":     "OtherParameter",
			"Parameters.member.3.UsePreviousValue": "true",
		})
	})
	run(t, "deploy is skipped if notificationArns are the same", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.NotificationARNs = []string{topic}
		})
		res, err := e.deployOrSkip(t, skipOptions{options: options{notificationARNs: []string{topic}}})
		e.wantSkipped(t, res, err)
	})
	run(t, "deploy is not skipped if notificationArns are different", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.NotificationARNs = []string{topic}
		})
		e.deployOrSkip(t, skipOptions{options: options{notificationARNs: []string{"arn:aws:sns:bermuda-triangle-1337:123456789012:MagicTopic"}}})
		e.wantNotSkipped(t, "notification arns have changed")
	})
	run(t, "rollback configuration is passed through to CloudFormation", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		if _, err := e.deployOrSkip(t, skipOptions{options: options{rollbackConf: rollbackConf(10, alarm)}}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.calls("CreateChangeSet")[0], map[string]string{
			"RollbackConfiguration.RollbackTriggers.member.1.Arn":  alarm,
			"RollbackConfiguration.RollbackTriggers.member.1.Type": "AWS::CloudWatch::Alarm",
			"RollbackConfiguration.MonitoringTimeInMinutes":        "10",
		})
	})
	run(t, "deploy is skipped if rollback configuration is the same", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.RollbackConfiguration = rollbackConf(10, alarm)
		})
		res, err := e.deployOrSkip(t, skipOptions{options: options{rollbackConf: rollbackConf(10, alarm)}})
		e.wantSkipped(t, res, err)
	})
	run(t, "deploy is not skipped if rollback configuration is different", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.RollbackConfiguration = rollbackConf(10, alarm)
		})
		if _, err := e.deployOrSkip(t, skipOptions{options: options{rollbackConf: rollbackConf(30, alarm)}}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "rollback configuration has changed")
	})
	run(t, "deploy not skipped if template did not change and --force is applied", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		e.deployOrSkip(t, skipOptions{options: options{force: true}})
		e.wantNotSkipped(t, "forced deployment")
	})
	run(t, "deploy is skipped if template and tags did not change", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.Tags = tags("Key1", "Value1", "Key2", "Value2")
		})
		res, err := e.deployOrSkip(t, skipOptions{tags: tags("Key1", "Value1", "Key2", "Value2")})
		e.wantSkipped(t, res, err)
		awsfake.WantParams(t, e.calls("DescribeStacks")[0], map[string]string{"StackName": "withouterrors"})
		awsfake.WantParams(t, e.calls("GetTemplate")[0], map[string]string{"StackName": "withouterrors", "TemplateStage": "Original"})
	})
	run(t, "deploy not skipped if template did not change but tags changed", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate; s.Tags = tags("Key", "Value") })
		if _, err := e.deployOrSkip(t, skipOptions{tags: tags("Key", "NewValue")}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "tags have changed")
		awsfake.WantParams(t, e.calls("CreateChangeSet")[0], map[string]string{"Tags.member.1.Key": "Key", "Tags.member.1.Value": "NewValue"})
		e.wantCalls(t, "ExecuteChangeSet", 1)
		awsfake.WantParams(t, e.calls("GetTemplate")[0], map[string]string{"StackName": "withouterrors", "TemplateStage": "Original"})
	})
	run(t, "deploy not skipped if template did not change but one tag removed", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.Tags = tags("Key1", "Value1", "Key2", "Value2")
		})
		if _, err := e.deployOrSkip(t, skipOptions{tags: tags("Key1", "Value1")}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "tags have changed")
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "deploy is not skipped if stack is in a _FAILED state", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate; s.Status = "DELETE_FAILED" })
		e.deployOrSkip(t, skipOptions{})
		e.wantNotSkipped(t, "stack is in a failure state")
	})
	run(t, "deploy not skipped if template changed", func(t *testing.T, e *env) {
		e.givenStackExists(nil)
		if _, err := e.deployOrSkip(t, skipOptions{}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "template has changed")
		e.wantCalls(t, "ExecuteChangeSet", 1)
	})
	run(t, "deploy is not skipped if we are deploying and there is a change from the last hotswap deployment", func(t *testing.T, e *env) {
		// Every other check would skip, but a hotswap left the resources as the cache's template says.
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		stack := fakeStack(t)
		writeCache(t, stack, `{"Resources": {"Different": {"Type": "Test::Resource::Type"}}}`)
		if _, err := e.deployOrSkip(t, skipOptions{options: options{stack: stack}, skip: SkipOptions{Environment: testEnvironment}}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "template has changed in relation to last successful hotswap deployment")
	})
	run(t, "deploy is skipped if no changes detected between current and previous hotswap templates", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		stack := fakeStack(t)
		writeCache(t, stack, defaultTargetTemplate)
		res, err := e.deployOrSkip(t, skipOptions{options: options{stack: stack}, skip: SkipOptions{Hotswap: true, Environment: testEnvironment}})
		e.wantSkipped(t, res, err)
		if !e.hasMessage(iohost.LevelInfo, "\n ✨ hotswap deployment skipped - no changes were detected (use --force to override)\n") {
			t.Errorf("messages = %+v, want the hotswap skip announced", e.rec.Messages())
		}
	})
}

const alarm = "arn:aws:cloudwatch:bermuda-triangle-1337:123456789012:alarm:MyAlarm"

// rollbackConf returns a rollback configuration of metric alarms with the monitoring time in minutes, none when minutes is negative.
func rollbackConf(minutes int32, arns ...string) *types.RollbackConfiguration {
	rc := &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{}}
	for _, arn := range arns {
		rc.RollbackTriggers = append(rc.RollbackTriggers, types.RollbackTrigger{Arn: aws.String(arn), Type: aws.String("AWS::CloudWatch::Alarm")})
	}
	if minutes >= 0 {
		rc.MonitoringTimeInMinutes = aws.Int32(minutes)
	}
	return rc
}

// Rollback configurations the skip check compares, beyond upstream's tests: rollbackConfigurationEquals' order and default, and what an unmanaged configuration leaves alone.
func TestCanSkipRollbackConfiguration(t *testing.T) {
	const other = "arn:aws:cloudwatch:bermuda-triangle-1337:123456789012:alarm:Other"
	tests := []struct {
		name     string
		deployed *types.RollbackConfiguration
		want     *types.RollbackConfiguration
		skip     bool
	}{
		{"triggers in another order are the same", rollbackConf(5, alarm, other), rollbackConf(5, other, alarm), true},
		{"a missing monitoring time is 0", rollbackConf(-1, alarm), rollbackConf(0, alarm), true},
		{"a missing monitoring time is 0 the other way round", rollbackConf(0, alarm), rollbackConf(-1, alarm), true},
		{"an unmanaged configuration isn't compared", rollbackConf(10, alarm), nil, true},
		{"a stack without a configuration has no triggers", nil, rollbackConf(-1), true},
		{"clearing a stack's triggers is a change", rollbackConf(-1, alarm), rollbackConf(-1), false},
		{"setting triggers on a stack without them is a change", nil, rollbackConf(-1, alarm), false},
		{"another trigger is a change", rollbackConf(-1, alarm), rollbackConf(-1, other), false},
		{"another type is a change", rollbackConf(-1, alarm), &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{{Arn: aws.String(alarm), Type: aws.String("AWS::CloudWatch::CompositeAlarm")}}}, false},
		{"one more trigger is a change", rollbackConf(-1, alarm), rollbackConf(-1, alarm, other), false},
	}
	for _, tt := range tests {
		run(t, tt.name, func(t *testing.T, e *env) {
			e.givenStackExists(func(s *awsfake.StackSetup) {
				s.TemplateBody = defaultTargetTemplate
				s.RollbackConfiguration = tt.deployed
			})
			res, err := e.deployOrSkip(t, skipOptions{options: options{rollbackConf: tt.want}})
			if tt.skip {
				e.wantSkipped(t, res, err)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			e.wantNotSkipped(t, "rollback configuration has changed")
			if s, _ := e.m.Stack("withouterrors"); !slices.EqualFunc(s.RollbackConfiguration.RollbackTriggers, tt.want.RollbackTriggers, func(a, b types.RollbackTrigger) bool { return *a.Arn == *b.Arn && *a.Type == *b.Type }) {
				t.Errorf("stack's triggers = %+v, want %+v", s.RollbackConfiguration.RollbackTriggers, tt.want.RollbackTriggers)
			}
		})
	}
}

// writeCache writes the hotswap template cache of stack in testEnvironment, holding template as the deployed root template.
func writeCache(t *testing.T, stack *cloudassembly.Stack, template string) {
	t.Helper()
	root, err := cfntemplate.ParseJSON([]byte(template))
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteHotswapCache(stack.Assembly.Dir, stack.StackName, testEnvironment.Account, testEnvironment.Region, root.(*cfntemplate.Object), nil); err != nil {
		t.Fatal(err)
	}
}

// Tests of G.6's fixes, and of what CanSkip adds to upstream's.

func TestCanSkipFixes(t *testing.T) {
	run(t, "an unchanged redeploy sends only DescribeStacks and GetTemplate", func(t *testing.T, e *env) {
		// No change set is created, as upstream's creates none since toolkit-lib 1.43.0.
		if _, err := e.deployOrSkip(t, skipOptions{}); err != nil {
			t.Fatal(err)
		}
		before := len(e.f.Calls())
		res, err := e.deployOrSkip(t, skipOptions{})
		if d, ok := res.(*Deployed); err != nil || !ok || !d.NoOp {
			t.Fatalf("redeploy = %#v, %v; want a no-op", res, err)
		}
		var ops []string
		for _, c := range e.f.Calls()[before:] {
			if !slices.Contains(ops, c.Op) {
				ops = append(ops, c.Op)
			}
		}
		if !slices.Equal(ops, []string{"DescribeStacks", "GetTemplate"}) {
			t.Errorf("redeploy called %v, want only DescribeStacks and GetTemplate", ops)
		}
	})
	run(t, "a deployment that won't execute its change set isn't skipped", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		e.deployOrSkip(t, skipOptions{options: options{noExecute: true}})
		e.wantNotSkipped(t, "--no-execute, always creating change set")
	})
	run(t, "a deployment that reverts drift isn't skipped", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		e.deployOrSkip(t, skipOptions{options: options{changeSet: ChangeSetOptions{RevertDrift: true}}})
		e.wantNotSkipped(t, "--revert-drift, always creating change set")
	})
	run(t, "notification ARNs left alone aren't compared", func(t *testing.T, e *env) {
		// G.6-D3: upstream compares them as none, so a stack whose topics are managed elsewhere is never skipped.
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.NotificationARNs = []string{topic}
		})
		res, err := e.deployOrSkip(t, skipOptions{})
		e.wantSkipped(t, res, err)
	})
	run(t, "notification ARNs set to none are compared", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.NotificationARNs = []string{topic}
		})
		stack := writeStack(t, "withouterrors", defaultTargetTemplate, `, "notificationArns": []`)
		e.deployOrSkip(t, skipOptions{options: options{stack: stack}})
		e.wantNotSkipped(t, "notification arns have changed")
	})
	run(t, "a REVIEW_IN_PROGRESS stack counts as none, and its template isn't read", func(t *testing.T, e *env) {
		// G.6-D4.
		e.givenStackExists(func(s *awsfake.StackSetup) { s.Status = "REVIEW_IN_PROGRESS"; s.TemplateBody = "" })
		e.deployOrSkip(t, skipOptions{})
		e.wantNotSkipped(t, "no existing stack")
		e.wantCalls(t, "GetTemplate", 0)
	})
	run(t, "a new stack isn't skipped", func(t *testing.T, e *env) {
		e.deployOrSkip(t, skipOptions{})
		e.wantNotSkipped(t, "no existing stack")
	})
	run(t, "a change of termination protection alone isn't skipped, and is set when the empty change set is executed", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) { s.TemplateBody = defaultTargetTemplate })
		stack := writeStack(t, "withouterrors", defaultTargetTemplate, `, "terminationProtection": true`)
		if _, err := e.deployOrSkip(t, skipOptions{options: options{stack: stack}}); err != nil {
			t.Fatal(err)
		}
		e.wantNotSkipped(t, "termination protection has been updated")
		if s, _ := e.m.Stack("withouterrors"); !s.TerminationProtection {
			t.Error("termination protection wasn't set")
		}
	})
	run(t, "parameters from SSM aren't skipped", func(t *testing.T, e *env) {
		template := `{"Parameters": {"P": {"Type": "AWS::SSM::Parameter::Value<String>", "Default": "/my/param"}}, "Resources": {"R": {"Type": "Test::Resource::Type"}}}`
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = template
			s.Parameters = []types.Parameter{{ParameterKey: aws.String("P"), ParameterValue: aws.String("/my/param")}}
		})
		e.deployOrSkip(t, skipOptions{options: options{stack: writeStack(t, "withouterrors", template, "")}})
		e.wantNotSkipped(t, "some parameters come from SSM so we have to assume they may have changed")
	})
	run(t, "a stack in UPDATE_ROLLBACK_COMPLETE can be skipped", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.Status = "UPDATE_ROLLBACK_COMPLETE"
		})
		res, err := e.deployOrSkip(t, skipOptions{})
		e.wantSkipped(t, res, err)
	})
	run(t, "a skip carries the stack's ARN and outputs", func(t *testing.T, e *env) {
		e.givenStackExists(func(s *awsfake.StackSetup) {
			s.TemplateBody = defaultTargetTemplate
			s.Outputs = []types.Output{{OutputKey: aws.String("Out"), OutputValue: aws.String("v")}}
		})
		res, err := e.deployOrSkip(t, skipOptions{})
		e.wantSkipped(t, res, err)
		if d, _ := res.(*Deployed); d == nil || d.Outputs["Out"] != "v" || d.StackARN == "" {
			t.Errorf("result = %+v, want the stack's ARN and outputs", res)
		}
	})
}

func TestSameTags(t *testing.T) {
	for _, tc := range []struct {
		deployed, want []types.Tag
		same           bool
	}{
		{nil, nil, true},
		{nil, []types.Tag{}, true},
		{tags("A", "1", "B", "2"), tags("B", "2", "A", "1"), true},
		{tags("A", "1"), tags("A", "2"), false},
		{tags("A", "1"), tags("B", "1"), false},
		{tags("A", "1", "B", "2"), tags("A", "1"), false},
	} {
		if got := sameTags(tc.deployed, tc.want); got != tc.same {
			t.Errorf("sameTags(%v, %v) = %t, want %t", tc.deployed, tc.want, got, tc.same)
		}
	}
}

func TestSameSet(t *testing.T) {
	for _, tc := range []struct {
		a, b []string
		same bool
	}{
		{nil, []string{}, true},
		{[]string{"a", "b"}, []string{"b", "a"}, true},
		{[]string{"a", "a"}, []string{"a"}, true},
		{[]string{"a"}, []string{"a", "b"}, false},
	} {
		if got := sameSet(tc.a, tc.b); got != tc.same {
			t.Errorf("sameSet(%v, %v) = %t, want %t", tc.a, tc.b, got, tc.same)
		}
	}
}

func TestInvalidateHotswapCache(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, ".hotswap-cache", "MyStack.123456789012_eu-west-2.json")
	if err := os.MkdirAll(filepath.Dir(cache), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cache, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InvalidateHotswapCache(dir, "MyStack", "123456789012", "eu-west-2"); err != nil {
		t.Fatalf("InvalidateHotswapCache() = %v", err)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Errorf("cache still exists: %v", err)
	}
	if err := InvalidateHotswapCache(dir, "MyStack", "123456789012", "eu-west-2"); err != nil {
		t.Errorf("InvalidateHotswapCache() with no cache = %v, want nil", err)
	}
	// Characters other than letters, digits, - and _ are replaced, as upstream replaces them.
	odd := filepath.Join(dir, ".hotswap-cache", "S.a_b_c_r.json")
	if err := os.WriteFile(odd, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := InvalidateHotswapCache(dir, "S", "a.b", "c r"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(odd); !os.IsNotExist(err) {
		t.Errorf("cache %s still exists", odd)
	}
}
