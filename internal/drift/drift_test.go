// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package drift

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The detectStackDrift tests of upstream's api/drift/drift.test.ts, against the CloudFormation model or responses set on the fake rather than a mock client, then tests of K.5's decisions.
// Upstream's four "CloudFormation drift commands" tests only check that its mock SDK passes calls through, and aren't ported.

type detectEnv struct {
	f   *awsfake.Server
	m   *awsfake.CloudFormation
	cfn *cloudformation.Client
	rec *toolkittest.Recorder
}

// newDetectEnv returns a fake with the CloudFormation model, holding the stack test-stack, and a client of it; the fake starts outside any bubble.
func newDetectEnv(t *testing.T, opts awsfake.CloudFormationOptions) *detectEnv {
	t.Helper()
	f := awsfake.New(t)
	m := awsfake.NewCloudFormation(f, opts)
	m.CreateStackSync(awsfake.StackSetup{Name: "test-stack", TemplateBody: `{"Resources":{"MyResource1":{"Type":"AWS::S3::Bucket"}}}`})
	return &detectEnv{f: f, m: m, cfn: cloudformation.NewFromConfig(f.ConfigFor("us-east-1")), rec: &toolkittest.Recorder{}}
}

// detect runs Detect on test-stack in a synctest bubble.
func (e *detectEnv) detect(t *testing.T) (*Detection, error) {
	t.Helper()
	var d *Detection
	var err error
	synctest.Test(t, func(t *testing.T) {
		d, err = Detect(t.Context(), e.cfn, iohelper.New(e.rec, iohost.ActionDrift), "test-stack")
	})
	return d, err
}

// status makes every DescribeStackDriftDetectionStatus call return out.
func (e *detectEnv) status(out *cloudformation.DescribeStackDriftDetectionStatusOutput) {
	e.f.On("DescribeStackDriftDetectionStatus", awsfake.QueryResponse("DescribeStackDriftDetectionStatus", out))
}

// records makes every DescribeStackResourceDrifts call return out.
func (e *detectEnv) records(out *cloudformation.DescribeStackResourceDriftsOutput) {
	e.f.On("DescribeStackResourceDrifts", awsfake.QueryResponse("DescribeStackResourceDrifts", out))
}

// traces returns the texts of the trace messages, in order.
func (e *detectEnv) traces() []string {
	var out []string
	for _, m := range e.rec.Messages() {
		if m.Level == iohost.LevelTrace && m.Code == "" {
			out = append(out, m.Text)
		}
	}
	return out
}

// traced reports whether a trace contains every one of texts.
func (e *detectEnv) traced(texts ...string) bool {
	for _, tr := range e.traces() {
		all := true
		for _, s := range texts {
			all = all && strings.Contains(tr, s)
		}
		if all {
			return true
		}
	}
	return false
}

func complete(driftStatus types.StackDriftStatus) *cloudformation.DescribeStackDriftDetectionStatusOutput {
	return &cloudformation.DescribeStackDriftDetectionStatusOutput{DetectionStatus: types.StackDriftDetectionStatusDetectionComplete, StackDriftStatus: driftStatus}
}

