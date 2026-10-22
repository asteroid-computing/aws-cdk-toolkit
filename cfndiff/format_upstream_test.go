// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test at the pinned commit, as EJ-7 and its amendment give them to J.5: format.test.ts, format-foreach.test.ts's isForEachKey and ForEachDiffFormatter tests and the text assertions of its integration tests, and iam/broadening.test.ts's "permissions diff can be printed".
// Each names its upstream test.

import (
	"strings"
	"testing"
)

// format.test.ts: "format value can handle partial json strings".
func TestFormatValueCanHandlePartialJSONStrings(t *testing.T) {
	v := template(t, `{"nice": "great", "partialJson": "{\"wow\": \"great"}`)
	got := (&formatter{color: true}).formatValue(v, true, red)
	if want := paint(true, `{"nice":"great","partialJson":"{\"wow\": \"great"}`, red); got != want {
		t.Errorf("formatValue = %q, want %q", got, want)
	}
}

// format-foreach.test.ts: isForEachKey "returns true for ForEach keys".
func TestIsForEachKeyTrue(t *testing.T) {
	for _, k := range []string{"Fn::ForEach::Env", "Fn::ForEach::Item", "Fn::ForEach::MyLoop"} {
		if !isForEachKey(k) {
			t.Errorf("isForEachKey(%q) = false", k)
		}
	}
}

// format-foreach.test.ts: isForEachKey "returns false for non-ForEach keys".
func TestIsForEachKeyFalse(t *testing.T) {
	for _, k := range []string{"MyBucket", "AWS::S3::Bucket", "Fn::GetAtt"} {
		if isForEachKey(k) {
			t.Errorf("isForEachKey(%q) = true", k)
		}
	}
}

// forEachValue is format-foreach.test.ts's forEachValue.
const forEachValue = `[["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "test-${Env}"}}}]`

// forEachLines returns the ForEach formatter's lines for a change between two values written as JSON, an empty string standing for a missing one.
func forEachLines(t *testing.T, key, old, new string) []string {
	t.Helper()
	r := &ResourceDifference{}
	if old != "" {
		r.Old, r.HasOld = parse(t, old), true
	}
	if new != "" {
		r.New, r.HasNew = parse(t, new), true
	}
	return (&formatter{}).forEach(key, r)
}

// someLine reports whether any line contains s.
func someLine(lines []string, s string) bool {
	for _, l := range lines {
		if strings.Contains(l, s) {
			return true
		}
	}
	return false
}

// format-foreach.test.ts: ForEachDiffFormatter "formats ForEach addition".
func TestForEachFormatsAddition(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Env", "", forEachValue)
	if len(lines) == 0 {
		t.Fatal("no lines")
	}
	for _, s := range []string{"[+]", "Fn::ForEach::Env", "2 resources"} {
		if !strings.Contains(lines[0], s) {
			t.Errorf("first line %q lacks %q", lines[0], s)
		}
	}
	for _, s := range []string{"Loop variable", "Env", "Collection", "AWS::S3::Bucket"} {
		if !someLine(lines, s) {
			t.Errorf("no line contains %q: %q", s, lines)
		}
	}
}

// format-foreach.test.ts: ForEachDiffFormatter "formats ForEach removal".
func TestForEachFormatsRemoval(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Env", forEachValue, "")
	if len(lines) == 0 {
		t.Fatal("no lines")
	}
	for _, s := range []string{"[-]", "Fn::ForEach::Env"} {
		if !strings.Contains(lines[0], s) {
			t.Errorf("first line %q lacks %q", lines[0], s)
		}
	}
}

// format-foreach.test.ts: ForEachDiffFormatter "formats ForEach update".
func TestForEachFormatsUpdate(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Env",
		`[["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "old-${Env}"}}}]`,
		`[["dev", "prod", "staging"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "new-${Env}"}}}]`)
	if len(lines) == 0 {
		t.Fatal("no lines")
	}
	for _, s := range []string{"[~]", "3 resources"} {
		if !strings.Contains(lines[0], s) {
			t.Errorf("first line %q lacks %q", lines[0], s)
		}
	}
}

