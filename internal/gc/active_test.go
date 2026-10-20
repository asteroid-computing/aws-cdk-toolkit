// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The active set's tests: upstream's "CloudFormation API calls" tests check its qualifier filter and parameters through a collection that deletes, so they are here as tests of the set itself.

// refresh reads e's stacks into a new active set, as the toolkit stack's qualifier says.
func (e *testEnv) refresh(t *testing.T, qualifier string) (stackTexts, error) {
	t.Helper()
	active := &activeAssets{}
	cfn := cloudformation.NewFromConfig(e.f.ConfigFor(region))
	err := refreshStacks(t.Context(), cfn, iohelper.New(e.rec, iohost.ActionGC), active, qualifier)
	return active.snapshot(), err
}

// Stacks in five statuses are left out, and every other is read, by its ID.
func TestActiveSetStatuses(t *testing.T) {
	f := awsfake.New(t)
	e := &testEnv{f: f, cfn: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{PageSize: 3}), rec: &toolkittest.Recorder{}}
	ignored := []string{"CREATE_FAILED", "DELETE_COMPLETE", "DELETE_IN_PROGRESS", "DELETE_FAILED", "REVIEW_IN_PROGRESS"}
	kept := []string{"CREATE_IN_PROGRESS", "CREATE_COMPLETE", "ROLLBACK_IN_PROGRESS", "ROLLBACK_FAILED", "ROLLBACK_COMPLETE", "UPDATE_IN_PROGRESS", "UPDATE_COMPLETE_CLEANUP_IN_PROGRESS", "UPDATE_COMPLETE", "UPDATE_FAILED", "UPDATE_ROLLBACK_IN_PROGRESS", "UPDATE_ROLLBACK_FAILED", "UPDATE_ROLLBACK_COMPLETE_CLEANUP_IN_PROGRESS", "UPDATE_ROLLBACK_COMPLETE", "IMPORT_IN_PROGRESS", "IMPORT_COMPLETE", "IMPORT_ROLLBACK_IN_PROGRESS", "IMPORT_ROLLBACK_FAILED", "IMPORT_ROLLBACK_COMPLETE"}
	ids := map[string]string{}
	for _, status := range slices.Concat(ignored, kept) {
		ids[status] = e.stack(strings.ReplaceAll(status, "_", "-"), status, "abcde", "name-"+status)
	}
	texts, err := e.refresh(t, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(texts) != len(kept) {
		t.Errorf("read %d stacks, want %d", len(texts), len(kept))
	}
	for _, status := range ignored {
		if texts.contains(`"name-` + status + `"`) {
			t.Errorf("a stack in %s is active", status)
		}
	}
	var read []string
	for _, c := range f.CallsTo("GetTemplateSummary") {
		read = append(read, c.Params.Get("StackName"))
	}
	for _, status := range kept {
		if !texts.contains(`"name-` + status + `"`) {
			t.Errorf("a stack in %s isn't active", status)
		}
		if !slices.Contains(read, ids[status]) {
			t.Errorf("the stack in %s wasn't read by its ID %s: %q", status, ids[status], read)
		}
	}
	if got := len(f.CallsTo("ListStacks")); got != 8 {
		t.Errorf("ListStacks calls = %d, want 8 pages of 3", got)
	}
}

// A stack summary with no ID is read by its name.
func TestActiveSetStackWithoutID(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListStacks", `<ListStacksResponse><ListStacksResult><StackSummaries><member><StackName>Stack1</StackName><StackStatus>CREATE_COMPLETE</StackStatus></member></StackSummaries></ListStacksResult></ListStacksResponse>`)
	if _, err := e.refresh(t, ""); err != nil {
		t.Fatal(err)
	}
	calls := e.f.CallsTo("GetTemplateSummary")
	if len(calls) != 1 || calls[0].Params.Get("StackName") != "Stack1" {
		t.Errorf("GetTemplateSummary calls = %+v, want one for Stack1", calls)
	}
}

