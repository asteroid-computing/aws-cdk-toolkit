// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's actions/rollback.test.ts, and cloudformation-deployments.test.ts's rollback role test, against L.1's models rather than a mock of Deployments.rollbackStack, then tests of K.3's decisions for the rollback action.
// Rolling back publishes nothing, so the corpus's fixtures serve as they are.

// rollback rolls back the fixture's stacks in a synctest bubble.
func (e *deployEnv) rollback(t *testing.T, fixture string, opts RollbackOptions) (*RollbackResult, error) {
	t.Helper()
	var res *RollbackResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Rollback(t.Context(), fixtureSource(t, fixture, ""), opts)
	})
	return res, err
}

// failRollbackOf makes RollbackStack fail for the named stack.
func (e *deployEnv) failRollbackOf(name string) {
	e.f.Handle("RollbackStack", func(c awsfake.Call) awsfake.Response {
		if stackNameOf(c.Params.Get("StackName")) == name {
			return awsfake.Response{Status: http.StatusBadRequest, Body: `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>Rollback refused</Message></Error></ErrorResponse>`}
		}
		return e.m.Serve(c)
	})
}

func TestRollbackUpstream(t *testing.T) {
	t.Run("successful rollback", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.paused("Stack2", "UPDATE_FAILED")
		res, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if !e.hasMessage(iohost.ToolkitI6000.ID, "Rollback time:") || e.rec.WithCode(iohost.ToolkitI6000.ID)[0].Action != iohost.ActionRollback {
			t.Errorf("messages = %+v, want the rollback time", e.rec.Messages())
		}
		if len(res.Stacks) != 2 {
			t.Fatalf("result %+v, want both stacks", res)
		}
		for i, s := range res.Stacks {
			name := []string{"Stack1", "Stack2"}[i]
			st, _ := e.m.Stack(name)
			// K.3-D4: the resolved environment, where upstream's test asserts unknown-account and unknown-region.
			if s.StackName != name || s.Result != StackRolledBack || s.StackARN != st.ID || s.Environment.Account != "11111" || s.Environment.Region != "eu-west-3" {
				t.Errorf("result %d = %+v, want %s rolled back in 11111/eu-west-3", i, s, name)
			}
		}
	})
	t.Run("rollback not in rollbackable state", func(t *testing.T) {
		e := newDeployEnv(t)
		e.given("Stack1", "Stack2")
		res, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()})
		if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Code != "NoRollbackableStacks" || ce.Msg != "No stacks were in a state that could be rolled back" || res != nil {
			t.Errorf("Rollback() = %+v, %v; want NoRollbackableStacks", res, err)
		}
	})
	t.Run("rollback not in rollbackable state (a failed rollback)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.paused("Stack2", "UPDATE_FAILED")
		e.failRollbackOf("Stack1")
		_, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Code != "RollbackFailed" || ce.Msg != "Rollback failed (use --force to orphan failing resources)" || !strings.Contains(err.Error(), "Rollback refused") {
			t.Errorf("Rollback() = %v, want RollbackFailed with its cause", err)
		}
		msgs := e.rec.WithCode(iohost.ToolkitE6900.ID)
		if len(msgs) != 1 || !strings.Contains(msgs[0].Text, "Stack1 failed: ") || msgs[0].Action != iohost.ActionRollback {
			t.Errorf("CDK_TOOLKIT_E6900 messages = %+v, want Stack1's failure", msgs)
		}
	})
	t.Run("action disposes of assembly produced by source", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.paused("Stack2", "UPDATE_FAILED")
		outdir := t.TempDir()
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.tk.Rollback(t.Context(), fixtureSource(t, "two-empty-stacks", outdir), RollbackOptions{Stacks: all()}); err != nil {
				t.Fatal(err)
			}
		})
		wantNoLocks(t, outdir)
	})
	t.Run("rollback stack assumes role if necessary", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		if _, err := e.rollback(t, "stack-with-role", RollbackOptions{NoBootstrapVersionCheck: true}); err != nil {
			t.Fatal(err)
		}
		assumed := e.f.AssumedRoles()
		if len(assumed) == 0 || assumed[0].RoleARN != "arn:aws:iam::11111:role/cdk-hnb659fds-deploy-role-11111-eu-west-3" {
			t.Errorf("assumed %+v, want the deploy role", assumed)
		}
		if n := len(e.f.CallsTo("GetParameter")); n != 0 {
			t.Errorf("%d bootstrap version reads, want none", n)
		}
		awsfake.WantParams(t, e.f.CallsTo("RollbackStack")[0], map[string]string{"RoleARN": "arn:aws:iam::11111:role/cdk-hnb659fds-cfn-exec-role-11111-eu-west-3"})
	})
}

