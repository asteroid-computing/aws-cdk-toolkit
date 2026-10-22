// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"maps"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// arbitraryTemplates are templates in the shapes upstream's test-arbitraries.ts generates for its property test: roles, policies, a bucket with its policy, and a security group with its rules.
var arbitraryTemplates = []string{
	`{"Resources": {}}`,
	`{"Resources": {"MyRole": {"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Statement": [{"Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}]}, "ManagedPolicyArns": ["arn:aws:iam::aws:policy/X"]}}, "MyPolicy": {"Type": "AWS::IAM::Policy", "Properties": {"Roles": [{"Ref": "MyRole"}], "PolicyDocument": {"Statement": [{"Effect": "Deny", "NotAction": ["s3:*"], "Resource": "*"}]}}}}}`,
	`{"Resources": {"MyBucket": {"Type": "AWS::S3::Bucket"}, "MyBucketPolicy": {"Type": "AWS::S3::BucketPolicy", "Properties": {"Bucket": {"Ref": "MyBucket"}, "PolicyDocument": {"Statement": [{"Sid": "", "Effect": "Allow", "Principal": {"AWS": "*"}, "Action": ["s3:GetObject", {"Ref": "SomeAction"}], "Resource": ["arn:resource"], "Condition": {"StringEquals": {"Key": "Value"}, "NumberEquals": {"Key": 5}}}]}}}}}`,
	`{"Resources": {"MySecurityGroup": {"Type": "AWS::EC2::SecurityGroup", "Properties": {"SecurityGroupIngress": [{"IpProtocol": "tcp", "FromPort": 80, "ToPort": 81, "CidrIp": "0.0.0.0/0"}], "SecurityGroupEgress": {"Fn::If": ["C", [{"IpProtocol": "udp", "DestinationSecurityGroupId": "sg-1234"}], {"Ref": "AWS::NoValue"}]}}}, "MyIngress": {"Type": "AWS::EC2::SecurityGroupIngress", "Properties": {"GroupId": {"Ref": "MySecurityGroup"}, "IpProtocol": "icmp", "FromPort": -1}}, "MyEgress": {"Type": "AWS::EC2::SecurityGroupEgress", "Properties": {"GroupId": {"Fn::GetAtt": "MySecurityGroup.GroupId"}, "DestinationPrefixListId": "pl-1"}}}}`,
	`{"Resources": {"B": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "x"}, "DependsOn": ["Q", "MyRole"]}, "Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Fn::GetAtt": ["B", "Arn"]}}, "DependsOn": "B"}, "Fn::ForEach::E": [["a"], {"X${E}": {"Type": "AWS::SNS::Topic"}}]}, "Description": "d", "Unknown": [1]}`,
}

// hasNonArrayDependsOn reports whether a DependsOn anywhere in v holds something other than an array, which upstream's deepEqual never finds equal to anything, even a copy of itself.
func hasNonArrayDependsOn(v any) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, hasNonArrayDependsOn)
	case *Object:
		for _, k := range v.Keys() {
			e, _ := v.Get(k)
			if _, ok := e.([]any); k == "DependsOn" && !ok {
				return true
			}
			if hasNonArrayDependsOn(e) {
				return true
			}
		}
	}
	return false
}

// FuzzFullDiff replaces upstream's property test, diff-template.test.ts "diffing any two arbitrary templates should not crash" (J.2-D9).
// For any two templates, FullDiff doesn't panic and leaves them as they were; and a template diffed against a copy of itself has no differences, unless a DependsOn in it isn't an array once normalized, which upstream's comparison never finds equal.
func FuzzFullDiff(f *testing.F) {
	corpus := fixtures.Templates(f)
	paths := slices.Sorted(maps.Keys(corpus))
	for i, p := range paths {
		f.Add(corpus[p], []byte(`{}`))
		f.Add(corpus[p], corpus[paths[(i+1)%len(paths)]])
	}
	for _, a := range arbitraryTemplates {
		for _, b := range arbitraryTemplates {
			f.Add([]byte(a), []byte(b))
		}
	}
	f.Fuzz(func(t *testing.T, a, b []byte) {
		ta, ok := parseTemplate(a)
		if !ok {
			return
		}
		tb, ok := parseTemplate(b)
		if !ok {
			return
		}
		beforeA, beforeB := format(t, ta), format(t, tb)
		d := diffTemplates(t, ta, tb, Options{})
		d.DifferenceCount()
		for _, r := range d.Resources.All() {
			r.ChangeImpact()
			for range r.Differences() {
			}
		}
		if format(t, ta) != beforeA || format(t, tb) != beforeB {
			t.Fatalf("FullDiff changed its arguments:\n%s\n%s", format(t, ta), format(t, tb))
		}

		normalized := cfntemplate.Clone(ta)
		normalize(normalized)
		if hasNonArrayDependsOn(normalized) {
			return
		}
		if self := diffTemplates(t, ta, cfntemplate.Clone(ta).(*Object), Options{}); !self.IsEmpty() {
			t.Errorf("a template diffed against a copy of itself has %d differences: %s", self.DifferenceCount(), beforeA)
		}
	})
}

// parseTemplate parses b as a template, reporting false if it isn't a JSON object.
func parseTemplate(b []byte) (*Object, bool) {
	v, err := cfntemplate.ParseJSON(b)
	if err != nil {
		return nil, false
	}
	o, ok := v.(*Object)
	return o, ok
}
