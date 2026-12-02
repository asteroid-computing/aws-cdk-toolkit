// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The deploy tests of upstream's watch.test.ts, against awsfake's CloudFormation and Cloud Control rather than a mock of _deploy: each deployment hotswaps the stack Hot's state machine, whose deployed definition stays "old", so that every deployment updates it again.

// watchHot starts WatchDeploy of the stack Hot, its state machine's definition "new", with opts, in a synctest bubble, and returns the assembly's directory too.
func watchHot(t *testing.T, e *hotEnv, opts WatchDeployOptions) (*watching, string) {
	t.Helper()
	dir := hotAssembly(t, map[string]any{"Machine": machineDef(`"new"`)}, nil)
	src := FromAssemblyDirectory(dir, AssemblyDirectoryOptions{})
	return startWatchWith(t, e.tk, e.rec, func(ctx context.Context, tk *Toolkit) error {
		return tk.WatchDeploy(ctx, src, opts)
	}), dir
}

// edit changes the state machine's definition in the assembly in dir, as a change to the app would, and tells the watch a file changed.
func (w *watching) edit(t *testing.T, dir, definition string) {
	t.Helper()
	mustEditJSON(t, filepath.Join(dir, hotStack+".template.json"), func(m map[string]any) {
		m["Resources"].(map[string]any)["Machine"] = machineDef(definition)
	})
	w.watcher.change("app.ts")
}

// deployments returns how many stack deployments the watch started.
func (w *watching) deployments() int {
	return len(w.rec.WithCode(iohost.ToolkitI5100.ID))
}

// Upstream's watch.test.ts: "reports errors from %s and deploys again on the next change", for the initial deployment and a file change.
func TestWatchDeployReportsErrors(t *testing.T) {
	for _, failureOn := range []string{"initial deployment", "file change"} {
		t.Run(failureOn, func(t *testing.T) {
			e := newHotEnv(t)
			e.givenHot(t, "")
			synctest.Test(t, func(t *testing.T) {
				fail := func() {
					e.f.OnError("UpdateResource", 400, `{"__type": "ValidationException", "Message": "deployment failed"}`)
				}
				if failureOn == "initial deployment" {
					fail()
				}
				w, dir := watchHot(t, e, WatchDeployOptions{})
				if failureOn == "file change" {
					fail()
					w.edit(t, dir, `"newer"`)
				}
				errs := w.errorMessages()
				if len(errs) != 1 || errs[0].Action != iohost.ActionWatch || !strings.Contains(errs[0].Text, "deployment failed") || !strings.Contains(errs[0].Text, hotStack+" failed") {
					t.Fatalf("got error messages %v, want one watch message with the deployment's error", errs)
				}
				// The failure stays until the fake answers from Cloud Control again.
				e.f.On("UpdateResource")
				before := w.deployments()
				w.edit(t, dir, `"newest"`)
				if got := w.deployments(); got != before+1 {
					t.Errorf("deployed %d times after the next change, want %d", got, before+1)
				}
				if got := len(w.errorMessages()); got != 1 {
					t.Errorf("got %d error messages, want the one", got)
				}
				w.stop(t)
			})
		})
	}
}

// A deployment that fails in CloudFormation is reported with its diagnosis: the failed resource and its reason.
func TestWatchDeployReportsTheDiagnosis(t *testing.T) {
	e := newDeployEnv(t)
	var errs []iohost.Message
	synctest.Test(t, func(t *testing.T) {
		src := roleWith("Failing", map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}})(t)
		w := startWatchWith(t, e.tk, e.rec, func(ctx context.Context, tk *Toolkit) error {
			return tk.WatchDeploy(ctx, src, WatchDeployOptions{Method: &ChangeSetDeployment{}})
		})
		errs = w.errorMessages()
		w.stop(t)
	})
	if len(errs) != 1 {
		t.Fatalf("got %d error messages, want 1", len(errs))
	}
	failing := roleWith("Failing", map[string]any{"Type": "Test::Resource::Type", "Properties": map[string]any{"Fail": true}})
	_, err := e.deploy(t, failing, DeployOptions{})
	if err == nil {
		t.Fatal("Deploy succeeded")
	}
	want := formatErrorMessage(err)
	if errs[0].Text != want {
		t.Errorf("the error message is\n%s\nwant Deploy's error\n%s", errs[0].Text, want)
	}
}

