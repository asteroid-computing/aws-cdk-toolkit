// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test at the pinned commit, as J.2-D9 and EJ-7 list them: diff-template.test.ts, the equality and normalization tests of template-and-changeset-diff-merger.test.ts, and the model assertions of format-foreach.test.ts's integration tests.
// Each names its upstream test.
// The five merger tests that pass an empty change set, {}, pass none here, which changes nothing for them (EJ-7); J.3 runs them again with the change set.
// "diffing any two arbitrary templates should not crash" is FuzzFullDiff, in fuzz_test.go.

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// template returns a JSON object as a template.
func template(t testing.TB, s string) *Object {
	t.Helper()
	o, ok := parse(t, s).(*Object)
	if !ok {
		t.Fatalf("%s is not an object", s)
	}
	return o
}

// diffTemplates returns FullDiff of two templates.
func diffTemplates(_ testing.TB, current, new *Object, opts Options) *TemplateDiff {
	return FullDiff(current, new, opts)
}

// fullDiff returns FullDiff of two templates written as JSON, without a change set.
func fullDiff(t testing.TB, current, new string) *TemplateDiff {
	t.Helper()
	return diffTemplates(t, template(t, current), template(t, new), Options{})
}

// changedResource returns the resource's change from d's changed resources, failing if it isn't among them.
func changedResource(t *testing.T, d *TemplateDiff, id string) *ResourceDifference {
	t.Helper()
	for name, r := range d.Resources.Changes() {
		if name == id {
			return r
		}
	}
	t.Fatalf("resources.changes has no %s", id)
	return nil
}

// describe writes a difference as upstream's tests compare one: its values, missing ones as undefined, its impact and whether it differs.
func describe(t testing.TB, d *Difference) string {
	t.Helper()
	side := func(v any, has bool) string {
		if !has {
			return "undefined"
		}
		return format(t, v)
	}
	return "old=" + side(d.Old, d.HasOld) + " new=" + side(d.New, d.HasNew) + " impact=" + string(d.Impact) + " different=" + map[bool]string{true: "true", false: "false"}[d.Different]
}

// propertyUpdates describes a resource's changed properties, as upstream's propertyUpdates holds them.
func propertyUpdates(t testing.TB, r *ResourceDifference) map[string]string {
	t.Helper()
	m := map[string]string{}
	for name, d := range r.Properties.Changes() {
		m[name] = describe(t, d)
	}
	return m
}

func checkPropertyUpdates(t *testing.T, r *ResourceDifference, want map[string]string) {
	t.Helper()
	if got := propertyUpdates(t, r); !maps.Equal(got, want) {
		t.Errorf("propertyUpdates = %v\nwant %v", got, want)
	}
}

func checkCount(t *testing.T, what string, got, want int) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %d, want %d", what, got, want)
	}
}

const bucketPolicyResource = `{"Type": "AWS::S3::BucketPolicy", "Properties": {"PolicyDocument": {"foo": "Bar"}, "Bucket": {"Ref": "BucketResource"}}}`

// diff-template.test.ts: "when there is no difference".
func TestWhenThereIsNoDifference(t *testing.T) {
	tmpl := `{"Resources": {"BucketPolicyResource": ` + bucketPolicyResource + `, "BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "ShineyBucketName"}}}}`
	checkCount(t, "differenceCount", fullDiff(t, tmpl, tmpl).DifferenceCount(), 0)
}

// diff-template.test.ts: "when a resource is created".
func TestWhenAResourceIsCreated(t *testing.T) {
	d := fullDiff(t, `{"Resources": {}}`, `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "BucketResource")
	if !r.IsAddition() {
		t.Error("isAddition = false")
	}
	if r.NewType != "AWS::S3::Bucket" {
		t.Errorf("newResourceType = %q", r.NewType)
	}
	if got := r.ChangeImpact(); got != WillCreate {
		t.Errorf("changeImpact = %s, want %s", got, WillCreate)
	}
}

// diff-template.test.ts: "when a resource is deleted (no DeletionPolicy)".
func TestWhenAResourceIsDeletedNoDeletionPolicy(t *testing.T) {
	d := fullDiff(t, `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}, "BucketPolicyResource": `+bucketPolicyResource+`}}`, `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "BucketPolicyResource")
	if !r.IsRemoval() {
		t.Error("isRemoval = false")
	}
	if r.OldType != "AWS::S3::BucketPolicy" {
		t.Errorf("oldResourceType = %q", r.OldType)
	}
	if got := r.ChangeImpact(); got != WillDestroy {
		t.Errorf("changeImpact = %s, want %s", got, WillDestroy)
	}
}

