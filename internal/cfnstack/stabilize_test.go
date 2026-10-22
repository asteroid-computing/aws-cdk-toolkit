// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

const stackARN = "arn:aws:cloudformation:us-east-1:123456789012:stack/my-stack/guid"

// stabilizeFake returns a fake whose DescribeStacks answers with each of statuses in turn, repeating the last, and a client for it.
// The tests run in a synctest bubble, so the fake is started outside it, and the client doesn't keep idle connections, whose goroutines would never be durably blocked.
func stabilizeFake(t *testing.T, statuses ...string) (*awsfake.Server, *cloudformation.Client) {
	t.Helper()
	f := awsfake.New(t)
	var bodies []string
	for _, s := range statuses {
		bodies = append(bodies, describeStacks(statusMember(s, "")))
	}
	f.On("DescribeStacks", bodies...)
	cfg := f.ConfigFor("us-east-1")
	cfg.HTTPClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	return f, cloudformation.NewFromConfig(cfg)
}

// statusMember is the stack my-stack, with ARN stackARN, as DescribeStacks lists it, in status and with reason.
func statusMember(status, reason string) string {
	return `<member><StackName>my-stack</StackName><StackId>` + stackARN + `</StackId><StackStatus>` + status + `</StackStatus><StackStatusReason>` + reason + `</StackStatusReason><CreationTime>2024-01-01T00:00:00Z</CreationTime></member>`
}

func testHelper() (*iohelper.Helper, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	return iohelper.New(rec, iohost.ActionDeploy), rec
}

type stabilized struct {
	stack *Stack
	err   error
}

// start runs wait in a goroutine of the bubble, and returns a channel that delivers its result.
func start(wait func() (*Stack, error)) <-chan stabilized {
	done := make(chan stabilized, 1)
	go func() {
		s, err := wait()
		done <- stabilized{s, err}
	}()
	return done
}

func wantCalls(t *testing.T, f *awsfake.Server, n int) {
	t.Helper()
	synctest.Wait()
	if got := len(f.CallsTo("DescribeStacks")); got != n {
		t.Fatalf("DescribeStacks called %d times, want %d", got, n)
	}
}

func wantStatus(t *testing.T, r stabilized, want string) {
	t.Helper()
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.stack == nil || r.stack.Status().Name != want {
		t.Fatalf("stabilized stack = %+v; want status %s", r.stack, want)
	}
}

// The tests of upstream's cfn-api-stabilization.test.ts, then the toolkit's own.

func TestStabilizeDefaultInterval(t *testing.T) {
	f, cfn := stabilizeFake(t, "UPDATE_IN_PROGRESS", "UPDATE_IN_PROGRESS", "UPDATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		done := start(func() (*Stack, error) { return Stabilize(t.Context(), io, cfn, "my-stack", StabilizeOptions{}) })
		time.Sleep(4999 * time.Millisecond)
		wantCalls(t, f, 1)
		time.Sleep(time.Millisecond)
		wantCalls(t, f, 2)
		wantStatus(t, <-done, "UPDATE_COMPLETE")
		wantCalls(t, f, 3)
	})
}

func TestStabilizeGivenInterval(t *testing.T) {
	f, cfn := stabilizeFake(t, "UPDATE_IN_PROGRESS", "UPDATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		done := start(func() (*Stack, error) {
			return Stabilize(t.Context(), io, cfn, "my-stack", StabilizeOptions{PollingInterval: 10 * time.Second})
		})
		time.Sleep(9999 * time.Millisecond)
		wantCalls(t, f, 1)
		wantStatus(t, <-done, "UPDATE_COMPLETE")
		wantCalls(t, f, 2)
	})
}

func TestStabilizeStaleReviewAfterInProgress(t *testing.T) {
	_, cfn := stabilizeFake(t, "CREATE_IN_PROGRESS", "REVIEW_IN_PROGRESS", "CREATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second, ChangeSetExecuted: true})
		wantStatus(t, stabilized{s, err}, "CREATE_COMPLETE")
	})
}

func TestStabilizeReviewIsStableWithoutAnExecutedChangeSet(t *testing.T) {
	f, cfn := stabilizeFake(t, "REVIEW_IN_PROGRESS")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second})
		wantStatus(t, stabilized{s, err}, "REVIEW_IN_PROGRESS")
		wantCalls(t, f, 1)
	})
}

func TestStabilizeGivesUpOnALeadingReview(t *testing.T) {
	f, cfn := stabilizeFake(t, "REVIEW_IN_PROGRESS")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second, ChangeSetExecuted: true})
		wantStatus(t, stabilized{s, err}, "REVIEW_IN_PROGRESS")
		wantCalls(t, f, 1+staleReviewReads)
	})
}

