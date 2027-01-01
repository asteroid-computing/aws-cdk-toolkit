// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

const (
	usEast1 = "aws://123456789012/us-east-1"
	usEast2 = "aws://123456789012/us-east-2"

	// oldBucket is Stack1 as it was deployed before stack-with-bucket renamed its bucket.
	oldBucket = `{"Resources":{"OldLogicalID":{"Type":"AWS::S3::Bucket","UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain","Metadata":{"aws:cdk:path":"Stack1/OldLogicalID/Resource"}}}}`

	// photoBuckets is Stack1 as it was deployed before stack-with-two-buckets renamed both its buckets, which are the same.
	photoBuckets = `{"Resources":{"CatPhotos":{"Type":"AWS::S3::Bucket","UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain","Metadata":{"aws:cdk:path":"Stack1/CatPhotos/Resource"}},"DogPhotos":{"Type":"AWS::S3::Bucket","UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain","Metadata":{"aws:cdk:path":"Stack1/DogPhotos/Resource"}}}}`
)

var renamedBucket = cfndiff.TypedMapping{Type: "AWS::S3::Bucket", SourcePath: "Stack1/OldLogicalID/Resource", DestinationPath: "Stack1/MyBucket/Resource"}

// newRefactorEnv returns the env of [newMovesEnv], bootstrapped at version, whose credentials can assume the roles of us-east-2 too.
func newRefactorEnv(t *testing.T, version string) *deployEnv {
	t.Helper()
	e := newMovesEnv(t)
	for _, role := range []string{"deploy-role", "file-publishing-role"} {
		e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-"+role+"-123456789012-us-east-2", "123456789012")
	}
	e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{
		{OutputKey: aws.String("BucketName"), OutputValue: aws.String("staging")},
		{OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("staging.s3.amazonaws.com")},
		{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(version)},
	}})
	return e
}

func (e *deployEnv) givenTemplate(name, template string) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: name, TemplateBody: template})
}

// refactor refactors src in a synctest bubble.
func (e *deployEnv) refactor(t *testing.T, src func(t *testing.T) Source, opts RefactorOptions) (*RefactorResult, error) {
	t.Helper()
	var res *RefactorResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.Refactor(t.Context(), src(t), opts)
	})
	return res, err
}