// A failed deployment's message is upstream's formatErrorMessage of its error: the stack's prefix, then a toolkit error's message and its cause's, a diagnosis' included, and an AWS error's message alone.
func TestFormatErrorMessage(t *testing.T) {
	diagnosed := &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", Msg: "The stack named Hot failed to deploy: UPDATE_FAILED\n  Machine (AWS::StepFunctions::StateMachine): Invalid State Machine Definition", Diagnosis: &cdkerr.Diagnosis{}}
	api := &smithy.OperationError{ServiceID: "CloudControl", OperationName: "UpdateResource", Err: &smithy.GenericAPIError{Code: "ValidationException", Message: "deployment failed"}}
	cases := []struct {
		err  error
		want string
	}{
		{fmt.Errorf("Hot failed: %w", diagnosed), "Hot failed: " + diagnosed.Msg},
		{fmt.Errorf("Hot failed: %w", api), "Hot failed: deployment failed"},
		{&cdkerr.Error{Kind: cdkerr.KindToolkit, Msg: "hotswapping Hot", Err: api}, "hotswapping Hot\ndeployment failed"},
		{errors.Join(fmt.Errorf("A failed: %w", api), errors.New("B failed: broken")), "A failed: deployment failed\nB failed: broken"},
	}
	for _, c := range cases {
		if got := formatErrorMessage(c.err); got != c.want {
			t.Errorf("formatErrorMessage(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// Upstream's watch.test.ts: "%p mode passes through the correct hotswap mode to deployStack()", for a hotswap with a fallback, a hotswap, and a change set.
func TestWatchDeployMethodAndUserAgent(t *testing.T) {
	cases := []struct {
		name      string
		method    DeploymentMethod
		userAgent string
		hotswaps  bool
	}{
		{"hotswap with a change-set fallback", &HotswapDeployment{Fallback: &ChangeSetDeployment{}}, "cdk-watch/hotswap-on", true},
		{"hotswap", &HotswapDeployment{}, "cdk-watch/hotswap-on", true},
		{"change set", &ChangeSetDeployment{}, "cdk-watch/hotswap-off", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newHotEnv(t)
			e.givenHot(t, "")
			synctest.Test(t, func(t *testing.T) {
				w, _ := watchHot(t, e, WatchDeployOptions{Method: c.method})
				w.stop(t)
				if got := len(e.f.CallsTo("UpdateResource")) == 1; got != c.hotswaps {
					t.Errorf("hotswapped: %v, want %v", got, c.hotswaps)
				}
				checkWatchUserAgent(t, e, c.userAgent)
			})
		})
	}
}

// checkWatchUserAgent fails unless the CloudFormation calls of the stacks' deployments carry ua: the change-set calls, and the lookups of the stack through its deploy role, of which there is at least one.
// The hotswap's own calls, made with the base credentials, Cloud Control's included, don't carry it, as upstream's hotswap makes them through an SDK of its own.
func checkWatchUserAgent(t *testing.T, e *hotEnv, ua string) {
	t.Helper()
	lookups := 0
	for _, c := range e.f.Calls() {
		has := strings.Contains(c.Header.Get("User-Agent"), ua)
		switch c.Op {
		case "CreateChangeSet", "DescribeChangeSet", "ExecuteChangeSet", "DeleteChangeSet":
			if !has {
				t.Errorf("%s doesn't carry %s", c.Op, ua)
			}
		case "DescribeStacks":
			if has {
				lookups++
			}
		case "UpdateResource", "GetResourceRequestStatus":
			if has {
				t.Errorf("%s carries %s", c.Op, ua)
			}
		}
	}
	if lookups == 0 {
		t.Errorf("no DescribeStacks call carries %s", ua)
	}
}

// Upstream's watch.test.ts: "defaults hotswap to hotswap only deployment".
func TestWatchDeployDefaultsToHotswap(t *testing.T) {
	e := newHotEnv(t)
	e.givenHot(t, "")
	synctest.Test(t, func(t *testing.T) {
		w, dir := watchHot(t, e, WatchDeployOptions{})
		w.edit(t, dir, `"newer"`)
		w.stop(t)
		if got := len(e.f.CallsTo("UpdateResource")); got != 2 {
			t.Errorf("UpdateResource calls = %d, want one for each deployment", got)
		}
		if got := w.deployments(); got != 2 {
			t.Errorf("deployed %d times, want 2", got)
		}
		if got := e.calls("CreateChangeSet", "UpdateStack"); len(got) != 0 {
			t.Errorf("deployed through CloudFormation: %v", got)
		}
		if got := len(e.rec.WithCode(iohost.ToolkitW5400.ID)); got != 2 {
			t.Errorf("CDK_TOOLKIT_W5400 messages = %d, want one for each deployment", got)
		}
		checkWatchUserAgent(t, e, "cdk-watch/hotswap-on")
		for _, m := range e.rec.Messages() {
			if m.Action != iohost.ActionWatch {
				t.Errorf("%s %q has action %s, want watch", m.Code, m.Text, m.Action)
			}
		}
	})
}

// The options Deploy refuses are refused before anything is produced or watched.
func TestWatchDeployRefusesOptions(t *testing.T) {
	tk, _ := testToolkit(t)
	b := newCountingBuilder(t, "two-empty-stacks")
	for _, opts := range []WatchDeployOptions{
		{Concurrency: -1},
		{Method: &HotswapDeployment{ECS: ECSHotswapProperties{MinimumHealthyPercent: -1}}},
	} {
		err := tk.WatchDeploy(t.Context(), countingSource(b, ""), opts)
		if !isToolkitError(err) {
			t.Errorf("WatchDeploy(%+v) = %v, want a toolkit error", opts, err)
		}
	}
	if b.count() != 0 {
		t.Error("the watch produced an assembly")
	}
}

func isToolkitError(err error) bool {
	e, ok := err.(*cdkerr.Error)
	return ok && e.Kind == cdkerr.KindToolkit
}

// fnSource is stack-with-role with a Lambda function, whose log group the fake's physical ID names, /aws/lambda/stack1-fn-<n>.
var fnSource = roleWith("Fn", map[string]any{"Type": "AWS::Lambda::Function", "Properties": map[string]any{"Handler": "index.handler"}})

// Upstream's deploy-trace-logs.test.ts: "can trace logs".
func TestDeployTraceLogs(t *testing.T) {
	e := newDeployEnv(t)
	if _, err := e.deploy(t, fnSource, DeployOptions{TraceLogs: true}); err != nil {
		t.Fatal(err)
	}
	m := oneMessage(t, e.rec, iohost.ToolkitI5031.ID)
	if !strings.HasPrefix(m.Text, "The following log groups are added: /aws/lambda/stack1-fn-") || m.Action != iohost.ActionDeploy || m.Level != iohost.LevelInfo {
		t.Errorf("CDK_TOOLKIT_I5031 is %s %s %q, want the function's log group", m.Action, m.Level, m.Text)
	}
	// Deploy only finds the log groups: it returns once the stacks are deployed, so nothing tails them.
	if got := len(e.rec.WithCode(iohost.ToolkitI5032.ID)); got != 0 {
		t.Errorf("CDK_TOOLKIT_I5032 messages = %d, want none", got)
	}
}

// Without TraceLogs, no log groups are looked for.
func TestDeployWithoutTraceLogs(t *testing.T) {
	e := newDeployEnv(t)
	if _, err := e.deploy(t, fnSource, DeployOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := len(e.rec.WithCode(iohost.ToolkitI5031.ID)); got != 0 {
		t.Errorf("CDK_TOOLKIT_I5031 messages = %d, want none", got)
	}
	if got := len(e.f.CallsTo("ListStackResources")); got != 0 {
		t.Errorf("ListStackResources calls = %d, want none", got)
	}
}

// Upstream's watch.test.ts: "can trace logs".
// One monitor tails the deployed stacks' log groups while the watch waits for a change: stopped before each batch of deployments, which add their stacks' log groups to it, started after it, and stopped when the watch is over.
func TestWatchDeployTraceLogs(t *testing.T) {
	e := newDeployEnv(t)
	e.f.On("FilterLogEvents", `{"events": [{"message": "hello from the function", "timestamp": 946684800000}]}`, `{"events": []}`)
	src := fnSource(t)
	synctest.Test(t, func(t *testing.T) {
		w := startWatchWith(t, e.tk, e.rec, func(ctx context.Context, tk *Toolkit) error {
			return tk.WatchDeploy(ctx, src, WatchDeployOptions{Method: &ChangeSetDeployment{}, TraceLogs: true})
		})
		w.watcher.change("app.ts")
		w.stop(t)
	})
	var codes []string
	for _, m := range e.rec.Messages() {
		switch m.Code {
		case iohost.ToolkitI5031.ID, iohost.ToolkitI5032.ID, iohost.ToolkitI5034.ID, iohost.ToolkitI5312.ID:
			codes = append(codes, m.Code)
			if m.Action != iohost.ActionWatch {
				t.Errorf("%s has action %s, want watch", m.Code, m.Action)
			}
		}
	}
	want := []string{"CDK_TOOLKIT_I5034", "CDK_TOOLKIT_I5031", "CDK_TOOLKIT_I5032", "CDK_TOOLKIT_I5312", "CDK_TOOLKIT_I5034", "CDK_TOOLKIT_I5031", "CDK_TOOLKIT_I5032", "CDK_TOOLKIT_I5034"}
	if !slices.Equal(codes, want) {
		t.Errorf("the monitor's messages are %q, want %q", codes, want)
	}
	lines := e.rec.WithCode(iohost.ToolkitI5033.ID)
	if len(lines) == 0 || !strings.Contains(lines[0].Text, "hello from the function") || !strings.Contains(lines[0].Text, "/aws/lambda/stack1-fn-") {
		t.Errorf("CDK_TOOLKIT_I5033 messages %v, want the function's line", lines)
	}
}
