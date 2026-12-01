// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package hotswap

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The port's own tests: the decisions M.1 records, and the behaviour of upstream's that its tests leave out.

// changedMachine sets up a deployed state machine whose definition is "old", and returns the stack with it changed to "new", and the topic's display name changed when topic is set.
func changedMachine(t *testing.T, e *env, topic bool) string {
	t.Helper()
	givenMachine(e)
	deployed, synthesized := `"Machine": `+machineResource(`"old"`), `"Machine": `+machineResource(`"new"`)
	if topic {
		deployed += `, "Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "old"}}`
		synthesized += `, "Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "new"}}`
	}
	e.deployed(stackName, `{"Resources": {`+deployed+`}}`)
	e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
	return `{"Resources": {` + synthesized + `}}`
}

// statusAnswers makes GetResourceRequestStatus answer with the statuses in turn, the last one from then on, and returns how many times it was called.
func statusAnswers(e *env, statuses ...string) *atomic.Int32 {
	var calls atomic.Int32
	e.f.Handle("GetResourceRequestStatus", func(awsfake.Call) awsfake.Response {
		n := int(calls.Add(1))
		status := statuses[min(n, len(statuses))-1]
		body := `{"ProgressEvent": {"OperationStatus": "` + status + `", "RequestToken": "token", "TypeName": "` + stateMachine + `"`
		if status == "FAILED" || status == "CANCEL_COMPLETE" {
			body += `, "ErrorCode": "NotStabilized", "StatusMessage": "it fell over"`
		}
		return awsfake.Response{Status: 200, Body: body + `}}`}
	})
	return &calls
}

func TestCloudControlWait(t *testing.T) {
	runModes(t, "waits for the update to succeed, on the waiter's schedule (M.1-D6)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		calls := statusAnswers(e, "IN_PROGRESS", "IN_PROGRESS", "PENDING", "SUCCESS")
		start := time.Now()
		res, err := e.try(t, mode, stack, nil)
		wantResult(t, res, err, false, false)
		if got := calls.Load(); got != 4 {
			t.Errorf("GetResourceRequestStatus calls = %d, want 4", got)
		}
		// The first read is at once, and the next three each at least 5 s after the one before.
		if elapsed := time.Since(start); elapsed < 15*time.Second {
			t.Errorf("waited %v, want at least 15s", elapsed)
		}
		if got := e.messages(iohost.ToolkitI5403.ID); len(got) != 1 {
			t.Errorf("I5403 messages = %q, want one", got)
		}
	})
	for _, status := range []string{"FAILED", "CANCEL_COMPLETE"} {
		runModes(t, "fails the deployment when the update ends "+status+" (M.1-D6)", func(t *testing.T, e *env, mode iohost.HotswapMode) {
			stack := artifact(t, stackName, changedMachine(t, e, false), nil)
			statusAnswers(e, "IN_PROGRESS", status)
			res, err := e.try(t, mode, stack, nil)
			if res != nil {
				t.Errorf("Try() = %+v, want nil", res)
			}
			ce, ok := errors.AsType[*cdkerr.Error](err)
			if !ok || ce.Code != "HotswapFailed" {
				t.Fatalf("Try() error = %v, want a HotswapFailed error", err)
			}
			want := "[cloudcontrol] Failed to update " + stateMachineARN + " (" + stateMachine + ")"
			if !strings.HasPrefix(err.Error(), want) || !strings.Contains(err.Error(), "NotStabilized") || !strings.Contains(err.Error(), "it fell over") {
				t.Errorf("Try() error = %q, want it to start %q and carry the error code and status message", err, want)
			}
			if got := e.messages(iohost.ToolkitI5403.ID); len(got) != 0 {
				t.Errorf("I5403 messages = %q, want none", got)
			}
			ended := e.rec.WithCode(iohost.ToolkitI5410.ID)
			if len(ended) != 1 || ended[0].Data.(iohost.HotswapResult).Err == nil || ended[0].Data.(iohost.HotswapResult).Hotswapped {
				t.Errorf("I5410 messages = %+v, want one with the error, not hotswapped", ended)
			}
			if c := deploy.ReadHotswapCache(stack.Assembly.Dir, stackName, testEnv.Account, testEnv.Region, nil); c != nil {
				t.Error("the cache was written after a failed update")
			}
		})
	}
	run(t, "fails the deployment through the model's failure", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		e.cc.FailNextUpdate("NotUpdatable", "can't")
		_, err := e.try(t, iohost.HotswapFallBack, stack, nil)
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "HotswapFailed" || !strings.Contains(err.Error(), "NotUpdatable") {
			t.Errorf("Try() error = %v, want a HotswapFailed error with the error code", err)
		}
	})
	run(t, "stops waiting when the context is cancelled, and calls nothing after returning", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		calls := statusAnswers(e, "IN_PROGRESS")
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Minute, cancel)
		_, err := e.tryContext(ctx, t, iohost.HotswapOnly, stack, nil)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Try() error = %v, want context.Canceled", err)
		}
		after := calls.Load()
		if after < 2 {
			t.Errorf("GetResourceRequestStatus calls = %d, want the wait to have polled", after)
		}
		time.Sleep(time.Hour)
		if got := calls.Load(); got != after {
			t.Errorf("GetResourceRequestStatus calls = %d after returning, want %d", got, after)
		}
		if got := len(e.f.CallsTo("UpdateResource")); got != 1 {
			t.Errorf("UpdateResource calls = %d, want 1", got)
		}
	})
	run(t, "doesn't send the update when the context is already done", func(t *testing.T, e *env) {
		cfg := e.f.ConfigFor(testEnv.Region)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := updateResource(ctx, cloudcontrol.NewFromConfig(cfg), stateMachine, stateMachineARN, []any{patchOp("replace", "/DefinitionString", "new", true)})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("updateResource() error = %v, want context.Canceled", err)
		}
		if got := len(e.f.CallsTo("UpdateResource")); got != 0 {
			t.Errorf("UpdateResource calls = %d, want none", got)
		}
	})
}