func (e *deployEnv) mustRefactor(t *testing.T, src func(t *testing.T) Source, opts RefactorOptions) *RefactorResult {
	t.Helper()
	res, err := e.refactor(t, src, opts)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// refactorResults returns the payloads of the CDK_TOOLKIT_I8900 messages.
func (e *deployEnv) refactorResults(t *testing.T) []iohost.RefactorResult {
	t.Helper()
	var out []iohost.RefactorResult
	for _, m := range e.rec.WithCode("CDK_TOOLKIT_I8900") {
		if m.Action != iohost.ActionRefactor || m.Level != iohost.LevelResult {
			t.Errorf("CDK_TOOLKIT_I8900 has action %s and level %s", m.Action, m.Level)
		}
		out = append(out, m.Data.(iohost.RefactorResult))
	}
	return out
}

// wantRefactorFailure fails the test unless one CDK_TOOLKIT_E8900 message contains text, and err is one environment's, and says the same.
func (e *deployEnv) wantRefactorFailure(t *testing.T, err error, env, text string) {
	t.Helper()
	msgs := e.rec.WithCode("CDK_TOOLKIT_E8900")
	if len(msgs) != 1 || msgs[0].Level != iohost.LevelError || msgs[0].Action != iohost.ActionRefactor || !strings.HasPrefix(msgs[0].Text, "❌  Refactor failed: ") || !strings.Contains(msgs[0].Text, text) {
		t.Errorf("CDK_TOOLKIT_E8900 messages = %+v, want one saying %q", msgs, text)
	}
	if err == nil || !strings.HasPrefix(err.Error(), env+": ") || !strings.Contains(err.Error(), text) {
		t.Errorf("Refactor() = %v, want %s's error, saying %q", err, env, text)
	}
}

// changes returns the calls that change anything.
func (e *deployEnv) changes() []string {
	return e.calls("CreateStackRefactor", "ExecuteStackRefactor", "CreateChangeSet", "ExecuteChangeSet", "CreateStack", "UpdateStack", "DeleteStack", "PutObject")
}

// Upstream's actions/refactor.test.ts, against the AWS fake's CloudFormation model, but for its test that the feature is unstable, which the port has no gate for.
func TestRefactorUpstream(t *testing.T) {
	t.Run("detects the same resource in different locations", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		res := e.mustRefactor(t, fixture("stack-with-bucket"), RefactorOptions{DryRun: true})
		got := e.refactorResults(t)
		if len(got) != 1 || !slices.Equal(got[0].TypedMappings, []cfndiff.TypedMapping{renamedBucket}) || got[0].AmbiguousPaths != nil {
			t.Errorf("results = %+v, want the bucket's rename", got)
		}
		text := e.rec.WithCode("CDK_TOOLKIT_I8900")[0].Text
		if !slices.ContainsFunc(strings.Split(text, "\n"), func(l string) bool {
			return strings.Contains(l, "AWS::S3::Bucket") && strings.Contains(l, "Stack1/OldLogicalID/Resource") && strings.Contains(l, "Stack1/MyBucket/Resource")
		}) {
			t.Errorf("text =\n%s\nwant a row for the bucket", text)
		}
		if len(res.Environments) != 1 || res.Environments[0].Environment.Name != usEast1 || !slices.Equal(res.Environments[0].Mappings, got[0].TypedMappings) || res.Environments[0].Refactored {
			t.Errorf("result = %+v, want the rename, not refactored", res)
		}
	})
	t.Run("includes additional stacks in the comparison if provided", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		e.givenTemplate("Stack2", `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue","Metadata":{"aws:cdk:path":"Stack2/Queue/Resource"}}}}`)
		e.mustRefactor(t, fixture("stack-with-bucket"), RefactorOptions{DryRun: true})
		if got := e.refactorResults(t); len(got) != 1 || !slices.Equal(got[0].TypedMappings, []cfndiff.TypedMapping{renamedBucket}) {
			t.Errorf("results = %+v, want the bucket's rename", got)
		}
		_, err := e.refactor(t, fixture("stack-with-bucket"), RefactorOptions{DryRun: true, AdditionalStackNames: []string{"Stack2"}})
		e.wantRefactorFailure(t, err, usEast1, "A refactor operation cannot add, remove or update resources")
	})
	t.Run("detects ambiguous mappings", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", photoBuckets)
		res := e.mustRefactor(t, fixture("stack-with-two-buckets"), RefactorOptions{})
		want := []cfndiff.AmbiguousMove{{Removed: []string{"Stack1/CatPhotos/Resource", "Stack1/DogPhotos/Resource"}, Added: []string{"Stack1/MyBucket1/Resource", "Stack1/MyBucket2/Resource"}}}
		got := e.refactorResults(t)
		if len(got) != 1 || len(got[0].TypedMappings) != 0 || fmt.Sprint(got[0].AmbiguousPaths) != fmt.Sprint(want) || fmt.Sprint(res.Environments[0].AmbiguousPaths) != fmt.Sprint(want) {
			t.Errorf("results = %+v and %+v, want the ambiguous paths %+v", got, res, want)
		}
		text := e.rec.WithCode("CDK_TOOLKIT_I8900")[0].Text
		for _, s := range append([]string{"Detected ambiguities:", "Please provide an override file"}, slices.Concat(want[0].Removed, want[0].Added)...) {
			if !strings.Contains(text, s) {
				t.Errorf("text =\n%s\nwant %q in it", text, s)
			}
		}
		if len(e.rec.Requests()) != 0 || len(e.changes()) != 0 {
			t.Errorf("asked %d questions and made %q, want an ambiguous refactor to stop", len(e.rec.Requests()), e.changes())
		}
	})
	t.Run("detects modifications to the infrastructure", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", `{"Resources":{"OldName":{"Type":"AWS::SQS::Queue","Metadata":{"aws:cdk:path":"Stack1/OldName/Resource"}}}}`)
		_, err := e.refactor(t, fixture("stack-with-bucket"), RefactorOptions{DryRun: true})
		e.wantRefactorFailure(t, err, usEast1, "A refactor operation cannot add, remove or update resources")
		if code := errorCode(err); code != "RefactorResourceMismatch" {
			t.Errorf("code = %q, want RefactorResourceMismatch", code)
		}
	})
	for name, overrides := range map[string]map[string]string{
		"logical ID":     {"Stack1.CatPhotos": "Stack1.MyBucket1553EAA46"},
		"construct path": {"Stack1/CatPhotos/Resource": "Stack1/MyBucket1/Resource"},
	} {
		t.Run("overrides can be used to resolve ambiguities (using "+name+")", func(t *testing.T) {
			e := newRefactorEnv(t, "28")
			e.givenTemplate("Stack1", photoBuckets)
			e.mustRefactor(t, fixture("stack-with-two-buckets"), RefactorOptions{DryRun: true, Stacks: patterns("Stack1"), Overrides: []MappingGroup{
				{Account: "123456789012", Region: "us-east-2", Resources: map[string]string{"nowhere": "nowhere else"}},
				{Account: "123456789012", Region: "us-east-1", Resources: overrides},
			}})
			want := []cfndiff.TypedMapping{{Type: "AWS::S3::Bucket", SourcePath: "Stack1/CatPhotos/Resource", DestinationPath: "Stack1/MyBucket1/Resource"}, {Type: "AWS::S3::Bucket", SourcePath: "Stack1/DogPhotos/Resource", DestinationPath: "Stack1/MyBucket2/Resource"}}
			if got := e.refactorResults(t); len(got) != 1 || !slices.Equal(got[0].TypedMappings, want) || got[0].AmbiguousPaths != nil {
				t.Errorf("results = %+v, want %+v", got, want)
			}
		})
	}
	t.Run("filters stacks when stack selector is passed", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", strings.ReplaceAll(oldBucket, "OldLogicalID", "OldBucketName"))
		e.givenTemplate("Stack2", `{"Resources":{"OldQueueName":{"Type":"AWS::SQS::Queue","UpdateReplacePolicy":"Delete","DeletionPolicy":"Delete","Metadata":{"aws:cdk:path":"Stack2/OldQueueName/Resource"}}}}`)
		e.mustRefactor(t, fixture("two-different-stacks"), RefactorOptions{DryRun: true, Stacks: patterns("Stack1")})
		got := e.refactorResults(t)
		if len(got) != 1 || len(got[0].TypedMappings) != 1 || got[0].TypedMappings[0].SourcePath != "Stack1/OldBucketName/Resource" {
			t.Errorf("results = %+v, want Stack1's rename alone", got)
		}
		if text := e.rec.WithCode("CDK_TOOLKIT_I8900")[0].Text; strings.Contains(text, "OldQueueName") {
			t.Errorf("text =\n%s\nwant nothing of Stack2", text)
		}
	})
	t.Run("computes one set of mappings per environment", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTwoEnvironments()
		e.mustRefactor(t, fixture("multiple-environments"), RefactorOptions{DryRun: true})
		var texts []string
		for _, m := range e.rec.Messages() {
			if m.Level == iohost.LevelInfo && strings.Contains(m.Text, "aws://") {
				texts = append(texts, strings.TrimSpace(m.Text))
			}
		}
		if !slices.Equal(texts, []string{usEast1, usEast2}) {
			t.Errorf("headers = %q, want one for each environment", texts)
		}
		got := e.refactorResults(t)
		if len(got) != 2 {
			t.Fatalf("results = %+v, want one for each environment", got)
		}
		for i, s := range []string{"Stack1", "Stack2"} {
			want := cfndiff.TypedMapping{Type: "AWS::S3::Bucket", SourcePath: s + "/OldBucketName/Resource", DestinationPath: s + "/NewBucketNameIn" + s + "/Resource"}
			if !slices.Equal(got[i].TypedMappings, []cfndiff.TypedMapping{want}) {
				t.Errorf("result %d = %+v, want %+v", i, got[i], want)
			}
		}
	})
	t.Run("happy path", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		before, _ := e.m.Stack("Stack1")
		// Without template assets, since the fake reads no template a deployment names by URL, and this checks what the finishing deployment leaves.
		res := e.mustRefactor(t, stripped("stack-with-bucket"), RefactorOptions{})
		creates := e.f.CallsTo("CreateStackRefactor")
		if len(creates) != 1 {
			t.Fatalf("%d refactors created, want one", len(creates))
		}
		awsfake.WantParams(t, creates[0], map[string]string{
			"ResourceMappings.member.1.Source.StackName":              "Stack1",
			"ResourceMappings.member.1.Source.LogicalResourceId":      "OldLogicalID",
			"ResourceMappings.member.1.Destination.StackName":         "Stack1",
			"ResourceMappings.member.1.Destination.LogicalResourceId": "MyBucketF68F3FF0",
			"StackDefinitions.member.1.StackName":                     "Stack1",
		})
		body := creates[0].Params.Get("StackDefinitions.member.1.TemplateBody")
		if !strings.HasPrefix(body, `{"Resources":{"MyBucketF68F3FF0":{"Type":"AWS::S3::Bucket",`) || !strings.Contains(body, `"Parameters":{"BootstrapVersion"`) || !strings.Contains(body, `"Rules":{"CheckBootstrapVersion"`) {
			t.Errorf("template = %s, want the synthesized one", body)
		}
		if !e.hasMessage("", "✅  Stack refactor complete") {
			t.Error("no message says the refactor is complete")
		}
		if !res.Environments[0].Refactored {
			t.Errorf("result = %+v, want it refactored", res)
		}
		if st, _ := e.m.Stack("Stack1"); st.PhysicalIDs["MyBucketF68F3FF0"] != before.PhysicalIDs["OldLogicalID"] {
			t.Errorf("physical IDs = %v, want the bucket's kept, from %v", st.PhysicalIDs, before.PhysicalIDs)
		}
	})
	t.Run("new stacks are not allowed", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		_, err := e.refactor(t, fixture("two-different-stacks"), RefactorOptions{})
		const want = "The following stack is new: Stack2\nCreation of new stacks is not yet supported by the refactor command. Please deploy any new stacks separately before refactoring your stacks."
		if got := textMessages(e.rec, iohost.LevelError); !slices.Equal(got, []string{want}) {
			t.Errorf("error messages = %q, want %q alone", got, want)
		}
		if err == nil || err.Error() != usEast1+": "+want {
			t.Errorf("Refactor() = %v, want %q", err, want)
		}
	})
	t.Run("interactive mode, without force", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		e.mustRefactor(t, fixture("stack-with-bucket"), RefactorOptions{})
		var asked int
		for _, r := range e.rec.Requests() {
			if r.Code != "CDK_TOOLKIT_I8910" {
				continue
			}
			asked++
			if r.Action != iohost.ActionRefactor || r.Level != iohost.LevelInfo || r.Default != true || r.Text != "Do you wish to refactor these resources?" || r.Data != (iohost.ConfirmationRequest{Motivation: "User input is needed"}) {
				t.Errorf("request = %+v", r)
			}
		}
		if asked != 1 {
			t.Errorf("CDK_TOOLKIT_I8910 was asked %d times, want once", asked)
		}
	})
	t.Run("interactive mode, with force", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		res := e.mustRefactor(t, fixture("stack-with-bucket"), RefactorOptions{Force: true})
		if slices.ContainsFunc(e.rec.Requests(), func(r iohost.Request) bool { return r.Code == "CDK_TOOLKIT_I8910" }) || !res.Environments[0].Refactored {
			t.Errorf("requests = %+v and result %+v, want the refactor done without a confirmation", e.rec.Requests(), res)
		}
	})
	t.Run("refactor execution fails", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		e.m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusExecuteFailed, "Some error occurred during execution")
		res, err := e.refactor(t, fixture("stack-with-bucket"), RefactorOptions{})
		e.wantRefactorFailure(t, err, usEast1, "Refactor execution: [EXECUTE_FAILED] Some error occurred during execution")
		if res.Environments[0].Refactored || len(e.calls("CreateChangeSet")) != 0 {
			t.Errorf("result = %+v with calls %q, want nothing refactored or deployed", res, e.changes())
		}
	})
	t.Run("refactor creation fails", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", oldBucket)
		e.f.On("DescribeStackRefactor", `<DescribeStackRefactorResponse><DescribeStackRefactorResult><Status>CREATE_FAILED</Status><StatusReason>Some error occurred during creation</StatusReason></DescribeStackRefactorResult></DescribeStackRefactorResponse>`)
		_, err := e.refactor(t, fixture("stack-with-bucket"), RefactorOptions{})
		e.wantRefactorFailure(t, err, usEast1, "Refactor creation: [CREATE_FAILED] Some error occurred during creation")
		if n := len(e.f.CallsTo("ExecuteStackRefactor")); n != 0 {
			t.Errorf("%d executions, want none", n)
		}
	})
	t.Run("bootstrap version lower than minimum required", func(t *testing.T) {
		e := newRefactorEnv(t, "27")
		e.givenTemplate("Stack1", oldBucket)
		_, err := e.refactor(t, fixture("stack-with-bucket"), RefactorOptions{})
		e.wantRefactorFailure(t, err, usEast1, "The CDK toolkit stack in environment aws://123456789012/us-east-1 doesn't support refactoring. Please run 'cdk bootstrap aws://123456789012/us-east-1' to update it.")
	})
}