// diff-template.test.ts: "when a resource is deleted (DeletionPolicy=%s)", a test.each.
func TestWhenAResourceIsDeletedDeletionPolicy(t *testing.T) {
	for _, policy := range []string{"Retain", "RetainExceptOnCreate"} {
		t.Run(policy, func(t *testing.T) {
			d := fullDiff(t, `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}, "BucketPolicyResource": {"Type": "AWS::S3::BucketPolicy", "DeletionPolicy": "`+policy+`", "Properties": {"PolicyDocument": {"foo": "Bar"}, "Bucket": {"Ref": "BucketResource"}}}}}`, `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}}}`)
			checkCount(t, "differenceCount", d.DifferenceCount(), 1)
			checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
			r := changedResource(t, d, "BucketPolicyResource")
			if !r.IsRemoval() {
				t.Error("isRemoval = false")
			}
			if r.OldType != "AWS::S3::BucketPolicy" {
				t.Errorf("oldResourceType = %q", r.OldType)
			}
			if got := r.ChangeImpact(); got != WillOrphan {
				t.Errorf("changeImpact = %s, want %s", got, WillOrphan)
			}
		})
	}
}

// diff-template.test.ts: "when a property changes".
func TestWhenAPropertyChanges(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"QueueResource": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "ShineyBucketName"}}}}`,
		`{"Resources": {"QueueResource": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "ShineyBucketName-v2"}}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "BucketResource")
	if r.OldType != "AWS::S3::Bucket" {
		t.Errorf("oldResourceType = %q", r.OldType)
	}
	checkPropertyUpdates(t, r, map[string]string{"BucketName": `old="ShineyBucketName" new="ShineyBucketName-v2" impact=WILL_REPLACE different=true`})
}

// diff-template.test.ts: "change in dependencies counts as a simple update".
func TestChangeInDependenciesCountsAsASimpleUpdate(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "DependsOn": ["SomeResource"]}}}`,
		`{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "DependsOn": ["SomeResource", "SomeOtherResource"]}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	if got := changedResource(t, d, "BucketResource").ChangeImpact(); got != WillUpdate {
		t.Errorf("changeImpact = %s, want %s", got, WillUpdate)
	}
}

// diff-template.test.ts: "when a property is deleted".
func TestWhenAPropertyIsDeleted(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"QueueResource": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "ShineyBucketName"}}}}`,
		`{"Resources": {"QueueResource": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket"}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "BucketResource")
	if r.OldType != "AWS::S3::Bucket" {
		t.Errorf("oldResourceType = %q", r.OldType)
	}
	checkPropertyUpdates(t, r, map[string]string{"BucketName": `old="ShineyBucketName" new=undefined impact=WILL_REPLACE different=true`})
}

// diff-template.test.ts: "when a property is added".
func TestWhenAPropertyIsAdded(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"QueueResource": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket"}}}`,
		`{"Resources": {"QueueResource": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "ShineyBucketName"}}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "BucketResource")
	if r.OldType != "AWS::S3::Bucket" {
		t.Errorf("oldResourceType = %q", r.OldType)
	}
	checkPropertyUpdates(t, r, map[string]string{"BucketName": `old=undefined new="ShineyBucketName" impact=WILL_REPLACE different=true`})
}

// diff-template.test.ts: "when a resource type changed".
func TestWhenAResourceTypeChanged(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"BucketResource": {"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "PolicyName"}}}}`,
		`{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "BucketName"}}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "BucketResource")
	if r.OldType != "AWS::IAM::Policy" || r.NewType != "AWS::S3::Bucket" {
		t.Errorf("types = %q, %q", r.OldType, r.NewType)
	}
	if got := r.ChangeImpact(); got != WillReplace {
		t.Errorf("changeImpact = %s, want %s", got, WillReplace)
	}
}

// diff-template.test.ts: "resource replacement is tracked through references".
func TestResourceReplacementIsTrackedThroughReferences(t *testing.T) {
	tmpl := func(name string) string {
		return `{"Resources": {
			"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `"}},
			"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "Bucket"}}},
			"Topic": {"Type": "AWS::SNS::Topic", "Properties": {"TopicName": {"Ref": "Queue"}}}}}`
	}
	d := fullDiff(t, tmpl("Name1"), tmpl("Name2"))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 3)
}

// diff-template.test.ts: "adding and removing quotes from a numeric property causes no changes".
func TestAddingAndRemovingQuotesFromANumericPropertyCausesNoChanges(t *testing.T) {
	tmpl := func(maxAge string) string {
		return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"CorsConfiguration": {"CorsRules": [{"AllowedMethods": ["GET"], "AllowedOrigins": ["*"], "MaxAge": ` + maxAge + `}]}}}}}`
	}
	checkCount(t, "resources.differenceCount", fullDiff(t, tmpl(`10`), tmpl(`"10"`)).Resources.DifferenceCount(), 0)
	checkCount(t, "resources.differenceCount, reversed", fullDiff(t, tmpl(`"10"`), tmpl(`10`)).Resources.DifferenceCount(), 0)
}