// Tests of K.3's decisions for the rollback action.
func TestRollbackDecisions(t *testing.T) {
	t.Run("conflicting options fail before the environment is reached", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_ROLLBACK_FAILED")
		_, err := e.rollback(t, "stack-with-role", RollbackOptions{OrphanFailedResources: true, OrphanLogicalIDs: []string{"Role1ABCC5F0"}})
		if errorCode(err) != "RollbackFailed" || findError(err, func(ce *cdkerr.Error) bool { return ce.Code == "ConflictingRollbackOptions" }) == nil {
			t.Errorf("Rollback() = %v, want ConflictingRollbackOptions", err)
		}
		if n := len(e.f.AssumedRoles()) + len(e.f.CallsTo("DescribeStacks")) + len(e.f.CallsTo("GetParameter")); n != 0 {
			t.Errorf("calls %+v, want none to the environment", e.f.Calls())
		}
	})
	t.Run("the bootstrap stack must be version 23", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.f.On("GetParameter", `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"22"}}`)
		_, err := e.rollback(t, "stack-with-role", RollbackOptions{})
		if errorCode(err) != "RollbackFailed" || !strings.Contains(err.Error(), "requires bootstrap stack version '23', found '22'") {
			t.Errorf("Rollback() = %v, want the bootstrap version's failure", err)
		}
		if n := len(e.f.CallsTo("RollbackStack")); n != 0 {
			t.Errorf("%d rollbacks, want none", n)
		}
	})
	t.Run("a stack that can't be rolled back is already stable", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.paused("Stack2", "ROLLBACK_FAILED")
		res, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 2 || res.Stacks[0].Result != StackRolledBack || res.Stacks[1].Result != StackAlreadyStable || res.Stacks[1].StackARN == "" {
			t.Errorf("result %+v, want Stack1 rolled back and Stack2 already stable", res)
		}
	})
	t.Run("no stacks selected", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: patterns("Nope")})
		if err != nil || res == nil || res.Stacks == nil || len(res.Stacks) != 0 || !e.hasMessage(iohost.ToolkitE6001.ID, "No stacks selected") {
			t.Errorf("Rollback() = %+v, %v; want an empty result and CDK_TOOLKIT_E6001", res, err)
		}
	})
	t.Run("the stacks rolled back before a failure are returned beside it (K.3-D4)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.paused("Stack2", "UPDATE_FAILED")
		e.failRollbackOf("Stack2")
		res, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()})
		if errorCode(err) != "RollbackFailed" || res == nil || len(res.Stacks) != 1 || res.Stacks[0].StackName != "Stack1" {
			t.Errorf("Rollback() = %+v, %v; want Stack1 beside Stack2's failure", res, err)
		}
	})
	t.Run("a failed stack's span is ended, after CDK_TOOLKIT_E6900, where upstream's is left open (K.3-D10)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		e.paused("Stack2", "UPDATE_FAILED")
		e.failRollbackOf("Stack2")
		if _, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()}); err == nil {
			t.Fatal("Rollback() succeeded, want Stack2's failure")
		}
		if starts, ends := len(e.rec.WithCode(iohost.ToolkitI6100.ID)), len(e.rec.WithCode(iohost.ToolkitI6000.ID)); starts != 2 || ends != 2 {
			t.Errorf("%d spans started and %d ended, want 2 and 2", starts, ends)
		}
		wantAfter(t, e.rec.Messages(), iohost.ToolkitE6900.ID, iohost.ToolkitI6000.ID)
	})
	t.Run("a cancelled stack's span is ended, with a context that isn't done (K.3-D10)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("RollbackStack", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			_, err = e.toolkitWith(t, strictHost{e.rec}).Rollback(ctx, fixtureSource(t, "stack-with-role", ""), RollbackOptions{})
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Rollback() = %v, want the context's error", err)
		}
		if starts, ends := len(e.rec.WithCode(iohost.ToolkitI6100.ID)), len(e.rec.WithCode(iohost.ToolkitI6000.ID)); starts != 1 || ends != 1 {
			t.Errorf("%d spans started and %d ended, want 1 and 1", starts, ends)
		}
	})
	t.Run("the polling interval and the role are passed (K.3-D8)", func(t *testing.T) {
		e := newDeployEnv(t)
		e.paused("Stack1", "UPDATE_FAILED")
		reads := e.readsAfter("RollbackStack")
		if _, err := e.rollback(t, "stack-with-role", RollbackOptions{StackEventPollingInterval: 10 * time.Second, RoleARN: "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/mine"}); err != nil {
			t.Fatal(err)
		}
		if len(*reads) < 2 || (*reads)[1]-(*reads)[0] != 10*time.Second {
			t.Errorf("status read at %v after the rollback, want reads 10s apart", *reads)
		}
		awsfake.WantParams(t, e.f.CallsTo("RollbackStack")[0], map[string]string{"RoleARN": "arn:aws:iam::11111:role/mine"})
		start := oneMessage(t, e.rec, iohost.ToolkitI6100.ID)
		if d, ok := iohost.ToolkitI6100.Data(start); !ok || d.Total != 1 || d.Current != 1 || d.Stack == nil || start.Text != "Rolling back Stack1" {
			t.Errorf("CDK_TOOLKIT_I6100 = %+v, want the progress", start)
		}
		// Rolled back on its own, the work's messages are the span's.
		for _, m := range e.rec.Messages() {
			if strings.Contains(m.Text, "Initiating rollback of stack Stack1") && (m.Action != iohost.ActionRollback || m.SpanID != start.SpanID) {
				t.Errorf("rollback step message %+v, want the rollback action and the span", m)
			}
		}
	})
}

// wantAfter fails t unless msgs have a message with code after that comes after one with code before.
func wantAfter(t *testing.T, msgs []iohost.Message, before, after string) {
	t.Helper()
	seen := false
	for _, m := range msgs {
		switch m.Code {
		case before:
			seen = true
		case after:
			if seen {
				return
			}
		}
	}
	t.Errorf("no %s after %s in %+v", after, before, msgs)
}
