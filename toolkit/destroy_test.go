// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's actions/destroy.test.ts, against L.1's CloudFormation and STS models rather than a mock of Deployments.destroyStack, then tests of G.8's decisions.
// Upstream's stack-with-stage and stage-only fixtures are the Go app's of the same names.

type destroyEnv struct {
	tk  *Toolkit
	rec *toolkittest.Recorder
	f   *awsfake.Server
	m   *awsfake.CloudFormation
}

// newDestroyEnv returns a toolkit whose credentials are for account 11111 in eu-west-3, which may assume the fixtures' deploy roles, and whose CloudFormation is L.1's model.
func newDestroyEnv(t *testing.T) *destroyEnv {
	t.Helper()
	tk, rec, f := fakeToolkit(t)
	f.RegisterRole("11111", "arn:aws:iam::11111:role/cdk-hnb659fds-deploy-role-11111-eu-west-3")
	for _, env := range []string{"123456789012:role/cdk-hnb659fds-deploy-role-123456789012-us-east-1", "123456789012:role/cdk-hnb659fds-deploy-role-123456789012-eu-west-1"} {
		f.RegisterRole("123456789012", "arn:aws:iam::"+env, "11111")
	}
	m := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
	return &destroyEnv{tk: tk, rec: rec, f: f, m: m}
}

// given sets up deployed stacks with the names.
func (e *destroyEnv) given(names ...string) {
	for _, n := range names {
		e.m.CreateStackSync(awsfake.StackSetup{Name: n, TemplateBody: `{"Resources": {"R": {"Type": "Test::Resource::Type"}}}`})
	}
}

// destroy destroys the fixture's stacks selected by sel, in a synctest bubble.
func (e *destroyEnv) destroy(t *testing.T, fixture string, opts DestroyOptions) (*DestroyResult, error) {
	t.Helper()
	var res *DestroyResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Destroy(t.Context(), fixtureSource(t, fixture, ""), opts)
	})
	return res, err
}

// deleted returns the stack names DeleteStack was called for, in order, by the name of the stack its ARN names.
func (e *destroyEnv) deleted() []string {
	var out []string
	for _, c := range e.f.CallsTo("DeleteStack") {
		arn := c.Params.Get("StackName")
		_, rest, _ := strings.Cut(arn, ":stack/")
		name, _, _ := strings.Cut(rest, "/")
		out = append(out, name)
	}
	return out
}

func (e *destroyEnv) hasMessage(code, text string) bool {
	for _, m := range e.rec.WithCode(code) {
		if strings.Contains(m.Text, text) {
			return true
		}
	}
	return false
}

func all() cloudassembly.Selector {
	return cloudassembly.Selector{Strategy: cloudassembly.StrategyAllStacks}
}

func patterns(p ...string) cloudassembly.Selector {
	return cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMatch, Patterns: p}
}

