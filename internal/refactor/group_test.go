// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

const (
	account = "123456789012"
	region  = "us-east-1"
)

// newFake returns a fake whose default credentials are for account, in region, with a CloudFormation model whose pages hold two stacks, and a provider for it.
func newFake(t *testing.T) (*awsfake.Server, *awsfake.CloudFormation, *awsauth.Provider) {
	t.Helper()
	f := awsfake.New(t)
	f.RegisterUser(account, "AKIDEXAMPLE", "")
	m := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{PageSize: 2})
	cfg := f.ConfigFor(region)
	p, err := awsauth.NewProvider(t.Context(), iohelper.New(&toolkittest.Recorder{}, iohost.ActionDiff), awsauth.Options{Config: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	return f, m, p
}

func localStack(t *testing.T, name string, env cloudassembly.Environment) *Stack {
	t.Helper()
	return &Stack{Env: env, Name: name, Template: &cfntemplate.Object{}}
}

func names(stacks []*Stack) []string {
	var out []string
	for _, s := range stacks {
		out = append(out, s.Name)
	}
	return out
}

var agnostic = cloudassembly.MakeEnvironment(cloudassembly.UnknownAccount, cloudassembly.UnknownRegion)

// Group groups the local stacks by resolved environment, and reads the deployed stacks of their names, and of the additional ones, in the five statuses, as upstream's groupStacks does.
func TestGroup(t *testing.T) {
	f, m, p := newFake(t)
	m.CreateStackSync(awsfake.StackSetup{Name: "A", TemplateBody: `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket"}}}`})
	m.CreateStackSync(awsfake.StackSetup{Name: "Unselected"})
	m.CreateStackSync(awsfake.StackSetup{Name: "B", Status: "UPDATE_ROLLBACK_COMPLETE"})
	m.CreateStackSync(awsfake.StackSetup{Name: "Extra", Status: "ROLLBACK_COMPLETE"})
	m.CreateStackSync(awsfake.StackSetup{Name: "D", Status: "REVIEW_IN_PROGRESS"})
	m.CreateStackSync(awsfake.StackSetup{Name: "E", Status: "IMPORT_COMPLETE"})
	m.CreateStackSync(awsfake.StackSetup{Name: "C", Status: "UPDATE_COMPLETE"})

	resolved := cloudassembly.MakeEnvironment(account, region)
	europe := cloudassembly.MakeEnvironment(account, "eu-west-1")
	local := []*Stack{localStack(t, "A", agnostic), localStack(t, "C", europe), localStack(t, "B", resolved), localStack(t, "D", resolved), localStack(t, "E", resolved)}
	groups, err := Group(t.Context(), p, local, []string{"Extra"})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 2 {
		t.Fatalf("Group() = %d groups, want 2", len(groups))
	}
	for i, want := range []struct {
		env             cloudassembly.Environment
		local, deployed []string
	}{
		{resolved, []string{"A", "B", "D", "E"}, []string{"A", "B", "Extra", "E"}},
		// The fake has one set of stacks in every region.
		{europe, []string{"C"}, []string{"Extra", "C"}},
	} {
		g := groups[i]
		if g.Env != want.env || !slices.Equal(names(g.Local), want.local) || !slices.Equal(names(g.Deployed), want.deployed) {
			t.Errorf("group %d = %v, local %q, deployed %q; want %v, %q, %q", i, g.Env, names(g.Local), names(g.Deployed), want.env, want.local, want.deployed)
		}
		for _, d := range g.Deployed {
			if d.Env != want.env || d.ID == "" || d.Template == nil {
				t.Errorf("deployed stack %s = %+v", d.Name, d)
			}
		}
	}
	if local[0].Env != agnostic {
		t.Errorf("Group() changed a local stack's environment to %v", local[0].Env)
	}
	a := groups[0].Deployed[0]
	if got, _ := cfntemplate.FormatJSON(a.Template, ""); string(got) != `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket"}}}` {
		t.Errorf("A's template = %s", got)
	}

	lists := f.CallsTo("ListStacks")
	// Seven stacks, five in the statuses, two to a page, for each of two environments.
	if len(lists) != 6 {
		t.Errorf("ListStacks was called %d times, want 6", len(lists))
	}
	awsfake.WantParams(t, lists[0], map[string]string{
		"StackStatusFilter.member.1": "CREATE_COMPLETE",
		"StackStatusFilter.member.2": "UPDATE_COMPLETE",
		"StackStatusFilter.member.3": "UPDATE_ROLLBACK_COMPLETE",
		"StackStatusFilter.member.4": "IMPORT_COMPLETE",
		"StackStatusFilter.member.5": "ROLLBACK_COMPLETE",
	})
	for _, c := range f.CallsTo("GetTemplate") {
		if c.Params.Has("TemplateStage") {
			t.Errorf("GetTemplate asked for stage %s, want the default, the original", c.Params.Get("TemplateStage"))
		}
	}
}

// A deployed template is read as YAML or JSON; one that is empty or isn't an object is an empty template.
func TestGroupTemplates(t *testing.T) {
	for _, tt := range []struct {
		body, want string
	}{
		{"Resources:\n  Q:\n    Type: AWS::SQS::Queue\n    Properties:\n      Name: !Ref Other\n", `{"Resources":{"Q":{"Type":"AWS::SQS::Queue","Properties":{"Name":{"Ref":"Other"}}}}}`},
		{`{"Resources":{}}`, `{"Resources":{}}`},
		{"", `{}`},
		{"just a string", `{}`},
		{"- a list", `{}`},
	} {
		f, m, p := newFake(t)
		m.CreateStackSync(awsfake.StackSetup{Name: "S"})
		f.On("GetTemplate", awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{TemplateBody: aws.String(tt.body)}))
		groups, err := Group(t.Context(), p, []*Stack{localStack(t, "S", agnostic)}, nil)
		if err != nil {
			t.Fatalf("body %q: %v", tt.body, err)
		}
		if got, _ := cfntemplate.FormatJSON(groups[0].Deployed[0].Template, ""); string(got) != tt.want {
			t.Errorf("body %q: template = %s, want %s", tt.body, got, tt.want)
		}
	}

	f, m, p := newFake(t)
	m.CreateStackSync(awsfake.StackSetup{Name: "S"})
	f.On("GetTemplate", awsfake.QueryResponse("GetTemplate", &cloudformation.GetTemplateOutput{TemplateBody: aws.String("a: [")}))
	if _, err := Group(t.Context(), p, []*Stack{localStack(t, "S", agnostic)}, nil); err == nil {
		t.Error("Group() of a template that doesn't parse succeeded")
	}
}