// diff-template.test.ts: "versions are correctly detected as not numbers".
func TestVersionsAreCorrectlyDetectedAsNotNumbers(t *testing.T) {
	tmpl := func(version string) string {
		return `{"Resources": {"ImageBuilderComponent": {"Type": "AWS::ImageBuilder::Component", "Properties": {"Platform": "Linux", "Version": "` + version + `"}}}}`
	}
	checkCount(t, "resources.differenceCount", fullDiff(t, tmpl("0.0.1"), tmpl("0.0.2")).Resources.DifferenceCount(), 1)
}

// diff-template.test.ts: "boolean properties are considered equal with their stringified counterparts".
func TestBooleanPropertiesAreConsideredEqualWithTheirStringifiedCounterparts(t *testing.T) {
	tmpl := func(v string) string {
		return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"PublicAccessBlockConfiguration": {"BlockPublicAcls": ` + v + `}}}}}`
	}
	checkCount(t, "differenceCount", fullDiff(t, tmpl(`"true"`), tmpl(`true`)).DifferenceCount(), 0)
}

// diff-template.test.ts: "when a property changes including equivalent DependsOn".
func TestWhenAPropertyChangesIncludingEquivalentDependsOn(t *testing.T) {
	current := `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "DependsOn": ["SomeResource"], "BucketName": "ShineyBucketName"}}}`
	new := `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "DependsOn": ["SomeResource"], "BucketName": "ShineyBucketName-v2"}}}`
	checkCount(t, "resources.differenceCount", fullDiff(t, current, new).Resources.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount, reversed", fullDiff(t, new, current).Resources.DifferenceCount(), 1)
}

// diff-template.test.ts: "reports a change when a string property with a number-like format changes from '%s' to '%s'", a test.each.
func TestReportsAChangeWhenAStringPropertyWithANumberLikeFormatChanges(t *testing.T) {
	for _, tt := range [][2]string{
		{"0.31.1-prod", "0.31.2-prod"},
		{"8.0.5.5.4-identifier", "8.0.5.5.5-identifier"},
		{"1.1.1.1", "1.1.1.2"},
		{"1.2.3", "1.2.4"},
		{"2.2.2.2", "2.2.3.2"},
		{"3.3.3.3", "3.4.3.3"},
		{"2021-10-23T06:07:08.000Z", "2021-10-23T09:10:11.123Z"},
	} {
		t.Run(tt[0]+" to "+tt[1], func(t *testing.T) {
			tmpl := func(tag string) string {
				return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"Tags": ["` + tag + `"]}}}}`
			}
			d := fullDiff(t, tmpl(tt[0]), tmpl(tt[1]))
			checkCount(t, "differenceCount", d.DifferenceCount(), 1)
			checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
			r := changedResource(t, d, "BucketResource")
			if r.OldType != "AWS::S3::Bucket" {
				t.Errorf("oldResourceType = %q", r.OldType)
			}
			checkPropertyUpdates(t, r, map[string]string{"Tags": `old=["` + tt[0] + `"] new=["` + tt[1] + `"] impact=WILL_UPDATE different=true`})
		})
	}
}