func TestDestroyUpstream(t *testing.T) {
	t.Run("destroy from builder", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "stack-with-bucket", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		msgs := e.rec.WithCode(iohost.ToolkitI7900.ID)
		if len(msgs) != 1 || msgs[0].Level != iohost.LevelResult || !strings.Contains(msgs[0].Text, "destroyed") {
			t.Fatalf("CDK_TOOLKIT_I7900 messages = %+v, want the result", msgs)
		}
		if s, ok := iohost.ToolkitI7900.Data(msgs[0]); !ok || s.DisplayName == "" {
			t.Errorf("CDK_TOOLKIT_I7900 data = %#v, want the stack", msgs[0].Data)
		}
	})
	t.Run("reports a stack that is not deployed instead of claiming it was destroyed", func(t *testing.T) {
		e := newDestroyEnv(t)
		res, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		msgs := e.rec.WithCode(iohost.ToolkitI7900.ID)
		if len(msgs) != 1 || msgs[0].Action != iohost.ActionDestroy || msgs[0].Level != iohost.LevelResult || !strings.Contains(msgs[0].Text, "Stack1: not deployed, nothing to destroy") {
			t.Errorf("CDK_TOOLKIT_I7900 messages = %+v, want the stack reported as not deployed", msgs)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].StackExisted {
			t.Errorf("Destroy() = %+v, want a stack that didn't exist", res)
		}
	})
	t.Run("request response before destroying", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		reqs := e.rec.Requests()
		if len(reqs) != 1 || reqs[0].Code != iohost.ToolkitI7010.ID || reqs[0].Level != iohost.LevelInfo || reqs[0].Action != iohost.ActionDestroy || !strings.Contains(reqs[0].Text, "Are you sure you want to delete: Stack1") {
			t.Errorf("requests = %+v, want the confirmation", reqs)
		}
		if p, ok := iohost.ToolkitI7010.Data(reqs[0].Message); !ok || p.Motivation != "Destroying stacks is an irreversible action" {
			t.Errorf("request data = %#v, want upstream's motivation", reqs[0].Data)
		}
	})
	t.Run("multiple stacks", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1", "Stack2")
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitI7900.ID, "Stack1: destroyed") || !e.hasMessage(iohost.ToolkitI7900.ID, "Stack2: destroyed") {
			t.Errorf("messages = %+v, want both destroyed", e.rec.WithCode(iohost.ToolkitI7900.ID))
		}
	})
	stabilizing := func(e *destroyEnv) {
		e.f.Handle("DescribeStackEvents", func(c awsfake.Call) awsfake.Response {
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeStackEvents", &cloudformation.DescribeStackEventsOutput{StackEvents: []types.StackEvent{{EventId: aws.String("e1"), StackName: aws.String("Stack1"), LogicalResourceId: aws.String("MyBucket"), ResourceType: aws.String("AWS::S3::Bucket"), ResourceStatus: types.ResourceStatusDeleteComplete, ResourceStatusReason: aws.String("Resource is stabilizing"), Timestamp: aws.Time(time.Now())}}})}
		})
	}
	t.Run("warns about resources still tearing down in Express Mode", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		stabilizing(e)
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all(), Express: true}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW7902.ID, "still tearing down: MyBucket") {
			t.Errorf("messages = %+v, want the warning", e.rec.Messages())
		}
	})
	t.Run("does not warn about tearing down resources when not in Express Mode", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		stabilizing(e)
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		if msgs := e.rec.WithCode(iohost.ToolkitW7902.ID); len(msgs) != 0 {
			t.Errorf("messages = %+v, want no warning", msgs)
		}
	})
	t.Run("destroy deployment fails", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TerminationProtection: true})
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()}); err == nil {
			t.Error("Destroy() succeeded, want termination protection's refusal")
		}
		msgs := e.rec.WithCode(iohost.ToolkitE7900.ID)
		if len(msgs) != 1 || msgs[0].Level != iohost.LevelError || msgs[0].Action != iohost.ActionDestroy || !strings.Contains(msgs[0].Text, "Stack1: destroy failed") {
			t.Errorf("CDK_TOOLKIT_E7900 messages = %+v, want the failure", msgs)
		}
	})
	t.Run("a failed stack's span is ended, after CDK_TOOLKIT_E7900, where upstream's is left open (K.3-D10)", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TerminationProtection: true})
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()}); err == nil {
			t.Fatal("Destroy() succeeded, want termination protection's refusal")
		}
		starts, ends := e.rec.WithCode(iohost.ToolkitI7100.ID), e.rec.WithCode(iohost.ToolkitI7001.ID)
		if len(starts) != 1 || len(ends) != 1 || ends[0].SpanID != starts[0].SpanID {
			t.Errorf("%d spans started and %d ended, want 1 and 1, the same", len(starts), len(ends))
		}
		wantAfter(t, e.rec.Messages(), iohost.ToolkitE7900.ID, iohost.ToolkitI7001.ID)
	})
	t.Run("destroy with concurrency", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1", "Stack2")
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: all(), Concurrency: 3}); err != nil {
			t.Fatal(err)
		}
		if got := e.deleted(); len(got) != 2 {
			t.Errorf("deleted %v, want both", got)
		}
	})
	t.Run("express option is passed in", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "stack-with-bucket", DestroyOptions{Stacks: all(), Express: true}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("DeleteStack")[0], map[string]string{"DeploymentConfig.Mode": "EXPRESS"})
	})
	t.Run("stackEventPollingInterval option is passed in", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		var deleted time.Time
		var reads []time.Duration
		e.f.Handle("DeleteStack", func(c awsfake.Call) awsfake.Response {
			deleted = time.Now()
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			if !deleted.IsZero() {
				reads = append(reads, time.Since(deleted))
			}
			return e.m.Serve(c)
		})
		if _, err := e.destroy(t, "stack-with-bucket", DestroyOptions{Stacks: all(), StackEventPollingInterval: 10 * time.Second}); err != nil {
			t.Fatal(err)
		}
		if len(reads) < 2 || reads[1]-reads[0] != 10*time.Second {
			t.Errorf("status read at %v after the deletion, want reads 10s apart", reads)
		}
	})
	t.Run("action disposes of assembly produced by source", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1", "Stack2")
		outdir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Destroy(t.Context(), fixtureSource(t, "two-empty-stacks", outdir), DestroyOptions{Stacks: all()}); err != nil {
				t.Fatal(err)
			}
		})
		wantNoLocks(t, outdir)
	})
	t.Run("warns when no stacks match the given name(s)", func(t *testing.T) {
		e := newDestroyEnv(t)
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("DoesNotExist")}); err != nil {
			t.Fatal(err)
		}
		msgs := e.rec.WithCode(iohost.ToolkitW7011.ID)
		if len(msgs) != 1 || msgs[0].Level != iohost.LevelWarn || !strings.Contains(msgs[0].Text, "No stacks match the name(s)") {
			t.Errorf("CDK_TOOLKIT_W7011 messages = %+v, want the warning", msgs)
		}
		if got := e.deleted(); len(got) != 0 {
			t.Errorf("deleted %v, want nothing", got)
		}
	})
	t.Run("suggests a closely matching stack when the name does not exist", func(t *testing.T) {
		e := newDestroyEnv(t)
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("stack1")}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW7010.ID, "does not exist. Do you mean") || len(e.deleted()) != 0 {
			t.Errorf("messages = %+v, deleted %v; want a suggestion and nothing deleted", e.rec.Messages(), e.deleted())
		}
	})
	t.Run("suggests a closely matching stack when an exclusion does not exist", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1", "Stack2")
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("!stack1")}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW7010.ID, "!stack1 does not exist. Do you mean") {
			t.Errorf("messages = %+v, want a suggestion for the exclusion", e.rec.Messages())
		}
	})
	t.Run("a stack cancelled out by an exclusion is not reported as missing", func(t *testing.T) {
		e := newDestroyEnv(t)
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("Stack1", "!Stack1")}); err != nil {
			t.Fatal(err)
		}
		if len(e.rec.WithCode(iohost.ToolkitW7010.ID)) != 0 || len(e.rec.WithCode(iohost.ToolkitW7011.ID)) != 1 || len(e.deleted()) != 0 {
			t.Errorf("messages = %+v, deleted %v; want only the empty-selection warning", e.rec.Messages(), e.deleted())
		}
	})
	t.Run("warns about a missing name but still destroys the matching stacks", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("Stack1", "DoesNotExist")}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW7010.ID, "DoesNotExist does not exist.") || len(e.rec.WithCode(iohost.ToolkitW7011.ID)) != 0 || !slices.Equal(e.deleted(), []string{"Stack1"}) {
			t.Errorf("messages = %+v, deleted %v; want a warning for DoesNotExist and Stack1 destroyed", e.rec.Messages(), e.deleted())
		}
	})
	t.Run("destroys all top-level stacks with the MAIN_ASSEMBLY strategy (cdk destroy --all)", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1", "Stack2")
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyMainAssembly}}); err != nil {
			t.Fatal(err)
		}
		if got := e.deleted(); len(got) != 2 {
			t.Errorf("deleted %v, want both", got)
		}
	})
	t.Run("destroys the single stack with the ONLY_SINGLE strategy (cdk destroy with no patterns)", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "stack-with-bucket", DestroyOptions{Stacks: cloudassembly.Selector{Strategy: cloudassembly.StrategyOnlySingle}}); err != nil {
			t.Fatal(err)
		}
		if got := e.deleted(); len(got) != 1 {
			t.Errorf("deleted %v, want one", got)
		}
	})
	t.Run("warns about every non-existent name when none of them match", func(t *testing.T) {
		e := newDestroyEnv(t)
		if _, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("NopeA", "NopeB")}); err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitW7010.ID, "NopeA does not exist") || !e.hasMessage(iohost.ToolkitW7010.ID, "NopeB does not exist") || len(e.rec.WithCode(iohost.ToolkitW7011.ID)) != 1 || len(e.deleted()) != 0 {
			t.Errorf("messages = %+v, deleted %v; want a warning per name and the no-match warning", e.rec.Messages(), e.deleted())
		}
	})
	stageCases := []struct {
		name, fixture string
		patterns      []string
		deleted       []string
		w7010, w7011  string
	}{
		{"destroys a stack inside a stage by its hierarchical id", "stack-with-stage", []string{"Stage/StackInStage"}, []string{"Stage-StackInStage"}, "", ""},
		{"destroys a staged stack via a wildcard pattern", "stack-with-stage", []string{"Stage/*"}, []string{"Stage-StackInStage"}, "", ""},
		{"destroys a stack in a stage-only app (no top-level stacks)", "stage-only", []string{"Stage/StackInStage"}, []string{"Stage-StackInStage"}, "", ""},
		{"destroys a staged stack via wildcard in a stage-only app", "stage-only", []string{"Stage/*"}, []string{"Stage-StackInStage"}, "", ""},
		{"warns without failing for a non-existent name in a stage-only app", "stage-only", []string{"DoesNotExist/*"}, nil, "", "No stacks match the name(s)"},
		{"suggests a nested-stage stack when only the casing differs", "stage-only", []string{"stage/stackinstage"}, nil, "does not exist. Do you mean Stage/StackInStage?", ""},
		{"suggests a nested-stage stack for a wildcard pattern that differs only in case", "stage-only", []string{"stage/*"}, nil, "does not exist. Do you mean Stage/StackInStage?", ""},
	}
	for _, c := range stageCases {
		t.Run("stacks nested in a stage/"+c.name, func(t *testing.T) {
			e := newDestroyEnv(t)
			e.given("Stage-StackInStage", "TopLevelStack")
			if _, err := e.destroy(t, c.fixture, DestroyOptions{Stacks: patterns(c.patterns...)}); err != nil {
				t.Fatal(err)
			}
			if got := e.deleted(); !slices.Equal(got, c.deleted) {
				t.Errorf("deleted %v, want %v", got, c.deleted)
			}
			if c.w7010 != "" && !e.hasMessage(iohost.ToolkitW7010.ID, c.w7010) {
				t.Errorf("messages = %+v, want %q", e.rec.Messages(), c.w7010)
			}
			if c.w7011 != "" && !e.hasMessage(iohost.ToolkitW7011.ID, c.w7011) {
				t.Errorf("messages = %+v, want %q", e.rec.Messages(), c.w7011)
			}
		})
	}
}