// givenTwoEnvironments deploys the stacks of multiple-environments, Stack1 in us-east-1 and Stack2 in us-east-2, as they were before their buckets were renamed.
func (e *deployEnv) givenTwoEnvironments() {
	for _, s := range []string{"Stack1", "Stack2"} {
		e.givenTemplate(s, strings.ReplaceAll(strings.ReplaceAll(oldBucket, "OldLogicalID", "OldBucketName"), "Stack1", s))
	}
}

// answering is a Host that answers CDK_TOOLKIT_I8910 with the next of answers, and passes on everything else.
type answering struct {
	iohost.Host
	answers []func() (any, error)
}

func (h *answering) Request(ctx context.Context, req iohost.Request) (any, error) {
	if req.Code != "CDK_TOOLKIT_I8910" {
		return h.Host.Request(ctx, req)
	}
	next := h.answers[0]
	h.answers = h.answers[1:]
	return next()
}

func answer(v any, err error) func() (any, error) { return func() (any, error) { return v, err } }

func TestRefactorConfirmation(t *testing.T) {
	broken := errors.New("the host is broken")
	tests := []struct {
		name    string
		answers []func() (any, error)
		want    []bool // whether each environment reached was refactored
		check   func(t *testing.T, err error)
	}{
		{
			name:    "a decline is an error, and the next environment is still asked about",
			answers: []func() (any, error){answer(false, nil), answer(true, nil)},
			want:    []bool{false, true},
			check: func(t *testing.T, err error) {
				if !errors.Is(err, cdkerr.ErrAborted) || errorCode(err) != "RefactorAborted" || err.Error() != usEast1+": refactoring canceled" {
					t.Errorf("Refactor() = %v, want us-east-1's decline", err)
				}
			},
		},
		{
			name:    "both declines are returned",
			answers: []func() (any, error){answer(false, nil), answer(false, nil)},
			want:    []bool{false, false},
			check: func(t *testing.T, err error) {
				if want := usEast1 + ": refactoring canceled\n" + usEast2 + ": refactoring canceled"; err == nil || err.Error() != want {
					t.Errorf("Refactor() = %v, want %q", err, want)
				}
			},
		},
		{
			name:    "a host's error stops the action",
			answers: []func() (any, error){answer(nil, broken)},
			want:    []bool{false},
			check: func(t *testing.T, err error) {
				if !errors.Is(err, broken) {
					t.Errorf("Refactor() = %v, want the host's error", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newRefactorEnv(t, "28")
			e.givenTwoEnvironments()
			e.tk.host = &answering{Host: e.tk.host, answers: tt.answers}
			res, err := e.refactor(t, fixture("multiple-environments"), RefactorOptions{})
			tt.check(t, err)
			var got []bool
			for _, env := range res.Environments {
				got = append(got, env.Refactored)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("refactored = %v, want %v", got, tt.want)
			}
			if n := len(e.rec.WithCode("CDK_TOOLKIT_E8900")); n != 0 {
				t.Errorf("%d failures sent, want none", n)
			}
			if tt.want[0] == false && errors.Is(err, cdkerr.ErrAborted) && !e.hasMessage("", "Refactoring canceled for environment "+usEast1) {
				t.Error("no message says that us-east-1's refactor was canceled")
			}
		})
	}
}

// A failure in one environment leaves the next to be refactored, and both failures are returned.
func TestRefactorCarriesOn(t *testing.T) {
	t.Run("one fails", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTwoEnvironments()
		e.m.FailNextStackRefactorExecution(types.StackRefactorExecutionStatusExecuteFailed, "busy")
		res, err := e.refactor(t, fixture("multiple-environments"), RefactorOptions{})
		e.wantRefactorFailure(t, err, usEast1, "busy")
		if len(res.Environments) != 2 || res.Environments[0].Refactored || !res.Environments[1].Refactored {
			t.Errorf("result = %+v, want us-east-2 refactored alone", res)
		}
	})
	t.Run("both fail", func(t *testing.T) {
		e := newRefactorEnv(t, "27")
		e.givenTwoEnvironments()
		_, err := e.refactor(t, fixture("multiple-environments"), RefactorOptions{})
		for _, env := range []string{usEast1, usEast2} {
			if err == nil || !strings.Contains(err.Error(), env+": The CDK toolkit stack in environment "+env+" doesn't support refactoring.") {
				t.Errorf("Refactor() = %v, want %s's failure in it", err, env)
			}
		}
		if n := len(e.rec.WithCode("CDK_TOOLKIT_E8900")); n != 2 {
			t.Errorf("%d failures sent, want 2", n)
		}
	})
	t.Run("a cancellation stops it", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTwoEnvironments()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			e.f.Handle("ExecuteStackRefactor", func(c awsfake.Call) awsfake.Response {
				cancel()
				return e.m.Serve(c)
			})
			res, err := e.tk.Refactor(ctx, fixture("multiple-environments")(t), RefactorOptions{})
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "it continues in CloudFormation") || len(res.Environments) != 1 {
				t.Errorf("Refactor() = %+v, %v, want the cancellation, in us-east-1 alone", res, err)
			}
		})
		if n := len(e.f.CallsTo("CreateStackRefactor")); n != 1 {
			t.Errorf("%d refactors created, want one", n)
		}
	})
}