func TestUserAgent(t *testing.T) {
	run(t, "an operation's calls carry its user agent, and the evaluation's don't (M.1-D12)", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		res, err := e.try(t, iohost.HotswapOnly, stack, nil)
		wantResult(t, res, err, false, false)
		const ua = "cdk-hotswap/success-cloudcontrol"
		for _, op := range []string{"UpdateResource", "GetResourceRequestStatus"} {
			for _, c := range e.f.CallsTo(op) {
				if got := c.Header.Get("User-Agent"); !strings.Contains(got, ua) {
					t.Errorf("%s User-Agent = %q, want it to carry %s", op, got, ua)
				}
			}
		}
		for _, op := range []string{"DescribeType", "ListStackResources", "GetTemplate"} {
			for _, c := range e.f.CallsTo(op) {
				if got := c.Header.Get("User-Agent"); strings.Contains(got, "cdk-hotswap") {
					t.Errorf("%s User-Agent = %q, want no hotswap user agent", op, got)
				}
			}
		}
	})
	run(t, "operations running at once carry only their own user agents (M.1-D12)", func(t *testing.T, e *env) {
		var started sync.WaitGroup
		services := []string{"lambda", "ecs", "appsync"}
		started.Add(len(services))
		var ops []operation
		for _, service := range services {
			ops = append(ops, operation{service: service, apply: func(ctx context.Context, cfg aws.Config) error {
				// Every operation is under way before any calls.
				started.Done()
				started.Wait()
				_, _ = cloudcontrol.NewFromConfig(cfg).GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: aws.String("AWS::Test::Thing"), Identifier: aws.String(service)})
				return nil
			}})
		}
		cfg := e.f.ConfigFor(testEnv.Region)
		if err := applyAll(t.Context(), iohelper.New(e.rec, iohost.ActionDeploy), cfg, ops); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("GetResource")
		if len(calls) != len(services) {
			t.Fatalf("GetResource calls = %d, want %d", len(calls), len(services))
		}
		for _, c := range calls {
			ua := c.Header.Get("User-Agent")
			for _, service := range services {
				if strings.Contains(ua, "cdk-hotswap/success-"+service) != strings.Contains(c.Body, `"`+service+`"`) {
					t.Errorf("User-Agent of the call %s = %q, want only its own operation's", c.Body, ua)
				}
			}
		}
		if len(cfg.APIOptions) != 0 {
			t.Errorf("the configuration's API options = %d, want them untouched", len(cfg.APIOptions))
		}
	})
}