// diff-template.test.ts: "when a property with a number-like format doesn't change".
func TestWhenAPropertyWithANumberLikeFormatDoesntChange(t *testing.T) {
	tmpl := `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "Properties": {"Tags": ["0.31.1-prod", "8.0.5.5.4-identifier", "1.1.1.1", "1.2.3"]}}}}`
	d := fullDiff(t, tmpl, tmpl)
	checkCount(t, "differenceCount", d.DifferenceCount(), 0)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
	for name := range d.Resources.Changes() {
		t.Errorf("resources.changes has %s", name)
	}
}

// diff-template.test.ts: "handles a resource changing its Type".
// Upstream compares the difference's private fields; this checks the same values through the Go fields and methods.
func TestHandlesAResourceChangingItsType(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"FunctionApi": {"Type": "AWS::Serverless::Api", "Properties": {"StageName": "prod"}}}}`,
		`{"Resources": {"FunctionApi": {"Type": "AWS::ApiGateway::RestApi"}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	r := changedResource(t, d, "FunctionApi")
	if r.IsAddition() || r.IsRemoval() || !r.HasOld || !r.HasNew {
		t.Errorf("isAddition = %t, isRemoval = %t, HasOld = %t, HasNew = %t", r.IsAddition(), r.IsRemoval(), r.HasOld, r.HasNew)
	}
	if got, want := format(t, r.New), `{"Type":"AWS::ApiGateway::RestApi"}`; got != want {
		t.Errorf("newValue = %s, want %s", got, want)
	}
	if got, want := format(t, r.Old), `{"Type":"AWS::Serverless::Api","Properties":{"StageName":"prod"}}`; got != want {
		t.Errorf("oldValue = %s, want %s", got, want)
	}
	for name := range r.Properties.All() {
		t.Errorf("propertyDiffs has %s", name)
	}
	for name := range r.Other.All() {
		t.Errorf("otherDiffs has %s", name)
	}
	if r.OldType != "AWS::Serverless::Api" || r.NewType != "AWS::ApiGateway::RestApi" {
		t.Errorf("resourceTypes = %q, %q", r.OldType, r.NewType)
	}
	if r.Import || r.Move != nil {
		t.Errorf("Import = %t, Move = %v", r.Import, r.Move)
	}
}

// diff-template.test.ts: "metadata changes are rendered in the diff".
func TestMetadataChangesAreRenderedInTheDiff(t *testing.T) {
	tmpl := func(path string) string {
		return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "BucketName": "magic-bucket", "Metadata": {"aws:cdk:path": "` + path + `"}}}}`
	}
	checkCount(t, "differenceCount", fullDiff(t, tmpl("/foo/BucketResource"), tmpl("/bar/BucketResource")).DifferenceCount(), 1)
	checkCount(t, "resources.differenceCount, reversed", fullDiff(t, tmpl("/bar/BucketResource"), tmpl("/foo/BucketResource")).Resources.DifferenceCount(), 1)
}

// template-and-changeset-diff-merger.test.ts: "Fn::GetAtt short form and long form are equivalent".
func TestFnGetAttShortFormAndLongFormAreEquivalent(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "BucketName"}}}, "Outputs": {"BucketArnOneWay": {"Fn::GetAtt": ["BucketName", "Arn"]}, "BucketArnAnotherWay": {"Fn::GetAtt": "BucketName.Arn"}}}`,
		`{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "BucketName"}}}, "Outputs": {"BucketArnOneWay": {"Fn::GetAtt": "BucketName.Arn"}, "BucketArnAnotherWay": {"Fn::GetAtt": ["BucketName", "Arn"]}}}`)
	checkCount(t, "differenceCount", d.DifferenceCount(), 0)
}

// dependsOnTemplate is a template with a bucket depending on dependsOn, written as JSON.
func dependsOnTemplate(dependsOn string) string {
	return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket", "DependsOn": ` + dependsOn + `}}}`
}

// checkDependsOn checks both directions of a diff between two DependsOn values.
func checkDependsOn(t *testing.T, before, after string, want int) {
	t.Helper()
	checkCount(t, "resources.differenceCount", fullDiff(t, dependsOnTemplate(before), dependsOnTemplate(after)).Resources.DifferenceCount(), want)
	checkCount(t, "resources.differenceCount, reversed", fullDiff(t, dependsOnTemplate(after), dependsOnTemplate(before)).Resources.DifferenceCount(), want)
}

