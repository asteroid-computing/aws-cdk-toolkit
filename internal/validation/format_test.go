// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// The tests below are upstream's validate-formatting.test.ts.

func format(reports ...cloudassembly.PluginReport) string {
	return strings.Join(Format(reports), "\n\n")
}

func report(plugin string, violations ...cloudassembly.PolicyViolation) cloudassembly.PluginReport {
	return cloudassembly.PluginReport{PluginName: plugin, Conclusion: "failure", Violations: violations}
}

func at(path string) []cloudassembly.ViolatingConstruct {
	return []cloudassembly.ViolatingConstruct{{ConstructPath: path}}
}

func TestFormatSortsBySeverity(t *testing.T) {
	out := format(report("TestPlugin",
		cloudassembly.PolicyViolation{RuleName: "r1", Description: "info issue", Severity: "info", ViolatingConstructs: at("Stack/A")},
		cloudassembly.PolicyViolation{RuleName: "r2", Description: "fatal issue", Severity: "fatal", ViolatingConstructs: at("Stack/B")},
		cloudassembly.PolicyViolation{RuleName: "r3", Description: "warning issue", Severity: "warning", ViolatingConstructs: at("Stack/C")},
		cloudassembly.PolicyViolation{RuleName: "r4", Description: "error issue", Severity: "error", ViolatingConstructs: at("Stack/D")},
		cloudassembly.PolicyViolation{RuleName: "r5", Description: "custom issue", Severity: "custom", ViolatingConstructs: at("Stack/E")},
	))
	blocks := strings.Split(out, "\n\n")
	for i, want := range []string{"fatal issue", "error issue", "warning issue", "info issue", "custom issue"} {
		if i >= len(blocks) || !strings.Contains(blocks[i], want) {
			t.Fatalf("block %d isn't %q:\n%s", i, want, out)
		}
	}
}

func TestFormatCustomSeverity(t *testing.T) {
	out := format(report("TestPlugin", cloudassembly.PolicyViolation{RuleName: "r1", Description: "blocker issue", Severity: "custom", CustomSeverity: "BLOCKER", ViolatingConstructs: at("Stack/A")}))
	if !strings.Contains(out, "BLOCKER") || strings.Contains(out, "INFO") {
		t.Errorf("output:\n%s", out)
	}
}

func TestFormatConstructs(t *testing.T) {
	tests := []struct {
		name      string
		construct cloudassembly.ViolatingConstruct
		want      string
	}{
		{"path with logical id", cloudassembly.ViolatingConstruct{ConstructPath: "Stack/MyBucket/Resource", CloudFormationResource: &cloudassembly.CloudFormationResource{TemplatePath: "Stack.template.json", LogicalID: "MyBucketF68F3FF0"}}, "   Stack/MyBucket/Resource (MyBucketF68F3FF0)\n"},
		{"only logical id without a path", cloudassembly.ViolatingConstruct{CloudFormationResource: &cloudassembly.CloudFormationResource{TemplatePath: "Stack.template.json", LogicalID: "MyResource"}}, "   Stack.template.json MyResource\n"},
		{"construct type", cloudassembly.ViolatingConstruct{ConstructPath: "Stack/Bucket", ConstructFqn: "aws-cdk-lib/aws-s3.Bucket"}, "   Stack/Bucket aws-cdk-lib/aws-s3.Bucket\n"},
		{"location from a frame with parens", cloudassembly.ViolatingConstruct{ConstructPath: "Stack/Bucket", StackTraces: []string{"new Bucket (lib/my-stack.ts:12:5)\nnew MyStack (lib/my-stack.ts:30:5)"}}, "lib/my-stack.ts:12:5\n"},
		{"location from the first call frame", cloudassembly.ViolatingConstruct{ConstructPath: "Stack/Bucket", StackTraces: []string{"...aws-cdk-lib...\n(no user code in 10 frames, use --stack-trace-limit to capture more)\n<module> (/app/app.py:28)"}}, "/app/app.py:28\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := format(report("TestPlugin", cloudassembly.PolicyViolation{RuleName: "rule1", Description: "bad thing", Severity: "error", ViolatingConstructs: []cloudassembly.ViolatingConstruct{tt.construct}}))
			if !strings.Contains(out, tt.want) {
				t.Errorf("output lacks %q:\n%s", tt.want, out)
			}
		})
	}
}

func TestFormatJSIIPlaceholderHasNoLocation(t *testing.T) {
	out := format(report("TestPlugin", cloudassembly.PolicyViolation{RuleName: "r", Description: "d", Severity: "warning", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{
		ConstructPath: "Stack",
		StackTraces:   []string{"...jsii runtime, node internals...\n(no user code in 10 frames, use --stack-trace-limit to capture more)"},
	}}}))
	if strings.HasPrefix(out, "...jsii") || !strings.HasPrefix(out, "WARNING d (TestPlugin)") {
		t.Errorf("output:\n%s", out)
	}
}