func TestHotswapCacheBaseline(t *testing.T) {
	run(t, "hotswap-only mode writes the synthesized templates, the skipped changes included, as the next baseline (M.1-D9)", func(t *testing.T, e *env) {
		synthesized := changedMachine(t, e, true)
		stack := artifact(t, stackName, synthesized, nil)
		res, err := e.try(t, iohost.HotswapOnly, stack, nil)
		wantResult(t, res, err, false, false)
		c := deploy.ReadHotswapCache(stack.Assembly.Dir, stackName, testEnv.Account, testEnv.Region, nil)
		if c == nil {
			t.Fatal("the cache wasn't written")
		}
		if n := cfndiff.DiffTemplate(c.Root, tplOf(t, synthesized)).DifferenceCount(); n != 0 {
			t.Errorf("the cache differs from the synthesized template in %d ways, want none", n)
		}
		// The next hotswap finds nothing to do, the skipped topic included.
		e.rec = &toolkittest.Recorder{}
		res, err = e.try(t, iohost.HotswapFallBack, stack, nil)
		wantResult(t, res, err, false, true)
		if got := len(e.updates(t)); got != 1 {
			t.Errorf("UpdateResource requests = %d, want the first deployment's alone", got)
		}
		if got := e.messages(""); slices.ContainsFunc(got, func(s string) bool { return strings.Contains(s, "non-hotswappable") }) {
			t.Errorf("messages = %q, want no changes that can't be hotswapped", got)
		}
	})
	run(t, "the cache is read in place of CloudFormation's templates", func(t *testing.T, e *env) {
		synthesized := changedMachine(t, e, false)
		stack := artifact(t, stackName, synthesized, nil)
		// The last hotswap deployed the synthesized template, which CloudFormation doesn't know.
		if err := deploy.WriteHotswapCache(stack.Assembly.Dir, stackName, testEnv.Account, testEnv.Region, tplOf(t, synthesized), nil); err != nil {
			t.Fatal(err)
		}
		res, err := e.try(t, iohost.HotswapFallBack, stack, nil)
		wantResult(t, res, err, false, true)
		e.wantNoUpdate(t)
		if got := len(e.f.CallsTo("GetTemplate")); got != 0 {
			t.Errorf("GetTemplate calls = %d, want none", got)
		}
	})
	run(t, "fall-back mode writes no cache when it falls back", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, true), nil)
		res, err := e.try(t, iohost.HotswapFallBack, stack, nil)
		wantResult(t, res, err, true, false)
		if c := deploy.ReadHotswapCache(stack.Assembly.Dir, stackName, testEnv.Account, testEnv.Region, nil); c != nil {
			t.Error("the cache was written")
		}
	})
}