// A dry run changes nothing, uploads nothing, asks nothing, and needs no bootstrap stack, whatever the templates' size.
func TestRefactorDryRun(t *testing.T) {
	e := newMovesEnv(t)
	big := strings.Repeat("x", 60_000)
	resource := map[string]any{"Type": "AWS::S3::Bucket", "Properties": map[string]any{"BucketName": big}}
	dir := writeAssembly(t, handStack{id: "Stack1", resources: map[string]any{"New": resource}})
	e.givenTemplate("Stack1", `{"Resources":{"Old":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"`+big+`"}}}}`)
	res := e.mustRefactor(t, inDir(dir), RefactorOptions{DryRun: true})
	if len(res.Environments[0].Mappings) != 1 || res.Environments[0].Refactored {
		t.Errorf("result = %+v, want one move, not made", res)
	}
	if len(e.changes()) != 0 || len(e.rec.Requests()) != 0 {
		t.Errorf("made %q and asked %+v, want neither", e.changes(), e.rec.Requests())
	}

	_, err := e.refactor(t, inDir(dir), RefactorOptions{})
	e.wantRefactorFailure(t, err, usEast1, `Template too large to refactor ("cdk bootstrap" is required)`)
}

func TestRefactorNothing(t *testing.T) {
	e := newRefactorEnv(t, "28")
	e.deployedFrom(t, "Stack1", fixtureFile(t, "stack-with-bucket", "Stack1.template.json"))
	res := e.mustRefactor(t, fixture("stack-with-bucket"), RefactorOptions{})
	if !e.hasMessage("", "Nothing to refactor.") || len(e.refactorResults(t)) != 0 || len(e.changes()) != 0 {
		t.Errorf("messages = %+v, want only that there is nothing to refactor", e.rec.Messages())
	}
	if len(res.Environments) != 1 || res.Environments[0].Mappings != nil {
		t.Errorf("result = %+v, want an environment without moves", res)
	}
}