// template-and-changeset-diff-merger.test.ts: "single element arrays are equivalent to the single element in DependsOn expressions".
func TestSingleElementArraysAreEquivalentToTheSingleElementInDependsOnExpressions(t *testing.T) {
	checkDependsOn(t, `["SomeResource"]`, `"SomeResource"`, 0)
}

// template-and-changeset-diff-merger.test.ts: "array equivalence is independent of element order in DependsOn expressions".
func TestArrayEquivalenceIsIndependentOfElementOrderInDependsOnExpressions(t *testing.T) {
	checkDependsOn(t, `["SomeResource", "AnotherResource"]`, `["AnotherResource", "SomeResource"]`, 0)
}

// template-and-changeset-diff-merger.test.ts: "arrays of different length are considered unequal in DependsOn expressions".
func TestArraysOfDifferentLengthAreConsideredUnequalInDependsOnExpressions(t *testing.T) {
	checkDependsOn(t, `["SomeResource", "AnotherResource", "LastResource"]`, `["AnotherResource", "SomeResource"]`, 1)
}

// template-and-changeset-diff-merger.test.ts: "same-length DependsOn arrays with different elements are unequal: %j vs %j", a test.each.
func TestSameLengthDependsOnArraysWithDifferentElementsAreUnequal(t *testing.T) {
	for _, tt := range [][2]string{
		{`["SomeResource","AnotherResource"]`, `["ThirdResource","FourthResource"]`},
		{`["SomeResource","AnotherResource"]`, `["SomeResource","FourthResource"]`},
		{`["SomeResource","AnotherResource","ThirdResource"]`, `["AnotherResource","ThirdResource","FourthResource"]`},
		{`["SomeResource","SomeResource"]`, `["SomeResource","AnotherResource"]`},
	} {
		t.Run(tt[0]+" vs "+tt[1], func(t *testing.T) {
			checkDependsOn(t, tt[0], tt[1], 1)
		})
	}
}

// template-and-changeset-diff-merger.test.ts: "DependsOn arrays with the same elements in a different order are equal, and inputs are not mutated".
func TestDependsOnArraysWithTheSameElementsInADifferentOrderAreEqualAndInputsAreNotMutated(t *testing.T) {
	current := template(t, dependsOnTemplate(`["SomeResource", "AnotherResource", "SomeResource"]`))
	new := template(t, dependsOnTemplate(`["SomeResource", "SomeResource", "AnotherResource"]`))
	d := diffTemplates(t, current, new, Options{})
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
	if got, want := format(t, current), `{"Resources":{"BucketResource":{"Type":"AWS::S3::Bucket","DependsOn":["SomeResource","AnotherResource","SomeResource"]}}}`; got != want {
		t.Errorf("current template after the diff = %s, want %s", got, want)
	}
	if got, want := format(t, new), `{"Resources":{"BucketResource":{"Type":"AWS::S3::Bucket","DependsOn":["SomeResource","SomeResource","AnotherResource"]}}}`; got != want {
		t.Errorf("new template after the diff = %s, want %s", got, want)
	}
}

// template-and-changeset-diff-merger.test.ts: "fullDiff does not mutate its input templates (issue #1575)", "DependsOn array order on the input is preserved (not sorted)".
func TestDependsOnArrayOrderOnTheInputIsPreserved(t *testing.T) {
	src := `{"Resources": {"Function": {"Type": "AWS::Lambda::Function", "Properties": {}, "DependsOn": ["FnServiceRoleDefaultPolicy", "FnServiceRole"]}}}`
	current, new := template(t, src), template(t, src)
	want := format(t, current)
	diffTemplates(t, current, new, Options{})
	if got := format(t, current); got != want {
		t.Errorf("current template after the diff = %s, want %s", got, want)
	}
	if got := format(t, new); got != want {
		t.Errorf("new template after the diff = %s, want %s", got, want)
	}
	if !strings.Contains(want, `"DependsOn":["FnServiceRoleDefaultPolicy","FnServiceRole"]`) {
		t.Errorf("the input's DependsOn isn't in its original order: %s", want)
	}
}

