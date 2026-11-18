// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test/template-and-changeset-diff-merger.test.ts at the pinned commit, as J.3-D8 and EJ-7 list them, with the tests upstream has added since: the 28 that call fullDiff with a change set, the 24 method tests of the merger's parts, and the five that J.2 ports without a change set, run again here with the empty one they pass.
// Each names its upstream test.
// The method tests build an overlay with a hand-made resources map, where upstream's pass changeSetResources, its option "only specifiable for testing" (J.3-D2).
// Upstream's change sets and fixtures from test/util.ts are written as the SDK's structs; contexts upstream gives as objects are written as the JSON strings CloudFormation sends, without the members it sets to undefined, and a change whose Type and ResourceChange are undefined is a zero types.Change.

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// changeSetOf returns a described change set holding changes.
func changeSetOf(changes ...types.Change) *cloudformation.DescribeChangeSetOutput {
	return &cloudformation.DescribeChangeSetOutput{Changes: changes}
}

// resourceChange returns a resource change as a change set holds it.
func resourceChange(rc types.ResourceChange) types.Change {
	return types.Change{Type: types.ChangeTypeResource, ResourceChange: &rc}
}

// propertyDetail returns a detail naming a property, edited by edit if it isn't nil.
func propertyDetail(name string, recreation types.RequiresRecreation, evaluation types.EvaluationType, edit func(*types.ResourceChangeDetail)) types.ResourceChangeDetail {
	d := types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String(name), RequiresRecreation: recreation}, Evaluation: evaluation, ChangeSource: types.ChangeSourceDirectModification}
	if edit != nil {
		edit(&d)
	}
	return d
}

// withValues sets a detail's path and values, as a description with property values has them.
func withValues(path, before, after string) func(*types.ResourceChangeDetail) {
	return func(d *types.ResourceChangeDetail) {
		d.Target.Path, d.Target.BeforeValue, d.Target.AfterValue, d.Target.AttributeChangeType = aws.String(path), aws.String(before), aws.String(after), types.AttributeChangeTypeModify
	}
}

// diffWithChangeSet returns FullDiff of two templates written as JSON, with a change set, failing the test if it fails.
func diffWithChangeSet(t testing.TB, current, new string, cs *cloudformation.DescribeChangeSetOutput) *TemplateDiff {
	t.Helper()
	return diffTemplates(t, template(t, current), template(t, new), Options{ChangeSet: cs})
}

// getResource returns the resource's difference, changed or not, failing if there is none, as upstream's resources.get does.
func getResource(t *testing.T, d *TemplateDiff, id string) *ResourceDifference {
	t.Helper()
	r, ok := d.Resources.Get(id)
	if !ok {
		t.Fatalf("no object with logical ID %q", id)
	}
	return r
}

// propertyUpdate returns the named changed property of r, failing if it isn't changed.
func propertyUpdate(t *testing.T, r *ResourceDifference, name string) *Difference {
	t.Helper()
	p, ok := r.Properties.Get(name)
	if !ok || !p.IsDifferent() {
		t.Fatalf("propertyUpdates has no %s", name)
	}
	return p
}

func checkImpactIs(t *testing.T, what string, got, want ResourceImpact) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

func checkValue(t *testing.T, what string, got any, want string) {
	t.Helper()
	if g := format(t, got); g != want {
		t.Errorf("%s = %s, want %s", what, g, want)
	}
}

// sqsQueueWithArgs is test/util.ts's sqsQueueWithArgs, written as JSON.
func sqsQueueWithArgs(waitTime string) string {
	return `{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "SsmParameterValuetestbugreportC9"}, "ReceiveMessageWaitTimeSeconds": ` + waitTime + `}}`
}