func TestRefactorOverrides(t *testing.T) {
	refused := func(name string, code, message string, groups ...MappingGroup) {
		t.Run(name, func(t *testing.T) {
			e := newRefactorEnv(t, "28")
			res, err := e.refactor(t, fixture("stack-with-two-buckets"), RefactorOptions{Overrides: groups})
			ce, ok := errors.AsType[*cdkerr.Error](err)
			if res != nil || !ok || ce.Kind != cdkerr.KindToolkit || ce.Code != code || ce.Msg != message {
				t.Errorf("Refactor() = %+v, %v, want Code %q saying %q", res, err, code, message)
			}
			if len(e.rec.Messages()) != 0 {
				t.Errorf("messages = %+v, want none before synthesis", e.rec.Messages())
			}
		})
	}
	refused("without resources", "MissingEnvironmentsArray", "Expected an 'environments' array whose entries each have a 'resources' object", MappingGroup{Account: "123456789012", Region: "us-east-1"})
	refused("two resources with one destination", "DuplicateDestinationResource", "Duplicate destination resource 'Stack1.B' in environment 123456789012/us-east-1", MappingGroup{Account: "123456789012", Region: "us-east-1", Resources: map[string]string{"Stack1.A": "Stack1.B", "Stack1.C": "Stack1.B"}})

	t.Run("a location that names nothing", func(t *testing.T) {
		e := newRefactorEnv(t, "28")
		e.givenTemplate("Stack1", photoBuckets)
		_, err := e.refactor(t, fixture("stack-with-two-buckets"), RefactorOptions{Overrides: []MappingGroup{{Account: "123456789012", Region: "us-east-1", Resources: map[string]string{"Stack1.BirdPhotos": "Stack1.MyBucket1553EAA46"}}}})
		e.wantRefactorFailure(t, err, usEast1, "Cannot find resource in location Stack1.BirdPhotos")
	})
}