// format-foreach.test.ts: ForEachDiffFormatter "handles dynamic collection".
func TestForEachHandlesDynamicCollection(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Env", "", `[{"Ref": "EnvList"}, {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]`)
	if !strings.Contains(lines[0], "dynamic count") {
		t.Errorf("first line %q lacks %q", lines[0], "dynamic count")
	}
}

// format-foreach.test.ts: ForEachDiffFormatter "truncates large collections".
func TestForEachTruncatesLargeCollections(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Item", "", `[["a", "b", "c", "d", "e", "f", "g"], {"Bucket${Item}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]`)
	if !someLine(lines, "+4 more") {
		t.Errorf("no line contains %q: %q", "+4 more", lines)
	}
}

// format-foreach.test.ts: ForEachDiffFormatter "handles malformed ForEach value gracefully".
func TestForEachHandlesMalformedValue(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Bad", "", `["only-one-element"]`)
	if len(lines) != 1 || !strings.Contains(lines[0], "unrecognized ForEach structure") {
		t.Errorf("lines = %q, want one saying the structure is unrecognized", lines)
	}
}

// format-foreach.test.ts: ForEachDiffFormatter "handles empty template object gracefully".
func TestForEachHandlesEmptyTemplateObject(t *testing.T) {
	lines := forEachLines(t, "Fn::ForEach::Empty", "", `[["a"], {}]`)
	if len(lines) != 1 || !strings.Contains(lines[0], "empty ForEach template") {
		t.Errorf("lines = %q, want one saying the template is empty", lines)
	}
}

// format-foreach.test.ts: integration "adding a ForEach resource produces diff output".
func TestForEachIntegrationAddition(t *testing.T) {
	out := formatText(t, `{"Resources": {}}`, `{"Resources": {"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "app-${Env}"}}}]}}`, FormatOptions{})
	for _, s := range []string{"Fn::ForEach::Env", "2 resources", "AWS::S3::Bucket"} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
}

// format-foreach.test.ts: integration "removing a ForEach resource produces diff output".
func TestForEachIntegrationRemoval(t *testing.T) {
	out := formatText(t, `{"Resources": {"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]}}`, `{"Resources": {}}`, FormatOptions{})
	for _, s := range []string{"Fn::ForEach::Env", "[-]"} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
}

// format-foreach.test.ts: integration "updating a ForEach resource produces diff output".
func TestForEachIntegrationUpdate(t *testing.T) {
	out := formatText(t,
		`{"Resources": {"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "old-${Env}"}}}]}}`,
		`{"Resources": {"Fn::ForEach::Env": [["dev", "staging", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "new-${Env}"}}}]}}`, FormatOptions{})
	for _, s := range []string{"[~]", "3 resources"} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
}

// format-foreach.test.ts: integration "unchanged ForEach resource produces no diff"; upstream asserts only the model, which J.2 ports, and here the text is empty too.
func TestForEachIntegrationUnchanged(t *testing.T) {
	tmpl := `{"Resources": {"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]}}`
	if out := formatText(t, tmpl, tmpl, FormatOptions{}); out != "" {
		t.Errorf("output = %q, want none", out)
	}
}

// format-foreach.test.ts: integration "ForEach alongside regular resources diffs correctly".
func TestForEachIntegrationAlongsideRegularResources(t *testing.T) {
	out := formatText(t, `{"Resources": {}}`, `{"Resources": {"MyBucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "solo"}}, "Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]}}`, FormatOptions{})
	for _, s := range []string{"MyBucket", "Fn::ForEach::Env"} {
		if !strings.Contains(out, s) {
			t.Errorf("output lacks %q:\n%s", s, out)
		}
	}
}

// iam/broadening.test.ts: "permissions diff can be printed"; upstream checks only that printing doesn't throw, at a width of 80 columns, which the port doesn't take (J.5-D5).
func TestPermissionsDiffCanBePrinted(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("QueuePolicy", cfnResource("AWS::SQS::QueuePolicy", `{"Queues": [{"Ref": "MyQueue"}], "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "sqs:SendMessage", "Resource": "*", "Principal": {"Service": "sns.amazonaws.com"}}`)+`}`)))
	var b strings.Builder
	if err := FormatSecurity(&b, d, FormatOptions{}); err != nil {
		t.Errorf("FormatSecurity: %v", err)
	}
}
