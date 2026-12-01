// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/appsync"
	"github.com/aws/aws-sdk-go-v2/service/codebuild"
	codebuildtypes "github.com/aws/aws-sdk-go-v2/service/codebuild/types"
)

func TestAppSyncRoutes(t *testing.T) {
	f := New(t)
	for _, op := range []string{"UpdateResolver", "ListFunctions", "UpdateFunction", "StartSchemaCreation", "GetSchemaCreationStatus", "UpdateApiKey"} {
		f.On(op, `{}`)
	}
	client := appsync.NewFromConfig(f.ConfigFor("us-east-1"))
	ctx := t.Context()
	api := aws.String("api1")
	steps := []struct {
		op     string
		params map[string]string
		call   func() error
	}{
		{"UpdateResolver", map[string]string{"TypeName": "Query", "FieldName": "f"}, func() error {
			_, err := client.UpdateResolver(ctx, &appsync.UpdateResolverInput{ApiId: api, TypeName: aws.String("Query"), FieldName: aws.String("f")})
			return err
		}},
		{"ListFunctions", map[string]string{"nextToken": "t"}, func() error {
			_, err := client.ListFunctions(ctx, &appsync.ListFunctionsInput{ApiId: api, NextToken: aws.String("t")})
			return err
		}},
		{"UpdateFunction", map[string]string{"FunctionId": "fn1"}, func() error {
			_, err := client.UpdateFunction(ctx, &appsync.UpdateFunctionInput{ApiId: api, FunctionId: aws.String("fn1"), Name: aws.String("n"), DataSourceName: aws.String("d")})
			return err
		}},
		{"StartSchemaCreation", nil, func() error {
			_, err := client.StartSchemaCreation(ctx, &appsync.StartSchemaCreationInput{ApiId: api, Definition: []byte("type Query")})
			return err
		}},
		{"GetSchemaCreationStatus", nil, func() error {
			_, err := client.GetSchemaCreationStatus(ctx, &appsync.GetSchemaCreationStatusInput{ApiId: api})
			return err
		}},
		{"UpdateApiKey", map[string]string{"Id": "key1"}, func() error {
			_, err := client.UpdateApiKey(ctx, &appsync.UpdateApiKeyInput{ApiId: api, Id: aws.String("key1")})
			return err
		}},
	}
	for _, s := range steps {
		if err := s.call(); err != nil {
			t.Fatalf("%s: %v", s.op, err)
		}
		calls := f.CallsTo(s.op)
		if len(calls) != 1 {
			t.Fatalf("calls = %+v, want one %s", f.Calls(), s.op)
		}
		WantParams(t, calls[0], map[string]string{"ApiId": "api1"})
		WantParams(t, calls[0], s.params)
	}
}

func TestRPCv2CBOR(t *testing.T) {
	f := New(t)
	f.On("UpdateProject", `{"project": {"name": "my-project", "concurrentBuildLimit": 2, "badge": {"badgeEnabled": false}}}`)
	client := codebuild.NewFromConfig(f.ConfigFor("us-east-1"))
	out, err := client.UpdateProject(t.Context(), &codebuild.UpdateProjectInput{Name: aws.String("my-project"), Source: &codebuildtypes.ProjectSource{Type: codebuildtypes.SourceTypeNoSource, Buildspec: aws.String("spec")}, ConcurrentBuildLimit: aws.Int32(-1)})
	if err != nil {
		t.Fatal(err)
	}
	// The answer, written as JSON, reaches the client as CBOR.
	if out.Project == nil || aws.ToString(out.Project.Name) != "my-project" || aws.ToInt32(out.Project.ConcurrentBuildLimit) != 2 {
		t.Errorf("UpdateProject = %+v, want the answer's project", out.Project)
	}
	// The call, sent as CBOR, is recorded as JSON.
	calls := f.CallsTo("UpdateProject")
	if len(calls) != 1 || calls[0].Body != `{"concurrentBuildLimit":-1,"name":"my-project","source":{"buildspec":"spec","type":"NO_SOURCE"}}` {
		t.Errorf("UpdateProject calls = %+v, want the call as JSON", calls)
	}
}
