// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

func TestResourceIdentifierSummaries(t *testing.T) {
	debugs := func(msgs []iohost.Message) []string {
		var out []string
		for _, m := range msgs {
			if m.Level == iohost.LevelDebug {
				out = append(out, m.Text)
			}
		}
		return out
	}
	t.Run("a body's summaries", func(t *testing.T) {
		f := awsfake.New(t)
		awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
		io, rec := testHelper()
		got, err := ResourceIdentifierSummaries(t.Context(), client(f), io, TemplateBody{Body: `{"Resources":{"B":{"Type":"AWS::S3::Bucket"}}}`})
		if err != nil || len(got) != 1 || aws.ToString(got[0].ResourceType) != "AWS::S3::Bucket" || !slices.Equal(got[0].ResourceIdentifiers, []string{"BucketName"}) {
			t.Errorf("ResourceIdentifierSummaries() = %+v, %v; want the bucket's", got, err)
		}
		awsfake.WantParams(t, f.CallsTo("GetTemplateSummary")[0], map[string]string{"TemplateBody": `{"Resources":{"B":{"Type":"AWS::S3::Bucket"}}}`, "TemplateURL": ""})
		if d := debugs(rec.Messages()); len(d) != 0 {
			t.Errorf("debug messages %q, want none", d)
		}
	})
	t.Run("a URL, and a response without summaries", func(t *testing.T) {
		f := awsfake.New(t)
		f.On("GetTemplateSummary", `<GetTemplateSummaryResponse><GetTemplateSummaryResult></GetTemplateSummaryResult></GetTemplateSummaryResponse>`)
		io, rec := testHelper()
		got, err := ResourceIdentifierSummaries(t.Context(), client(f), io, TemplateBody{URL: "https://example.com/t.yml"})
		if err != nil || got != nil {
			t.Errorf("ResourceIdentifierSummaries() = %+v, %v; want none", got, err)
		}
		awsfake.WantParams(t, f.CallsTo("GetTemplateSummary")[0], map[string]string{"TemplateURL": "https://example.com/t.yml", "TemplateBody": ""})
		if d := debugs(rec.Messages()); !slices.Equal(d, []string{`GetTemplateSummary API call did not return "ResourceIdentifierSummaries"`}) {
			t.Errorf("debug messages %q, want the missing summaries'", d)
		}
	})
	t.Run("an error", func(t *testing.T) {
		f := awsfake.New(t)
		f.OnError("GetTemplateSummary", 400, `<ErrorResponse><Error><Type>Sender</Type><Code>ValidationError</Code><Message>bad template</Message></Error><RequestId>1</RequestId></ErrorResponse>`)
		io, _ := testHelper()
		if _, err := ResourceIdentifierSummaries(t.Context(), client(f), io, TemplateBody{Body: "x"}); err == nil {
			t.Error("ResourceIdentifierSummaries() succeeded, want the error")
		}
	})
}
