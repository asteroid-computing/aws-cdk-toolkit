// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package spec

import (
	"strings"
	"testing"
)

func TestLookup(t *testing.T) {
	tests := []struct {
		cfnType  string
		scrutiny ResourceScrutiny
		props    map[string]Property
	}{
		// diff-template.test.ts expects changing a bucket's name to replace it.
		{"AWS::S3::Bucket", "", map[string]Property{"BucketName": {Replacement: ReplacementYes}, "VersioningConfiguration": {}}},
		{"AWS::SQS::Queue", "", map[string]Property{"ReceiveMessageWaitTimeSeconds": {}, "FifoQueue": {Replacement: ReplacementYes}}},
		// The security-group and IAM scrutiny that detect-changes.test.ts and iam-changes rely on.
		{"AWS::EC2::SecurityGroup", "", map[string]Property{"SecurityGroupIngress": {Scrutiny: PropertyIngressRules}, "SecurityGroupEgress": {Scrutiny: PropertyEgressRules}}},
		{"AWS::EC2::SecurityGroupIngress", ResourceIngressRuleResource, nil},
		{"AWS::EC2::SecurityGroupEgress", ResourceEgressRuleResource, nil},
		{"AWS::IAM::Policy", ResourceIdentityPolicyResource, nil},
		{"AWS::IAM::Role", "", map[string]Property{"Policies": {Scrutiny: PropertyInlineIdentityPolicies}, "ManagedPolicyArns": {Scrutiny: PropertyManagedPolicies}, "AssumeRolePolicyDocument": {Scrutiny: PropertyInlineResourcePolicy}}},
		{"AWS::Lambda::Permission", ResourceLambdaPermission, nil},
		{"AWS::S3::BucketPolicy", ResourceResourcePolicyResource, nil},
	}
	for _, tt := range tests {
		r, ok := Lookup(tt.cfnType)
		if !ok {
			t.Errorf("Lookup(%s) found nothing", tt.cfnType)
			continue
		}
		if r.Scrutiny != tt.scrutiny {
			t.Errorf("%s scrutiny = %q, want %q", tt.cfnType, r.Scrutiny, tt.scrutiny)
		}
		for name, want := range tt.props {
			got, ok := r.Properties[name]
			if !ok || got != want {
				t.Errorf("%s.%s = %+v, %t, want %+v", tt.cfnType, name, got, ok, want)
			}
		}
	}
	if _, ok := Lookup("AWS::Nope::Nothing"); ok {
		t.Error("Lookup of an unknown type found it")
	}
}

func TestTable(t *testing.T) {
	m := resources()
	if len(m) < 1000 {
		t.Errorf("the table has %d resource types, want the database's, over a thousand", len(m))
	}
	// Every scrutiny value is one upstream names, so that a new one shows when the baseline moves.
	known := map[string]bool{"": true}
	for _, s := range []PropertyScrutiny{PropertyNone, PropertyInlineIdentityPolicies, PropertyInlineResourcePolicy, PropertyManagedPolicies, PropertyIngressRules, PropertyEgressRules} {
		known["p"+string(s)] = true
	}
	for _, s := range []ResourceScrutiny{ResourceNone, ResourceResourcePolicyResource, ResourceIdentityPolicyResource, ResourceLambdaPermission, ResourceSsoAssignmentResource, ResourceSsoInstanceACAConfigResource, ResourceSsoPermissionSet, ResourceIngressRuleResource, ResourceEgressRuleResource} {
		known["r"+string(s)] = true
	}
	for typ, r := range m {
		if r.Scrutiny != "" && !known["r"+string(r.Scrutiny)] {
			t.Errorf("%s has resource scrutiny %q, which upstream doesn't name", typ, r.Scrutiny)
		}
		for name, p := range r.Properties {
			if p.Scrutiny != "" && !known["p"+string(p.Scrutiny)] {
				t.Errorf("%s.%s has property scrutiny %q, which upstream doesn't name", typ, name, p.Scrutiny)
			}
			switch p.Replacement {
			case "", ReplacementYes, ReplacementMaybe, ReplacementNo:
			default:
				t.Errorf("%s.%s has causesReplacement %q", typ, name, p.Replacement)
			}
		}
	}
}

func TestParse(t *testing.T) {
	good := "# header\nAWS::A::B\t*\t-\tIngressRuleResource\nAWS::A::B\tName\tyes\t-\nAWS::A::B\tRules\t-\tNone\nAWS::C::D\t*\t-\t-\n"
	m, err := parse(good)
	if err != nil {
		t.Fatal(err)
	}
	if got := m["AWS::A::B"]; got.Scrutiny != ResourceIngressRuleResource || got.Properties["Name"] != (Property{Replacement: ReplacementYes}) || got.Properties["Rules"] != (Property{Scrutiny: PropertyNone}) {
		t.Errorf("parse = %+v", got)
	}
	if got := m["AWS::C::D"]; got == nil || len(got.Properties) != 0 {
		t.Errorf("a type with no properties = %+v, want it with none", got)
	}
	for name, bad := range map[string]string{
		"three fields":         "AWS::A::B\t*\t\n",
		"property before type": "AWS::A::B\tName\tyes\t\n",
		"type twice":           "AWS::A::B\t*\t\t\nAWS::A::B\t*\t\t\n",
		"empty property":       "AWS::A::B\t*\t\t\nAWS::A::B\t\tyes\t\n",
	} {
		if _, err := parse(bad); err == nil || !strings.Contains(err.Error(), "resources.tsv:") {
			t.Errorf("parse of %s = %v, want an error naming the line", name, err)
		}
	}
}