// ssmParamFromChangeset is test/util.ts's ssmParamFromChangeset.
func ssmParamFromChangeset() types.Change {
	return resourceChange(types.ResourceChange{
		Action:             types.ChangeActionModify,
		LogicalResourceId:  aws.String("mySsmParameter"),
		PhysicalResourceId: aws.String("mySsmParameterFromStack"),
		ResourceType:       aws.String("AWS::SSM::Parameter"),
		Replacement:        types.ReplacementFalse,
		Scope:              []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details:            []types.ResourceChangeDetail{propertyDetail("Value", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Value", "changedddd", "sdflkja"))},
		BeforeContext:      aws.String(`{"Properties":{"Value":"changedddd","Type":"String","Name":"mySsmParameterFromStack"},"Metadata":{"aws:cdk:path":"cdkbugreport/mySsmParameter/Resource"}}`),
		AfterContext:       aws.String(`{"Properties":{"Value":"sdflkja","Type":"String","Name":"mySsmParameterFromStack"},"Metadata":{"aws:cdk:path":"cdkbugreport/mySsmParameter/Resource"}}`),
	})
}

// queueFromChangeset is test/util.ts's queueFromChangeset; its wait times default to "20".
func queueFromChangeset(beforeWaitTime, afterWaitTime string) types.Change {
	return resourceChange(types.ResourceChange{
		PolicyAction:       types.PolicyActionReplaceAndDelete,
		Action:             types.ChangeActionModify,
		LogicalResourceId:  aws.String("Queue"),
		PhysicalResourceId: aws.String("https://sqs.us-east-1.amazonaws.com/012345678901/newValuechangedddd"),
		ResourceType:       aws.String("AWS::SQS::Queue"),
		Replacement:        types.ReplacementTrue,
		Scope:              []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details: []types.ResourceChangeDetail{
			propertyDetail("ReceiveMessageWaitTimeSeconds", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/ReceiveMessageWaitTimeSeconds", beforeWaitTime, afterWaitTime)),
			propertyDetail("QueueName", types.RequiresRecreationAlways, types.EvaluationTypeStatic, withValues("/Properties/QueueName", "newValuechangedddd", "newValuesdflkja")),
		},
		BeforeContext: aws.String(`{"Properties":{"QueueName":"newValuechangedddd","ReceiveMessageWaitTimeSeconds":"` + beforeWaitTime + `"},"Metadata":{"aws:cdk:path":"cdkbugreport/Queue/Resource"},"UpdateReplacePolicy":"Delete","DeletionPolicy":"Delete"}`),
		AfterContext:  aws.String(`{"Properties":{"QueueName":"newValuesdflkja","ReceiveMessageWaitTimeSeconds":"` + afterWaitTime + `"},"Metadata":{"aws:cdk:path":"cdkbugreport/Queue/Resource"},"UpdateReplacePolicy":"Delete","DeletionPolicy":"Delete"}`),
	})
}

// utilChangeSet is test/util.ts's changeSet.
func utilChangeSet() *cloudformation.DescribeChangeSetOutput {
	cs := changeSetOf(queueFromChangeset("20", "20"), ssmParamFromChangeset())
	cs.ChangeSetName = aws.String("newesteverr2223")
	cs.StackName = aws.String("cdkbugreport")
	cs.Parameters = []types.Parameter{
		{ParameterKey: aws.String("BootstrapVersion"), ParameterValue: aws.String("/cdk-bootstrap/000000000/version"), ResolvedValue: aws.String("20")},
		{ParameterKey: aws.String("SsmParameterValuetestbugreportC9"), ParameterValue: aws.String("testbugreport"), ResolvedValue: aws.String("sdflkja")},
	}
	cs.ExecutionStatus = types.ExecutionStatusAvailable
	cs.Status = types.ChangeSetStatusCreateComplete
	return cs
}

// changeSetWithPartiallyFilledChanges is test/util.ts's, with the contexts it gives as objects written as JSON, and the QueueName it sets to undefined left out.
func changeSetWithPartiallyFilledChanges() *cloudformation.DescribeChangeSetOutput {
	ssm := ssmParamFromChangeset()
	ssm.ResourceChange.ResourceType = nil
	ssm.ResourceChange.Details[0].Evaluation = ""
	queue := queueFromChangeset("20", "20")
	queue.ResourceChange.Details[0].Target = nil
	queue.ResourceChange.ResourceType = nil
	queue.ResourceChange.AfterContext = aws.String(`{"Properties":{"ReceiveMessageWaitTimeSeconds":"20"},"Metadata":{"aws:cdk:path":"cdkbugreport/Queue/Resource"},"UpdateReplacePolicy":"Delete","DeletionPolicy":"Delete"}`)
	queue.ResourceChange.BeforeContext = aws.String(`{"Properties":{"ReceiveMessageWaitTimeSeconds":"20","Random":"nice"},"Metadata":{"aws:cdk:path":"cdkbugreport/Queue/Resource"},"UpdateReplacePolicy":"Delete","DeletionPolicy":"Delete"}`)
	return changeSetOf(ssm, queue)
}

// changeSetWithUndefinedDetails is test/util.ts's.
func changeSetWithUndefinedDetails() *cloudformation.DescribeChangeSetOutput {
	return changeSetOf(resourceChange(types.ResourceChange{
		PolicyAction:       types.PolicyActionReplaceAndDelete,
		Action:             types.ChangeActionModify,
		LogicalResourceId:  aws.String("Queue"),
		PhysicalResourceId: aws.String("https://sqs.us-east-1.amazonaws.com/012345678901/newValuechangedddd"),
		Replacement:        types.ReplacementTrue,
		Scope:              []types.ResourceAttribute{types.ResourceAttributeProperties},
	}))
}

// template-and-changeset-diff-merger.test.ts: "changeset overrides spec replacements".
func TestChangesetOverridesSpecReplacements(t *testing.T) {
	cs := changeSetOf()
	cs.Parameters = []types.Parameter{{ParameterKey: aws.String("BucketName"), ParameterValue: aws.String("Name1")}}
	cs.Changes = []types.Change{}
	d := diffWithChangeSet(t,
		`{"Parameters": {"BucketName": {"Type": "String"}}, "Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "Name1"}}}}`,
		`{"Parameters": {"BucketName": {"Type": "String"}}, "Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": {"Ref": "BucketName"}}}}}`,
		cs)
	checkCount(t, "differenceCount", d.DifferenceCount(), 0)
}

// template-and-changeset-diff-merger.test.ts: "static changes are not hidden by a changeset that fails to detect them".
func TestStaticChangesAreNotHiddenByAChangesetThatFailsToDetectThem(t *testing.T) {
	acl := func(action string) string {
		return `{"Resources": {"WebAcl": {"Type": "AWS::WAFv2::WebACL", "Properties": {"Scope": "CLOUDFRONT", "DefaultAction": {"` + action + `": {}}, "VisibilityConfig": {"MetricName": "cf", "CloudWatchMetricsEnabled": true, "SampledRequestsEnabled": true}}}}}`
	}
	d := diffWithChangeSet(t, acl("Allow"), acl("Block"), &cloudformation.DescribeChangeSetOutput{Changes: []types.Change{}})
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	webACL := getResource(t, d, "WebAcl")
	if !webACL.IsDifferent() {
		t.Error("isDifferent = false")
	}
	if !propertyUpdate(t, webACL, "DefaultAction").IsDifferent() {
		t.Error("DefaultAction isDifferent = false")
	}
}

// template-and-changeset-diff-merger.test.ts: "changeset replacements are respected".
func TestChangesetReplacementsAreRespected(t *testing.T) {
	cs := changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Bucket"),
		ResourceType:      aws.String("AWS::S3::Bucket"),
		Replacement:       types.ReplacementTrue,
		Details:           []types.ResourceChangeDetail{propertyDetail("BucketName", types.RequiresRecreationAlways, types.EvaluationTypeStatic, nil)},
	}))
	cs.Parameters = []types.Parameter{{ParameterKey: aws.String("BucketName"), ParameterValue: aws.String("Name2")}}
	d := diffWithChangeSet(t,
		`{"Parameters": {"BucketName": {"Type": "String"}}, "Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "Name1"}}}}`,
		`{"Parameters": {"BucketName": {"Type": "String"}}, "Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": {"Ref": "BucketName"}}}}}`,
		cs)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
}

// template-and-changeset-diff-merger.test.ts: "dynamic changeset replacements are considered conditional replacements".
func TestDynamicChangesetReplacementsAreConsideredConditionalReplacements(t *testing.T) {
	instance := func(key string) string {
		return `{"Resources": {"Instance": {"Type": "AWS::EC2::Instance", "Properties": {"ImageId": "ami-79fd7eee", "KeyName": "` + key + `"}}}}`
	}
	d := diffWithChangeSet(t, instance("rsa-is-fun"), instance("but-sha-is-cool"), changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Instance"),
		ResourceType:      aws.String("AWS::EC2::Instance"),
		Replacement:       types.ReplacementConditional,
		Details:           []types.ResourceChangeDetail{propertyDetail("KeyName", types.RequiresRecreationAlways, types.EvaluationTypeDynamic, nil)},
	})))
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	r := changedResource(t, d, "Instance")
	checkImpactIs(t, "changeImpact", r.ChangeImpact(), MayReplace)
	checkPropertyUpdates(t, r, map[string]string{"KeyName": `old="rsa-is-fun" new="but-sha-is-cool" impact=MAY_REPLACE different=true`})
}

// template-and-changeset-diff-merger.test.ts: "changeset resource replacement is not tracked through references".
func TestChangesetResourceReplacementIsNotTrackedThroughReferences(t *testing.T) {
	tmpl := func(bucketName string) string {
		return `{"Parameters": {"BucketName": {"Type": "String"}}, "Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": ` + bucketName + `}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "Bucket"}}}, "Topic": {"Type": "AWS::SNS::Topic", "Properties": {"TopicName": {"Ref": "Queue"}}}}}`
	}
	cs := changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Bucket"),
		ResourceType:      aws.String("AWS::S3::Bucket"),
		Replacement:       types.ReplacementFalse,
		Details:           []types.ResourceChangeDetail{},
	}))
	cs.Parameters = []types.Parameter{{ParameterKey: aws.String("BucketName"), ParameterValue: aws.String("Name1")}}
	d := diffWithChangeSet(t, tmpl(`"Name1"`), tmpl(`{"Ref": "BucketName"}`), cs)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
}