// An environment-agnostic stack is refactored through its deploy role, found by the environment it resolves to.
func TestRefactorAgnosticStackRole(t *testing.T) {
	e := newRefactorEnv(t, "28")
	const role = "arn:aws:iam::123456789012:role/cdk-hnb659fds-deploy-role-123456789012-us-east-1"
	bucket := map[string]any{"Type": "AWS::S3::Bucket"}
	dir := writeAssembly(t, handStack{id: "Stack1", resources: map[string]any{"New": bucket}, props: map[string]any{"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-hnb659fds-deploy-role-${AWS::AccountId}-${AWS::Region}"}})
	e.givenTemplate("Stack1", `{"Resources":{"Old":{"Type":"AWS::S3::Bucket"}}}`)
	res := e.mustRefactor(t, inDir(dir), RefactorOptions{})
	if !res.Environments[0].Refactored {
		t.Errorf("result = %+v, want it refactored", res)
	}
	if assumed := e.f.AssumedRoles(); len(assumed) == 0 || assumed[0].RoleARN != role {
		t.Errorf("assumed %+v, want %s first", assumed, role)
	}
	if auth := e.f.CallsTo("CreateStackRefactor")[0].Header.Get("Authorization"); strings.Contains(auth, "AKIDMOVES") {
		t.Errorf("CreateStackRefactor was signed with the base credentials: %s", auth)
	}
}

// Refactor's messages carry no colour.
func TestRefactorWithoutColor(t *testing.T) {
	e := newRefactorEnv(t, "28")
	e.givenTwoEnvironments()
	e.tk.host = &answering{Host: e.tk.host, answers: []func() (any, error){answer(false, nil), answer(true, nil)}}
	e.refactor(t, fixture("multiple-environments"), RefactorOptions{})
	for _, m := range e.rec.Messages() {
		if m.Action == iohost.ActionRefactor && strings.Contains(m.Text, "\x1b") {
			t.Errorf("message %q has colour", m.Text)
		}
	}
}