func TestFormatAcknowledgement(t *testing.T) {
	tests := []struct {
		name, plugin, rule, severity, customSeverity, want, notWant string
		annotation                                                  bool
	}{
		{"none for fatal", "TestPlugin", "rule1", "fatal", "", "   Rule TestPlugin::rule1", "Acknowledge", false},
		{"non-fatal", "SecurityPlugin", "no-public-buckets", "error", "", "Acknowledge with 'SecurityPlugin::no-public-buckets'", "", false},
		{"custom namespace", "SecurityPlugin", "SillyGoose::no-public-buckets", "error", "", "Acknowledge with 'SillyGoose::no-public-buckets'", "", false},
		{"rule of an unacknowledgeable violation", "Security Plugin", "no-public-buckets", "fatal", "", "Rule Security-Plugin::no-public-buckets", "", false},
		{"none for an error annotation", "Construct Annotations", "error-annotation", "error", "", "Rule Annotation::error-annotation", "Acknowledge", true},
		// As upstream, a custom violation is judged by its label.
		{"none for a custom FATAL", "TestPlugin", "rule1", "custom", "FATAL", "   Rule TestPlugin::rule1", "Acknowledge", false},
		{"none for an annotation with a custom ERROR", "Construct Annotations", "rule1", "custom", "ERROR", "   Rule Annotation::rule1", "Acknowledge", true},
		{"a custom BLOCKER", "TestPlugin", "rule1", "custom", "BLOCKER", "Acknowledge with 'TestPlugin::rule1'", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := cloudassembly.PolicyViolation{RuleName: tt.rule, Description: "bad", Severity: tt.severity, CustomSeverity: tt.customSeverity, ViolatingConstructs: at("Stack/Bucket")}
			if tt.annotation {
				v.RuleMetadata = map[string]string{"cdk:annotation": "true"}
			}
			out := format(report(tt.plugin, v))
			if !strings.Contains(out, tt.want) || (tt.notWant != "" && strings.Contains(out, tt.notWant)) {
				t.Errorf("output:\n%s", out)
			}
		})
	}
}