// template-and-changeset-diff-merger.test.ts: "metadata changes are obscured from the diff".
func TestMetadataChangesAreObscuredFromTheDiff(t *testing.T) {
	tmpl := func(path string) string {
		return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "BucketName": "magic-bucket", "Metadata": {"aws:cdk:path": "` + path + `"}}}}`
	}
	d := diffWithChangeSet(t, tmpl("/foo/BucketResource"), tmpl("/bar/BucketResource"), &cloudformation.DescribeChangeSetOutput{})
	checkCount(t, "differenceCount", d.DifferenceCount(), 0)
}

// template-and-changeset-diff-merger.test.ts: "metadata that was %s is obscured from the diff", a test.each.
// JSON has no undefined, so Metadata set to undefined is written as absent, which makes the last two rows the first two again.
func TestMetadataThatWasChangedIsObscuredFromTheDiff(t *testing.T) {
	const metadata = `, "Metadata": {"aws:cdk:path": "/foo/BucketResource"}`
	tmpl := func(metadata string) string {
		return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "magic-bucket"}` + metadata + `}}}`
	}
	for _, tt := range []struct{ name, old, new string }{
		{"removed", metadata, ``},
		{"added", ``, metadata},
		{"set to undefined", metadata, ``},
		{"added over undefined", ``, metadata},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, tmpl(tt.old), tmpl(tt.new), &cloudformation.DescribeChangeSetOutput{})
			checkCount(t, "differenceCount", d.DifferenceCount(), 0)
		})
	}
}

// checkDependsOnWithChangeSet checks both directions of a diff between two DependsOn values, with an empty change set, as the five DependsOn tests J.2 ports without one pass it.
func checkDependsOnWithChangeSet(t *testing.T, before, after string, want int) {
	t.Helper()
	empty := &cloudformation.DescribeChangeSetOutput{}
	checkCount(t, "resources.differenceCount", diffWithChangeSet(t, dependsOnTemplate(before), dependsOnTemplate(after), empty).Resources.DifferenceCount(), want)
	checkCount(t, "resources.differenceCount, reversed", diffWithChangeSet(t, dependsOnTemplate(after), dependsOnTemplate(before), empty).Resources.DifferenceCount(), want)
}

// template-and-changeset-diff-merger.test.ts: "single element arrays are equivalent to the single element in DependsOn expressions", with its empty change set.
func TestSingleElementArraysAreEquivalentToTheSingleElementInDependsOnExpressionsWithChangeSet(t *testing.T) {
	checkDependsOnWithChangeSet(t, `["SomeResource"]`, `"SomeResource"`, 0)
}

// template-and-changeset-diff-merger.test.ts: "array equivalence is independent of element order in DependsOn expressions", with its empty change set.
func TestArrayEquivalenceIsIndependentOfElementOrderInDependsOnExpressionsWithChangeSet(t *testing.T) {
	checkDependsOnWithChangeSet(t, `["SomeResource", "AnotherResource"]`, `["AnotherResource", "SomeResource"]`, 0)
}

// template-and-changeset-diff-merger.test.ts: "arrays of different length are considered unequal in DependsOn expressions", with its empty change set.
func TestArraysOfDifferentLengthAreConsideredUnequalInDependsOnExpressionsWithChangeSet(t *testing.T) {
	checkDependsOnWithChangeSet(t, `["SomeResource", "AnotherResource", "LastResource"]`, `["AnotherResource", "SomeResource"]`, 1)
}

// template-and-changeset-diff-merger.test.ts: "same-length DependsOn arrays with different elements are unequal: %j vs %j", a test.each, with its empty change set.
func TestSameLengthDependsOnArraysWithDifferentElementsAreUnequalWithChangeSet(t *testing.T) {
	for _, tt := range [][2]string{
		{`["SomeResource","AnotherResource"]`, `["ThirdResource","FourthResource"]`},
		{`["SomeResource","AnotherResource"]`, `["SomeResource","FourthResource"]`},
		{`["SomeResource","AnotherResource","ThirdResource"]`, `["AnotherResource","ThirdResource","FourthResource"]`},
		{`["SomeResource","SomeResource"]`, `["SomeResource","AnotherResource"]`},
	} {
		t.Run(tt[0]+" vs "+tt[1], func(t *testing.T) {
			checkDependsOnWithChangeSet(t, tt[0], tt[1], 1)
		})
	}
}

// template-and-changeset-diff-merger.test.ts: "DependsOn arrays with the same elements in a different order are equal, and inputs are not mutated", with its empty change set.
func TestDependsOnArraysWithTheSameElementsInADifferentOrderAreEqualAndInputsAreNotMutatedWithChangeSet(t *testing.T) {
	current := template(t, dependsOnTemplate(`["SomeResource", "AnotherResource", "SomeResource"]`))
	new := template(t, dependsOnTemplate(`["SomeResource", "SomeResource", "AnotherResource"]`))
	d := diffTemplates(t, current, new, Options{ChangeSet: &cloudformation.DescribeChangeSetOutput{}})
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
	checkValue(t, "current template after the diff", current, `{"Resources":{"BucketResource":{"Type":"AWS::S3::Bucket","DependsOn":["SomeResource","AnotherResource","SomeResource"]}}}`)
	checkValue(t, "new template after the diff", new, `{"Resources":{"BucketResource":{"Type":"AWS::S3::Bucket","DependsOn":["SomeResource","SomeResource","AnotherResource"]}}}`)
}