// The deployment that finishes an environment's refactor is forced, and selects only that environment's stacks the refactor changed.
func TestRefactorFinishes(t *testing.T) {
	bucket := map[string]any{"Type": "AWS::S3::Bucket", "Properties": map[string]any{"BucketName": "moved"}}
	queue, topic := map[string]any{"Type": "AWS::SQS::Queue"}, map[string]any{"Type": "AWS::SNS::Topic"}
	e := newRefactorEnv(t, "28")
	dir := writeAssembly(t,
		handStack{id: "From", resources: map[string]any{"Queue": queue}},
		handStack{id: "To", resources: map[string]any{"Topic": topic, "Bucket": bucket}, deps: []string{"Untouched"}},
		handStack{id: "Untouched", resources: map[string]any{"Topic": topic}},
	)
	e.givenTemplate("From", `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue"},"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"moved"}}}}`)
	e.givenTemplate("To", `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"}}}`)
	e.givenTemplate("Untouched", `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"}}}`)
	e.mustRefactor(t, inDir(dir), RefactorOptions{})
	var deployed []string
	for _, c := range e.f.CallsTo("CreateChangeSet") {
		deployed = append(deployed, stackNameOf(c.Params.Get("StackName")))
	}
	slices.Sort(deployed)
	if !slices.Equal(deployed, []string{"From", "To"}) {
		t.Errorf("deployed %q, want the stacks the refactor changed", deployed)
	}
	for _, code := range []string{"CDK_TOOLKIT_I5000"} {
		for _, m := range e.rec.WithCode(code) {
			if m.Action != iohost.ActionDeploy {
				t.Errorf("%s has action %s, want deploy", code, m.Action)
			}
		}
	}
}

// A stack with an error among its validation findings, whose finishing deployment would be refused, is refused before any AWS call.
func TestRefactorValidationFindings(t *testing.T) {
	for _, dryRun := range []bool{false, true} {
		t.Run(fmt.Sprintf("DryRun %t", dryRun), func(t *testing.T) {
			e := newRefactorEnv(t, "28")
			res, err := e.refactor(t, fixture("stack-with-validation-report"), RefactorOptions{DryRun: dryRun})
			if ce, _ := errors.AsType[*cdkerr.Error](err); res != nil || ce == nil || ce.SynthesisCode != "AnnotationErrors" {
				t.Errorf("Refactor() = %+v, %v, want AnnotationErrors", res, err)
			}
			if n := len(e.f.Calls()); n != 0 {
				t.Errorf("%d AWS calls, want none", n)
			}
			if msgs := e.rec.WithCode("CDK_TOOLKIT_E9600"); len(msgs) != 1 || msgs[0].Action != iohost.ActionRefactor {
				t.Errorf("CDK_TOOLKIT_E9600 messages = %+v, want one of the refactor's", msgs)
			}
		})
	}
}

// Each environment's refactor is finished before the next begins, and only its own stacks are deployed.
func TestRefactorFinishesEachEnvironment(t *testing.T) {
	e := newRefactorEnv(t, "28")
	e.givenTwoEnvironments()
	e.mustRefactor(t, fixture("multiple-environments"), RefactorOptions{})
	var got []string
	for _, c := range e.f.Calls() {
		switch c.Op {
		case "CreateStackRefactor":
			got = append(got, "refactor "+c.Params.Get("StackDefinitions.member.1.StackName"))
		case "CreateChangeSet":
			got = append(got, "deploy "+stackNameOf(c.Params.Get("StackName")))
		}
	}
	if want := []string{"refactor Stack1", "deploy Stack1", "refactor Stack2", "deploy Stack2"}; !slices.Equal(got, want) {
		t.Errorf("calls = %q, want %q", got, want)
	}
}

// When the finishing deployment fails, the environment's error says so, and the result that its resources moved.
func TestRefactorFinishFails(t *testing.T) {
	e := newRefactorEnv(t, "28")
	e.givenTemplate("Stack1", oldBucket)
	e.f.OnError("CreateChangeSet", 400, accessDeniedResponse)
	res, err := e.refactor(t, fixture("stack-with-bucket"), RefactorOptions{})
	e.wantRefactorFailure(t, err, usEast1, "deploying the refactored stacks: Stack1 failed: ")
	if !res.Environments[0].Refactored {
		t.Errorf("result = %+v, want it refactored", res)
	}
}

