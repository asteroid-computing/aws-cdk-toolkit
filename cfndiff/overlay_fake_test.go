// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff_test

// These tests take a change set from internal/awsfake's CloudFormation, with the changes the test supplies, described by internal/diagnose's Describer, as J.6 will, and overlay it with FullDiff (J.3-D6).
// The fake doesn't compute details or contexts, so each test supplies the changes CloudFormation would.

import (
	"fmt"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// diffThroughFake sets up a stack with the deployed template and a change set of it to the new one holding changes, describes the change set with diagnose's Describer, and returns FullDiff of the templates with the description.
func diffThroughFake(t *testing.T, deployed, new string, changes []types.Change) *cfndiff.TemplateDiff {
	t.Helper()
	f := awsfake.New(t)
	model := awsfake.NewCloudFormation(f, awsfake.CloudFormationOptions{})
	model.CreateStackSync(awsfake.StackSetup{Name: "my-stack", TemplateBody: deployed})
	model.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "my-stack", Name: "my-change-set", TemplateBody: new, Changes: changes})
	cfn := cloudformation.NewFromConfig(f.ConfigFor("us-east-1"))
	templates := diagnose.Templates{Deployed: parseTemplate(t, deployed), Generated: parseTemplate(t, new)}
	cs, err := diagnose.NewDescriber(cfn, iohelper.New(&toolkittest.Recorder{}, iohost.ActionDiff), "my-stack", "my-change-set", templates).DescribeCurrentState(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(cs.Changes) != len(changes) {
		t.Fatalf("the description has %d changes, want %d", len(cs.Changes), len(changes))
	}
	return cfndiff.FullDiff(parseTemplate(t, deployed), parseTemplate(t, new), cfndiff.Options{ChangeSet: cs})
}

func parseTemplate(t *testing.T, s string) *cfndiff.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfndiff.Object)
}

func modify(id, resourceType string, details []types.ResourceChangeDetail, before, after string) types.Change {
	rc := types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String(id),
		ResourceType:      aws.String(resourceType),
		Replacement:       types.ReplacementFalse,
		Scope:             []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details:           details,
	}
	if before != "" {
		rc.BeforeContext, rc.AfterContext = aws.String(before), aws.String(after)
	}
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &rc}
}

func detail(name string, recreation types.RequiresRecreation, before, after string) types.ResourceChangeDetail {
	d := types.ResourceChangeDetail{
		Target:       &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String(name), RequiresRecreation: recreation, Path: aws.String("/Properties/" + name)},
		Evaluation:   types.EvaluationTypeStatic,
		ChangeSource: types.ChangeSourceParameterReference,
	}
	if before != "" {
		d.Target.BeforeValue, d.Target.AfterValue = aws.String(before), aws.String(after)
	}
	return d
}

func describe(t *testing.T, d *cfndiff.Difference) string {
	t.Helper()
	old, err := cfntemplate.FormatJSON(d.Old, "")
	if err != nil {
		t.Fatal(err)
	}
	new, err := cfntemplate.FormatJSON(d.New, "")
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s -> %s %s", old, new, d.Impact)
}

func changedProperties(t *testing.T, d *cfndiff.TemplateDiff, id string) map[string]string {
	t.Helper()
	r, ok := d.Resources.Get(id)
	if !ok {
		t.Fatalf("no difference for %s", id)
	}
	m := map[string]string{}
	for name, p := range r.Properties.Changes() {
		m[name] = describe(t, p)
	}
	return m
}

func checkProperties(t *testing.T, d *cfndiff.TemplateDiff, id string, want map[string]string) {
	t.Helper()
	got := changedProperties(t, d, id)
	if len(got) != len(want) {
		t.Errorf("%s's changed properties = %v, want %v", id, got, want)
		return
	}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s's %s = %q, want %q", id, name, got[name], w)
		}
	}
}

