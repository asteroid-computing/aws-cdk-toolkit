// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests from upstream's change-set-describer.test.ts, with DescribeChangeSet scripted, then tests of waiting.

// incompleteData is what CloudFormation puts in a change set's reason when it dropped data from a description made with IncludePropertyValues.
const incompleteData = "[WARN] --include-property-values option can return incomplete ChangeSet data because: Logical Id: DataSource, failed property validation"

type describerEnv struct {
	f   *awsfake.Server
	cfn *cloudformation.Client
	rec *toolkittest.Recorder
}

func newDescriberEnv(t *testing.T) *describerEnv {
	t.Helper()
	f := awsfake.New(t)
	return &describerEnv{f: f, cfn: cloudformation.NewFromConfig(f.ConfigFor("us-east-1")), rec: &toolkittest.Recorder{}}
}

// describer returns a describer whose templates are identical, so that the check against them never asks for a second description, as upstream's tests' is.
func (e *describerEnv) describer() *diagnose.Describer {
	return e.describerWith(diagnose.Templates{Deployed: &cfntemplate.Object{}, Generated: &cfntemplate.Object{}})
}

func (e *describerEnv) describerWith(templates diagnose.Templates) *diagnose.Describer {
	return diagnose.NewDescriber(e.cfn, iohelper.New(e.rec, iohost.ActionDiff), "my-stack", "my-change-set", templates)
}

// describedAs makes DescribeChangeSet answer detailed, created, when property values are asked for, and plain, created, otherwise.
func (e *describerEnv) describedAs(detailed, plain []types.Change) {
	e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
		out := &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusCreateComplete, Changes: plain}
		if c.Params.Get("IncludePropertyValues") == "true" {
			out.Changes = detailed
		}
		return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeChangeSet", out)}
	})
}