func TestClassificationRules(t *testing.T) {
	runModes(t, "a renamed resource is a change with no properties", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, `{"Resources": {"Old": `+machineResource(`"same"`)+`}}`)
		e.resources(stackName, summary("Old", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"New": `+machineResource(`"same"`)+`}}`, nil), nil)
		wantResult(t, res, err, false, true)
		e.wantNoUpdate(t)
	})
	runModes(t, "a renamed resource whose properties changed is a creation and a deletion", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		e.deployed(stackName, `{"Resources": {"Old": `+machineResource(`"old"`)+`}}`)
		e.resources(stackName, summary("Old", stateMachine, stateMachineARN))
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"New": `+machineResource(`"new"`)+`}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "a changed output can't be hotswapped, and only fall-back mode lists it", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"Machine": `+machineResource(`"same"`)+`}, "Outputs": {"Out": {"Value": "old"}}}`)
		res, err := e.try(t, mode, artifact(t, stackName, `{"Resources": {"Machine": `+machineResource(`"same"`)+`}, "Outputs": {"Out": {"Value": "new"}}}`, nil), nil)
		wantSkipped(t, mode, res, err)
		listed := slices.ContainsFunc(e.messages(""), func(s string) bool { return strings.Contains(s, "    output: Out, reason: output was changed") })
		if listed != (mode == iohost.HotswapFallBack) {
			t.Errorf("messages = %q, want the output listed only in fall-back mode", e.messages(""))
		}
		details := e.rec.WithCode(iohost.ToolkitI5401.ID)[0].Data.(iohost.HotswapDeploymentDetails)
		if r := details.NonHotswappableChanges; len(r) != 1 || r[0].Reason != iohost.ReasonOutput || r[0].Subject.Type != "Output" || r[0].Subject.LogicalID != "Out" {
			t.Errorf("non-hotswappable changes = %+v, want the output's", r)
		}
	})
	run(t, "hotswap-only mode lists only the changes a detector rejected", func(t *testing.T, e *env) {
		givenMachine(e)
		e.m.SetResourceSchema(stateMachine, `{"primaryIdentifier": ["/properties/Arn"], "createOnlyProperties": ["/properties/StateMachineName"]}`)
		e.deployed(stackName, `{"Resources": {"Machine": `+machineResource(`"same", "StateMachineName": "old"`)+`, "Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "old"}}}}`)
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN))
		res, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, `{"Resources": {"Machine": `+machineResource(`"same", "StateMachineName": "new"`)+`, "Topic": {"Type": "AWS::SNS::Topic", "Properties": {"DisplayName": "new"}}}}`, nil), nil)
		wantResult(t, res, err, false, true)
		want := "\n⚠️ The following non-hotswappable changes were found. To reconcile these using CloudFormation, specify --hotswap-fallback\n    resource: Machine, type: AWS::StepFunctions::StateMachine, rejected changes: StateMachineName, reason: resource properties 'StateMachineName' are not hotswappable on this resource type\n"
		if got := e.messages(""); !slices.Contains(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
	})
	run(t, "fall-back mode lists every change that can't be hotswapped", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, true), nil)
		res, err := e.try(t, iohost.HotswapFallBack, stack, nil)
		wantResult(t, res, err, true, false)
		want := "\n⚠️ The following non-hotswappable changes were found:\n    resource: Topic, type: AWS::SNS::Topic, rejected changes: DisplayName, reason: This resource type is not supported for hotswap deployments\n"
		if got := e.messages(""); !slices.Contains(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
	})
	runModes(t, "a stack that doesn't exist has nothing to hotswap", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		cfg := e.f.ConfigFor(testEnv.Region)
		missing, err := cfnstack.Lookup(t.Context(), cloudformation.NewFromConfig(cfg), "missing", false)
		if err != nil {
			t.Fatal(err)
		}
		template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
		if err != nil {
			t.Fatal(err)
		}
		stack.StackName = "missing"
		res, err := Try(t.Context(), Options{IO: iohelper.New(e.rec, iohost.ActionDeploy), Stack: stack, Template: template, Environment: testEnv, Credentials: e.credentials, Deployed: missing, Mode: mode})
		wantSkipped(t, mode, res, err)
		e.wantNoUpdate(t)
	})
	runModes(t, "a cancellation while evaluating an attribute escapes, and writes no cache", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		givenMachine(e)
		machineWith := func(value string) string {
			return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}, "Machine": {"Type": "AWS::StepFunctions::StateMachine", "Properties": {"DefinitionString": {"Fn::Join": ["", ["` + value + `", {"Fn::GetAtt": ["Bucket", "UnknownAttribute"]}]]}, "StateMachineName": "my-machine"}}}}`
		}
		e.deployed(stackName, machineWith("old"))
		e.resources(stackName, summary("Machine", stateMachine, stateMachineARN), summary("Bucket", "AWS::S3::Bucket", "my-bucket"))
		stack := artifact(t, stackName, machineWith("new"), nil)
		ctx, cancel := context.WithCancel(t.Context())
		e.f.Handle("GetResource", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: 400, Body: `{"__type": "ResourceNotFoundException", "Message": "Resource not found"}`}
		})
		res, err := e.tryContext(ctx, t, mode, stack, nil)
		if res != nil || !errors.Is(err, ctx.Err()) || IsEvaluationError(err) {
			t.Fatalf("Try() = %+v, %v, want the cancellation", res, err)
		}
		e.wantNoUpdate(t)
		if c := deploy.ReadHotswapCache(stack.Assembly.Dir, stackName, testEnv.Account, testEnv.Region, nil); c != nil {
			t.Error("the cache was written")
		}
	})
	run(t, "a cancellation after the operations writes no cache", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		ctx, cancel := context.WithCancel(t.Context())
		// The update succeeds; the deployment is cancelled once its wait reads that.
		e.f.Handle("GetResourceRequestStatus", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: 200, Body: `{"ProgressEvent": {"OperationStatus": "SUCCESS", "RequestToken": "token"}}`}
		})
		_, err := e.tryContext(ctx, t, iohost.HotswapOnly, stack, nil)
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Try() error = %v, want the cancellation", err)
		}
		if c := deploy.ReadHotswapCache(stack.Assembly.Dir, stackName, testEnv.Account, testEnv.Region, nil); c != nil {
			t.Error("the cache was written")
		}
	})
	runModes(t, "an expression that can't be evaluated escapes, and ends the span with its error", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, `{"Resources": {"NestedStack": `+nestedStack("nested.template.json", "https://www.amazoff.com", `{"P": {"Ref": "Missing"}}`)+`}}`)
		e.deployed("NestedStack", `{"Resources": {"Machine": `+machineResource(`"old"`)+`}}`)
		e.resources(stackName, summary("NestedStack", "AWS::CloudFormation::Stack", nestedARN("NestedStack")))
		stack := artifact(t, stackName, `{"Resources": {"NestedStack": `+nestedStack("nested.template.json", "https://www.amazon.com", `{"P": {"Ref": "Missing"}}`)+`}}`, map[string]string{
			"nested.template.json": `{"Parameters": {"P": {"Type": "String"}}, "Resources": {"Machine": ` + machineResource(`"new"`) + `}}`,
		})
		res, err := e.try(t, mode, stack, nil)
		if res != nil || !IsEvaluationError(err) {
			t.Fatalf("Try() = %+v, %v, want an evaluation error", res, err)
		}
		if got := e.rec.WithCode(iohost.ToolkitI5400.ID); len(got) != 1 {
			t.Errorf("I5400 messages = %d, want 1", len(got))
		}
		got := e.rec.WithCode(iohost.ToolkitI5410.ID)
		if len(got) != 1 {
			t.Fatalf("I5410 messages = %d, want 1", len(got))
		}
		if r, ok := got[0].Data.(iohost.HotswapResult); !ok || !IsEvaluationError(r.Err) || r.Hotswapped {
			t.Errorf("I5410 payload = %+v, want a result that isn't hotswapped, with the evaluation error", got[0].Data)
		}
	})
}

func TestHotswapMessages(t *testing.T) {
	runModes(t, "the span, the plan and each operation's messages", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		stack := artifact(t, stackName, changedMachine(t, e, false), nil)
		res, err := e.try(t, mode, stack, nil)
		wantResult(t, res, err, false, false)
		var codes []string
		for _, m := range e.rec.Messages() {
			if strings.HasPrefix(m.Code, "CDK_TOOLKIT_I54") {
				codes = append(codes, m.Code)
			}
		}
		if want := []string{"CDK_TOOLKIT_I5400", "CDK_TOOLKIT_I5401", "CDK_TOOLKIT_I5402", "CDK_TOOLKIT_I5403", "CDK_TOOLKIT_I5410"}; !slices.Equal(codes, want) {
			t.Errorf("codes = %q, want %q", codes, want)
		}
		attempt := e.rec.WithCode(iohost.ToolkitI5400.ID)[0].Data.(iohost.HotswapDeploymentAttempt)
		if attempt.Stack != stack || attempt.Mode != mode {
			t.Errorf("I5400 payload = %+v, want the stack and mode %s", attempt, mode)
		}
		details := e.rec.WithCode(iohost.ToolkitI5401.ID)[0].Data.(iohost.HotswapDeploymentDetails)
		if len(details.HotswappableChanges) != 1 || len(details.NonHotswappableChanges) != 0 || details.Mode != mode {
			t.Errorf("I5401 payload = %+v, want one hotswappable change", details)
		}
		change := details.HotswappableChanges[0]
		if r := change.Resources; len(r) != 1 || r[0].LogicalID != "Machine" || r[0].ResourceType != stateMachine || r[0].PhysicalName != stateMachineARN {
			t.Errorf("affected resources = %+v, want the state machine", r)
		}
		if change.Cause.LogicalID != "Machine" || change.Cause.PropertyUpdates.DifferenceCount() != 1 {
			t.Errorf("cause = %+v, want the state machine's one property update", change.Cause)
		}
		line := "   ✨ AWS::StepFunctions::StateMachine '" + stateMachineARN + "'"
		if got := e.messages(iohost.ToolkitI5402.ID); !slices.Equal(got, []string{line}) {
			t.Errorf("I5402 = %q, want %q", got, line)
		}
		if got := e.messages(iohost.ToolkitI5403.ID); !slices.Equal(got, []string{line + " hotswapped!"}) {
			t.Errorf("I5403 = %q, want %q", got, line+" hotswapped!")
		}
		if got := e.messages(""); !slices.Contains(got, "\n✨ hotswapping resources:") {
			t.Errorf("messages = %q, want the hotswapping header", got)
		}
		result := e.rec.WithCode(iohost.ToolkitI5410.ID)[0].Data.(iohost.HotswapResult)
		if !result.Hotswapped || result.HotswapFallback || result.Err != nil || result.Duration < 0 {
			t.Errorf("I5410 payload = %+v, want hotswapped", result)
		}
	})
	run(t, "fall-back mode's result says it falls back", func(t *testing.T, e *env) {
		stack := artifact(t, stackName, changedMachine(t, e, true), nil)
		res, err := e.try(t, iohost.HotswapFallBack, stack, nil)
		wantResult(t, res, err, true, false)
		result := e.rec.WithCode(iohost.ToolkitI5410.ID)[0].Data.(iohost.HotswapResult)
		if result.Hotswapped || !result.HotswapFallback || len(result.HotswappableChanges) != 1 || len(result.NonHotswappableChanges) != 1 {
			t.Errorf("I5410 payload = %+v, want a fall-back with one change of each kind", result)
		}
		if got := e.rec.WithCode(iohost.ToolkitI5402.ID); len(got) != 0 {
			t.Errorf("I5402 messages = %d, want none", len(got))
		}
	})
}
