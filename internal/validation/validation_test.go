// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func load(t *testing.T, dir string) *cloudassembly.Assembly {
	t.Helper()
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func loadFixture(t *testing.T, name string) *cloudassembly.Assembly {
	t.Helper()
	return load(t, fixtures.CloudAssembly(t, name))
}

// writeAssembly writes an assembly with one stack, Stack1, whose metadata and validation report are given as JSON; an empty report means none.
func writeAssembly(t *testing.T, metadata, report string) *cloudassembly.Assembly {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Stack1.template.json", `{"Resources": {}}`)
	if metadata == "" {
		metadata = "{}"
	}
	write("manifest.json", `{"version": "54.0.0", "artifacts": {"Stack1": {"type": "aws:cloudformation:stack", "environment": "aws://unknown-account/unknown-region", "properties": {"templateFile": "Stack1.template.json"}, "metadata": `+metadata+`}}}`)
	if report != "" {
		write(cloudassembly.ValidationReportFile, report)
	}
	return load(t, dir)
}

func check(t *testing.T, a *cloudassembly.Assembly, failAt FailAt) (*toolkittest.Recorder, error) {
	t.Helper()
	rec := &toolkittest.Recorder{}
	err := Check(t.Context(), iohelper.New(rec, iohost.ActionSynth), a, a.StacksRecursively(), failAt)
	return rec, err
}

func TestCheckFixture(t *testing.T) {
	a := loadFixture(t, "stack-with-validation-report")
	rec, err := check(t, a, FailAtError)
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindAssembly || e.Code != "AssemblyError" || e.SynthesisCode != "AnnotationErrors" || e.Msg != "synthesis finished with errors" {
		t.Fatalf("err = %#v", err)
	}
	if se, ok := errors.AsType[*cloudassembly.StacksError](err); !ok || len(se.Stacks) != 1 || se.Stacks[0].ID != "Stack1" {
		t.Errorf("cause = %v, want the stacks checked", errors.Unwrap(err))
	}
	if err.Error() != "synthesis finished with errors: in stack Stack1" {
		t.Errorf("Error() = %q", err.Error())
	}

	msgs := rec.WithCode(iohost.ToolkitE9600.ID)
	if len(msgs) != 1 {
		t.Fatalf("%d E9600 messages, want 1", len(msgs))
	}
	data, _ := iohost.ToolkitE9600.Data(msgs[0])
	if data.Conclusion != "failure" || len(data.PluginReports) != 2 || msgs[0].Level != iohost.LevelError {
		t.Errorf("E9600 = %+v, data %+v", msgs[0], data)
	}
	want := "lib/my-stack.ts:12:5\n" +
		"ERROR S3 Buckets must not be publicly accessible (TestPlugin)\n" +
		"   Stack1/MyBucket/Resource (MyBucketF68F3FF0) aws-cdk-lib/aws-s3.Bucket\n" +
		"   Suggested fix: Set PublicAccessBlockConfiguration on the bucket\n" +
		"   Acknowledge with 'TestPlugin::no-public-buckets'"
	if msgs[0].Text != want {
		t.Errorf("text =\n%s\nwant\n%s", msgs[0].Text, want)
	}
}

func TestCheckFailAt(t *testing.T) {
	warning := `{"/Stack1": [{"type": "aws:cdk:warning", "data": "careful [ack: my-ack]"}]}`
	errorAnn := `{"/Stack1": [{"type": "aws:cdk:error", "data": "broken (ns::id)"}]}`
	tests := []struct {
		name, metadata string
		failAt         FailAt
		wantCode       string // empty means no failure
	}{
		{"error fails at error", errorAnn, FailAtError, "AnnotationErrors"},
		{"error fails at warn", errorAnn, FailAtWarning, "StrictAnnotationWarnings"},
		{"error passes at none", errorAnn, FailAtNone, ""},
		{"warning passes at error", warning, FailAtError, ""},
		{"warning fails at warn", warning, FailAtWarning, "StrictAnnotationWarnings"},
		{"nothing passes at warn", "", FailAtWarning, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec, err := check(t, writeAssembly(t, tt.metadata, ""), tt.failAt)
			e, _ := errors.AsType[*cdkerr.Error](err)
			switch {
			case tt.wantCode == "" && err != nil:
				t.Errorf("err = %v, want none", err)
			case tt.wantCode != "" && (e == nil || e.SynthesisCode != tt.wantCode):
				t.Errorf("err = %v, want SynthesisCode %s", err, tt.wantCode)
			}
			if tt.metadata == "" && len(rec.Messages()) != 0 {
				t.Errorf("messages sent with nothing to report: %v", rec.Messages())
			}
		})
	}
}