// A stack's text is its template body as GetTemplate gives it, followed by GetTemplateSummary's parameters as JSON.stringify writes them.
func TestActiveSetText(t *testing.T) {
	e := newEnv(t)
	e.f.On("ListStacks", awsfake.QueryResponse("ListStacks", &cloudformation.ListStacksOutput{StackSummaries: []types.StackSummary{{StackId: aws.String("id1"), StackStatus: types.StackStatusCreateComplete}, {StackId: aws.String("id2"), StackStatus: types.StackStatusCreateComplete}, {StackId: aws.String("id3"), StackStatus: types.StackStatusCreateComplete}}}))
	e.f.On("GetTemplate", awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{TemplateBody: aws.String("Resources: {}\n")}), awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{}), awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{TemplateBody: aws.String("x")}))
	e.f.On("GetTemplateSummary",
		`<GetTemplateSummaryResponse><GetTemplateSummaryResult><Parameters><member><ParameterKey>AssetParametersasset1</ParameterKey><DefaultValue>asset1</DefaultValue><ParameterType>String</ParameterType><NoEcho>false</NoEcho><Description>a "quoted" &lt;tab&gt;&#9;</Description><ParameterConstraints><AllowedValues><member>a</member><member>b</member></AllowedValues></ParameterConstraints></member><member><ParameterKey>K</ParameterKey><Description></Description><ParameterConstraints/></member></Parameters></GetTemplateSummaryResult></GetTemplateSummaryResponse>`,
		`<GetTemplateSummaryResponse><GetTemplateSummaryResult><Parameters/></GetTemplateSummaryResult></GetTemplateSummaryResponse>`,
		`<GetTemplateSummaryResponse><GetTemplateSummaryResult></GetTemplateSummaryResult></GetTemplateSummaryResponse>`)
	texts, err := e.refresh(t, "")
	if err != nil {
		t.Fatal(err)
	}
	want := stackTexts{
		"Resources: {}\n" + `[{"ParameterKey":"AssetParametersasset1","DefaultValue":"asset1","ParameterType":"String","NoEcho":false,"Description":"a \"quoted\" <tab>\t","ParameterConstraints":{"AllowedValues":["a","b"]}},{"ParameterKey":"K","Description":"","ParameterConstraints":{}}]`,
		"[]",
		"xundefined",
	}
	if !slices.Equal(texts, want) {
		t.Errorf("texts = %q\nwant %q", texts, want)
	}
}

// Identical texts are remembered once, and texts are only ever added.
func TestActiveAssetsRemember(t *testing.T) {
	var a activeAssets
	if a.snapshot().contains("") {
		t.Error("an empty set contains the empty string")
	}
	a.remember([]string{"one", "two", "one"})
	a.remember([]string{"three", "two"})
	if got := a.snapshot(); !slices.Equal(got, stackTexts{"one", "two", "three"}) {
		t.Errorf("texts = %q", got)
	}
	s := a.snapshot()
	if !s.contains("") || !s.contains("hre") || s.contains("four") {
		t.Errorf("contains is wrong on %q", s)
	}
}