// The finishing deployment uses the assembly the refactor was found in, so an app whose output directory is fixed, and locked by the action, runs once and is finished.
func TestRefactorFinishesFixedOutdir(t *testing.T) {
	e := newRefactorEnv(t, "28")
	e.givenTemplate("Stack1", oldBucket)
	outdir, dir := t.TempDir(), fixtures.CloudAssembly(t, "stack-with-bucket")
	runs := 0
	src := FromAssemblyBuilder(func(_ context.Context, p BuilderProps) (string, error) {
		runs++
		return p.Outdir, os.CopyFS(p.Outdir, os.DirFS(dir))
	}, AssemblyBuilderOptions{Outdir: outdir, DisableDefaultEnvironment: true})
	res := e.mustRefactor(t, func(*testing.T) Source { return src }, RefactorOptions{})
	if runs != 1 || !res.Environments[0].Refactored || len(e.f.CallsTo("ExecuteChangeSet")) != 1 {
		t.Errorf("the app ran %d times, result %+v and calls %q, want one run, and Stack1 refactored and deployed", runs, res, e.changes())
	}
}

// A stack's ID that is a pattern selects that stack alone for the finishing deployment.
func TestRefactorFinishesPatternID(t *testing.T) {
	e := newRefactorEnv(t, "28")
	bucket, topic := map[string]any{"Type": "AWS::S3::Bucket"}, map[string]any{"Type": "AWS::SNS::Topic"}
	dir := writeAssembly(t,
		handStack{id: "S*[a]{b}!(c)", name: "Odd", resources: map[string]any{"New": bucket}},
		handStack{id: "Sx", resources: map[string]any{"Topic": topic}},
	)
	e.givenTemplate("Odd", `{"Resources":{"Old":{"Type":"AWS::S3::Bucket"}}}`)
	e.givenTemplate("Sx", `{"Resources":{"Topic":{"Type":"AWS::SNS::Topic"}}}`)
	e.mustRefactor(t, inDir(dir), RefactorOptions{})
	if sets := e.f.CallsTo("CreateChangeSet"); len(sets) != 1 || stackNameOf(sets[0].Params.Get("StackName")) != "Odd" {
		t.Errorf("%d change sets, want Odd's alone", len(sets))
	}
}

// A stack the refactor doesn't change is left out of it, and of the deployment after it, whatever the types of its properties' values.
func TestRefactorLeavesUnchangedStacks(t *testing.T) {
	e := newRefactorEnv(t, "28")
	bucket := map[string]any{"Type": "AWS::S3::Bucket"}
	values := map[string]any{"Type": "AWS::SQS::Queue", "Properties": map[string]any{"Int": 30, "Float": 1.5, "Big": 1e21, "Bool": true, "Text": "30", "Date": "2012-10-17", "List": []any{0, -1, "x", false}, "Nested": map[string]any{"A": map[string]string{"Ref": "AWS::Region"}}}}
	dir := writeAssembly(t, handStack{id: "Moved", resources: map[string]any{"New": bucket}}, handStack{id: "Same", resources: map[string]any{"Queue": values}})
	e.givenTemplate("Moved", `{"Resources":{"Old":{"Type":"AWS::S3::Bucket"}}}`)
	e.deployedFrom(t, "Same", filepath.Join(dir, "Same.template.json"))
	e.mustRefactor(t, inDir(dir), RefactorOptions{})
	if p := e.f.CallsTo("CreateStackRefactor")[0].Params; p.Get("StackDefinitions.member.1.StackName") != "Moved" || p.Has("StackDefinitions.member.2.StackName") {
		t.Errorf("CreateStackRefactor = %v, want a definition of Moved alone", p)
	}
	if n := len(e.f.CallsTo("CreateChangeSet")); n != 1 {
		t.Errorf("%d change sets, want Moved's alone", n)
	}
}

// failingAt is a Host that fails with err on a message whose text contains on, and passes on everything else.
type failingAt struct {
	iohost.Host
	on  string
	err error
}

func (h failingAt) Notify(ctx context.Context, msg iohost.Message) error {
	if strings.Contains(msg.Text, h.on) {
		return h.err
	}
	return h.Host.Notify(ctx, msg)
}

// A host's error on one of an environment's messages, or of the deployment that finishes it, stops the action.
func TestRefactorHostErrors(t *testing.T) {
	broken := errors.New("the host is broken")
	for _, tt := range []struct{ name, on string }{
		{"an environment's header", usEast1},
		{"the finishing deployment", "Stack1: deploying..."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := newRefactorEnv(t, "28")
			e.givenTwoEnvironments()
			e.tk.host = failingAt{Host: e.tk.host, on: tt.on, err: broken}
			res, err := e.refactor(t, fixture("multiple-environments"), RefactorOptions{})
			if !errors.Is(err, broken) {
				t.Errorf("Refactor() = %v, want the host's error", err)
			}
			if len(res.Environments) != 1 {
				t.Errorf("result = %+v, want us-east-1 alone", res)
			}
			if n := len(e.rec.WithCode("CDK_TOOLKIT_E8900")); n != 0 {
				t.Errorf("%d failures sent to a host that failed, want none", n)
			}
		})
	}
}