// Detection reads with the base credentials, so it fails for an environment they aren't for, and any failure fails it (J.8-D5).
func TestGroupFailures(t *testing.T) {
	t.Run("another account", func(t *testing.T) {
		_, _, p := newFake(t)
		_, err := Group(t.Context(), p, []*Stack{localStack(t, "S", cloudassembly.MakeEnvironment("999999999999", region))}, nil)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "IncorrectDefaultCredentials" {
			t.Errorf("Group() error = %v, want IncorrectDefaultCredentials", err)
		}
	})
	t.Run("ListStacks", func(t *testing.T) {
		f, _, p := newFake(t)
		f.OnError("ListStacks", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		if _, err := Group(t.Context(), p, []*Stack{localStack(t, "S", agnostic)}, nil); err == nil {
			t.Error("Group() succeeded")
		}
	})
	t.Run("GetTemplate", func(t *testing.T) {
		f, m, p := newFake(t)
		m.CreateStackSync(awsfake.StackSetup{Name: "S"})
		f.OnError("GetTemplate", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>AccessDenied</Code><Message>not allowed</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		if _, err := Group(t.Context(), p, []*Stack{localStack(t, "S", agnostic)}, nil); err == nil {
			t.Error("Group() succeeded")
		}
	})
}

// MappingsByEnvironment finds the rename in upstream's diff test, actions/diff.test.ts:103: a deployed bucket under OldLogicalID, and the corpus's stack-with-bucket holding it as MyBucketF68F3FF0.
func TestMappingsByEnvironment(t *testing.T) {
	_, m, p := newFake(t)
	m.CreateStackSync(awsfake.StackSetup{Name: "Stack1", TemplateBody: `{"Resources":{"OldLogicalID":{"Type":"AWS::S3::Bucket","UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain","Metadata":{"aws:cdk:path":"Stack1/OldLogicalID/Resource"}}}}`})
	local := []*Stack{{Env: agnostic, Name: "Stack1", Template: template(t, string(fixtures.ReadFile(t, "stack-with-bucket/cdk.out/Stack1.template.json")))}}

	got, err := MappingsByEnvironment(t.Context(), p, local, true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"Stack1.OldLogicalID": "Stack1.MyBucketF68F3FF0"}
	if len(got) != 1 || got[0].Env != cloudassembly.MakeEnvironment(account, region) || !maps.Equal(got[0].Mappings, want) {
		t.Errorf("MappingsByEnvironment() = %+v, want the resolved environment with %v", got, want)
	}

	// The bucket's CDK metadata resource has no digest, so nothing else differs, and without ignoring modifications the move is still found.
	if got, err := MappingsByEnvironment(t.Context(), p, local, false); err != nil || len(got) != 1 || !maps.Equal(got[0].Mappings, want) {
		t.Errorf("MappingsByEnvironment() without ignoring modifications = %+v, %v", got, err)
	}

	local[0].Template = template(t, `{"Resources":{"MyBucketF68F3FF0":{"Type":"AWS::S3::Bucket","UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain","Metadata":{"aws:cdk:path":"Stack1/MyBucket/Resource"}},"Added":{"Type":"AWS::SQS::Queue"}}}`)
	if _, err := MappingsByEnvironment(t.Context(), p, local, false); err == nil {
		t.Error("MappingsByEnvironment() of an addition without ignoring modifications succeeded")
	}
	got, err = MappingsByEnvironment(t.Context(), p, local, true)
	if err != nil || len(got) != 1 || !maps.Equal(got[0].Mappings, want) {
		t.Errorf("MappingsByEnvironment() of a move beside an addition = %+v, %v", got, err)
	}
}