func TestStabilizeSurvivesManyStaleReads(t *testing.T) {
	_, cfn := stabilizeFake(t, "CREATE_IN_PROGRESS", "REVIEW_IN_PROGRESS", "CREATE_IN_PROGRESS", "REVIEW_IN_PROGRESS", "CREATE_IN_PROGRESS", "REVIEW_IN_PROGRESS", "CREATE_IN_PROGRESS", "REVIEW_IN_PROGRESS", "CREATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second, ChangeSetExecuted: true})
		wantStatus(t, stabilized{s, err}, "CREATE_COMPLETE")
	})
}

// G.7-D2: a rollback's starting status, read back before the rollback shows, may be stale.
func TestStabilizeStaleLeftStatus(t *testing.T) {
	_, cfn := stabilizeFake(t, "UPDATE_FAILED", "UPDATE_ROLLBACK_IN_PROGRESS", "UPDATE_ROLLBACK_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second, LeftStatus: "UPDATE_FAILED"})
		wantStatus(t, stabilized{s, err}, "UPDATE_ROLLBACK_COMPLETE")
	})
}

func TestStabilizeBelievesALeadingLeftStatusAtLast(t *testing.T) {
	f, cfn := stabilizeFake(t, "UPDATE_FAILED")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second, LeftStatus: "UPDATE_FAILED"})
		wantStatus(t, stabilized{s, err}, "UPDATE_FAILED")
		wantCalls(t, f, 1+staleReviewReads)
	})
}

func TestStabilizeBelievesTheLeftStatusAfterAnOperation(t *testing.T) {
	// A continued rollback that fails again ends as it began.
	f, cfn := stabilizeFake(t, "UPDATE_ROLLBACK_IN_PROGRESS", "UPDATE_ROLLBACK_FAILED")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, stackARN, StabilizeOptions{PollingInterval: 10 * time.Second, LeftStatus: "UPDATE_ROLLBACK_FAILED"})
		wantStatus(t, stabilized{s, err}, "UPDATE_ROLLBACK_FAILED")
		wantCalls(t, f, 2)
	})
}

func TestStabilizeDeletedMidWait(t *testing.T) {
	_, cfn := stabilizeFake(t, "UPDATE_IN_PROGRESS", "DELETE_IN_PROGRESS", "DELETE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := Stabilize(t.Context(), io, cfn, "my-stack", StabilizeOptions{PollingInterval: 10 * time.Second})
		if err != nil || s != nil {
			t.Errorf("Stabilize = %+v, %v; want nil, nil for a deleted stack", s, err)
		}
	})
}

func TestStabilizeNarrowsNameToARN(t *testing.T) {
	f, cfn := stabilizeFake(t, "CREATE_IN_PROGRESS", "CREATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		if _, err := Stabilize(t.Context(), io, cfn, "my-stack", StabilizeOptions{PollingInterval: 10 * time.Second}); err != nil {
			t.Fatal(err)
		}
		calls := f.CallsTo("DescribeStacks")
		awsfake.WantParams(t, calls[0], map[string]string{"StackName": "my-stack"})
		awsfake.WantParams(t, calls[1], map[string]string{"StackName": stackARN})
	})
}

func TestWaitForDeployInterval(t *testing.T) {
	f, cfn := stabilizeFake(t, "CREATE_IN_PROGRESS", "CREATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		done := start(func() (*Stack, error) { return WaitForDeploy(t.Context(), io, cfn, "my-stack", 10*time.Second) })
		time.Sleep(9999 * time.Millisecond)
		wantCalls(t, f, 1)
		wantStatus(t, <-done, "CREATE_COMPLETE")
		wantCalls(t, f, 2)
	})
}

func TestWaitForDeployFailures(t *testing.T) {
	tests := []struct{ status, code, msg string }{
		// a change set that was never executed still fails, after the stale-read budget
		{"REVIEW_IN_PROGRESS", "StackDeployFailed", "The stack named my-stack failed to deploy: REVIEW_IN_PROGRESS"},
		// the stack is named, not its ARN
		{"ROLLBACK_COMPLETE", "StackCreationFailed", "The stack named my-stack failed creation, it may need to be manually deleted from the AWS console: ROLLBACK_COMPLETE"},
		{"UPDATE_ROLLBACK_COMPLETE", "StackDeployFailed", "The stack named my-stack failed to deploy: UPDATE_ROLLBACK_COMPLETE"},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			_, cfn := stabilizeFake(t, tt.status)
			synctest.Test(t, func(t *testing.T) {
				io, _ := testHelper()
				s, err := WaitForDeploy(t.Context(), io, cfn, stackARN, 10*time.Second)
				e, ok := errors.AsType[*cdkerr.Error](err)
				if !ok || e.Kind != cdkerr.KindDeployment || e.Code != "DeploymentError" || e.DeploymentCode != tt.code || e.Msg != tt.msg {
					t.Errorf("WaitForDeploy = %+v, %#v; want a %s deployment error %q", s, err, tt.code, tt.msg)
				}
			})
		})
	}
}

