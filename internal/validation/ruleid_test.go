// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"regexp"
	"testing"
)

// The tests below are upstream's cloud-assembly-api parsing.test.ts.

func TestParseRuleID(t *testing.T) {
	tests := []struct {
		name, id string
		want     ruleID
	}{
		{"a bare id has no namespace", "MyRule", ruleID{rule: "MyRule"}},
		{"splits a namespace off on the first ::", "my-plugin::MyRule", ruleID{namespace: "my-plugin", hasNamespace: true, rule: "MyRule"}},
		{"normalizes spaces in the namespace to dashes", "My Plugin::MyRule", ruleID{namespace: "My-Plugin", hasNamespace: true, rule: "MyRule"}},
		{"ignores :: nested inside brackets", "[cdk::nag]", ruleID{rule: "[cdk::nag]"}},
		{"ignores :: nested inside brackets of the rule", "plugin::Rule[a::b]", ruleID{namespace: "plugin", hasNamespace: true, rule: "Rule[a::b]"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := parseRuleID(tt.id); err != nil || got != tt.want {
				t.Errorf("parseRuleID(%q) = %+v, %v, want %+v", tt.id, got, err, tt.want)
			}
		})
	}
}

func TestParseRuleIDRejects(t *testing.T) {
	tests := []struct {
		name, id string
		message  *regexp.Regexp
	}{
		{"a second delimiter", "a::b::c", regexp.MustCompile(`delimiter is reserved`)},
		{"a missing plugin name", "::MyRule", regexp.MustCompile(`Missing plugin name`)},
		{"an unmatched closing brace", "MyRule]", regexp.MustCompile(`Unmatched closing brace`)},
		{"a mismatched closing brace", "MyRule[a)", regexp.MustCompile(`Mismatched closing brace`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseRuleID(tt.id); err == nil || !tt.message.MatchString(err.Error()) {
				t.Errorf("parseRuleID(%q) error = %v, want one matching %s", tt.id, err, tt.message)
			}
		})
	}
}

func TestParseRuleIDLeniently(t *testing.T) {
	tests := []struct {
		id   string
		want ruleID
	}{
		{"a::b::c", ruleID{namespace: "a", hasNamespace: true, rule: "b::c"}},
		{"::MyRule", ruleID{hasNamespace: true, rule: "MyRule"}},
		{"My Plugin::MyRule]", ruleID{namespace: "My-Plugin", hasNamespace: true, rule: "MyRule]"}},
		{"MyRule[a)", ruleID{rule: "MyRule[a)"}},
		{"my-plugin::MyRule", ruleID{namespace: "my-plugin", hasNamespace: true, rule: "MyRule"}},
	}
	for _, tt := range tests {
		if got := parseRuleIDLeniently(tt.id); got != tt.want {
			t.Errorf("parseRuleIDLeniently(%q) = %+v, want %+v", tt.id, got, tt.want)
		}
	}
}

func TestNormalizeRuleID(t *testing.T) {
	const defaultNamespace = "fallback-plugin"
	tests := []struct {
		name, id, want string
	}{
		{"qualifies a bare id with the default namespace", "MyRule", "fallback-plugin::MyRule"},
		{"keeps an explicit namespace", "other-plugin::MyRule", "other-plugin::MyRule"},
		{"replaces spaces on both sides of the delimiter", "My Plugin::My Rule", "My-Plugin::My-Rule"},
		{"folds the annotation alias onto the canonical annotation namespace", "annotation::MyRule", "Annotation::MyRule"},
		{"folds the Construct-Annotations alias onto the canonical annotation namespace", "Construct-Annotations::MyRule", "Annotation::MyRule"},
		{"folds the Construct Annotations alias onto the canonical annotation namespace", "Construct Annotations::MyRule", "Annotation::MyRule"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			id, err := parseRuleID(tt.id)
			if err != nil {
				t.Fatal(err)
			}
			if got := id.normalize(defaultNamespace); got != tt.want {
				t.Errorf("normalize(%q) = %q, want %q", tt.id, got, tt.want)
			}
		})
	}
	t.Run("defaults to the annotation namespace for annotations", func(t *testing.T) {
		for id, want := range map[string]string{"MyRule": "Annotation::MyRule", "p::MyRule": "p::MyRule"} {
			if got := parseRuleIDLeniently(id).normalize(annotationNamespace); got != want {
				t.Errorf("normalize(%q) = %q, want %q", id, got, want)
			}
		}
	})
}

func TestNamespaces(t *testing.T) {
	if got := namespaceFromPluginName(constructAnnotations); got != annotationNamespace || annotationNamespace != "Annotation" {
		t.Errorf("namespaceFromPluginName(%q) = %q, want %q", constructAnnotations, got, "Annotation")
	}
	if got := pluginNameFromNamespace(namespaceFromPluginName("My Plugin")); got != "My Plugin" {
		t.Errorf("a plugin name round-trips as %q", got)
	}
}