func TestDetectUpstream(t *testing.T) {
	t.Run("successfully detects drift and returns results", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		d, err := e.detect(t)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Available || d.ResourceDrifts == nil || len(d.ResourceDrifts) != 0 {
			t.Errorf("Detect() = %+v, want available results, none of them", d)
		}
		awsfake.WantParams(t, e.f.CallsTo("DetectStackDrift")[0], map[string]string{"StackName": "test-stack"})
		id := e.f.CallsTo("DescribeStackDriftDetectionStatus")[0].Params.Get("StackDriftDetectionId")
		if id == "" || len(e.f.CallsTo("DescribeStackResourceDrifts")) != 1 {
			t.Errorf("calls %+v, want the status of the detection and one read of the records", e.f.Calls())
		}
		awsfake.WantParams(t, e.f.CallsTo("DescribeStackResourceDrifts")[0], map[string]string{"StackName": "test-stack"})
		if got := e.traces(); len(got) == 0 || got[0] != "Detecting drift with ID "+id+" for stack test-stack..." {
			t.Errorf("traces %q, want the detection's ID first", got)
		}
	})
	t.Run("throws error when drift detection takes too long", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.status(&cloudformation.DescribeStackDriftDetectionStatusOutput{DetectionStatus: types.StackDriftDetectionStatusDetectionInProgress})
		var elapsed time.Duration
		var err error
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			_, err = Detect(t.Context(), e.cfn, iohelper.New(e.rec, iohost.ActionDrift), "test-stack")
			elapsed = time.Since(start)
		})
		ce, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || ce.Kind != cdkerr.KindToolkit || ce.Code != "DriftDetectionTimeout" || err.Error() != "Drift detection failed: Timed out after 300 seconds." {
			t.Errorf("Detect() = %v, want DriftDetectionTimeout", err)
		}
		// Polled every 2 s, and given up at the first poll past 5 minutes.
		if elapsed != 302*time.Second || len(e.f.CallsTo("DescribeStackDriftDetectionStatus")) != 152 {
			t.Errorf("gave up after %v and %d polls, want 302s and 152", elapsed, len(e.f.CallsTo("DescribeStackDriftDetectionStatus")))
		}
		if !e.traced("Detecting drift") || len(e.f.CallsTo("DescribeStackResourceDrifts")) != 0 {
			t.Errorf("traces %q and calls %+v, want the detection traced and no records read", e.traces(), e.f.Calls())
		}
	})
	t.Run("sends periodic check-in notifications during long-running drift detection", func(t *testing.T) {
		// Upstream's two check-in tests, 206 and 380, as one: the detection takes 25 s, so the polls at 12 s and 24 s are past a check-in.
		e := newDetectEnv(t, awsfake.CloudFormationOptions{Delay: 25 * time.Second})
		if _, err := e.detect(t); err != nil {
			t.Fatal(err)
		}
		var start time.Time
		var waiting []time.Duration
		for _, m := range e.rec.Messages() {
			switch {
			case strings.HasPrefix(m.Text, "Detecting drift"):
				start = m.Time
			case m.Text == "Waiting for drift detection to complete...":
				waiting = append(waiting, m.Time.Sub(start))
			}
		}
		if len(waiting) != 2 || waiting[0] != 12*time.Second || waiting[1] != 24*time.Second || len(e.f.CallsTo("DescribeStackDriftDetectionStatus")) != 14 {
			t.Errorf("check-ins at %v after %d polls, want at 12s and 24s in 14 polls", waiting, len(e.f.CallsTo("DescribeStackDriftDetectionStatus")))
		}
	})
	t.Run("throws error when detection status is DETECTION_FAILED", func(t *testing.T) {
		for _, tt := range []struct{ reason, want string }{
			{"Something went wrong", "Drift detection failed: Something went wrong"},
			// Upstream's "throws error when detection fails", with the reason trimmed, and no reason.
			{"  Some failure reason\n", "Drift detection failed: Some failure reason"},
			{"", "Drift detection failed: No reason provided"},
		} {
			e := newDetectEnv(t, awsfake.CloudFormationOptions{})
			out := &cloudformation.DescribeStackDriftDetectionStatusOutput{DetectionStatus: types.StackDriftDetectionStatusDetectionFailed}
			if tt.reason != "" {
				out.DetectionStatusReason = aws.String(tt.reason)
			}
			e.status(out)
			_, err := e.detect(t)
			if ce, ok := errors.AsType[*cdkerr.Error](err); !ok || ce.Kind != cdkerr.KindToolkit || ce.Code != "DriftDetectionFailed" || err.Error() != tt.want {
				t.Errorf("Detect() with reason %q = %v, want DriftDetectionFailed %q", tt.reason, err, tt.want)
			}
			if !e.traced("Detecting drift") || len(e.f.CallsTo("DescribeStackDriftDetectionStatus")) != 1 || len(e.f.CallsTo("DescribeStackResourceDrifts")) != 0 {
				t.Errorf("calls %+v, want one status read and no records read", e.f.Calls())
			}
		}
	})
	t.Run("handles UNKNOWN stack drift status", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		out := complete(types.StackDriftStatusUnknown)
		out.DetectionStatusReason = aws.String("Unable to check drift for some resources")
		e.status(out)
		if _, err := e.detect(t); err != nil {
			t.Fatal(err)
		}
		if !e.traced("Stack drift status is UNKNOWN. This may occur when CloudFormation is unable to detect drift for at least one resource and all other resources are IN_SYNC.\nReason: Unable to check drift for some resources") {
			t.Errorf("traces %q, want the UNKNOWN status with its reason", e.traces())
		}
	})
	t.Run("handles resources with UNKNOWN drift status", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.status(complete(types.StackDriftStatusUnknown))
		e.records(&cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{
			{StackId: aws.String("stack-id"), LogicalResourceId: aws.String("MyResource1"), ResourceType: aws.String("AWS::S3::Bucket"), StackResourceDriftStatus: types.StackResourceDriftStatusUnknown, DriftStatusReason: aws.String("Insufficient permissions to check drift")},
		}})
		if _, err := e.detect(t); err != nil {
			t.Fatal(err)
		}
		if !e.traced("Some resources have UNKNOWN drift status", "MyResource1", "Insufficient permissions to check drift") {
			t.Errorf("traces %q, want the UNKNOWN resource with its reason", e.traces())
		}
	})
	t.Run("several resources with UNKNOWN drift status, one line each", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.status(complete(types.StackDriftStatusUnknown))
		e.records(&cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{
			{LogicalResourceId: aws.String("MyResource1"), ResourceType: aws.String("AWS::S3::Bucket"), StackResourceDriftStatus: types.StackResourceDriftStatusUnknown, DriftStatusReason: aws.String("Insufficient permissions to check drift")},
			{LogicalResourceId: aws.String("Fine"), StackResourceDriftStatus: types.StackResourceDriftStatusInSync},
			{LogicalResourceId: aws.String("MyResource2"), StackResourceDriftStatus: types.StackResourceDriftStatusUnknown},
		}})
		if _, err := e.detect(t); err != nil {
			t.Fatal(err)
		}
		want := "Some resources have UNKNOWN drift status. This may be due to insufficient permissions or throttling:\n  - MyResource1: Insufficient permissions to check drift\n  - MyResource2: No reason provided"
		if got := e.traces(); got[len(got)-1] != want || !e.traced("Stack drift status is UNKNOWN", "No reason provided") {
			t.Errorf("traces %q, want the stack's UNKNOWN status, then the UNKNOWN resources", got)
		}
	})
}