// template-and-changeset-diff-merger.test.ts: "fullDiff does not mutate its input templates (issue #1575)", "Fn::GetAtt short form on the input is not rewritten to an array".
func TestFnGetAttShortFormOnTheInputIsNotRewrittenToAnArray(t *testing.T) {
	src := `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {}}}, "Outputs": {"Arn": {"Value": {"Fn::GetAtt": "Bucket.Arn"}}}}`
	current, new := template(t, src), template(t, src)
	diffTemplates(t, current, new, Options{})
	outputs, _ := current.Get("Outputs")
	arn, _ := outputs.(*Object).Get("Arn")
	value, _ := arn.(*Object).Get("Value")
	if got, _ := value.(*Object).Get("Fn::GetAtt"); got != "Bucket.Arn" {
		t.Errorf("current template's Fn::GetAtt = %#v, want \"Bucket.Arn\"", got)
	}
}

// template-and-changeset-diff-merger.test.ts: "fullDiff does not mutate its input templates (issue #1575)", "the diff is still computed correctly while leaving inputs intact".
func TestTheDiffIsStillComputedCorrectlyWhileLeavingInputsIntact(t *testing.T) {
	current := template(t, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "DependsOn": ["B", "A"]}}}`)
	new := template(t, `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "DependsOn": ["A", "B"]}}}`)
	d := diffTemplates(t, current, new, Options{})
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
	if got := format(t, current); !strings.Contains(got, `"DependsOn":["B","A"]`) {
		t.Errorf("current template after the diff = %s", got)
	}
	if got := format(t, new); !strings.Contains(got, `"DependsOn":["A","B"]`) {
		t.Errorf("new template after the diff = %s", got)
	}
}

// forEachTemplate is a template whose Resources hold resources, written as JSON members.
func forEachTemplate(resources string) string {
	return `{"Resources": {` + resources + `}}`
}

// format-foreach.test.ts: "adding a ForEach resource produces diff output", its model assertions; J.5 checks its text.
func TestAddingAForEachResourceProducesDiffOutput(t *testing.T) {
	d := fullDiff(t, forEachTemplate(``), forEachTemplate(`"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "app-${Env}"}}}]`))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
}

// format-foreach.test.ts: "removing a ForEach resource produces diff output", its model assertions; J.5 checks its text.
func TestRemovingAForEachResourceProducesDiffOutput(t *testing.T) {
	d := fullDiff(t, forEachTemplate(`"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]`), forEachTemplate(``))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
}

// format-foreach.test.ts: "updating a ForEach resource produces diff output", its model assertions; J.5 checks its text.
func TestUpdatingAForEachResourceProducesDiffOutput(t *testing.T) {
	d := fullDiff(t,
		forEachTemplate(`"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "old-${Env}"}}}]`),
		forEachTemplate(`"Fn::ForEach::Env": [["dev", "staging", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "new-${Env}"}}}]`))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
}

// format-foreach.test.ts: "unchanged ForEach resource produces no diff".
func TestUnchangedForEachResourceProducesNoDiff(t *testing.T) {
	tmpl := template(t, forEachTemplate(`"Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]`))
	checkCount(t, "resources.differenceCount", diffTemplates(t, tmpl, tmpl, Options{}).Resources.DifferenceCount(), 0)
}

// format-foreach.test.ts: "ForEach alongside regular resources diffs correctly", its model assertions; J.5 checks its text.
func TestForEachAlongsideRegularResourcesDiffsCorrectly(t *testing.T) {
	d := fullDiff(t, forEachTemplate(``), forEachTemplate(`"MyBucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "solo"}}, "Fn::ForEach::Env": [["dev", "prod"], {"Bucket${Env}": {"Type": "AWS::S3::Bucket", "Properties": {}}}]`))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 2)
	var ids []string
	for id := range d.Resources.Changes() {
		ids = append(ids, id)
	}
	if want := []string{"MyBucket", "Fn::ForEach::Env"}; !slices.Equal(ids, want) {
		t.Errorf("changed resources = %q, want %q", ids, want)
	}
}

// joinedJSON is diff-template.test.ts's json: Stack.toJsonString({ stack: Aws.STACK_NAME, ...values }) stored in a string property, written as JSON, with the members after stack's given as they are written inside a JSON string.
func joinedJSON(members string) string {
	return `{"Fn::Join": ["", ["{\"stack\":\"", {"Ref": "AWS::StackName"}, "\",` + members + `}"]]}`
}