// jsonParameterTemplate returns a template with one SSM parameter whose value is Stack.toJsonString({ stack: Aws.STACK_NAME, ...values }), the values written as JSON members: upstream's jsonParameterTemplate.
func jsonParameterTemplate(t *testing.T, members string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(`{"Resources": {"Param": {"Type": "AWS::SSM::Parameter", "Properties": {"Type": "String", "Value": {"Fn::Join": ["", ["{\"stack\":\"", {"Ref": "AWS::StackName"}, ` + strconv.Quote(`",`+members+`}`) + `]]}}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

// parameterValueChange is the change CloudFormation describes, without property values, for a changed SSM parameter value: upstream's parameterValueChange.
func parameterValueChange(logicalID string) types.Change {
	return change(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String(logicalID),
		ResourceType:      aws.String("AWS::SSM::Parameter"),
		Replacement:       types.ReplacementFalse,
		Scope:             []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details: []types.ResourceChangeDetail{{
			Target:       &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String("Value"), RequiresRecreation: types.RequiresRecreationNever},
			Evaluation:   types.EvaluationTypeStatic,
			ChangeSource: types.ChangeSourceDirectModification,
		}},
	})
}

// diagnoser is one that finds no problem in a change set that didn't fail, as upstream's tests stub it, since nothing here fails.
func (e *describerEnv) diagnoser() *diagnose.Diagnoser {
	return diagnose.New(diagnose.Options{CFN: e.cfn, IO: iohelper.New(e.rec, iohost.ActionDiff), TopLevelStackHierarchicalID: "my-stack"})
}

// flagged makes DescribeChangeSet answer detailed, flagged as incomplete, when property values are asked for, and plain otherwise.
func (e *describerEnv) flagged(detailed, plain *cloudformation.DescribeChangeSetOutput) {
	if detailed.Status == "" {
		detailed.Status = types.ChangeSetStatusCreateComplete
	}
	if detailed.StatusReason == nil {
		detailed.StatusReason = aws.String(incompleteData)
	}
	if plain.Status == "" {
		plain.Status = types.ChangeSetStatusCreateComplete
	}
	e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
		out := plain
		if c.Params.Get("IncludePropertyValues") == "true" {
			out = detailed
		}
		return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeChangeSet", out)}
	})
}

func (e *describerEnv) plainCalls() []awsfake.Call {
	return slices.DeleteFunc(e.f.CallsTo("DescribeChangeSet"), func(c awsfake.Call) bool { return c.Params.Get("IncludePropertyValues") != "false" })
}

func change(rc types.ResourceChange) types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &rc}
}

func detail(attr types.ResourceAttribute, name string, edit func(*types.ResourceChangeDetail)) types.ResourceChangeDetail {
	d := types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{Attribute: attr, Name: aws.String(name)}, ChangeSource: types.ChangeSourceDirectModification}
	if edit != nil {
		edit(&d)
	}
	return d
}

func TestDescriber(t *testing.T) {
	t.Run("restores a resource change that CloudFormation dropped from the detailed response", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{}}, &cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{
			Action:            types.ChangeActionModify,
			LogicalResourceId: aws.String("DataSource"),
			ResourceType:      aws.String("AWS::QBusiness::DataSource"),
			Replacement:       types.ReplacementFalse,
			Scope:             []types.ResourceAttribute{types.ResourceAttributeProperties},
			Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "Configuration", func(d *types.ResourceChangeDetail) {
				d.Target.RequiresRecreation, d.Evaluation = types.RequiresRecreationNever, types.EvaluationTypeStatic
			})},
		})}})
		r, err := e.describer().WaitForReport(t.Context(), e.diagnoser())
		if err != nil {
			t.Fatal(err)
		}
		if c := r.ChangeSet.Changes; len(c) != 1 || aws.ToString(c[0].ResourceChange.LogicalResourceId) != "DataSource" || aws.ToString(c[0].ResourceChange.Details[0].Target.Name) != "Configuration" {
			t.Errorf("changes = %+v, want DataSource's, restored", c)
		}
	})
	t.Run("keeps the real status reason rather than the incomplete-data warning", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(&cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusFailed, Changes: []types.Change{}}, &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusFailed, StatusReason: aws.String("(AWS::EarlyValidation::SomeError). Blah blah blah."), Changes: []types.Change{}})
		cs, err := e.describer().DescribeCurrentState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if got := aws.ToString(cs.StatusReason); got != "(AWS::EarlyValidation::SomeError). Blah blah blah." {
			t.Errorf("reason = %q, want the plain description's", got)
		}
	})
	t.Run("keeps the detailed change (with property values) when a resource is present in both responses", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(
			&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Bucket"), ResourceType: aws.String("AWS::S3::Bucket"), BeforeContext: aws.String(`{"Properties":{"BucketName":"old"}}`), AfterContext: aws.String(`{"Properties":{"BucketName":"new"}}`), Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "BucketName", func(d *types.ResourceChangeDetail) {
				d.Target.RequiresRecreation, d.Target.BeforeValue, d.Target.AfterValue = types.RequiresRecreationAlways, aws.String("old"), aws.String("new")
			})}})}},
			&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Bucket"), ResourceType: aws.String("AWS::S3::Bucket"), Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "BucketName", func(d *types.ResourceChangeDetail) { d.Target.RequiresRecreation = types.RequiresRecreationAlways })}})}},
		)
		r, err := e.describer().WaitForReport(t.Context(), e.diagnoser())
		if err != nil {
			t.Fatal(err)
		}
		c := r.ChangeSet.Changes
		if len(c) != 1 || aws.ToString(c[0].ResourceChange.BeforeContext) != `{"Properties":{"BucketName":"old"}}` || len(c[0].ResourceChange.Details) != 1 || aws.ToString(c[0].ResourceChange.Details[0].Target.BeforeValue) != "old" {
			t.Errorf("changes = %+v, want the detailed change only", c)
		}
	})
	t.Run("restores per-property change details dropped from the detailed response", func(t *testing.T) {
		e := newDescriberEnv(t)
		never := func(d *types.ResourceChangeDetail) { d.Target.RequiresRecreation = types.RequiresRecreationNever }
		e.flagged(
			&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("DataSource"), Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "DisplayName", func(d *types.ResourceChangeDetail) {
				never(d)
				d.Target.BeforeValue, d.Target.AfterValue = aws.String("a"), aws.String("b")
			})}})}},
			&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("DataSource"), Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "DisplayName", never), detail(types.ResourceAttributeProperties, "Configuration", never)}})}},
		)
		r, err := e.describer().WaitForReport(t.Context(), e.diagnoser())
		if err != nil {
			t.Fatal(err)
		}
		details := r.ChangeSet.Changes[0].ResourceChange.Details
		if len(details) != 2 || aws.ToString(details[0].Target.Name) != "DisplayName" || aws.ToString(details[0].Target.BeforeValue) != "a" || aws.ToString(details[1].Target.Name) != "Configuration" {
			t.Errorf("details = %+v, want DisplayName's detailed one and Configuration's, restored", details)
		}
	})
	t.Run("does not treat details with a different change source as the same change", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(
			&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Bucket"), Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "BucketName", func(d *types.ResourceChangeDetail) {
				d.Target.RequiresRecreation, d.Evaluation = types.RequiresRecreationAlways, types.EvaluationTypeStatic
			})}})}},
			&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Bucket"), Details: []types.ResourceChangeDetail{detail(types.ResourceAttributeProperties, "BucketName", func(d *types.ResourceChangeDetail) {
				d.Target.RequiresRecreation, d.Evaluation, d.ChangeSource, d.CausingEntity = types.RequiresRecreationAlways, types.EvaluationTypeDynamic, types.ChangeSourceParameterReference, aws.String("MyParam")
			})}})}},
		)
		r, err := e.describer().WaitForReport(t.Context(), e.diagnoser())
		if err != nil {
			t.Fatal(err)
		}
		if n := len(r.ChangeSet.Changes[0].ResourceChange.Details); n != 2 {
			t.Errorf("got %d details, want 2", n)
		}
	})
	t.Run("skips plain changes that cannot be correlated by logical id", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{}}, &cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify})}})
		r, err := e.describer().WaitForReport(t.Context(), e.diagnoser())
		if err != nil {
			t.Fatal(err)
		}
		if n := len(r.ChangeSet.Changes); n != 0 {
			t.Errorf("got %d changes, want none", n)
		}
	})
	t.Run("logs that it is describing the change set again", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{}}, &cloudformation.DescribeChangeSetOutput{Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("DataSource")})}})
		if _, err := e.describer().DescribeCurrentState(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
			return m.Level == iohost.LevelDebug && strings.Contains(m.Text, "was described with incomplete data")
		}) {
			t.Errorf("messages = %+v, want a debug message that it describes again", e.rec.Messages())
		}
	})
	t.Run("describes the change set a second time when CloudFormation flags the response as incomplete", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.flagged(&cloudformation.DescribeChangeSetOutput{Changes: []types.Change{}}, &cloudformation.DescribeChangeSetOutput{Changes: []types.Change{}})
		if _, err := e.describer().WaitForReport(t.Context(), e.diagnoser()); err != nil {
			t.Fatal(err)
		}
		if n := len(e.plainCalls()); n != 1 {
			t.Errorf("got %d plain descriptions, want 1", n)
		}
	})
	t.Run("does not describe the change set a second time when the response is not flagged", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.f.On("DescribeChangeSet", awsfake.QueryResponse("DescribeChangeSet", &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusCreateComplete, Changes: []types.Change{}}))
		if _, err := e.describer().WaitForReport(t.Context(), e.diagnoser()); err != nil {
			t.Fatal(err)
		}
		calls := e.f.CallsTo("DescribeChangeSet")
		if len(calls) != 1 || calls[0].Params.Get("IncludePropertyValues") != "true" {
			t.Errorf("descriptions = %+v, want one, with property values", calls)
		}
	})
	t.Run("does not describe a second time for an ordinary status reason", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.f.On("DescribeChangeSet", awsfake.QueryResponse("DescribeChangeSet", &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusFailed, StatusReason: aws.String("The submitted information didn't contain changes."), Changes: []types.Change{}}))
		if _, err := e.describer().DescribeCurrentState(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := len(e.f.CallsTo("DescribeChangeSet")); n != 1 {
			t.Errorf("got %d descriptions, want 1", n)
		}
	})
	t.Run("does not describe a second time while the change set is still creating", func(t *testing.T) {
		e := newDescriberEnv(t)
		detailed := 0
		e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
			out := &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusCreateComplete, Changes: []types.Change{}}
			if c.Params.Get("IncludePropertyValues") == "true" {
				out.StatusReason = aws.String(incompleteData)
				if detailed++; detailed == 1 {
					out.Status = types.ChangeSetStatusCreateInProgress
				}
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeChangeSet", out)}
		})
		synctest.Test(t, func(t *testing.T) {
			if _, err := e.describer().WaitForReport(t.Context(), e.diagnoser()); err != nil {
				t.Fatal(err)
			}
		})
		if n := len(e.plainCalls()); n != 1 {
			t.Errorf("got %d plain descriptions, want 1, for the settled change set only", n)
		}
	})
	t.Run("always fetches all pages of changes", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.f.Handle("DescribeChangeSet", func(c awsfake.Call) awsfake.Response {
			out := &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusCreateComplete, NextToken: aws.String("page-2"), Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("First")})}}
			if c.Params.Get("NextToken") != "" {
				out = &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusCreateComplete, Changes: []types.Change{change(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Second")})}}
			}
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeChangeSet", out)}
		})
		cs, err := e.describer().DescribeCurrentState(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, c := range cs.Changes {
			ids = append(ids, aws.ToString(c.ResourceChange.LogicalResourceId))
		}
		if !slices.Equal(ids, []string{"First", "Second"}) || cs.NextToken != nil {
			t.Errorf("changes = %q, token %v, want both pages' and no token", ids, cs.NextToken)
		}
	})

	// With the templates (aws-cdk-cli#2036): a JSON string built with Stack.toJsonString() gains a key, which CloudFormation can leave out of a description with property values without a warning.
	templates := func(t *testing.T) diagnose.Templates {
		return diagnose.Templates{Deployed: jsonParameterTemplate(t, `"a":"1"`), Generated: jsonParameterTemplate(t, `"a":"1","b":"2"`)}
	}
	t.Run("with the templates, describes a created change set again without property values when it would hide a template difference", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.describedAs([]types.Change{}, []types.Change{parameterValueChange("Param")})
		r, err := e.describerWith(templates(t)).WaitForReport(t.Context(), e.diagnoser())
		if err != nil {
			t.Fatal(err)
		}
		// What the first description left out is put back.
		if got := r.ChangeSet.Changes; len(got) != 1 || aws.ToString(got[0].ResourceChange.LogicalResourceId) != "Param" || len(got[0].ResourceChange.Details) != 1 || aws.ToString(got[0].ResourceChange.Details[0].Target.Name) != "Value" {
			t.Errorf("changes = %+v, want Param's Value change", got)
		}
		if n := len(e.plainCalls()); n != 1 {
			t.Errorf("%d descriptions without property values, want 1", n)
		}
		if !slices.ContainsFunc(e.rec.Messages(), func(m iohost.Message) bool {
			return m.Level == iohost.LevelDebug && m.Text == "Changeset my-change-set on stack my-stack did not mention the template differences of Param.Value; describing it again without property values"
		}) {
			t.Error("want the debug message naming Param.Value")
		}
	})
	t.Run("with the templates, does not describe a created change set again when it mentions every template difference", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.describedAs([]types.Change{parameterValueChange("Param")}, []types.Change{parameterValueChange("Param")})
		if _, err := e.describerWith(templates(t)).WaitForReport(t.Context(), e.diagnoser()); err != nil {
			t.Fatal(err)
		}
		// A single describe, with property values.
		if calls := e.f.CallsTo("DescribeChangeSet"); len(calls) != 1 || calls[0].Params.Get("IncludePropertyValues") != "true" {
			t.Errorf("DescribeChangeSet calls = %+v, want one, with property values", calls)
		}
	})
	t.Run("with the templates, does not check a change set that isn't created", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.f.On("DescribeChangeSet", awsfake.QueryResponse("DescribeChangeSet", &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusFailed, StatusReason: aws.String("The submitted information didn't contain changes.")}))
		if _, err := e.describerWith(templates(t)).WaitForReport(t.Context(), e.diagnoser()); err != nil {
			t.Fatal(err)
		}
		if n := len(e.plainCalls()); n != 0 {
			t.Errorf("%d descriptions without property values, want none", n)
		}
	})
}

func TestDescriberWaits(t *testing.T) {
	// statuses makes DescribeChangeSet answer each status in turn, repeating the last.
	statuses := func(f *awsfake.Server, op string, ss ...types.ChangeSetStatus) {
		var bodies []string
		for _, s := range ss {
			bodies = append(bodies, awsfake.QueryResponse(op, &cloudformation.DescribeChangeSetOutput{ChangeSetName: aws.String("my-change-set"), Status: s, StatusReason: aws.String("reason")}))
		}
		f.On(op, bodies...)
	}
	t.Run("WaitForSettled polls every 5 seconds until the change set settles", func(t *testing.T) {
		e := newDescriberEnv(t)
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusCreatePending, types.ChangeSetStatusCreateInProgress, types.ChangeSetStatusCreateComplete)
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			cs, err := e.describer().WaitForSettled(t.Context())
			if err != nil || cs.Status != types.ChangeSetStatusCreateComplete {
				t.Fatalf("WaitForSettled() = %v, %v; want the settled change set", cs, err)
			}
			if d := time.Since(start); d != 10*time.Second {
				t.Errorf("waited %v, want 10s", d)
			}
		})
	})
	t.Run("WaitForSettled stops when the context is cancelled", func(t *testing.T) {
		e := newDescriberEnv(t)
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusCreatePending)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if _, err := e.describer().WaitForSettled(ctx); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "change set my-change-set on stack my-stack") {
				t.Errorf("WaitForSettled() error = %v, want the context's, naming the change set and the stack", err)
			}
		})
	})
	t.Run("WaitForSettled cancelled during a describe names the change set", func(t *testing.T) {
		e := newDescriberEnv(t)
		ctx, cancel := context.WithCancel(t.Context())
		e.f.Handle("DescribeChangeSet", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: http.StatusOK, Body: awsfake.QueryResponse("DescribeChangeSet", &cloudformation.DescribeChangeSetOutput{Status: types.ChangeSetStatusCreatePending})}
		})
		if _, err := e.describer().WaitForSettled(ctx); !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "change set my-change-set on stack my-stack") {
			t.Errorf("WaitForSettled() error = %v, want the context's, naming the change set and the stack", err)
		}
	})
	t.Run("WaitForGone stops when the context is cancelled", func(t *testing.T) {
		e := newDescriberEnv(t)
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusDeleteInProgress)
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			if err := e.describer().WaitForGone(ctx); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "change set my-change-set on stack my-stack") {
				t.Errorf("WaitForGone() error = %v, want the context's, naming the change set and the stack", err)
			}
			n := len(e.f.Calls())
			time.Sleep(time.Hour)
			if got := len(e.f.Calls()); got != n {
				t.Errorf("%d calls after WaitForGone returned", got-n)
			}
		})
	})
	t.Run("WaitAndCheck fails with the diagnosis' error", func(t *testing.T) {
		e := newDescriberEnv(t)
		e.f.On("ListHookResults", awsfake.QueryResponse("ListHookResults", &cloudformation.ListHookResultsOutput{}))
		e.f.On("DescribeEvents", awsfake.QueryResponse("DescribeEvents", &cloudformation.DescribeEventsOutput{}))
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusFailed)
		_, err := e.describer().WaitAndCheck(t.Context(), e.diagnoser())
		if err == nil || err.Error() != "Failed to create change set my-change-set:\nmy-stack  (AWS::CloudFormation::Stack)\n  reason" {
			t.Errorf("WaitAndCheck() error = %v, want the change set's failure", err)
		}
	})
	t.Run("DescribeForExecution fails for a change set still being created, without waiting", func(t *testing.T) {
		e := newDescriberEnv(t)
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusCreateInProgress)
		_, err := e.describer().DescribeForExecution(t.Context(), e.diagnoser())
		if err == nil || err.Error() != "Change set my-change-set is still being created (CREATE_IN_PROGRESS). Try again when it's finished." {
			t.Errorf("DescribeForExecution() error = %v, want it not ready", err)
		}
	})
	t.Run("WaitForGone waits for the change set to be deleted, or not found", func(t *testing.T) {
		e := newDescriberEnv(t)
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusDeleteInProgress, types.ChangeSetStatusDeleteComplete)
		synctest.Test(t, func(t *testing.T) {
			if err := e.describer().WaitForGone(t.Context()); err != nil {
				t.Errorf("WaitForGone() = %v", err)
			}
		})
		e.f.OnError("DescribeChangeSet", http.StatusBadRequest, "<ErrorResponse><Error><Type>Sender</Type><Code>ChangeSetNotFound</Code><Message>ChangeSet [my-change-set] does not exist</Message></Error><RequestId>1</RequestId></ErrorResponse>")
		if err := e.describer().WaitForGone(t.Context()); err != nil {
			t.Errorf("WaitForGone() of a missing change set = %v", err)
		}
	})
	t.Run("WaitForGone fails for a change set that failed to delete", func(t *testing.T) {
		// Upstream counts it as gone (G.1-D5).
		e := newDescriberEnv(t)
		statuses(e.f, "DescribeChangeSet", types.ChangeSetStatusDeleteFailed)
		err := e.describer().WaitForGone(t.Context())
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.DeploymentCode != "ChangeSetDeleteFailed" || e.Msg != "Change set my-change-set on stack my-stack failed to delete: reason" {
			t.Errorf("WaitForGone() error = %#v, want ChangeSetDeleteFailed", err)
		}
	})
}