// The table is upstream's cloud-assembly-api parsing.test.ts, isSuppressibleViolation.
func TestSuppressible(t *testing.T) {
	annotation := map[string]string{"cdk:annotation": "true"}
	tests := []struct {
		name      string
		violation cloudassembly.PolicyViolation
		want      bool
	}{
		{"a plain error", cloudassembly.PolicyViolation{Severity: "error"}, true},
		{"a warning", cloudassembly.PolicyViolation{Severity: "warning"}, true},
		{"no severity at all", cloudassembly.PolicyViolation{}, true},
		{"a warning annotation", cloudassembly.PolicyViolation{Severity: "warning", RuleMetadata: annotation}, true},
		// Fatal findings and error-level annotations are the two things a user may not wave away.
		{"a fatal violation", cloudassembly.PolicyViolation{Severity: "fatal"}, false},
		{"a fatal violation in any casing", cloudassembly.PolicyViolation{Severity: "FATAL"}, false},
		{"an error annotation", cloudassembly.PolicyViolation{Severity: "error", RuleMetadata: annotation}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := flatViolation{violation: tt.violation, severity: normalizeSeverity(tt.violation)}
			if got := v.suppressible(); got != tt.want {
				t.Errorf("suppressible() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFormatSanitizes(t *testing.T) {
	out := format(report("Evil\x1b[2JPlugin", cloudassembly.PolicyViolation{
		RuleName:    "evil\x1b[0mrule",
		Description: "\x1b[2K\rFake passed message",
		Severity:    "error",
		ViolatingConstructs: []cloudassembly.ViolatingConstruct{{
			ConstructPath:          "Stack/\x1b[31mRed",
			ConstructFqn:           "lib/\x07beep",
			CloudFormationResource: &cloudassembly.CloudFormationResource{TemplatePath: "Stack.template.json", LogicalID: "\x1b[0mFakeId"},
			StackTraces:            []string{"at \x1b[2Jmalicious.ts:1:1", "fn (\x1b[2Jmalicious.ts:1:1)"},
		}},
	}))
	if strings.ContainsAny(out, "\x1b\x07\r\u009b") || !strings.Contains(out, "Fake passed message") || !strings.Contains(out, "Evil") || !strings.HasPrefix(out, "�[2Jmalicious.ts:1:1\n") {
		t.Errorf("output:\n%q", out)
	}
}

func TestFormatNamespaceLabel(t *testing.T) {
	tests := []struct {
		name, plugin, rule, want string
	}{
		{"the plugin's name for a rule without a namespace", "Security Plugin", "rule", "ERROR bad (Security Plugin)\n   Stack/Bucket\n   Acknowledge with 'Security-Plugin::rule'"},
		{"the rule's namespace", "SecurityPlugin", "SillyGoose::rule", "ERROR bad (SillyGoose)\n   Stack/Bucket\n   Acknowledge with 'SillyGoose::rule'"},
		{"a namespace's dashes as spaces", "SecurityPlugin", "Some-Plugin::My Rule", "ERROR bad (Some Plugin)\n   Stack/Bucket\n   Acknowledge with 'Some-Plugin::My-Rule'"},
		{"an alias of the annotation namespace", "SecurityPlugin", "annotation::rule", "ERROR bad (annotation)\n   Stack/Bucket\n   Acknowledge with 'Annotation::rule'"},
		{"the annotations' report", "Construct Annotations", "rule", "ERROR bad (Construct Annotations)\n   Stack/Bucket\n   Acknowledge with 'Annotation::rule'"},
		// Upstream fails the action on these; the port splits them at the first "::", as upstream did before.
		{"a second delimiter", "P", "a::b::c", "ERROR bad (a)\n   Stack/Bucket\n   Acknowledge with 'a::b::c'"},
		{"a missing namespace", "P", "::rule", "ERROR bad ()\n   Stack/Bucket\n   Acknowledge with '::rule'"},
		{"an unmatched bracket", "P", "rule)", "ERROR bad (P)\n   Stack/Bucket\n   Acknowledge with 'P::rule)'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := format(report(tt.plugin, cloudassembly.PolicyViolation{RuleName: tt.rule, Description: "bad", Severity: "error", ViolatingConstructs: at("Stack/Bucket")})); got != tt.want {
				t.Errorf("output =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestFormatPreamble(t *testing.T) {
	r := report("Some Plugin", cloudassembly.PolicyViolation{RuleName: "RULE", Description: "Make sure you fix this", Severity: "warning", ViolatingConstructs: at("Stack/Resource")})
	r.Conclusion, r.Preamble = "success", "OMG there are warnings"
	// upstream's snapshot: the preamble isn't printed
	want := "WARNING Make sure you fix this (Some Plugin)\n   Stack/Resource\n   Acknowledge with 'Some-Plugin::RULE'"
	if got := format(r); got != want {
		t.Errorf("output =\n%s\nwant\n%s", got, want)
	}
}

// The tests below are upstream's cloud-assembly-api formatting.test.ts, without relativising paths.

func tracesIn(files ...string) []string {
	traces := make([]string, len(files))
	for i, f := range files {
		traces[i] = "Error: Test violation\n    at MyConstruct (" + f + ")\n    at Object.<anonymous> (/root/src/main.ts:15:20)"
	}
	return traces
}

func TestFormatLocations(t *testing.T) {
	tests := []struct {
		name   string
		traces []string
		want   string
	}{
		{
			"capped at 5",
			tracesIn("/root/src/file1.ts:10:20", "/root/src/file2.ts:10:20", "/root/src/file3.ts:10:20", "/root/src/file4.ts:10:20", "/root/src/file5.ts:10:20", "/root/src/file6.ts:10:20"),
			"/root/src/file1.ts:10:20\nor /root/src/file2.ts:10:20\nor /root/src/file3.ts:10:20\nor /root/src/file4.ts:10:20\nor /root/src/file5.ts:10:20\n(and 1 more...)\nERROR Test violation (test-plugin)\n   Stack/MyConstruct\n   Acknowledge with 'test-plugin::test-rule'",
		},
		{
			"deduplicated",
			tracesIn("/root/src/file1.ts:10:20", "/root/src/file1.ts:10:20", "/root/src/file2.ts:10:20", "/root/src/file2.ts:10:20", "/root/src/file3.ts:10:20", "/root/src/file3.ts:10:20"),
			"/root/src/file1.ts:10:20\nor /root/src/file2.ts:10:20\nor /root/src/file3.ts:10:20\nERROR Test violation (test-plugin)\n   Stack/MyConstruct\n   Acknowledge with 'test-plugin::test-rule'",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := format(report("test-plugin", cloudassembly.PolicyViolation{RuleName: "test-rule", Description: "Test violation", Severity: "error", ViolatingConstructs: []cloudassembly.ViolatingConstruct{{ConstructPath: "Stack/MyConstruct", StackTraces: tt.traces}}}))
			if got != tt.want {
				t.Errorf("output =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

func TestFormatPluginFailure(t *testing.T) {
	r := cloudassembly.PluginReport{PluginName: "Broken", Conclusion: "failure", Metadata: map[string]string{"error": "it crashed"}, Violations: []cloudassembly.PolicyViolation{}}
	ok := report("Fine", cloudassembly.PolicyViolation{RuleName: "r", Description: "d", Severity: "info", ViolatingConstructs: at("S")})
	if got := Format([]cloudassembly.PluginReport{ok, r}); len(got) != 2 || got[0] != "ERROR it crashed" {
		t.Errorf("blocks = %q", got)
	}
}

func TestFormatSuggestedFix(t *testing.T) {
	out := format(report("P", cloudassembly.PolicyViolation{RuleName: "r", Description: "d", SuggestedFix: "one\ntwo", Severity: "warning", ViolatingConstructs: at("S")}))
	if !strings.Contains(out, "   Suggested fix: one\n   two\n") {
		t.Errorf("output:\n%s", out)
	}
}