func TestOtherQualifier(t *testing.T) {
	version := func(def *string) []types.ParameterDeclaration {
		return []types.ParameterDeclaration{{ParameterKey: aws.String("Other"), DefaultValue: aws.String("/cdk-bootstrap/zzzzz/version")}, {ParameterKey: aws.String("BootstrapVersion"), DefaultValue: def}, {ParameterKey: aws.String("BootstrapVersion"), DefaultValue: aws.String("/cdk-bootstrap/zzzzz/version")}}
	}
	for _, tc := range []struct {
		name      string
		params    []types.ParameterDeclaration
		qualifier string
		want      bool
	}{
		{"another qualifier", version(aws.String("/cdk-bootstrap/zzzzz/version")), "abcde", true},
		{"the same qualifier", version(aws.String("/cdk-bootstrap/abcde/version")), "abcde", false},
		{"only the third part counts", version(aws.String("x/y/zzzzz/w")), "abcde", true},
		{"three parts", version(aws.String("cdk-bootstrap/zzzzz/version")), "abcde", false},
		{"five parts", version(aws.String("/cdk-bootstrap/zzzzz/version/x")), "abcde", false},
		{"no default", version(nil), "abcde", false},
		{"an empty default", version(aws.String("")), "abcde", false},
		{"no toolkit qualifier", version(aws.String("/cdk-bootstrap/zzzzz/version")), "", false},
		{"no BootstrapVersion parameter", []types.ParameterDeclaration{{ParameterKey: aws.String("Other"), DefaultValue: aws.String("/cdk-bootstrap/zzzzz/version")}}, "abcde", false},
		{"no parameters", nil, "abcde", false},
	} {
		if got := otherQualifier(tc.params, tc.qualifier); got != tc.want {
			t.Errorf("%s: otherQualifier = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Upstream's "bootstrap filters out other bootstrap versions": a stack bootstrapped with another qualifier than the toolkit stack's is never read.
func TestActiveSetLeavesOutOtherQualifiers(t *testing.T) {
	f := awsfake.New(t)
	e := &testEnv{f: f, cfn: awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{}), bucket: newBucket(t, f), repo: newRepo(t, f), rec: &toolkittest.Recorder{}}
	e.toolkitStack("zzzzzz")
	e.stack("Stack1", "CREATE_COMPLETE", "abcde", "qqq1")
	e.stack("Stack2", "UPDATE_COMPLETE", "zzzzzz", "qqq2")
	e.bucket.add(&fakeObject{key: "qqq1.zip", modified: new(daysAgo(10))})
	e.bucket.add(&fakeObject{key: "qqq2.zip", modified: new(daysAgo(10))})
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	if got := len(f.CallsTo("GetTemplateSummary")); got != 3 {
		t.Errorf("GetTemplateSummary calls = %d, want 3", got)
	}
	if got := len(f.CallsTo("GetTemplate")); got != 2 {
		t.Errorf("GetTemplate calls = %d, want 2, the toolkit stack's and Stack2's", got)
	}
	e.wantDebug(t, "1 isolated assets", "1 not isolated assets")
}

// Upstream's "parameter hashes are included": an asset named only in a parameter's default is in use.
func TestActiveSetIncludesParameters(t *testing.T) {
	e := newEnv(t)
	e.cfn.CreateStackSync(awsfake.StackSetup{Name: "Params", TemplateBody: `{"Parameters":{"AssetParametersasset1":{"Type":"String","Default":"asset1"}}}`})
	e.defaultObjects()
	if err := e.collect(t, Options{Action: ActionPrint, Type: TypeS3}); err != nil {
		t.Fatal(err)
	}
	e.wantDebug(t, "2 isolated assets", "1 not isolated assets")
}

// A failure to read the stacks is StackRefreshFailed, with upstream's text, wrapping the error, where upstream's keeps only its text (M.3-D5).
func TestRefreshStacksFailure(t *testing.T) {
	for _, op := range []string{"ListStacks", "GetTemplateSummary", "GetTemplate"} {
		t.Run(op, func(t *testing.T) {
			e := newEnv(t)
			e.f.OnError(op, http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>no</Message></Error></ErrorResponse>`)
			_, err := e.refresh(t, "")
			if !errors.Is(err, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "StackRefreshFailed"}) || !strings.HasPrefix(err.Error(), "Error refreshing stacks: ") {
				t.Errorf("error = %v", err)
			}
			if ae, ok := errors.AsType[smithy.APIError](err); !ok || ae.ErrorCode() != "ValidationError" {
				t.Errorf("error = %#v, want it to keep its cause", err)
			}
		})
	}
}