// An SSM parameter whose value comes from a stack parameter, unchanged in the template, changes per the change set.
func TestSSMParameterThroughFake(t *testing.T) {
	tmpl := `{"Parameters": {"P": {"Type": "AWS::SSM::Parameter::Value<String>", "Default": "/p"}}, "Resources": {"Param": {"Type": "AWS::SSM::Parameter", "Properties": {"Type": "String", "Value": {"Ref": "P"}}}}}`
	d := diffThroughFake(t, tmpl, tmpl, []types.Change{modify("Param", "AWS::SSM::Parameter",
		[]types.ResourceChangeDetail{detail("Value", types.RequiresRecreationNever, "", "")},
		`{"Properties":{"Type":"String","Value":"old"}}`, `{"Properties":{"Type":"String","Value":"new"}}`)})
	checkProperties(t, d, "Param", map[string]string{"Value": `"old" -> "new" WILL_UPDATE`})
	if r, _ := d.Resources.Get("Param"); r.ChangeImpact() != cfndiff.WillUpdate {
		t.Errorf("changeImpact = %s, want %s", r.ChangeImpact(), cfndiff.WillUpdate)
	}
}

// A property holding a dynamic reference, unchanged in the template, changes per the change set beside a property the template changes, and replaces the resource.
func TestDynamicReferenceChangedOnlyInChangeSetThroughFake(t *testing.T) {
	tmpl := func(wait int) string {
		return fmt.Sprintf(`{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "{{resolve:ssm:/queue-name}}", "ReceiveMessageWaitTimeSeconds": %d}}}}`, wait)
	}
	d := diffThroughFake(t, tmpl(10), tmpl(20), []types.Change{modify("Queue", "AWS::SQS::Queue", []types.ResourceChangeDetail{
		detail("ReceiveMessageWaitTimeSeconds", types.RequiresRecreationNever, "10", "20"),
		detail("QueueName", types.RequiresRecreationAlways, "old-name", "new-name"),
	}, "", "")})
	checkProperties(t, d, "Queue", map[string]string{
		"ReceiveMessageWaitTimeSeconds": `10 -> 20 WILL_UPDATE`,
		"QueueName":                     `"old-name" -> "new-name" WILL_REPLACE`,
	})
}

// A dynamic reference that changes in the template, which the change set doesn't name, resolves to the same value, so it is hidden, while a property the change set names shows.
func TestDynamicReferenceNotInChangeSetThroughFake(t *testing.T) {
	tmpl := func(param, retention string) string {
		return `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "{{resolve:ssm:` + param + `}}", "MessageRetentionPeriod": ` + retention + `}}}}`
	}
	d := diffThroughFake(t, tmpl("/a", "60"), tmpl("/b", "120"), []types.Change{modify("Queue", "AWS::SQS::Queue", []types.ResourceChangeDetail{
		detail("MessageRetentionPeriod", types.RequiresRecreationNever, "60", "120"),
	}, "", "")})
	checkProperties(t, d, "Queue", map[string]string{"MessageRetentionPeriod": `60 -> 120 WILL_UPDATE`})
}

// More changes than a page holds reach the overlay, since the describer reads every page.
func TestManyChangesThroughFake(t *testing.T) {
	resources, changes := "", []types.Change{}
	for i := range 7 {
		if i > 0 {
			resources += ", "
		}
		id := fmt.Sprintf("Queue%d", i)
		resources += `"` + id + `": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}`
		changes = append(changes, modify(id, "AWS::SQS::Queue", []types.ResourceChangeDetail{detail("QueueName", types.RequiresRecreationAlways, "", "")},
			fmt.Sprintf(`{"Properties":{"QueueName":"old-%d"}}`, i), fmt.Sprintf(`{"Properties":{"QueueName":"new-%d"}}`, i)))
	}
	tmpl := `{"Resources": {` + resources + `}}`
	d := diffThroughFake(t, tmpl, tmpl, changes)
	if got := d.Resources.DifferenceCount(); got != 7 {
		t.Fatalf("resources.differenceCount = %d, want 7", got)
	}
	for i := range 7 {
		checkProperties(t, d, fmt.Sprintf("Queue%d", i), map[string]string{"QueueName": fmt.Sprintf(`"old-%d" -> "new-%d" WILL_REPLACE`, i, i)})
	}
}