// Tests of K.5's decisions and of what upstream's tests leave out.
func TestDetectDecisions(t *testing.T) {
	t.Run("every page of records is read, as upstream's are since toolkit-lib 1.44.0 (K.5-D1)", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		ids := []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J", "K"}
		e.m.EditStack("test-stack", func(st *awsfake.FakeStack) {
			for _, id := range ids {
				st.ResourceDrifts = append(st.ResourceDrifts, types.StackResourceDrift{LogicalResourceId: aws.String(id), ResourceType: aws.String("AWS::S3::Bucket"), StackResourceDriftStatus: types.StackResourceDriftStatusModified})
			}
		})
		d, err := e.detect(t)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range d.ResourceDrifts {
			got = append(got, aws.ToString(r.LogicalResourceId))
		}
		if !slices.Equal(got, ids) || !d.Available {
			t.Errorf("records %q, available %v; want all %d, in order", got, d.Available, len(ids))
		}
		calls := e.f.CallsTo("DescribeStackResourceDrifts")
		if len(calls) != 3 || calls[0].Params.Has("NextToken") || !calls[1].Params.Has("NextToken") || !calls[2].Params.Has("NextToken") {
			t.Errorf("calls %+v, want three pages, the later two with the token", calls)
		}
		for _, c := range calls {
			if c.Params.Has("MaxResults") {
				t.Errorf("call %+v sends MaxResults, want the service's default page", c)
			}
		}
	})
	t.Run("results are unavailable only when the member is absent", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.records(&cloudformation.DescribeStackResourceDriftsOutput{})
		if d, err := e.detect(t); err != nil || d.Available || d.ResourceDrifts != nil {
			t.Errorf("Detect() with no member = %+v, %v; want results unavailable", d, err)
		}
		e = newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.records(&cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{}})
		if d, err := e.detect(t); err != nil || !d.Available {
			t.Errorf("Detect() with an empty member = %+v, %v; want results available", d, err)
		}
		// A later page makes the results available, as upstream's merging of the pages into a list does (K.5-D1).
		e = newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.f.On("DescribeStackResourceDrifts",
			awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{NextToken: aws.String("next")}),
			awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{{LogicalResourceId: aws.String("R")}}}),
		)
		if d, err := e.detect(t); err != nil || !d.Available || len(d.ResourceDrifts) != 1 {
			t.Errorf("Detect() with no member on the first page = %+v, %v; want results available, with the later page's record", d, err)
		}
		// So does a later page without the member, as upstream's list is empty then, but there.
		e = newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.f.On("DescribeStackResourceDrifts",
			awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{NextToken: aws.String("next")}),
			awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{}),
		)
		if d, err := e.detect(t); err != nil || !d.Available || len(d.ResourceDrifts) != 0 {
			t.Errorf("Detect() with no member on either page = %+v, %v; want results available, with no records", d, err)
		}
	})
	// From upstream's "follows continuation tokens through empty pages", with an empty member and with none.
	for _, empty := range []struct {
		name   string
		drifts []types.StackResourceDrift
	}{{"empty", []types.StackResourceDrift{}}, {"absent", nil}} {
		t.Run("follows continuation tokens through a page whose member is "+empty.name, func(t *testing.T) {
			e := newDetectEnv(t, awsfake.CloudFormationOptions{})
			inSync := types.StackResourceDrift{StackId: aws.String("stack-id"), LogicalResourceId: aws.String("InSync"), ResourceType: aws.String("AWS::SSM::Parameter"), StackResourceDriftStatus: types.StackResourceDriftStatusInSync}
			deleted, unknown := inSync, inSync
			deleted.LogicalResourceId, deleted.StackResourceDriftStatus = aws.String("Deleted"), types.StackResourceDriftStatusDeleted
			unknown.LogicalResourceId, unknown.StackResourceDriftStatus, unknown.DriftStatusReason = aws.String("Unknown"), types.StackResourceDriftStatusUnknown, aws.String("access denied")
			e.f.On("DescribeStackResourceDrifts",
				awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: slices.Repeat([]types.StackResourceDrift{inSync}, 100), NextToken: aws.String("page-2")}),
				awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: empty.drifts, NextToken: aws.String("page-3")}),
				awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{deleted, unknown}}),
			)
			d, err := e.detect(t)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range d.ResourceDrifts {
				got = append(got, aws.ToString(r.LogicalResourceId)+" "+string(r.StackResourceDriftStatus))
			}
			want := append(slices.Repeat([]string{"InSync IN_SYNC"}, 100), "Deleted DELETED", "Unknown UNKNOWN")
			if !slices.Equal(got, want) || !d.Available {
				t.Errorf("records %q, available %v; want %q", got, d.Available, want)
			}
			calls := e.f.CallsTo("DescribeStackResourceDrifts")
			var tokens []string
			for _, c := range calls {
				if c.Params.Get("StackName") != "test-stack" {
					t.Errorf("call %+v, want one for test-stack", c)
				}
				tokens = append(tokens, c.Params.Get("NextToken"))
			}
			if !slices.Equal(tokens, []string{"", "page-2", "page-3"}) {
				t.Errorf("tokens %q, want none, page-2 and page-3", tokens)
			}
			if !e.traced("Unknown: access denied") {
				t.Errorf("traces %q, want the UNKNOWN resource's", e.traces())
			}
		})
	}
	t.Run("errors from later pages are returned", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.f.On("DescribeStackResourceDrifts", awsfake.QueryResponse("DescribeStackResourceDrifts", &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: []types.StackResourceDrift{}, NextToken: aws.String("page-2")}))
		e.f.Then("DescribeStackResourceDrifts", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>pagination failed</Message></Error></ErrorResponse>`)
		d, err := e.detect(t)
		if _, ok := errors.AsType[*cdkerr.Error](err); err == nil || ok || d != nil || !strings.Contains(err.Error(), "pagination failed") {
			t.Errorf("Detect() = %+v, %v; want the later page's AWS error as it is", d, err)
		}
	})
	t.Run("AWS errors are returned as they are", func(t *testing.T) {
		for _, op := range []string{"DetectStackDrift", "DescribeStackDriftDetectionStatus", "DescribeStackResourceDrifts"} {
			e := newDetectEnv(t, awsfake.CloudFormationOptions{})
			e.f.OnError(op, http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>Refused</Message></Error></ErrorResponse>`)
			_, err := e.detect(t)
			if _, ok := errors.AsType[*cdkerr.Error](err); err == nil || ok || !strings.Contains(err.Error(), "Refused") {
				t.Errorf("Detect() with %s failing = %v, want the AWS error as it is", op, err)
			}
		}
	})
	t.Run("cancelling stops the wait, and nothing is called after", func(t *testing.T) {
		e := newDetectEnv(t, awsfake.CloudFormationOptions{})
		e.status(&cloudformation.DescribeStackDriftDetectionStatusOutput{DetectionStatus: types.StackDriftDetectionStatusDetectionInProgress})
		var err error
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			start := time.Now()
			_, err = Detect(ctx, e.cfn, iohelper.New(e.rec, iohost.ActionDrift), "test-stack")
			// At once, not at the end of the wait in progress.
			if elapsed := time.Since(start); elapsed != 5*time.Second {
				t.Errorf("Detect() returned after %v, want 5s, when the context was done", elapsed)
			}
			n := len(e.f.Calls())
			time.Sleep(time.Minute)
			if len(e.f.Calls()) != n {
				t.Errorf("calls after Detect returned: %+v", e.f.Calls()[n:])
			}
		})
		if !errors.Is(err, context.DeadlineExceeded) || len(e.f.CallsTo("DescribeStackDriftDetectionStatus")) != 3 {
			t.Errorf("Detect() = %v after %d polls, want the context's error after 3", err, len(e.f.CallsTo("DescribeStackDriftDetectionStatus")))
		}
	})
}