func TestAnnotationReport(t *testing.T) {
	a := writeAssembly(t, `{
		"/Stack1": [{"type": "aws:cdk:warning", "data": "Use a newer runtime [ack: aws-lambda:runtime]"}, {"type": "aws:cdk:info", "data": "fyi"}],
		"/Stack1/A": [{"type": "aws:cdk:error", "data": "It is broken (aws-cdk-lib::broken)"}, {"type": "aws:cdk:warning", "data": "Use a newer runtime [ack: aws-lambda:runtime]"}],
		"/Stack1/B": [{"type": "aws:cdk:error", "data": {"not": "a string"}}]
	}`, "")
	r := annotationReport(a.Stacks())
	if r.PluginName != "Construct Annotations" || r.Conclusion != "failure" {
		t.Errorf("report = %+v", r)
	}
	var got []string
	for _, v := range r.Violations {
		var paths []string
		for _, c := range v.ViolatingConstructs {
			paths = append(paths, c.ConstructPath)
		}
		got = append(got, v.Severity+" "+v.RuleName+" "+v.Description+" @ "+strings.Join(paths, ","))
		if v.RuleMetadata["cdk:annotation"] != "true" {
			t.Errorf("%s lacks cdk:annotation", v.RuleName)
		}
	}
	want := []string{
		"warning aws-lambda:runtime Use a newer runtime @ Stack1,Stack1/A",
		"info info-annotation fyi @ Stack1",
		"error aws-cdk-lib::broken It is broken @ Stack1/A",
		`error error-annotation {"not":"a string"} @ Stack1/B`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("violations =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The test below is upstream's cloud-assembly-api loading.test.ts, "extracts the rule name from %s".
func TestAnnotationReportRuleName(t *testing.T) {
	tests := []struct{ name, level, message, wantRule, wantDescription string }{
		{"an [ack: id] tag in a warning", "warning", "be careful [ack: my-rule]", "my-rule", "be careful"},
		{"an [ack: id::with::double::colons] tag in a warning", "warning", "be careful [ack: id::with::double::colons]", "id_with_double_colons", "be careful"},
		{"an Annotation:: tag in a warning", "warning", "be careful [ack: Annotation::woop]", "Annotation::woop", "be careful"},
		{"a trailing (ns::id) in an error", "error", "very bad (ns::my-rule)", "ns::my-rule", "very bad"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.message)
			if err != nil {
				t.Fatal(err)
			}
			a := writeAssembly(t, `{"/Stack1/B": [{"type": "aws:cdk:`+tt.level+`", "data": `+string(data)+`}]}`, "")
			vs := annotationReport(a.Stacks()).Violations
			if len(vs) != 1 || vs[0].RuleName != tt.wantRule || vs[0].Description != tt.wantDescription {
				t.Errorf("violations = %+v, want one with rule %q and description %q", vs, tt.wantRule, tt.wantDescription)
			}
		})
	}
}

// The tests below are upstream's cloud-assembly-api loading.test.ts, "stack traces".
func TestAnnotationReportStackTraces(t *testing.T) {
	traces := func(a *cloudassembly.Assembly) [][]string {
		var out [][]string
		for _, v := range annotationReport(a.Stacks()).Violations {
			for _, c := range v.ViolatingConstructs {
				out = append(out, c.StackTraces)
			}
		}
		return out
	}
	t.Run("renders the recorded trace as JustMyCode", func(t *testing.T) {
		// A trace as the constructs library records it: the user's own frame below the library frames that led to it.
		a := writeAssembly(t, `{"/Stack1/Bucket": [{"type": "aws:cdk:warning", "data": "meh", "trace": [
			"new Bucket (/home/dev/app/node_modules/aws-cdk-lib/aws-s3/lib/bucket.js:1:2)",
			"new Bucket2 (/home/dev/app/node_modules/aws-cdk-lib/core/lib/prop-injectable.js:1:726)",
			"new MyStack (/home/dev/app/lib/my-stack.ts:12:5)"
		]}]}`, "")
		want := [][]string{{"    ...new Bucket2 in aws-cdk-lib...\n    at new MyStack (/home/dev/app/lib/my-stack.ts:12:5)"}}
		if got := traces(a); !reflect.DeepEqual(got, want) {
			t.Errorf("stack traces = %q, want %q", got, want)
		}
	})
	t.Run("is empty when the annotation carries no trace", func(t *testing.T) {
		a := writeAssembly(t, `{"/Stack1/Bucket": [{"type": "aws:cdk:warning", "data": "meh"}]}`, "")
		got := traces(a)
		if len(got) != 1 || got[0] == nil || len(got[0]) != 0 {
			t.Errorf("stack traces = %#v, want one empty list", got)
		}
		// The payload carries the empty list, as upstream's does.
		b, err := json.Marshal(annotationReport(a.Stacks()).Violations[0].ViolatingConstructs[0])
		if err != nil || !strings.Contains(string(b), `"stackTraces":[]`) {
			t.Errorf("construct = %s, %v, want an empty stackTraces", b, err)
		}
	})
	t.Run("an empty recorded trace is rendered, as upstream's is", func(t *testing.T) {
		a := writeAssembly(t, `{"/Stack1/Bucket": [{"type": "aws:cdk:warning", "data": "meh", "trace": []}]}`, "")
		want := [][]string{{"    (no user code in 10 frames, use --stack-trace-limit to capture more)"}}
		if got := traces(a); !reflect.DeepEqual(got, want) {
			t.Errorf("stack traces = %q, want %q", got, want)
		}
	})
	t.Run("each grouped construct keeps its own trace", func(t *testing.T) {
		a := writeAssembly(t, `{
			"/Stack1/A": [{"type": "aws:cdk:warning", "data": "same message", "trace": ["new MyStack (/home/dev/app/lib/a.ts:1:1)"]}],
			"/Stack1/B": [{"type": "aws:cdk:warning", "data": "same message", "trace": ["new MyStack (/home/dev/app/lib/b.ts:2:2)"]}]
		}`, "")
		want := [][]string{{"    at new MyStack (/home/dev/app/lib/a.ts:1:1)"}, {"    at new MyStack (/home/dev/app/lib/b.ts:2:2)"}}
		if got := traces(a); !reflect.DeepEqual(got, want) {
			t.Errorf("stack traces = %q, want %q", got, want)
		}
	})
	t.Run("gives the report its source locations", func(t *testing.T) {
		a := writeAssembly(t, `{"/Stack1/Bucket": [{"type": "aws:cdk:error", "data": "broken", "trace": [
			"new Bucket (/home/dev/app/node_modules/aws-cdk-lib/aws-s3/lib/bucket.js:1:2)",
			"new MyStack (/home/dev/app/lib/my-stack.ts:12:5)"
		]}]}`, "")
		want := "/home/dev/app/lib/my-stack.ts:12:5\nERROR broken (Construct Annotations)\n   Stack1/Bucket\n   Rule Annotation::error-annotation"
		if got := strings.Join(Format([]cloudassembly.PluginReport{annotationReport(a.Stacks())}), "\n\n"); got != want {
			t.Errorf("text =\n%s\nwant\n%s", got, want)
		}
	})
}

func TestReport(t *testing.T) {
	t.Run("annotations already in the report aren't added again", func(t *testing.T) {
		a := loadFixture(t, "stack-with-validation-report")
		reports, err := Report(a, a.Stacks())
		if err != nil {
			t.Fatal(err)
		}
		if len(reports) != 2 || reports[1].PluginName != "Construct Annotations" || len(reports[1].Violations) != 0 {
			t.Errorf("reports = %+v", reports)
		}
	})
	t.Run("several plugins", func(t *testing.T) {
		a := loadFixture(t, "stack-with-multi-plugin-validation")
		reports, err := Report(a, a.Stacks())
		if err != nil {
			t.Fatal(err)
		}
		if len(reports) != 2 || reports[0].PluginName != "SecurityPlugin" || Conclusion(reports) != "failure" {
			t.Errorf("reports = %+v", reports)
		}
	})
	t.Run("no title", func(t *testing.T) {
		a := loadFixture(t, "stack-with-no-title-validation")
		reports, err := Report(a, a.Stacks())
		if err != nil || len(reports) != 1 || reports[0].Violations[0].RuleName != "no-public-buckets" {
			t.Errorf("reports = %+v, %v", reports, err)
		}
	})
	t.Run("passing", func(t *testing.T) {
		a := loadFixture(t, "stack-with-passing-validation")
		reports, err := Report(a, a.Stacks())
		if err != nil || Conclusion(reports) != "success" {
			t.Errorf("reports = %+v, %v", reports, err)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		a := loadFixture(t, "stack-with-malformed-validation-report")
		if _, err := Report(a, a.Stacks()); !errors.Is(err, cdkerr.ErrAssembly) {
			t.Errorf("err = %v, want an assembly error", err)
		}
	})
	t.Run("a stack nested in a construct", func(t *testing.T) {
		a := loadFixture(t, "stack-with-nested-validation-report")
		reports, err := Report(a, a.Stacks())
		if err != nil {
			t.Fatal(err)
		}
		if Conclusion(reports) != "failure" || reports[0].Violations[0].ViolatingConstructs[0].ConstructPath != "myGroup/MyStack/MyBucket/Resource" {
			t.Errorf("reports = %+v", reports)
		}
		if strings.Contains(strings.Join(Format(reports), "\n"), "jsii runtime") {
			t.Error("the jsii placeholder stack trace is shown as a location")
		}
	})
}

func TestFilterReport(t *testing.T) {
	r := cloudassembly.PluginReport{
		PluginName: "P",
		Conclusion: "failure",
		Violations: []cloudassembly.PolicyViolation{
			{RuleName: "in", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "myGroup/MyStack/Bucket"}, {ConstructPath: "Other/Bucket"}}},
			{RuleName: "out", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "myGroupX/Bucket"}, {ConstructPath: "myGroup"}}},
			{RuleName: "no path", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: ""}}},
			{RuleName: "no constructs", ViolatingConstructs: []cloudassembly.ViolatingConstruct{}},
		},
	}
	got := filterReport(r, []string{"myGroup/MyStack"})
	var names []string
	for _, v := range got.Violations {
		names = append(names, v.RuleName)
	}
	if strings.Join(names, ",") != "in,no path,no constructs" || len(got.Violations[0].ViolatingConstructs) != 1 || got.Conclusion != "failure" {
		t.Errorf("filtered = %+v", got)
	}
	if got := filterReport(r, []string{"Nowhere"}); got.Conclusion != "failure" || len(got.Violations) != 2 {
		t.Errorf("violations without placeable constructs are kept: %+v", got)
	}
	r.Violations = r.Violations[:2]
	if got := filterReport(r, []string{"Nowhere"}); got.Conclusion != "success" || len(got.Violations) != 0 {
		t.Errorf("a report with nothing left is a success: %+v", got)
	}
}

func TestCheckDeduplicatesStacks(t *testing.T) {
	a := writeAssembly(t, `{"/Stack1": [{"type": "aws:cdk:error", "data": "broken"}]}`, "")
	rec := &toolkittest.Recorder{}
	s := a.Stacks()[0]
	Check(t.Context(), iohelper.New(rec, iohost.ActionSynth), a, []*cloudassembly.Stack{s, s}, FailAtNone)
	data, _ := iohost.ToolkitE9600.Data(rec.WithCode(iohost.ToolkitE9600.ID)[0])
	if n := len(data.PluginReports[0].Violations[0].ViolatingConstructs); n != 1 {
		t.Errorf("the annotation is reported %d times, want once", n)
	}
}