func TestWaitForDeleteInterval(t *testing.T) {
	f, cfn := stabilizeFake(t, "DELETE_IN_PROGRESS", "DELETE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		done := start(func() (*Stack, error) { return WaitForDelete(t.Context(), io, cfn, "my-stack", 10*time.Second) })
		time.Sleep(9999 * time.Millisecond)
		wantCalls(t, f, 1)
		if r := <-done; r.err != nil || r.stack != nil {
			t.Errorf("WaitForDelete = %+v, %v; want nil, nil", r.stack, r.err)
		}
		wantCalls(t, f, 2)
	})
}

func TestWaitForDeleteOutcomes(t *testing.T) {
	_, cfn := stabilizeFake(t, "DELETE_FAILED")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		_, err := WaitForDelete(t.Context(), io, cfn, stackARN, 0)
		e, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || e.Code != "StackDeleteFailed" || !strings.Contains(e.Msg, "The stack named my-stack is in a failed state") {
			t.Errorf("WaitForDelete of DELETE_FAILED = %v; want StackDeleteFailed", err)
		}
	})
	_, cfn = stabilizeFake(t, "UPDATE_COMPLETE")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		s, err := WaitForDelete(t.Context(), io, cfn, stackARN, 0)
		wantStatus(t, stabilized{s, err}, "UPDATE_COMPLETE")
	})
}

func TestStabilizeMissingStack(t *testing.T) {
	f := awsfake.New(t)
	f.OnError("DescribeStacks", http.StatusBadRequest, doesNotExist("my-stack"))
	io, rec := testHelper()
	s, err := Stabilize(t.Context(), io, client(f), "my-stack", StabilizeOptions{})
	if err != nil || s != nil {
		t.Errorf("Stabilize = %+v, %v; want nil, nil", s, err)
	}
	var texts []string
	for _, m := range rec.Messages() {
		texts = append(texts, m.Text)
	}
	if want := []string{"Waiting for stack my-stack to finish creating or updating...", "Stack my-stack does not exist"}; !slices.Equal(texts, want) {
		t.Errorf("messages = %q, want %q", texts, want)
	}
	for _, m := range rec.Messages() {
		if m.Level != iohost.LevelDebug {
			t.Errorf("message %q at level %s, want debug", m.Text, m.Level)
		}
	}
}

func TestStabilizeLookupError(t *testing.T) {
	f := awsfake.New(t)
	f.OnError("DescribeStacks", http.StatusBadRequest, apiError("AccessDenied", "not allowed"))
	io, _ := testHelper()
	if _, err := Stabilize(t.Context(), io, client(f), "my-stack", StabilizeOptions{}); err == nil || errors.Is(err, context.Canceled) {
		t.Errorf("Stabilize = %v; want DescribeStacks's error", err)
	}
}

// Cancelling the context ends the wait with an error that names the stack and wraps the context's (G.3-D1).
func TestStabilizeCancelled(t *testing.T) {
	f, cfn := stabilizeFake(t, "UPDATE_IN_PROGRESS")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		ctx, cancel := context.WithCancel(t.Context())
		done := start(func() (*Stack, error) { return Stabilize(ctx, io, cfn, "my-stack", StabilizeOptions{}) })
		time.Sleep(58 * time.Second)
		wantCalls(t, f, 12) // at 0, 5, ..., 55 seconds
		cancel()
		r := <-done
		if !errors.Is(r.err, context.Canceled) || !strings.Contains(r.err.Error(), "my-stack") || r.stack != nil {
			t.Errorf("Stabilize after cancel = %+v, %v; want an error naming the stack that wraps context.Canceled", r.stack, r.err)
		}
		// EG-5 and G.10-D1: the operation goes on, so the error says where the stack was.
		if !strings.Contains(r.err.Error(), "last seen UPDATE_IN_PROGRESS") {
			t.Errorf("Stabilize after cancel = %v; want it to say the stack was last seen UPDATE_IN_PROGRESS", r.err)
		}
		if e, ok := errors.AsType[*cdkerr.Error](r.err); ok && e.Kind == cdkerr.KindAborted {
			t.Error("a cancelled wait is KindAborted, which means a declined confirmation")
		}
		// Nothing happens after return (G.10-D6).
		time.Sleep(time.Hour)
		wantCalls(t, f, 12)
	})
}