// template-and-changeset-diff-merger.test.ts: "arrays that differ only in element order are considered unequal outside of DependsOn expressions".
func TestArraysThatDifferOnlyInElementOrderAreConsideredUnequalOutsideOfDependsOnExpressions(t *testing.T) {
	tmpl := func(names string) string {
		return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "BucketName": {"Fn::Select": [0, ` + names + `]}}}}`
	}
	d := diffWithChangeSet(t, tmpl(`["name1", "name2"]`), tmpl(`["name2", "name1"]`), changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("BucketResource"),
		ResourceType:      aws.String("AWS::S3::Bucket"),
		Replacement:       types.ReplacementTrue,
		Details:           []types.ResourceChangeDetail{propertyDetail("BucketName", types.RequiresRecreationAlways, types.EvaluationTypeStatic, func(d *types.ResourceChangeDetail) { d.ChangeSource = "" })},
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
}

// template-and-changeset-diff-merger.test.ts: "SAM Resources are rendered with changeset diffs".
func TestSAMResourcesAreRenderedWithChangesetDiffs(t *testing.T) {
	tmpl := func(handler string) string {
		return `{"Resources": {"ServerlessFunction": {"Type": "AWS::Serverless::Function", "Properties": {"CodeUri": "s3://bermuda-triangle-1337-bucket/` + handler + `"}}}}`
	}
	d := diffWithChangeSet(t, tmpl("old-handler.zip"), tmpl("new-handler.zip"), changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("ServerlessFunction"),
		// The SAM transform is applied before the change set is created, so the change set has a Lambda resource here.
		ResourceType: aws.String("AWS::Lambda::Function"),
		Replacement:  types.ReplacementFalse,
		Details:      []types.ResourceChangeDetail{propertyDetail("Code", types.RequiresRecreationNever, types.EvaluationTypeStatic, func(d *types.ResourceChangeDetail) { d.ChangeSource = "" })},
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
}

// importChangeSet is a change set importing BucketResource.
func importChangeSet() *cloudformation.DescribeChangeSetOutput {
	return changeSetOf(resourceChange(types.ResourceChange{Action: types.ChangeActionImport, LogicalResourceId: aws.String("BucketResource")}))
}

// template-and-changeset-diff-merger.test.ts: "imports are respected for new stacks".
// Upstream's second assertion has no matcher; it is a real one here.
func TestImportsAreRespectedForNewStacks(t *testing.T) {
	d := diffWithChangeSet(t, `{}`, `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}}}`, importChangeSet())
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	checkImpactIs(t, "changeImpact", getResource(t, d, "BucketResource").ChangeImpact(), WillImport)
}

// template-and-changeset-diff-merger.test.ts: "imports are respected for existing stacks".
// Upstream's second assertion has no matcher; it is a real one here.
func TestImportsAreRespectedForExistingStacks(t *testing.T) {
	d := diffWithChangeSet(t,
		`{"Resources": {"OldResource": {"Type": "AWS::Something::Resource"}}}`,
		`{"Resources": {"OldResource": {"Type": "AWS::Something::Resource"}, "BucketResource": {"Type": "AWS::S3::Bucket"}}}`,
		importChangeSet())
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	checkImpactIs(t, "changeImpact", getResource(t, d, "BucketResource").ChangeImpact(), WillImport)
}

// ssmBackedQueueTemplate is the template of upstream's "changeset-only resource changes (issue #641)" tests.
const ssmBackedQueueTemplate = `{"Parameters": {"QueueNameParam": {"Type": "AWS::SSM::Parameter::Value<String>", "Default": "/cdk/test/queue-name-param"}}, "Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "QueueNameParam"}}}}}`

// queueNameChange is a Modify of Queue whose QueueName always replaces it, edited by edit.
func queueNameChange(edit func(*types.ResourceChange)) types.Change {
	rc := types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Queue"),
		ResourceType:      aws.String("AWS::SQS::Queue"),
		Replacement:       types.ReplacementTrue,
		Scope:             []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details: []types.ResourceChangeDetail{propertyDetail("QueueName", types.RequiresRecreationAlways, types.EvaluationTypeStatic, func(d *types.ResourceChangeDetail) {
			d.ChangeSource = types.ChangeSourceParameterReference
		})},
		BeforeContext: aws.String(`{"Properties":{"QueueName":"old-queue-name"}}`),
		AfterContext:  aws.String(`{"Properties":{"QueueName":"new-queue-name"}}`),
	}
	if edit != nil {
		edit(&rc)
	}
	return resourceChange(rc)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "a replacement-causing change known only to the change set is surfaced".
func TestAReplacementCausingChangeKnownOnlyToTheChangeSetIsSurfaced(t *testing.T) {
	d := diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(nil)))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	queue := getResource(t, d, "Queue")
	checkImpactIs(t, "changeImpact", queue.ChangeImpact(), WillReplace)
	p := propertyUpdate(t, queue, "QueueName")
	checkValue(t, "QueueName.oldValue", p.Old, `"old-queue-name"`)
	checkValue(t, "QueueName.newValue", p.New, `"new-queue-name"`)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "an update-only change known only to the change set is surfaced as WILL_UPDATE".
func TestAnUpdateOnlyChangeKnownOnlyToTheChangeSetIsSurfacedAsWillUpdate(t *testing.T) {
	tmpl := `{"Resources": {"mySsmParameter": {"Type": "AWS::SSM::Parameter", "Properties": {"Type": "String", "Value": {"Ref": "SomeParam"}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("mySsmParameter"),
		ResourceType:      aws.String("AWS::SSM::Parameter"),
		Replacement:       types.ReplacementFalse,
		Scope:             []types.ResourceAttribute{types.ResourceAttributeProperties},
		Details:           []types.ResourceChangeDetail{propertyDetail("Value", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil)},
		BeforeContext:     aws.String(`{"Properties":{"Type":"String","Value":"old"}}`),
		AfterContext:      aws.String(`{"Properties":{"Type":"String","Value":"new"}}`),
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	checkImpactIs(t, "changeImpact", getResource(t, d, "mySsmParameter").ChangeImpact(), WillUpdate)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "falls back to per-property Before/After values when no Before/AfterContext is present".
func TestFallsBackToPerPropertyBeforeAfterValuesWhenNoBeforeAfterContextIsPresent(t *testing.T) {
	d := diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(func(rc *types.ResourceChange) {
		rc.BeforeContext, rc.AfterContext = nil, nil
		rc.Details[0].Target.BeforeValue, rc.Details[0].Target.AfterValue = aws.String("old-queue-name"), aws.String("new-queue-name")
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	queue := getResource(t, d, "Queue")
	checkImpactIs(t, "changeImpact", queue.ChangeImpact(), WillReplace)
	p := propertyUpdate(t, queue, "QueueName")
	checkValue(t, "QueueName.oldValue", p.Old, `"old-queue-name"`)
	checkValue(t, "QueueName.newValue", p.New, `"new-queue-name"`)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "does not add a change set resource that the template diff already covers".
func TestDoesNotAddAChangeSetResourceThatTheTemplateDiffAlreadyCovers(t *testing.T) {
	queue := func(name string) string {
		return `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "` + name + `"}}}}`
	}
	d := diffWithChangeSet(t, queue("first"), queue("second"), changeSetOf(queueNameChange(func(rc *types.ResourceChange) {
		rc.Details[0].ChangeSource = types.ChangeSourceDirectModification
		rc.BeforeContext, rc.AfterContext = aws.String(`{"Properties":{"QueueName":"context-old"}}`), aws.String(`{"Properties":{"QueueName":"context-new"}}`)
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := getResource(t, d, "Queue")
	p := propertyUpdate(t, r, "QueueName")
	checkValue(t, "QueueName.oldValue", p.Old, `"first"`)
	checkValue(t, "QueueName.newValue", p.New, `"second"`)
	checkImpactIs(t, "changeImpact", r.ChangeImpact(), WillReplace)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "does not add Add/Remove/Import change set actions as synthesized changes".
func TestDoesNotAddAddRemoveImportChangeSetActionsAsSynthesizedChanges(t *testing.T) {
	tmpl := `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionAdd,
		LogicalResourceId: aws.String("SomethingElse"),
		ResourceType:      aws.String("AWS::SQS::Queue"),
		AfterContext:      aws.String(`{"Properties":{"QueueName":"x"}}`),
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
}