// Tests of G.8's decisions D4 to D7 and of G.10's rules for the action.
func TestDestroyDecisions(t *testing.T) {
	t.Run("a stack is destroyed before the stacks it depends on", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Producer", "consumer-with-its-own-name")
		if _, err := e.destroy(t, "cross-stack-references", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		if got := e.deleted(); !slices.Equal(got, []string{"consumer-with-its-own-name", "Producer"}) {
			t.Errorf("deleted %v, want the consumer, then the producer", got)
		}
	})
	t.Run("at concurrency 1, upstream's ready-pool order", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Dev-Network", "Dev-Service", "Prod-Network", "Prod-Service")
		if _, err := e.destroy(t, "stages", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		if got, want := e.deleted(), []string{"Dev-Service", "Prod-Service", "Dev-Network", "Prod-Network"}; !slices.Equal(got, want) {
			t.Errorf("deleted %v, want %v", got, want)
		}
	})
	t.Run("at concurrency 2, two at once, and never before a dependent stack is deleted", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Dev-Network", "Dev-Service", "Prod-Network", "Prod-Service")
		var mu sync.Mutex
		inFlight, peak := 0, 0
		var gone []string
		e.f.Handle("DeleteStack", func(c awsfake.Call) awsfake.Response {
			mu.Lock()
			inFlight++
			peak = max(peak, inFlight)
			mu.Unlock()
			return e.m.Serve(c)
		})
		e.f.Handle("DescribeStacks", func(c awsfake.Call) awsfake.Response {
			r := e.m.Serve(c)
			if strings.Contains(r.Body, "<StackStatus>DELETE_COMPLETE</StackStatus>") {
				mu.Lock()
				if name := c.Params.Get("StackName"); !slices.Contains(gone, name) {
					gone = append(gone, name)
					inFlight--
				}
				mu.Unlock()
			}
			return r
		})
		if _, err := e.destroy(t, "stages", DestroyOptions{Stacks: all(), Concurrency: 2}); err != nil {
			t.Fatal(err)
		}
		deleted := e.deleted()
		if peak != 2 {
			t.Errorf("at most %d deletions at once, want 2", peak)
		}
		for _, pair := range [][2]string{{"Dev-Service", "Dev-Network"}, {"Prod-Service", "Prod-Network"}} {
			if slices.Index(deleted, pair[0]) > slices.Index(deleted, pair[1]) {
				t.Errorf("deleted %v: %s before %s, which depends on it", deleted, pair[1], pair[0])
			}
		}
	})
	t.Run("a failure stops new deletions and returns those done with the error", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Dev-Network", "Prod-Network", "Prod-Service")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Dev-Service", TerminationProtection: true})
		res, err := e.destroy(t, "stages", DestroyOptions{Stacks: all()})
		if err == nil || !strings.Contains(err.Error(), "TerminationProtection") {
			t.Fatalf("Destroy() error = %v, want Dev-Service's refusal", err)
		}
		// Dev-Service is first; nothing more starts.
		if res == nil || len(res.Stacks) != 0 || !slices.Equal(e.deleted(), []string{"Dev-Service"}) {
			t.Errorf("Destroy() = %+v, deleted %v; want nothing destroyed after the failure", res, e.deleted())
		}
	})
	t.Run("the stacks destroyed before a failure are returned", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Dev-Service", "Prod-Service", "Prod-Network")
		e.m.CreateStackSync(awsfake.StackSetup{Name: "Dev-Network", TerminationProtection: true})
		res, err := e.destroy(t, "stages", DestroyOptions{Stacks: all()})
		if err == nil {
			t.Fatal("Destroy() succeeded, want Dev-Network's refusal")
		}
		var names []string
		for _, s := range res.Stacks {
			names = append(names, s.StackName)
		}
		if !slices.Equal(names, []string{"Dev-Service", "Prod-Service"}) {
			t.Errorf("results %v, want Dev-Service and Prod-Service, destroyed before the failure", names)
		}
	})
	t.Run("declining the confirmation is an abort (G.8-D4)", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		e.rec.Responses = map[string]any{iohost.ToolkitI7010.ID: false}
		res, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindAborted || ce.Code != "DestroyAborted" || ce.Msg != "Deletion cancelled" || res != nil {
			t.Errorf("Destroy() = %+v, %v; want DestroyAborted", res, err)
		}
		if !e.hasMessage(iohost.ToolkitE7010.ID, "Aborted by user") || len(e.f.CallsTo("DeleteStack")) != 0 {
			t.Errorf("messages = %+v, %d deletions; want CDK_TOOLKIT_E7010 and none", e.rec.Messages(), len(e.f.CallsTo("DeleteStack")))
		}
	})
	t.Run("a negative concurrency is refused before synthesis (G.8-D5)", func(t *testing.T) {
		e := newDestroyEnv(t)
		synthesized := false
		src := FromAssemblyBuilder(func(context.Context, BuilderProps) (string, error) {
			synthesized = true
			return "", errors.New("unreachable")
		}, AssemblyBuilderOptions{})
		_, err := e.tk.Destroy(t.Context(), src, DestroyOptions{Concurrency: -1})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || synthesized {
			t.Errorf("Destroy() = %v, synthesized %t; want a toolkit error before synthesis", err, synthesized)
		}
	})
	t.Run("roles: the deploy role assumed and the execution role sent, placeholders replaced", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all()}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("DeleteStack")[0], map[string]string{"RoleARN": "arn:aws:iam::11111:role/cdk-hnb659fds-cfn-exec-role-11111-eu-west-3"})
		assumed := e.f.AssumedRoles()
		if len(assumed) == 0 || assumed[0].RoleARN != "arn:aws:iam::11111:role/cdk-hnb659fds-deploy-role-11111-eu-west-3" {
			t.Errorf("assumed %+v, want the deploy role", assumed)
		}
	})
	t.Run("RoleARN replaces the execution role", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		if _, err := e.destroy(t, "stack-with-role", DestroyOptions{Stacks: all(), RoleARN: "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/mine"}); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("DeleteStack")[0], map[string]string{"RoleARN": "arn:aws:iam::11111:role/mine"})
	})
	t.Run("the result's environment is resolved (G.8-D6)", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Stack1")
		res, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("Stack1", "Stack2")})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 2 {
			t.Fatalf("results %+v, want both", res.Stacks)
		}
		for _, s := range res.Stacks {
			if s.Environment.Account != "11111" || s.Environment.Region != "eu-west-3" || s.StackExisted != (s.StackName == "Stack1") || (s.StackARN != "") != s.StackExisted {
				t.Errorf("result %+v, want the resolved environment, and Stack2 reported as never existing", s)
			}
		}
	})
	t.Run("an empty selection returns an empty result", func(t *testing.T) {
		e := newDestroyEnv(t)
		res, err := e.destroy(t, "two-empty-stacks", DestroyOptions{Stacks: patterns("Nope")})
		if err != nil || res == nil || res.Stacks == nil || len(res.Stacks) != 0 {
			t.Errorf("Destroy() = %+v, %v; want an empty result", res, err)
		}
	})
	t.Run("cancelling stops new deletions, and the action's span ends", func(t *testing.T) {
		e := newDestroyEnv(t)
		e.given("Dev-Network", "Dev-Service", "Prod-Network", "Prod-Service")
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("DeleteStack", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			_, err = e.tk.Destroy(ctx, fixtureSource(t, "stages", ""), DestroyOptions{Stacks: all()})
			n := len(e.f.Calls())
			time.Sleep(time.Hour)
			if got := len(e.f.Calls()); got != n {
				t.Errorf("%d calls after Destroy returned", got-n)
			}
		})
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Destroy() = %v, want the context's error", err)
		}
		if got := e.deleted(); len(got) != 1 {
			t.Errorf("deleted %v, want only the first", got)
		}
		if len(e.rec.WithCode(iohost.ToolkitI7000.ID)) != 1 {
			t.Errorf("messages = %+v, want the action's span ended", e.rec.Messages())
		}
	})
}
