// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"errors"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

func tag(k, v string) types.Tag {
	return types.Tag{Key: aws.String(k), Value: aws.String(v)}
}

func TestStackTags(t *testing.T) {
	tests := []struct {
		name      string
		tags      []types.Tag
		stackTags map[string]string
		want      []types.Tag
	}{
		{name: "the options' tags win", tags: []types.Tag{tag("Z", "1"), tag("A", "2")}, stackTags: map[string]string{"S": "s"}, want: []types.Tag{tag("Z", "1"), tag("A", "2")}},
		{name: "else the stack's, sorted", stackTags: map[string]string{"b": "2", "a": "1"}, want: []types.Tag{tag("a", "1"), tag("b", "2")}},
		{name: "none is an empty list", want: []types.Tag{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := StackTags(tt.tags, tt.stackTags)
			if got == nil || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("StackTags() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestNotificationARNs(t *testing.T) {
	const topic, other = "arn:aws:sns:us-east-1:123456789012:topic", "arn:aws:sns:us-east-1:123456789012:other"
	tests := []struct {
		name      string
		arns      []string
		manage    bool
		stackARNs []string
		want      []string // nil to leave them alone
	}{
		{name: "neither sets them, so they are left alone"},
		{name: "managing with none clears them", manage: true, want: []string{}},
		{name: "a stack that lists none clears them", stackARNs: []string{}, want: []string{}},
		{name: "the options' topics", arns: []string{topic}, want: []string{topic}},
		{name: "the options' topics, then the stack's", arns: []string{topic}, stackARNs: []string{other}, want: []string{topic, other}},
		{name: "the stack's", stackARNs: []string{other}, want: []string{other}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NotificationARNs(tt.arns, tt.manage, tt.stackARNs)
			if err != nil {
				t.Fatal(err)
			}
			if (got == nil) != (tt.want == nil) || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("NotificationARNs() = %#v, want %#v", got, tt.want)
			}
		})
	}
}

func TestNotificationARNsInvalid(t *testing.T) {
	_, err := NotificationARNs(nil, false, []string{"arn:aws:sqs:us-east-1:123456789012:queue"})
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Code != "InvalidSnsTopicArn" || e.Msg != "Notification arn arn:aws:sqs:us-east-1:123456789012:queue is not a valid arn for an SNS topic" {
		t.Errorf("NotificationARNs() error = %v, want InvalidSnsTopicArn", err)
	}
}

func TestValidateSNSTopicARN(t *testing.T) {
	tests := map[string]bool{
		"arn:aws:sns:us-east-1:123456789012:my_topic-1":      true,
		"ARN:AWS:SNS:US-EAST-1:123456789012:Topic":           false, // only the topic's name is case-insensitive
		"arn:aws-cn:sns:cn-north-1:123456789012:topic":       true,  // G.5-D6
		"arn:aws-us-gov:sns:us-gov-west-1:123456789012:t":    true,
		"arn:aws-iso-b:sns:us-isob-east-1:123456789012:t":    true,
		"arn:aws:sns:us-east-1:123456789012:topic.fifo":      false,
		"arn:aws:sqs:us-east-1:123456789012:queue":           false,
		"arn:aws:sns:us-east-1:123456789012:":                false,
		"arn:aws:sns:us-east-1:account:topic":                false,
		"arn:aws:sns:us-east-1:123456789012:topic:extra":     false,
		"prefix arn:aws:sns:us-east-1:123456789012:topic":    false,
		"arn:awsx:sns:us-east-1:123456789012:topic":          false, // the partition is aws or aws- and a word
		"arn:aws:sns:us-east-1:123456789012:topic\nnewline":  false,
		"arn:aws:sns:us_east_1:123456789012:topic":           false,
		"arn:aws:sns:us-east-1:123456789012:topic with dots": false,
		"arn:aws:sns:us-east-1:123456789012:topic\n":         false,
		"arn:aws:sns:us-east-1:123456789012:Kelvin":          false, // the Kelvin sign, which Go's case folding, but not JavaScript's, matches with k
		"arn:aws:sns:us-east-1:123456789012:ſign":            false, // the long s, likewise with s
		"arn:aws-cn-:sns:cn-north-1:123456789012:topic":      false,
		"arn:aws--cn:sns:cn-north-1:123456789012:topic":      false,
		"arn:aws-c1:sns:cn-north-1:123456789012:topic":       false,
		"arn:aws:sns:US-EAST-1:123456789012:topic":           false,
		"arn:aws:sns:us-east-1:123456789012:TOPIC":           true,
		"ARN:aws:sns:us-east-1:123456789012:topic":           false,

		// From upstream's validateSnsTopicArn tests.
		"":                              false,
		"arn:aws:sns:eu-west-1:abc:foo": false,
		"arn:sns:eu-west-1:foobar":      false,
		"arn:aws:sns:eu-west-1:123456789876:foo-bar":                true,
		"arn:aws:sns:eu-west-1:123456789876:foo-bar_baz":            true,
		"arn:aws:sns:eu-west-1:123456789876:MyTopic":                true,
		"arn:aws-cn:sns:cn-northwest-1:123456789876:my-topic":       true,
		"arn:aws-us-gov:sns:us-gov-west-1:123456789876:my-topic":    true,
		"arn:aws-iso-b:sns:us-isob-east-1:123456789876:my-topic":    true,
		"arn:awscn:sns:cn-northwest-1:123456789876:my-topic":        false,
		"arn:aws-:sns:cn-northwest-1:123456789876:my-topic":         false,
		"arn:aws-cn:sqs:cn-northwest-1:123456789876:my-queue":       false,
		"arn:aws-cn:sns:cn-northwest-1:123456789876:my-topic:extra": false,
		"arn:aws-cn:sns:cn-northwest-1:123456789876":                false,
		"arn:aws:SnS:eu-west-1:123456789876:my-topic":               false,
		"arn:AWS-CN:sns:cn-northwest-1:123456789876:my-topic":       false,
	}
	for arn, want := range tests {
		if got := ValidateSNSTopicARN(arn); got != want {
			t.Errorf("ValidateSNSTopicARN(%q) = %v, want %v", arn, got, want)
		}
	}
}

func TestValidateCloudWatchAlarmARN(t *testing.T) {
	tests := map[string]bool{
		// From upstream's validateCloudWatchAlarmArn tests.
		"":                                       false, // empty string is invalid
		"arn:aws:sns:eu-west-1:123456789012:foo": false, // an SNS topic arn is not a valid alarm arn
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:MyAlarm":                true,  // a metric alarm arn is valid
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:My-Alarm_1 with spaces": true,  // an alarm arn with special characters in the name is valid
		"arn:aws-us-gov:cloudwatch:us-gov-west-1:123456789012:alarm:MyAlarm":     true,  // gov-cloud partition alarm arn is valid
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:":                       false, // an arn without an alarm name is invalid

		// Upstream's pattern is case-insensitive, and its dot matches anything but a line break.
		"ARN:AWS:CLOUDWATCH:US-EAST-1:123456789012:ALARM:MyAlarm":        true,
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:a:b/c":          true,
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:name\n":         false, // JavaScript's $, without the m flag, is only the end
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:name\nmore":     false,
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:name\r":         false,
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:name\u2028":     false,
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm:\u212aelvin":    true,  // the name is anything
		"arn:aws:cloudwatch:us-east-1:123456789012:\u212alarm:MyAlarm":   false, // the Kelvin sign, which Go's case folding, but not JavaScript's, matches with k
		"arn:aws:\u017fcloudwatch:us-east-1:123456789012:alarm:MyAlarm":  false,
		"arn:aws:cloudwatch:us-east-1:123456789012:alarm":                false,
		"arn:aws:cloudwatch:us-east-1:account:alarm:MyAlarm":             false,
		"arn:aws:cloudwatch:us_east_1:123456789012:alarm:MyAlarm":        false,
		"arn:aws:cloudwatch:us-east-1:123456789012:dashboard:MyAlarm":    false,
		"prefix arn:aws:cloudwatch:us-east-1:123456789012:alarm:MyAlarm": false,
	}
	for arn, want := range tests {
		if got := ValidateCloudWatchAlarmARN(arn); got != want {
			t.Errorf("ValidateCloudWatchAlarmARN(%q) = %v, want %v", arn, got, want)
		}
	}
}

func TestTerminationProtectionChanged(t *testing.T) {
	tests := []struct {
		deployed *bool
		want     bool
		changed  bool
	}{
		{nil, false, false},
		{nil, true, true},
		{aws.Bool(false), true, true},
		{aws.Bool(true), true, false},
		{aws.Bool(true), false, true},
	}
	for _, tt := range tests {
		if got := TerminationProtectionChanged(tt.deployed, tt.want); got != tt.changed {
			t.Errorf("TerminationProtectionChanged(%v, %v) = %v, want %v", aws.ToBool(tt.deployed), tt.want, got, tt.changed)
		}
	}
}

func TestCapabilities(t *testing.T) {
	want := []types.Capability{"CAPABILITY_IAM", "CAPABILITY_NAMED_IAM", "CAPABILITY_AUTO_EXPAND"}
	if got := Capabilities(); !reflect.DeepEqual(got, want) {
		t.Errorf("Capabilities() = %v, want %v", got, want)
	}
}

// The SDK sends an empty list for an empty, non-nil slice, and nothing for nil, which is what clearing tags and topics relies on (G.5-D4).
func TestEmptyListsAreSent(t *testing.T) {
	f := awsfake.New(t)
	f.On("UpdateStack", `<UpdateStackResponse><UpdateStackResult><StackId>id</StackId></UpdateStackResult></UpdateStackResponse>`)
	cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))

	if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S"), NotificationARNs: []string{}, Tags: StackTags(nil, nil)}); err != nil {
		t.Fatal(err)
	}
	if _, err := cfn.UpdateStack(t.Context(), &cloudformation.UpdateStackInput{StackName: aws.String("S")}); err != nil {
		t.Fatal(err)
	}
	calls := f.CallsTo("UpdateStack")
	for _, p := range []string{"NotificationARNs", "Tags"} {
		if v, ok := calls[0].Params[p]; !ok || len(v) != 1 || v[0] != "" {
			t.Errorf("empty %s sent as %q, want an empty value", p, v)
		}
		if v, ok := calls[1].Params[p]; ok {
			t.Errorf("nil %s sent as %q, want nothing", p, v)
		}
	}
}