// serverlessFunctionTemplate is the template of the SAM tests of "changeset-only resource changes (issue #641)": a SAM function, the same on both sides.
const serverlessFunctionTemplate = `{"Resources": {"ServerlessFunction": {"Type": "AWS::Serverless::Function", "Properties": {"CodeUri": "s3://bucket/handler.zip"}}}}`

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "reports deploy-time changes on transformed SAM resources".
func TestReportsDeployTimeChangesOnTransformedSAMResources(t *testing.T) {
	d := diffWithChangeSet(t, serverlessFunctionTemplate, serverlessFunctionTemplate, changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("ServerlessFunction"),
		ResourceType:      aws.String("AWS::Lambda::Function"),
		Replacement:       types.ReplacementFalse,
		Details:           []types.ResourceChangeDetail{},
		BeforeContext:     aws.String(`{"Properties":{"Code":{"S3Bucket":"bucket","S3Key":"old.zip"}}}`),
		AfterContext:      aws.String(`{"Properties":{"Code":{"S3Bucket":"bucket","S3Key":"new.zip"}}}`),
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	propertyUpdate(t, getResource(t, d, "ServerlessFunction"), "Code")
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "skips change set entries that still carry a SAM resource type".
func TestSkipsChangeSetEntriesThatStillCarryASAMResourceType(t *testing.T) {
	d := diffWithChangeSet(t, serverlessFunctionTemplate, serverlessFunctionTemplate, changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("ServerlessFunction"),
		ResourceType:      aws.String("AWS::Serverless::Function"),
		Replacement:       types.ReplacementFalse,
		Details:           []types.ResourceChangeDetail{},
		BeforeContext:     aws.String(`{"Properties":{"CodeUri":"s3://bucket/old.zip"}}`),
		AfterContext:      aws.String(`{"Properties":{"CodeUri":"s3://bucket/new.zip"}}`),
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
}

// stackChange returns a Modify of an AWS::CloudFormation::Stack, as the SAM transform turns an AWS::Serverless::Application into, with no details and the contexts given.
func stackChange(id, beforeContext, afterContext string) types.Change {
	return resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String(id),
		ResourceType:      aws.String("AWS::CloudFormation::Stack"),
		Replacement:       types.ReplacementFalse,
		Details:           []types.ResourceChangeDetail{},
		BeforeContext:     aws.String(beforeContext),
		AfterContext:      aws.String(afterContext),
	})
}

// templateURLContext returns a context whose only property is a TemplateURL.
func templateURLContext(templateURL string) string {
	return `{"Properties":{"TemplateURL":"` + templateURL + `"}}`
}

// checkNoPropertyUpdate fails the test if r's named property is changed, as upstream's propertyUpdates[name] being undefined checks.
func checkNoPropertyUpdate(t *testing.T, r *ResourceDifference, name string) {
	t.Helper()
	if p, ok := r.Properties.Get(name); ok && p.IsDifferent() {
		t.Errorf("propertyUpdates has %s: %s to %s", name, format(t, p.Old), format(t, p.New))
	}
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "skips an AWS::Serverless::Application reported as an AWS::CloudFormation::Stack with a regenerated TemplateURL".
func TestSkipsAnAWSServerlessApplicationReportedAsAStackWithARegeneratedTemplateURL(t *testing.T) {
	tmpl := `{"Mappings": {"SARMapping": {"aws": {"semanticVersion": "1.1.671"}}}, "Resources": {"DatabaseRotationSingleUser65F55654": {"Type": "AWS::Serverless::Application", "Properties": {"Location": {"ApplicationId": "arn:aws:serverlessrepo:us-east-1:297356227824:applications/SecretsManagerRDSMySQLRotationSingleUser", "SemanticVersion": {"Fn::FindInMap": ["SARMapping", "aws", "semanticVersion"]}}, "Parameters": {"functionName": "RotationFunction"}}}}}`
	context := func(templateURL string) string {
		return `{"Properties":{"TemplateURL":"` + templateURL + `","Tags":[{"Key":"serverlessrepo:semanticVersion","Value":"1.1.671"}],"Parameters":{"functionName":"RotationFunction"}}}`
	}
	const (
		beforeURL = "https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/123456789012/arn%3Aaws%3Aserverlessrepo%3Aus-east-1%3A297356227824%3Aapplications-SecretsManagerRDSMySQLRotationSingleUser-versions-1.1.671/3ed23c6d.yaml?X-Amz-Date=20261007T103150Z"
		afterURL  = "https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/123456789012/arn%3Aaws%3Aserverlessrepo%3Aus-east-1%3A297356227824%3Aapplications-SecretsManagerRDSMySQLRotationSingleUser-versions-1.1.671/47919d9d.yaml?X-Amz-Date=20261007T104147Z"
	)
	change := stackChange("DatabaseRotationSingleUser65F55654", context(beforeURL), context(afterURL))
	change.ResourceChange.Details = []types.ResourceChangeDetail{propertyDetail("TemplateURL", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/TemplateURL", beforeURL, afterURL))}
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(change))
	checkCount(t, "differenceCount", d.DifferenceCount(), 0)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "ignores a regenerated TemplateURL on an AWS::Serverless::Application when the change set has no contexts".
func TestIgnoresARegeneratedTemplateURLOnAnAWSServerlessApplicationWhenTheChangeSetHasNoContexts(t *testing.T) {
	tmpl := `{"Resources": {"App": {"Type": "AWS::Serverless::Application", "Properties": {"Location": {"ApplicationId": "arn:aws:serverlessrepo:us-east-1:123456789012:applications/App", "SemanticVersion": "1.0.0"}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("App"),
		ResourceType:      aws.String("AWS::CloudFormation::Stack"),
		Replacement:       types.ReplacementFalse,
		Details: []types.ResourceChangeDetail{{Target: &types.ResourceTargetDefinition{
			Attribute:          types.ResourceAttributeProperties,
			Name:               aws.String("TemplateURL"),
			RequiresRecreation: types.RequiresRecreationNever,
			BeforeValue:        aws.String("https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/123456789012/app-versions-1.0.0/a.yaml?X-Amz-Signature=a"),
			AfterValue:         aws.String("https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/123456789012/app-versions-1.0.0/b.yaml?X-Amz-Signature=b"),
		}}},
	})))
	checkCount(t, "differenceCount", d.DifferenceCount(), 0)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "reports deploy-time changes on an AWS::Serverless::Application other than its TemplateURL".
func TestReportsDeployTimeChangesOnAnAWSServerlessApplicationOtherThanItsTemplateURL(t *testing.T) {
	tmpl := `{"Parameters": {"Endpoint": {"Type": "AWS::SSM::Parameter::Value<String>", "Default": "/my/endpoint"}}, "Resources": {"App": {"Type": "AWS::Serverless::Application", "Properties": {"Location": {"ApplicationId": "arn:aws:serverlessrepo:us-east-1:123456789012:applications/App", "SemanticVersion": "1.0.0"}, "Parameters": {"endpoint": {"Ref": "Endpoint"}}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(stackChange("App",
		`{"Properties":{"TemplateURL":"https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.0/a.yaml?X-Amz-Signature=a","Parameters":{"endpoint":"old"}}}`,
		`{"Properties":{"TemplateURL":"https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.0/b.yaml?X-Amz-Signature=b","Parameters":{"endpoint":"new"}}}`,
	)))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := getResource(t, d, "App")
	propertyUpdate(t, r, "Parameters")
	checkNoPropertyUpdate(t, r, "TemplateURL")
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "reports a nested stack TemplateURL change from the change set when %s", a test.each.
func TestReportsANestedStackTemplateURLChangeFromTheChangeSet(t *testing.T) {
	tmpl := `{"Resources": {"Nested": {"Type": "AWS::CloudFormation::Stack", "Properties": {"TemplateURL": {"Ref": "NestedTemplateUrl"}}}}}`
	for _, tt := range []struct{ name, before, after string }{
		{"the URLs have no query string", "https://bucket.s3.amazonaws.com/assets/a.json", "https://bucket.s3.amazonaws.com/assets/b.json"},
		{"the URLs are pre-signed but not from SAR", "https://bucket.s3.amazonaws.com/templates/a.yaml?X-Amz-Signature=a", "https://bucket.s3.amazonaws.com/templates/b.yaml?X-Amz-Signature=b"},
		{"the SAR folder differs", "https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.0/a.yaml?X-Amz-Signature=a", "https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.1/b.yaml?X-Amz-Signature=b"},
		{"the host differs", "https://bucket-a.s3.amazonaws.com/app/a.yaml?X-Amz-Signature=a", "https://bucket-b.s3.amazonaws.com/app/a.yaml?X-Amz-Signature=b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(stackChange("Nested", templateURLContext(tt.before), templateURLContext(tt.after))))
			checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
			propertyUpdate(t, getResource(t, d, "Nested"), "TemplateURL")
		})
	}
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "shows only the location of SAR TemplateURLs that point into different folders".
func TestShowsOnlyTheLocationOfSARTemplateURLsThatPointIntoDifferentFolders(t *testing.T) {
	tmpl := `{"Resources": {"App": {"Type": "AWS::Serverless::Application", "Properties": {"Location": {"ApplicationId": "app", "SemanticVersion": "1.0.0"}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(stackChange("App",
		templateURLContext("https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.0/a.yaml?X-Amz-Signature=a"),
		templateURLContext("https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.1/b.yaml?X-Amz-Signature=b"),
	)))
	p := propertyUpdate(t, getResource(t, d, "App"), "TemplateURL")
	checkValue(t, "TemplateURL.oldValue", p.Old, `"https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.0/"`)
	checkValue(t, "TemplateURL.newValue", p.New, `"https://awsserverlessrepo-changesets-abc123.s3.us-east-1.amazonaws.com/app-versions-1.0.1/"`)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "still reports template changes to SAM resources".
func TestStillReportsTemplateChangesToSAMResources(t *testing.T) {
	tmpl := func(location string) string {
		return `{"Resources": {"ServerlessApp": {"Type": "AWS::Serverless::Application", "Properties": {"Location": "` + location + `"}}}}`
	}
	d := diffWithChangeSet(t, tmpl("https://bucket.s3.amazonaws.com/old.yaml"), tmpl("https://bucket.s3.amazonaws.com/new.yaml"), changeSetOf(stackChange("ServerlessApp", templateURLContext("https://example.com/a.yaml"), templateURLContext("https://example.com/b.yaml"))))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := getResource(t, d, "ServerlessApp")
	propertyUpdate(t, r, "Location")
	checkNoPropertyUpdate(t, r, "TemplateURL")
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "does not add a change set resource when there is no before/after data to diff".
func TestDoesNotAddAChangeSetResourceWhenThereIsNoBeforeAfterDataToDiff(t *testing.T) {
	tmpl := `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Queue"),
		ResourceType:      aws.String("AWS::SQS::Queue"),
		Replacement:       types.ReplacementFalse,
		Details:           []types.ResourceChangeDetail{},
	})))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only resource changes (issue #641)", "surfaces a change set change for a resource present-but-unchanged in the template diff".
func TestSurfacesAChangeSetChangeForAResourcePresentButUnchangedInTheTemplateDiff(t *testing.T) {
	tmpl := func(bucketName string) string {
		return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + bucketName + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}}}`
	}
	d := diffWithChangeSet(t, tmpl("old-bucket"), tmpl("new-bucket"), changeSetOf(
		resourceChange(types.ResourceChange{
			Action:            types.ChangeActionModify,
			LogicalResourceId: aws.String("Bucket"),
			ResourceType:      aws.String("AWS::S3::Bucket"),
			Replacement:       types.ReplacementFalse,
			Details:           []types.ResourceChangeDetail{propertyDetail("BucketName", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil)},
		}),
		queueNameChange(func(rc *types.ResourceChange) { rc.Scope = nil }),
	))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 2)
	queue := getResource(t, d, "Queue")
	checkImpactIs(t, "Queue changeImpact", queue.ChangeImpact(), WillReplace)
	checkValue(t, "QueueName.newValue", propertyUpdate(t, queue, "QueueName").New, `"new-queue-name"`)
}

// template-and-changeset-diff-merger.test.ts: "changeset-only property changes on a resource already in the template diff (issue #641)", "adds the change-set-only property (a hidden replacement) alongside the template change".
func TestAddsTheChangeSetOnlyPropertyAlongsideTheTemplateChange(t *testing.T) {
	tmpl := func(waitTime string) string {
		return `{"Parameters": {"SsmParameterValuetestbugreportC9": {"Type": "AWS::SSM::Parameter::Value<String>", "Default": "x"}}, "Resources": {"Queue": ` + sqsQueueWithArgs(waitTime) + `}}`
	}
	d := diffWithChangeSet(t, tmpl("10"), tmpl("20"), changeSetOf(queueFromChangeset("10", "20")))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	queue := getResource(t, d, "Queue")
	checkImpactIs(t, "ReceiveMessageWaitTimeSeconds changeImpact", propertyUpdate(t, queue, "ReceiveMessageWaitTimeSeconds").Impact, WillUpdate)
	p := propertyUpdate(t, queue, "QueueName")
	checkImpactIs(t, "QueueName changeImpact", p.Impact, WillReplace)
	checkValue(t, "QueueName.oldValue", p.Old, `"newValuechangedddd"`)
	checkValue(t, "QueueName.newValue", p.New, `"newValuesdflkja"`)
	checkImpactIs(t, "changeImpact", queue.ChangeImpact(), WillReplace)
}

// template-and-changeset-diff-merger.test.ts: "changeset with Add action preserves addition diff".
func TestChangesetWithAddActionPreservesAdditionDiff(t *testing.T) {
	d := diffWithChangeSet(t, `{}`,
		`{"Resources": {"NewRole": {"Type": "AWS::IAM::Role", "Properties": {"AssumeRolePolicyDocument": {"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}, "Action": "sts:AssumeRole"}]}}}}}`,
		changeSetOf(resourceChange(types.ResourceChange{Action: types.ChangeActionAdd, LogicalResourceId: aws.String("NewRole"), ResourceType: aws.String("AWS::IAM::Role")})))
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	role := getResource(t, d, "NewRole")
	if !role.IsAddition() {
		t.Error("isAddition = false")
	}
	if !role.IsDifferent() {
		t.Error("isDifferent = false")
	}
}

// The method tests.

// modesOf returns replacement modes written as a JSON object of strings, in its order; "" is upstream's undefined mode.
func modesOf(t *testing.T, s string) *Object {
	t.Helper()
	return template(t, s)
}

// checkChangeSetResource checks what the overlay read of a resource's change.
func checkChangeSetResource(t *testing.T, o *overlay, id, resourceType, modes string) {
	t.Helper()
	r, ok := o.resources[id]
	if !ok {
		t.Fatalf("changeSetResources has no %s", id)
	}
	if r.resourceType != resourceType {
		t.Errorf("%s resourceType = %q, want %q", id, r.resourceType, resourceType)
	}
	checkValue(t, id+" propertyReplacementModes", r.modes, modes)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "TemplateAndChangeSetDiffMerger constructor", "InspectChangeSet correctly parses changeset".
// resourceWasReplaced isn't ported, since nothing reads it.
func TestInspectChangeSetCorrectlyParsesChangeset(t *testing.T) {
	o := newOverlay(utilChangeSet())
	checkCount(t, "len(changeSetResources)", len(o.resources), 2)
	checkChangeSetResource(t, o, "Queue", "AWS::SQS::Queue", `{"ReceiveMessageWaitTimeSeconds":"Never","QueueName":"Always"}`)
	checkChangeSetResource(t, o, "mySsmParameter", "AWS::SSM::Parameter", `{"Value":"Never"}`)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "TemplateAndChangeSetDiffMerger constructor", "TemplateAndChangeSetDiffMerger constructor can handle undefined changeset".
func TestTemplateAndChangeSetDiffMergerConstructorCanHandleUndefinedChangeset(t *testing.T) {
	o := newOverlay(&cloudformation.DescribeChangeSetOutput{})
	checkCount(t, "len(changeSetResources)", len(o.resources), 0)
	checkCount(t, "len(changes)", len(o.changes), 0)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "TemplateAndChangeSetDiffMerger constructor", "TemplateAndChangeSetDiffMerger constructor can handle undefined changes in changset.Changes".
func TestTemplateAndChangeSetDiffMergerConstructorCanHandleUndefinedChangesInChangesetChanges(t *testing.T) {
	o := newOverlay(changeSetOf(types.Change{}))
	checkCount(t, "len(changeSetResources)", len(o.resources), 0)
	checkCount(t, "len(changes)", len(o.changes), 1)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "TemplateAndChangeSetDiffMerger constructor", "TemplateAndChangeSetDiffMerger constructor can handle partially defined changes in changset.Changes".
func TestTemplateAndChangeSetDiffMergerConstructorCanHandlePartiallyDefinedChangesInChangesetChanges(t *testing.T) {
	cs := changeSetWithPartiallyFilledChanges()
	o := newOverlay(cs)
	checkCount(t, "len(changes)", len(o.changes), 2)
	checkCount(t, "len(changeSetResources)", len(o.resources), 2)
	checkChangeSetResource(t, o, "mySsmParameter", unknownResourceType, `{"Value":"Never"}`)
	checkChangeSetResource(t, o, "Queue", unknownResourceType, `{"QueueName":"Always"}`)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "TemplateAndChangeSetDiffMerger constructor", "TemplateAndChangeSetDiffMerger constructor can handle undefined Details in changset.Changes".
func TestTemplateAndChangeSetDiffMergerConstructorCanHandleUndefinedDetailsInChangesetChanges(t *testing.T) {
	o := newOverlay(changeSetWithUndefinedDetails())
	checkCount(t, "len(changeSetResources)", len(o.resources), 1)
	checkChangeSetResource(t, o, "Queue", unknownResourceType, `{}`)
}

func checkReplacementMode(t *testing.T, d types.ResourceChangeDetail, want string) {
	t.Helper()
	if got := replacementMode(d); got != want {
		t.Errorf("replacementMode = %q, want %q", got, want)
	}
}

// template-and-changeset-diff-merger.test.ts: "method tests", "determineChangeSetReplacementMode ", "can evaluate missing Target".
func TestCanEvaluateMissingTarget(t *testing.T) {
	checkReplacementMode(t, types.ResourceChangeDetail{}, modeConditionally)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "determineChangeSetReplacementMode ", "can evaluate missing RequiresRecreation".
func TestCanEvaluateMissingRequiresRecreation(t *testing.T) {
	checkReplacementMode(t, types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{}}, modeConditionally)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "determineChangeSetReplacementMode ", "can evaluate Always and Static".
func TestCanEvaluateAlwaysAndStatic(t *testing.T) {
	checkReplacementMode(t, types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{RequiresRecreation: types.RequiresRecreationAlways}, Evaluation: types.EvaluationTypeStatic}, modeAlways)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "determineChangeSetReplacementMode ", "can evaluate always dynamic".
func TestCanEvaluateAlwaysDynamic(t *testing.T) {
	checkReplacementMode(t, types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{RequiresRecreation: types.RequiresRecreationAlways}, Evaluation: types.EvaluationTypeDynamic}, modeConditionally)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "determineChangeSetReplacementMode ", "missing Evaluation".
func TestMissingEvaluation(t *testing.T) {
	checkReplacementMode(t, types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{RequiresRecreation: types.RequiresRecreationAlways}}, modeAlways)
}

// greatQueue returns an AWS::CDK::GREAT resource's difference with one property, QueueName, changing from old to new, written as JSON, with the given impact.
func greatQueue(t *testing.T, resourceType, old, new string, impact ResourceImpact) *ResourceDifference {
	t.Helper()
	p := newDifference(parse(t, old), true, parse(t, new), true)
	p.Impact = impact
	props := &Collection[*Difference]{}
	props.Set("QueueName", p)
	return &ResourceDifference{
		Old:        template(t, `{"Type": "`+resourceType+`", "Properties": {"QueueName": `+old+`}}`),
		New:        template(t, `{"Type": "`+resourceType+`", "Properties": {"QueueName": `+new+`}}`),
		HasOld:     true,
		HasNew:     true,
		OldType:    resourceType,
		NewType:    resourceType,
		Properties: props,
		Other:      &Collection[*Difference]{},
	}
}

// checkRefined refines Queue's impacts with o, and checks the outcome.
func checkRefined(t *testing.T, o *overlay, queue *ResourceDifference, different bool, impact ResourceImpact) {
	t.Helper()
	o.refineImpacts("Queue", queue)
	if got := queue.IsDifferent(); got != different {
		t.Errorf("isDifferent = %t, want %t", got, different)
	}
	checkImpactIs(t, "changeImpact", queue.ChangeImpact(), impact)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "can handle blank change".
func TestCanHandleBlankChange(t *testing.T) {
	checkRefined(t, newOverlay(&cloudformation.DescribeChangeSetOutput{}), &ResourceDifference{Properties: &Collection[*Difference]{}, Other: &Collection[*Difference]{}}, false, NoChange)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "keeps static changes that are not in changeset".
func TestKeepsStaticChangesThatAreNotInChangeset(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `"first"`, `"second"`, WillUpdate), true, WillUpdate)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "ignores deploy-time-resolved changes that are not in changeset".
func TestIgnoresDeployTimeResolvedChangesThatAreNotInChangeset(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `{"Ref": "Param1"}`, `{"Ref": "Param2"}`, WillUpdate), false, NoChange)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "can handle undefined properties".
func TestCanHandleUndefinedProperties(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {}}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `{"Ref": "Param1"}`, `{"Ref": "Param2"}`, WillUpdate), false, NoChange)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "can handle empty properties".
func TestCanHandleEmptyProperties(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {modes: modesOf(t, `{}`)}}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `{"Ref": "Param1"}`, `{"Ref": "Param2"}`, WillUpdate), false, NoChange)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "can handle property without replacementMode".
func TestCanHandlePropertyWithoutReplacementMode(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {modes: modesOf(t, `{"QueueName": ""}`)}}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `{"Ref": "Param1"}`, `{"Ref": "Param2"}`, WillUpdate), false, NoChange)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "handles Never case".
func TestHandlesNeverCase(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {modes: modesOf(t, `{"QueueName": "Never"}`)}}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `"first"`, `"second"`, NoChange), true, WillUpdate)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "handles Conditionally case".
func TestHandlesConditionallyCase(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {modes: modesOf(t, `{"QueueName": "Conditionally"}`)}}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `"first"`, `"second"`, NoChange), true, MayReplace)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "handles Always case".
func TestHandlesAlwaysCase(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {modes: modesOf(t, `{"QueueName": "Always"}`)}}}
	checkRefined(t, o, greatQueue(t, "AWS::CDK::GREAT", `"first"`, `"second"`, NoChange), true, WillReplace)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "overrideDiffResourceChangeImpactWithChangeSetChangeImpact", "returns if AWS::Serverless is resourcetype".
// WILL_ORPHAN shows that the change set is ignored.
func TestReturnsIfAWSServerlessIsResourcetype(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {modes: modesOf(t, `{"QueueName": "Always"}`)}}}
	queue := greatQueue(t, "AAWS::Serverless::IDK", `"first"`, `"second"`, WillOrphan)
	queue.OldType, queue.NewType = "AWS::Serverless::IDK", "AWS::Serverless::IDK"
	checkRefined(t, o, queue, true, WillOrphan)
}