// A wait cancelled before the stack was read says so.
func TestStabilizeCancelledBeforeRead(t *testing.T) {
	f, cfn := stabilizeFake(t, "UPDATE_IN_PROGRESS")
	synctest.Test(t, func(t *testing.T) {
		io, _ := testHelper()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := Stabilize(ctx, io, cfn, "my-stack", StabilizeOptions{})
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "my-stack, not yet read") {
			t.Errorf("Stabilize with a cancelled context = %v; want an error saying my-stack was not yet read that wraps context.Canceled", err)
		}
		wantCalls(t, f, 0)
	})
}

// The predicates, for every status CloudFormation defines, as upstream's StackStatus defines them.
func TestStackStatus(t *testing.T) {
	sets := map[string][]string{
		"IsCreationFailure":  {"ROLLBACK_FAILED", "ROLLBACK_COMPLETE"},
		"IsDeleted":          {"DELETE_IN_PROGRESS", "DELETE_FAILED", "DELETE_COMPLETE"},
		"IsFailure":          {"CREATE_FAILED", "ROLLBACK_FAILED", "DELETE_FAILED", "UPDATE_FAILED", "UPDATE_ROLLBACK_FAILED", "IMPORT_ROLLBACK_FAILED"},
		"IsInProgress":       {"CREATE_IN_PROGRESS", "ROLLBACK_IN_PROGRESS", "DELETE_IN_PROGRESS", "UPDATE_IN_PROGRESS", "UPDATE_COMPLETE_CLEANUP_IN_PROGRESS", "UPDATE_ROLLBACK_IN_PROGRESS", "UPDATE_ROLLBACK_COMPLETE_CLEANUP_IN_PROGRESS", "IMPORT_IN_PROGRESS", "IMPORT_ROLLBACK_IN_PROGRESS"},
		"IsReviewInProgress": {"REVIEW_IN_PROGRESS"},
		"IsDeploySuccess":    {"CREATE_COMPLETE", "UPDATE_COMPLETE", "IMPORT_COMPLETE"},
		"IsRollbackSuccess":  {"ROLLBACK_COMPLETE", "UPDATE_ROLLBACK_COMPLETE"},
		"IsRollbackable":     {"CREATE_FAILED", "UPDATE_FAILED", "UPDATE_ROLLBACK_FAILED"},
	}
	choices := map[string]RollbackChoice{"CREATE_FAILED": RollbackStart, "UPDATE_FAILED": RollbackStart, "UPDATE_ROLLBACK_FAILED": RollbackContinueUpdate, "ROLLBACK_FAILED": RollbackFailed}
	all := append(types.StackStatus("").Values(), StatusNotFound)
	if len(all) != 24 {
		t.Errorf("%d statuses; the SDK's list changed, so check the predicates against it", len(all))
	}
	for _, name := range all {
		s := StackStatus{Name: string(name)}
		got := map[string]bool{
			"IsCreationFailure":  s.IsCreationFailure(),
			"IsDeleted":          s.IsDeleted(),
			"IsFailure":          s.IsFailure(),
			"IsInProgress":       s.IsInProgress(),
			"IsReviewInProgress": s.IsReviewInProgress(),
			"IsDeploySuccess":    s.IsDeploySuccess(),
			"IsRollbackSuccess":  s.IsRollbackSuccess(),
			"IsRollbackable":     s.IsRollbackable(),
		}
		for pred, set := range sets {
			if want := slices.Contains(set, s.Name); got[pred] != want {
				t.Errorf("%s.%s() = %t, want %t", s.Name, pred, got[pred], want)
			}
		}
		if got, want := s.RollbackChoice(), choices[s.Name]; got != want {
			t.Errorf("%s.RollbackChoice() = %d, want %d", s.Name, got, want)
		}
		if got := s.IsNotFound(); got != (s.Name == StatusNotFound) {
			t.Errorf("%s.IsNotFound() = %t", s.Name, got)
		}
	}
	if got := (StackStatus{Name: "UPDATE_FAILED", Reason: "Resource failed"}).String(); got != "UPDATE_FAILED (Resource failed)" {
		t.Errorf("String = %q", got)
	}
}

func TestStackStatusOfLookup(t *testing.T) {
	f := awsfake.New(t)
	f.On("DescribeStacks", describeStacks(statusMember("UPDATE_FAILED", "Resource failed")))
	f.Then("DescribeStacks", http.StatusBadRequest, doesNotExist("gone"))
	s, err := Lookup(t.Context(), client(f), "my-stack", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Status(); got != (StackStatus{"UPDATE_FAILED", "Resource failed"}) {
		t.Errorf("Status = %+v", got)
	}
	gone, err := Lookup(t.Context(), client(f), "gone", false)
	if err != nil {
		t.Fatal(err)
	}
	if got := gone.Status(); got != (StackStatus{StatusNotFound, "Stack not found during lookup"}) || !got.IsNotFound() {
		t.Errorf("Status of a missing stack = %+v", got)
	}
}