// paramTemplate is diff-template.test.ts's template: a String SSM parameter with properties, written as JSON members.
func paramTemplate(t *testing.T, properties string) *Object {
	t.Helper()
	return template(t, `{"Resources": {"Param": {"Type": "AWS::SSM::Parameter", "Properties": {"Type": "String", `+properties+`}}}}`)
}

// paramChange is diff-template.test.ts's change: a change set that modifies Param and names properties, none requiring recreation.
func paramChange(properties ...string) *cloudformation.DescribeChangeSetOutput {
	var details []types.ResourceChangeDetail
	for _, name := range properties {
		details = append(details, types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String(name), RequiresRecreation: types.RequiresRecreationNever}})
	}
	return changeSetOf(resourceChange(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Param"), ResourceType: aws.String("AWS::SSM::Parameter"), Details: details}))
}

func checkHidden(t *testing.T, got []HiddenProperty, want ...HiddenProperty) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("PropertiesHiddenByChangeSet = %v, want %v", got, want)
	}
}

// hiddenValue is diff-template.test.ts's hiddenValue.
var hiddenValue = HiddenProperty{LogicalID: "Param", Property: "Value"}

// diff-template.test.ts: "propertiesHiddenByChangeSet (https://github.com/aws/aws-cdk-cli/issues/2036)", "returns a property whose value contains a token when the change set leaves out the resource".
func TestPropertiesHiddenByChangeSetReturnsATokenPropertyWhenTheChangeSetLeavesOutTheResource(t *testing.T) {
	before := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\"`))
	after := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\",\"b\":\"2\"`))
	checkHidden(t, PropertiesHiddenByChangeSet(before, after, changeSetOf()), hiddenValue)
}

// diff-template.test.ts: "propertiesHiddenByChangeSet (https://github.com/aws/aws-cdk-cli/issues/2036)", "returns a property whose value contains a token when the change set lists the resource without it".
func TestPropertiesHiddenByChangeSetReturnsATokenPropertyWhenTheChangeSetListsTheResourceWithoutIt(t *testing.T) {
	before := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\"`)+`, "Description": "d1"`)
	after := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\",\"b\":\"2\"`)+`, "Description": "d2"`)
	checkHidden(t, PropertiesHiddenByChangeSet(before, after, paramChange("Description")), hiddenValue)
}

// diff-template.test.ts: "propertiesHiddenByChangeSet (https://github.com/aws/aws-cdk-cli/issues/2036)", "returns nothing when the change set mentions the change".
func TestPropertiesHiddenByChangeSetReturnsNothingWhenTheChangeSetMentionsTheChange(t *testing.T) {
	before := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\"`))
	after := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\",\"b\":\"2\"`))
	checkHidden(t, PropertiesHiddenByChangeSet(before, after, paramChange("Value")))
}

// diff-template.test.ts: "propertiesHiddenByChangeSet (https://github.com/aws/aws-cdk-cli/issues/2036)", "returns nothing for an unchanged value with a token, when another property of the resource changes".
func TestPropertiesHiddenByChangeSetReturnsNothingForAnUnchangedTokenValue(t *testing.T) {
	before := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\"`)+`, "Description": "d1"`)
	after := paramTemplate(t, `"Value": `+joinedJSON(`\"a\":\"1\"`)+`, "Description": "d2"`)
	checkHidden(t, PropertiesHiddenByChangeSet(before, after, paramChange("Description")))
}

// diff-template.test.ts: "propertiesHiddenByChangeSet (https://github.com/aws/aws-cdk-cli/issues/2036)", "returns nothing for a static value, whether the change set leaves out the resource or only the property".
func TestPropertiesHiddenByChangeSetReturnsNothingForAStaticValue(t *testing.T) {
	before := paramTemplate(t, `"Value": "{\"a\":\"1\"}", "Description": "d1"`)
	after := paramTemplate(t, `"Value": "{\"a\":\"1\",\"b\":\"2\"}", "Description": "d2"`)
	checkHidden(t, PropertiesHiddenByChangeSet(before, after, changeSetOf()))
	checkHidden(t, PropertiesHiddenByChangeSet(before, after, paramChange("Description")))
}