// sqsQueue returns an AWS::SQS::Queue resource's difference from two resources written as JSON, with the given property differences.
func sqsQueue(t *testing.T, resourceType, old, new string, props map[string]*Difference) *ResourceDifference {
	t.Helper()
	c := &Collection[*Difference]{}
	for name, p := range props {
		c.Set(name, p)
	}
	return &ResourceDifference{Old: template(t, old), New: template(t, new), HasOld: true, HasNew: true, OldType: resourceType, NewType: resourceType, Properties: c, Other: &Collection[*Difference]{}}
}

func withImpact(d *Difference, impact ResourceImpact) *Difference {
	d.Impact = impact
	return d
}

// template-and-changeset-diff-merger.test.ts: "method tests", "addChangeSetPropertiesNotInTemplateDiff", "adds a change-set-only property with the impact derived from the change set".
func TestAddsAChangeSetOnlyPropertyWithTheImpactDerivedFromTheChangeSet(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {resourceType: "AWS::SQS::Queue", modes: modesOf(t, `{"QueueName": "Always"}`)}}}
	queue := sqsQueue(t, "AWS::SQS::Queue",
		`{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}, "Other": "a"}}`,
		`{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}, "Other": "b"}}`,
		map[string]*Difference{"Other": withImpact(newDifference("a", true, "b", true), WillUpdate)})
	o.addProperties("Queue", queue)
	p := propertyUpdate(t, queue, "QueueName")
	checkImpactIs(t, "QueueName changeImpact", p.Impact, WillReplace)
	if !p.IsDifferent() {
		t.Error("QueueName isDifferent = false")
	}
	checkImpactIs(t, "changeImpact", queue.ChangeImpact(), WillReplace)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "addChangeSetPropertiesNotInTemplateDiff", "does not clobber a property already present in the template diff".
func TestDoesNotClobberAPropertyAlreadyPresentInTheTemplateDiff(t *testing.T) {
	existing := withImpact(newDifference("a", true, "b", true), WillUpdate)
	o := &overlay{resources: map[string]changeSetResource{"Queue": {resourceType: "AWS::SQS::Queue", modes: modesOf(t, `{"QueueName": "Always"}`)}}}
	queue := sqsQueue(t, "AWS::SQS::Queue", `{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "a"}}`, `{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "b"}}`, map[string]*Difference{"QueueName": existing})
	o.addProperties("Queue", queue)
	if p := propertyUpdate(t, queue, "QueueName"); p != existing {
		t.Errorf("QueueName = %s, want the template's difference", describe(t, p))
	}
	checkImpactIs(t, "QueueName changeImpact", existing.Impact, WillUpdate)
}

// template-and-changeset-diff-merger.test.ts: "method tests", "addChangeSetPropertiesNotInTemplateDiff", "skips SAM resources (changeset describes the transformed resource)".
func TestSkipsSAMResourcesChangesetDescribesTheTransformedResource(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Fn": {resourceType: "AWS::Serverless::Function", modes: modesOf(t, `{"CodeUri": "Always"}`)}}}
	fn := sqsQueue(t, "AWS::Serverless::Function", `{"Type": "AWS::Serverless::Function", "Properties": {"CodeUri": "a"}}`, `{"Type": "AWS::Serverless::Function", "Properties": {"CodeUri": "a"}}`, nil)
	o.addProperties("Fn", fn)
	if p, ok := fn.Properties.Get("CodeUri"); ok && p.IsDifferent() {
		t.Error("propertyUpdates has CodeUri")
	}
	if fn.IsDifferent() {
		t.Error("isDifferent = true")
	}
}

// template-and-changeset-diff-merger.test.ts: "method tests", "addChangeSetPropertiesNotInTemplateDiff", "does nothing when the resource is not in the change set".
func TestDoesNothingWhenTheResourceIsNotInTheChangeSet(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{}}
	queue := sqsQueue(t, "AWS::SQS::Queue", `{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "a"}}`, `{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "b"}}`, map[string]*Difference{"QueueName": withImpact(newDifference("a", true, "b", true), WillUpdate)})
	o.addProperties("Queue", queue)
	if got := names(queue.Properties.Changes()); len(got) != 1 || got[0] != "QueueName" {
		t.Errorf("propertyUpdates = %q, want [QueueName]", got)
	}
	checkImpactIs(t, "QueueName changeImpact", propertyUpdate(t, queue, "QueueName").Impact, WillUpdate)
}
