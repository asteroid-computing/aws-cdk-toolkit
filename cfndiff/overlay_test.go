// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// The tests in this file pin the overlay's behaviour beyond upstream's tests, each row confirmed by running upstream's code (J.3-D8).

// bucketWithMetadata is a template with a bucket, its BucketName and, unless metadata is empty, its Metadata, written as JSON.
func bucketWithMetadata(name, metadata string) string {
	b := `"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `"}`
	if metadata != "" {
		b += `, "Metadata": ` + metadata
	}
	return `{"Resources": {"Bucket": {` + b + `}}}`
}

func bucketNameChange(recreation types.RequiresRecreation) types.Change {
	return resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Bucket"),
		ResourceType:      aws.String("AWS::S3::Bucket"),
		Details:           []types.ResourceChangeDetail{propertyDetail("BucketName", recreation, types.EvaluationTypeStatic, nil)},
	})
}

// J.3-D3: removing a resource's Metadata with a change set present hides the metadata change, as any other metadata change is hidden; upstream's diff threw "oldValue and newValue are both undefined!" in each of these cases until toolkit-lib 1.46.0 (aws-cdk-cli#1741).
// The hidden difference keeps its values, with Different cleared.
func TestRemovedMetadataWithChangeSet(t *testing.T) {
	const path = `{"aws:cdk:path": "Stack/Bucket/Resource"}`
	hidden := func(t *testing.T, r *ResourceDifference) {
		t.Helper()
		m, ok := r.Other.Get("Metadata")
		if !ok {
			t.Fatal("no Metadata difference")
		}
		if got, want := describe(t, m), `old=`+format(t, parse(t, path))+` new=undefined impact= different=false`; got != want {
			t.Errorf("Metadata = %s, want %s", got, want)
		}
	}
	for _, tt := range []struct {
		name    string
		new     string
		changes []types.Change
		count   int // the differences left: the BucketName change, where there is one
	}{
		{"an empty change set", bucketWithMetadata("b", ""), nil, 0},
		{"a Modify change naming it", bucketWithMetadata("b", ""), []types.Change{bucketNameChange(types.RequiresRecreationNever)}, 1},
		{"alongside a property change", bucketWithMetadata("c", ""), []types.Change{bucketNameChange(types.RequiresRecreationAlways)}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, bucketWithMetadata("b", path), tt.new, changeSetOf(tt.changes...))
			checkCount(t, "differenceCount", d.DifferenceCount(), tt.count)
			hidden(t, getResource(t, d, "Bucket"))
		})
	}
	t.Run("a resource only the change set changes", func(t *testing.T) {
		tmpl := `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}}}`
		d := diffWithChangeSet(t, tmpl, tmpl, changeSetOf(queueNameChange(func(rc *types.ResourceChange) {
			rc.BeforeContext = aws.String(`{"Properties":{"QueueName":"old"},"Metadata":{"aws:cdk:path":"Stack/Queue/Resource"}}`)
		})))
		r := getResource(t, d, "Queue")
		checkImpact(t, "queue", r.ChangeImpact(), WillReplace)
		if m, _ := r.Other.Get("Metadata"); m == nil || m.Different || !m.HasOld || m.HasNew {
			t.Errorf("Metadata = %+v, want the removal kept, not different", m)
		}
	})
	t.Run("without a change set", func(t *testing.T) {
		d := fullDiff(t, bucketWithMetadata("b", path), bucketWithMetadata("b", ""))
		checkCount(t, "differenceCount", d.DifferenceCount(), 1)
	})
	t.Run("added", func(t *testing.T) {
		d := diffWithChangeSet(t, bucketWithMetadata("b", ""), bucketWithMetadata("b", path), &cloudformation.DescribeChangeSetOutput{})
		checkCount(t, "differenceCount", d.DifferenceCount(), 0)
	})
}

// The overlay hides a Metadata change by clearing Different on the difference the template diff found, keeping its old and new values, as upstream's has since toolkit-lib 1.46.0 (J.3-D3); a null value is a value.
// Unlike the rest of this file, these rows weren't run through upstream's code: their wants follow its overlay at the pinned commit, which sets isDifferent to false on the existing difference.
func TestHiddenMetadata(t *testing.T) {
	for _, tt := range []struct {
		name, old, new, want string
	}{
		{"changed", `{"a": 1}`, `{"a": 2}`, `old={"a":1} new={"a":2} impact= different=false`},
		{"set to null", `{"a": 1}`, `null`, `old={"a":1} new=null impact= different=false`},
		{"added", ``, `{"a": 2}`, `old=undefined new={"a":2} impact= different=false`},
		{"removed", `{"a": 1}`, ``, `old={"a":1} new=undefined impact= different=false`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, bucketWithMetadata("b", tt.old), bucketWithMetadata("b", tt.new), &cloudformation.DescribeChangeSetOutput{})
			m, ok := getResource(t, d, "Bucket").Other.Get("Metadata")
			if !ok {
				t.Fatal("no Metadata difference")
			}
			if got := describe(t, m); got != tt.want {
				t.Errorf("Metadata = %s, want %s", got, tt.want)
			}
		})
	}
}

// keyNameChange is a Modify of Instance with a detail for KeyName, which always requires recreation, for each evaluation.
func keyNameChange(evaluations ...types.EvaluationType) types.Change {
	var details []types.ResourceChangeDetail
	for _, e := range evaluations {
		details = append(details, propertyDetail("KeyName", types.RequiresRecreationAlways, e, nil))
	}
	return resourceChange(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Instance"), ResourceType: aws.String("AWS::EC2::Instance"), Details: details})
}

// J.3-D4: when several details name one property, the last decides its mode, so the order of the details decides between a replacement and a conditional one.
func TestLastDetailDecidesMode(t *testing.T) {
	instance := func(key string) string {
		return `{"Resources": {"Instance": {"Type": "AWS::EC2::Instance", "Properties": {"KeyName": "` + key + `"}}}}`
	}
	tests := []struct {
		name        string
		evaluations []types.EvaluationType
		want        ResourceImpact
	}{
		{"Dynamic then Static", []types.EvaluationType{types.EvaluationTypeDynamic, types.EvaluationTypeStatic}, WillReplace},
		{"Static then Dynamic", []types.EvaluationType{types.EvaluationTypeStatic, types.EvaluationTypeDynamic}, MayReplace},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, instance("a"), instance("b"), changeSetOf(keyNameChange(tt.evaluations...)))
			checkImpactIs(t, "changeImpact", getResource(t, d, "Instance").ChangeImpact(), tt.want)
		})
	}
}

// policyTemplate is a template with a policy whose Roles and Tags are as given and whose PolicyName changes the template, written as JSON.
func policyTemplate(name string) string {
	return `{"Resources": {"Policy": {"Type": "AWS::IAM::Policy", "Properties": {"PolicyName": "` + name + `", "Roles": [{"Ref": "Role"}], "Tags": [{"Key": "a", "Value": {"Ref": "A"}}, {"Key": "b", "Value": {"Ref": "B"}}]}}}}`
}

// J.3-D5: a property only the change set knows takes a detail's values only when the detail is for the whole property, and otherwise the contexts', where upstream takes the values of a detail for an element below it.
func TestDetailBelowPropertyGivesItsValue(t *testing.T) {
	policyChange := func(details ...types.ResourceChangeDetail) *cloudformation.DescribeChangeSetOutput {
		return changeSetOf(resourceChange(types.ResourceChange{
			Action:            types.ChangeActionModify,
			LogicalResourceId: aws.String("Policy"),
			ResourceType:      aws.String("AWS::IAM::Policy"),
			Details:           append([]types.ResourceChangeDetail{propertyDetail("PolicyName", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil)}, details...),
			BeforeContext:     aws.String(`{"Properties":{"PolicyName":"one","Roles":["old-role"],"Tags":[{"Key":"a","Value":"1"},{"Key":"b","Value":"2"}]}}`),
			AfterContext:      aws.String(`{"Properties":{"PolicyName":"two","Roles":["{{changeSet:KNOWN_AFTER_APPLY}}"],"Tags":[{"Key":"a","Value":"3"},{"Key":"b","Value":"4"}]}}`),
		}))
	}
	tests := []struct {
		name, property string
		details        []types.ResourceChangeDetail
		want           string
	}{
		// Upstream shows old="old-role" new="{{changeSet:KNOWN_AFTER_APPLY}}", the element's values.
		{"Roles", "Roles", []types.ResourceChangeDetail{propertyDetail("Roles", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Roles/0", "old-role", "{{changeSet:KNOWN_AFTER_APPLY}}"))}, `old=["old-role"] new=["{{changeSet:KNOWN_AFTER_APPLY}}"] impact=WILL_UPDATE different=true`},
		// Upstream shows old=2 new=4, the last element's values.
		{"two elements", "Tags", []types.ResourceChangeDetail{
			propertyDetail("Tags", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Tags/0/Value", "1", "3")),
			propertyDetail("Tags", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Tags/1/Value", "2", "4")),
		}, `old=[{"Key":"a","Value":"1"},{"Key":"b","Value":"2"}] new=[{"Key":"a","Value":"3"},{"Key":"b","Value":"4"}] impact=WILL_UPDATE different=true`},
		{"a detail for the whole property", "Roles", []types.ResourceChangeDetail{propertyDetail("Roles", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Roles", `["a"]`, `["b"]`))}, `old=["a"] new=["b"] impact=WILL_UPDATE different=true`},
		{"a whole-property detail before an element's", "Roles", []types.ResourceChangeDetail{
			propertyDetail("Roles", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Roles", `["a"]`, `["b"]`)),
			propertyDetail("Roles", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Roles/0", "x", "y")),
		}, `old=["a"] new=["b"] impact=WILL_UPDATE different=true`},
		{"without a detail value, the contexts'", "Roles", []types.ResourceChangeDetail{propertyDetail("Roles", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil)}, `old=["old-role"] new=["{{changeSet:KNOWN_AFTER_APPLY}}"] impact=WILL_UPDATE different=true`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, policyTemplate("one"), policyTemplate("two"), policyChange(tt.details...))
			if got := describe(t, propertyUpdate(t, getResource(t, d, "Policy"), tt.property)); got != tt.want {
				t.Errorf("%s = %s\nwant %s", tt.property, got, tt.want)
			}
		})
	}
}

// J.3-D5: a resource only the change set knows, without contexts, is still added when only details below a property have values, as upstream adds it, but with the property's values an empty object on each side no whole-property detail gives, forced different, its impact from its mode; upstream shows the element's values as the property's.
func TestChangeSetOnlyResourceFromElementDetails(t *testing.T) {
	change := func(details ...types.ResourceChangeDetail) *cloudformation.DescribeChangeSetOutput {
		return changeSetOf(queueNameChange(func(rc *types.ResourceChange) {
			rc.BeforeContext, rc.AfterContext = nil, nil
			rc.Details = append(rc.Details, details...)
		}))
	}
	tags := func(recreation types.RequiresRecreation, path, before, after string) types.ResourceChangeDetail {
		return propertyDetail("Tags", recreation, types.EvaluationTypeStatic, func(d *types.ResourceChangeDetail) {
			withValues(path, before, after)(d)
			if before == "" {
				d.Target.BeforeValue = nil
			}
		})
	}
	for _, tt := range []struct {
		name    string
		details []types.ResourceChangeDetail
		want    string
		impact  ResourceImpact
	}{
		{"a whole-property detail", []types.ResourceChangeDetail{tags(types.RequiresRecreationNever, "/Properties/Tags", `"1"`, `"2"`)}, `old="1" new="2" impact=WILL_UPDATE different=true`, WillUpdate},
		{"a whole-property detail with only an after value", []types.ResourceChangeDetail{tags(types.RequiresRecreationNever, "/Properties/Tags", "", `["b"]`)}, `old=undefined new=["b"] impact=WILL_UPDATE different=true`, WillUpdate},
		// Upstream shows Tags going from "1" to "2" in the next three.
		{"an element's detail", []types.ResourceChangeDetail{tags(types.RequiresRecreationNever, "/Properties/Tags/0/Value", `"1"`, `"2"`)}, `old={} new={} impact=WILL_UPDATE different=true`, WillUpdate},
		{"an element's detail that replaces", []types.ResourceChangeDetail{tags(types.RequiresRecreationAlways, "/Properties/Tags/0/Value", `"1"`, `"2"`)}, `old={} new={} impact=WILL_REPLACE different=true`, WillReplace},
		// A mode none of the three keeps the impact the specification gives a change to the property, as for any refined property.
		{"an element's detail with an unrecognised mode", []types.ResourceChangeDetail{tags("Sometimes", "/Properties/Tags/0/Value", `"1"`, `"2"`)}, `old={} new={} impact=WILL_UPDATE different=true`, WillUpdate},
		{"an element's detail with only an after value", []types.ResourceChangeDetail{tags(types.RequiresRecreationNever, "/Properties/Tags/0/Value", "", `"2"`)}, `old={} new={} impact=WILL_UPDATE different=true`, WillUpdate},
		// A whole-property detail gives its side, and the other side is an empty object.
		{"an element's detail and a whole-property after value", []types.ResourceChangeDetail{
			tags(types.RequiresRecreationNever, "/Properties/Tags/0/Value", `"1"`, `"2"`),
			tags(types.RequiresRecreationNever, "/Properties/Tags", "", `["b"]`),
		}, `old={} new=["b"] impact=WILL_UPDATE different=true`, WillUpdate},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, change(tt.details...))
			r := changedResource(t, d, "Queue")
			checkPropertyUpdates(t, r, map[string]string{"Tags": tt.want})
			checkImpactIs(t, "changeImpact", r.ChangeImpact(), tt.impact)
		})
	}
}

// detailValues gives a detail's values only when its Path is absent or is the property's own (J.3-D5); upstream gives them whatever the Path.
func TestDetailValues(t *testing.T) {
	for _, tt := range []struct {
		path string
		want bool
	}{
		{"", true},
		{"/Properties/Roles", true},
		{"/Properties/Roles/0", false},
		{"/Properties/RolesX", false},
		{"/Properties/Other", false},
		{"/Metadata/Roles", false},
	} {
		target := &types.ResourceTargetDefinition{Name: aws.String("Roles"), BeforeValue: aws.String("b"), AfterValue: aws.String("a")}
		if tt.path != "" {
			target.Path = aws.String(tt.path)
		}
		before, after := detailValues(target, "Roles")
		if got := before != nil || after != nil; got != tt.want || (got && (*before != "b" || *after != "a")) {
			t.Errorf("detailValues with Path %q = %v, %v, want values %v", tt.path, before, after, tt.want)
		}
	}
}

// J.3-D7: a SAM resource unchanged in the template, whose change the change set gives under the transformed type, is replaced in the diff by a difference of that type, since only a change set naming a SAM type is skipped.
func TestSAMResourceChangedOnlyInChangeSet(t *testing.T) {
	tmpl := `{"Resources": {"Fn": {"Type": "AWS::Serverless::Function", "Properties": {"CodeUri": "s3://bucket/handler.zip"}}}}`
	change := func(resourceType string) *cloudformation.DescribeChangeSetOutput {
		return changeSetOf(resourceChange(types.ResourceChange{
			Action:            types.ChangeActionModify,
			LogicalResourceId: aws.String("Fn"),
			ResourceType:      aws.String(resourceType),
			Details:           []types.ResourceChangeDetail{propertyDetail("Code", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil)},
			BeforeContext:     aws.String(`{"Properties":{"Code":{"S3Key":"old.zip"}}}`),
			AfterContext:      aws.String(`{"Properties":{"Code":{"S3Key":"new.zip"}}}`),
		}))
	}
	d := diffWithChangeSet(t, tmpl, tmpl, change("AWS::Lambda::Function"))
	r := changedResource(t, d, "Fn")
	if r.OldType != "AWS::Lambda::Function" || r.NewType != "AWS::Lambda::Function" {
		t.Errorf("types = %s, %s, want the change set's", r.OldType, r.NewType)
	}
	checkImpactIs(t, "changeImpact", r.ChangeImpact(), WillUpdate)
	// The guard matches AWS::Serverless anywhere in the type.
	checkCount(t, "resources.differenceCount, a type containing AWS::Serverless", diffWithChangeSet(t, tmpl, tmpl, change("Custom::AWS::Serverless")).Resources.DifferenceCount(), 0)
}

// withSARTemplateURLLocation cuts a TemplateURL into a SAR change-set bucket to its location, keeping the path's percent-encoding, and leaves any other resource as it is, without changing the resource it is given.
// Unlike the rest of this file, these rows weren't run through upstream's code: their wants are what JavaScript's URL gives by its specification, the origin and the pathname up to its last "/", and upstream's tests never assert an encoded path.
func TestWithSARTemplateURLLocation(t *testing.T) {
	for _, tt := range []struct {
		name, properties, want string
	}{
		{"an encoded ARN in the path", `{"TemplateURL": "https://awsserverlessrepo-changesets-abc.s3.us-east-1.amazonaws.com/1234/arn%3Aaws%3Aserverlessrepo-versions-1.0.0/a.yaml?X-Amz-Date=1"}`, `{"TemplateURL":"https://awsserverlessrepo-changesets-abc.s3.us-east-1.amazonaws.com/1234/arn%3Aaws%3Aserverlessrepo-versions-1.0.0/","Tags":[]}`},
		{"another host", `{"TemplateURL": "https://bucket.s3.amazonaws.com/app/a.yaml?X-Amz-Signature=a"}`, `{"TemplateURL":"https://bucket.s3.amazonaws.com/app/a.yaml?X-Amz-Signature=a","Tags":[]}`},
		{"a relative URL", `{"TemplateURL": "awsserverlessrepo-changesets-abc/app/a.yaml"}`, `{"TemplateURL":"awsserverlessrepo-changesets-abc/app/a.yaml","Tags":[]}`},
		{"a scheme-relative URL", `{"TemplateURL": "//awsserverlessrepo-changesets-abc/app/a.yaml?s"}`, `{"TemplateURL":"//awsserverlessrepo-changesets-abc/app/a.yaml?s","Tags":[]}`},
		{"an empty path", `{"TemplateURL": "https://awsserverlessrepo-changesets-abc.s3.amazonaws.com?X-Amz-Signature=a"}`, `{"TemplateURL":"https://awsserverlessrepo-changesets-abc.s3.amazonaws.com/","Tags":[]}`},
		{"a TemplateURL that isn't a string", `{"TemplateURL": {"Ref": "Url"}}`, `{"TemplateURL":{"Ref":"Url"},"Tags":[]}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			resource := template(t, `{"Type": "AWS::CloudFormation::Stack", "Properties": `+strings.TrimSuffix(tt.properties, "}")+`, "Tags": []}}`)
			before := format(t, resource)
			got := withSARTemplateURLLocation(resource)
			checkValue(t, "Properties", member(got, "Properties"), tt.want)
			if after := format(t, resource); after != before {
				t.Errorf("the resource given became %s", after)
			}
		})
	}
	if r := template(t, `{"Type": "AWS::CloudFormation::Stack"}`); withSARTemplateURLLocation(r) != r {
		t.Error("a resource without Properties wasn't returned as it is")
	}
}

// The guard on the template's type matches AWS::Serverless anywhere in it, and skips a resource whose type changed.
func TestSkipsSAM(t *testing.T) {
	tests := []struct {
		old, new string
		want     bool
	}{
		{"AWS::S3::Bucket", "AWS::S3::Bucket", false},
		{"AWS::Serverless::Function", "AWS::Serverless::Function", true},
		{"Custom::AWS::Serverless", "Custom::AWS::Serverless", true},
		{"", "AWS::Serverless::Api", true},
		{"AWS::S3::Bucket", "AWS::SQS::Queue", true},
		{"AWS::S3::Bucket", "", false},
	}
	for _, tt := range tests {
		if got := skipsSAM(&ResourceDifference{OldType: tt.old, NewType: tt.new}); got != tt.want {
			t.Errorf("skipsSAM(%q, %q) = %t, want %t", tt.old, tt.new, got, tt.want)
		}
	}
}

// An empty change set hides a difference resolved at deploy time and keeps a static one; without a change set, both show.
func TestEmptyChangeSet(t *testing.T) {
	tmpl := func(name, size string) string {
		return `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": ` + name + `, "MaximumMessageSize": ` + size + `}}}}`
	}
	current, new := tmpl(`{"Ref": "A"}`, `1024`), tmpl(`{"Ref": "B"}`, `2048`)
	d := diffWithChangeSet(t, current, new, &cloudformation.DescribeChangeSetOutput{})
	checkPropertyUpdates(t, getResource(t, d, "Q"), map[string]string{"MaximumMessageSize": `old=1024 new=2048 impact=WILL_UPDATE different=true`})
	checkCount(t, "properties changed without a change set", getResource(t, fullDiff(t, current, new), "Q").Properties.DifferenceCount(), 2)
}

// Options.Import is ignored when a change set is given, whose own imports are marked instead.
func TestImportIgnoredWithChangeSet(t *testing.T) {
	d := diffTemplates(t, template(t, `{}`), template(t, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue"}, "BucketResource": {"Type": "AWS::S3::Bucket"}}}`), Options{Import: true, ChangeSet: importChangeSet()})
	if getResource(t, d, "Q").Import {
		t.Error("Q is marked as an import")
	}
	if !getResource(t, d, "BucketResource").Import {
		t.Error("BucketResource, which the change set imports, isn't marked as an import")
	}
}

// Imports are marked only on resources the template diff found changed.
func TestImportOnlyOnChangedResources(t *testing.T) {
	tmpl := func(name string) string {
		return `{"Resources": {"BucketResource": {"Type": "AWS::S3::Bucket"}, "Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "` + name + `"}}}}`
	}
	if getResource(t, diffWithChangeSet(t, tmpl("a"), tmpl("b"), importChangeSet()), "BucketResource").Import {
		t.Error("an unchanged resource is marked as an import")
	}
	added := changeSetOf(resourceChange(types.ResourceChange{Action: types.ChangeActionAdd, LogicalResourceId: aws.String("BucketResource")}))
	if getResource(t, diffWithChangeSet(t, `{}`, tmpl("a"), added), "BucketResource").Import {
		t.Error("a resource the change set adds is marked as an import")
	}
}

// A mode CloudFormation sends that is none of the three keeps the template's impact, even for a value resolved at deploy time, and adds nothing for a property the template didn't change.
func TestUnrecognisedRequiresRecreation(t *testing.T) {
	tmpl := func(name, param string) string {
		return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `", "Tags": [{"Key": "k", "Value": {"Ref": "` + param + `"}}]}}}}`
	}
	d := diffWithChangeSet(t, tmpl("a", "P"), tmpl("b", "Q"), changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Bucket"),
		ResourceType:      aws.String("AWS::S3::Bucket"),
		Details: []types.ResourceChangeDetail{
			propertyDetail("BucketName", "Sometimes", types.EvaluationTypeStatic, nil),
			propertyDetail("Tags", "Sometimes", types.EvaluationTypeStatic, nil),
			propertyDetail("AccessControl", "Sometimes", types.EvaluationTypeStatic, nil),
		},
	})))
	checkPropertyUpdates(t, getResource(t, d, "Bucket"), map[string]string{
		"BucketName": `old="a" new="b" impact=WILL_REPLACE different=true`,
		"Tags":       `old=[{"Key":"k","Value":{"Ref":"P"}}] new=[{"Key":"k","Value":{"Ref":"Q"}}] impact=WILL_UPDATE different=true`,
	})
}

// A resource the change set modifies without values or contexts, beside a resource the template changes, isn't added, nor given the properties the change set names.
func TestChangeSetResourceWithoutDataBesideTemplateChange(t *testing.T) {
	tmpl := func(name string) string {
		return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}}}`
	}
	d := diffWithChangeSet(t, tmpl("a"), tmpl("b"), changeSetOf(queueNameChange(func(rc *types.ResourceChange) { rc.BeforeContext, rc.AfterContext = nil, nil })))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 1)
	if getResource(t, d, "Queue").IsDifferent() {
		t.Error("Queue differs")
	}
}

// Only Modify changes add resources the template diff didn't find changed, and only those that differ.
func TestOnlyModifyChangesAddResources(t *testing.T) {
	tmpl := func(name string) string {
		return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `"}}}}`
	}
	var changes []types.Change
	for _, action := range []types.ChangeAction{types.ChangeActionAdd, types.ChangeActionRemove, types.ChangeActionDynamic, types.ChangeActionImport} {
		changes = append(changes, queueNameChange(func(rc *types.ResourceChange) {
			rc.Action, rc.LogicalResourceId = action, aws.String(string(action))
		}))
	}
	changes = append(changes, queueNameChange(func(rc *types.ResourceChange) {
		rc.LogicalResourceId, rc.AfterContext = aws.String("Ghost"), rc.BeforeContext
	}))
	d := diffWithChangeSet(t, tmpl("a"), tmpl("b"), changeSetOf(changes...))
	if got := names(d.Resources.All()); len(got) != 1 || got[0] != "Bucket" {
		t.Errorf("resources = %q, want only Bucket", got)
	}
}

// A property only the change set knows takes its values from its own resource's change.
func TestChangeSetPropertyValuesFromItsResourceChange(t *testing.T) {
	tmpl := func(name string) string {
		return `{"Resources": {"A": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "` + name + `", "DelaySeconds": {"Ref": "P"}}}, "B": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "` + name + `", "DelaySeconds": {"Ref": "P"}}}}}`
	}
	change := func(id, before, after string) types.Change {
		return resourceChange(types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String(id), Details: []types.ResourceChangeDetail{
			propertyDetail("DelaySeconds", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/DelaySeconds", before, after)),
		}})
	}
	d := diffWithChangeSet(t, tmpl("a"), tmpl("b"), changeSetOf(change("A", "1", "2"), change("B", "3", "4")))
	checkValue(t, "A's DelaySeconds", propertyUpdate(t, getResource(t, d, "A"), "DelaySeconds").New, `2`)
	checkValue(t, "B's DelaySeconds", propertyUpdate(t, getResource(t, d, "B"), "DelaySeconds").New, `4`)
}

// A resource only the change set changes, whose contexts don't parse, is built from the details' values, and is skipped when they have none.
func TestChangeSetOnlyResourceFromDetails(t *testing.T) {
	d := diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(func(rc *types.ResourceChange) {
		rc.ResourceType = nil
		rc.AfterContext = aws.String(`{"Properties":`)
		rc.Details[0].Target.BeforeValue, rc.Details[0].Target.AfterValue = aws.String(`"old"`), aws.String("20")
		metadata := propertyDetail("M", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Metadata/M", "1", "2"))
		metadata.Target.Attribute = types.ResourceAttributeMetadata
		rc.Details = append(rc.Details, metadata)
	})))
	r := getResource(t, d, "Queue")
	checkPropertyUpdates(t, r, map[string]string{"QueueName": `old="old" new=20 impact=WILL_REPLACE different=true`})
	if r.NewType != unknownResourceType {
		t.Errorf("type = %q, want %q", r.NewType, unknownResourceType)
	}
	d = diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(func(rc *types.ResourceChange) { rc.AfterContext = aws.String(`[1]`) })))
	checkCount(t, "resources.differenceCount, without detail values", d.Resources.DifferenceCount(), 0)
}

// A resource only the change set changes takes the change set's type, first, or UNKNOWN_RESOURCE_TYPE without one, and a Type in its contexts replaces it in place; one whose contexts are equal isn't added.
func TestChangeSetOnlyResourceType(t *testing.T) {
	d := diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(func(rc *types.ResourceChange) { rc.ResourceType = nil })))
	r := getResource(t, d, "Queue")
	if r.NewType != unknownResourceType {
		t.Errorf("type = %q, want %q", r.NewType, unknownResourceType)
	}
	checkValue(t, "the new resource", r.New, `{"Type":"UNKNOWN_RESOURCE_TYPE","Properties":{"QueueName":"new-queue-name"}}`)
	d = diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(func(rc *types.ResourceChange) {
		rc.AfterContext = aws.String(`{"Properties":{"QueueName":"new-queue-name"},"Type":"AWS::SNS::Topic"}`)
	})))
	checkValue(t, "the new resource, with a Type", getResource(t, d, "Queue").New, `{"Type":"AWS::SNS::Topic","Properties":{"QueueName":"new-queue-name"}}`)
	d = diffWithChangeSet(t, ssmBackedQueueTemplate, ssmBackedQueueTemplate, changeSetOf(queueNameChange(func(rc *types.ResourceChange) { rc.AfterContext = rc.BeforeContext })))
	checkCount(t, "resources.differenceCount, equal contexts", d.Resources.DifferenceCount(), 0)
}

// A later change for the same logical ID replaces an earlier one's modes, while a property's values come from the first change for the ID, as upstream's do.
func TestLaterChangeReplacesModes(t *testing.T) {
	tmpl := func(name string) string {
		return `{"Resources": {"Instance": {"Type": "AWS::EC2::Instance", "Properties": {"ImageId": "` + name + `", "KeyName": {"Ref": "K"}}}}}`
	}
	first := keyNameChange(types.EvaluationTypeStatic)
	first.ResourceChange.Details = append(first.ResourceChange.Details, propertyDetail("ImageId", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil))
	first.ResourceChange.Details[0].Target.BeforeValue, first.ResourceChange.Details[0].Target.AfterValue = aws.String("first-old"), aws.String("first-new")
	second := resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Instance"),
		Details: []types.ResourceChangeDetail{
			propertyDetail("KeyName", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/KeyName", "second-old", "second-new")),
		},
	})
	d := diffWithChangeSet(t, tmpl("a"), tmpl("b"), changeSetOf(first, second))
	checkPropertyUpdates(t, getResource(t, d, "Instance"), map[string]string{
		"ImageId": `old="a" new="b" impact=WILL_REPLACE different=true`,
		"KeyName": `old="first-old" new="first-new" impact=WILL_UPDATE different=true`,
	})
}

// The values of a property only the change set knows: per side, the last detail with a value, parsed as JSON where it parses; else the context's member, a null one included; else an empty object.
func TestChangeSetPropertyValues(t *testing.T) {
	values := func(before, after *string) types.ResourceChangeDetail {
		d := propertyDetail("P", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil)
		d.Target.BeforeValue, d.Target.AfterValue = before, after
		return d
	}
	other := propertyDetail("Other", types.RequiresRecreationNever, types.EvaluationTypeStatic, withValues("/Properties/Other", "x", "y"))
	tests := []struct {
		name string
		rc   *types.ResourceChange
		want string
	}{
		{"no change", nil, `{} {}`},
		{"a detail of another attribute", &types.ResourceChange{Details: []types.ResourceChangeDetail{func() types.ResourceChangeDetail {
			d := values(aws.String("1"), aws.String("2"))
			d.Target.Attribute = types.ResourceAttributeMetadata
			return d
		}()}}, `{} {}`},
		{"the last value wins, per side", &types.ResourceChange{Details: []types.ResourceChangeDetail{values(aws.String("1"), aws.String("a")), values(aws.String("2"), nil), other}}, `2 "a"`},
		{"JSON where it parses", &types.ResourceChange{Details: []types.ResourceChangeDetail{values(aws.String(`{"k":[1]}`), aws.String("{{changeSet:KNOWN_AFTER_APPLY}}"))}}, `{"k":[1]} "{{changeSet:KNOWN_AFTER_APPLY}}"`},
		{"the contexts", &types.ResourceChange{Details: []types.ResourceChangeDetail{values(nil, aws.String("d"))}, BeforeContext: aws.String(`{"Properties":{"P":null}}`), AfterContext: aws.String(`{"Properties":{"P":"c"}}`)}, `null "d"`},
		{"a context without the property", &types.ResourceChange{BeforeContext: aws.String(`{"Properties":{"Q":1}}`), AfterContext: aws.String(`{"Properties":"P"}`)}, `{} {}`},
		{"a context that doesn't parse", &types.ResourceChange{BeforeContext: aws.String(`{`), AfterContext: aws.String(`{"Properties":{"P":true}}`)}, `{} true`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old, new := changeSetPropertyValues(tt.rc, "P")
			if got := format(t, old) + " " + format(t, new); got != tt.want {
				t.Errorf("values = %s, want %s", got, tt.want)
			}
		})
	}
}

// A value resolved at deploy time is a dynamic reference in a string, or a Ref or Fn:: member, at any depth, even in an object with other members; Condition isn't one.
func TestContainsDeployTimeValue(t *testing.T) {
	tests := []struct {
		v    string
		want bool
	}{
		{`"{{resolve:ssm:/p}}"`, true},
		{`"prefix-{{resolve:secretsmanager:s}}"`, true},
		{`"{{changeSet:KNOWN_AFTER_APPLY}}"`, false},
		{`"plain"`, false},
		{`{"Ref": "P"}`, true},
		{`{"Fn::Sub": "x"}`, true},
		{`{"a": 1, "Fn::Join": ["", []]}`, true},
		{`{"Condition": "C"}`, false},
		{`{"a": {"b": [1, {"Ref": "P"}]}}`, true},
		{`[1, ["{{resolve:ssm:/p}}"]]`, true},
		{`[1, "x"]`, false},
		{`10`, false},
		{`null`, false},
		{`true`, false},
	}
	for _, tt := range tests {
		if got := containsDeployTimeValue(parse(t, tt.v)); got != tt.want {
			t.Errorf("containsDeployTimeValue(%s) = %t, want %t", tt.v, got, tt.want)
		}
	}
}

// replacementMode passes any RequiresRecreation but Always through as it is.
func TestReplacementModePassesThrough(t *testing.T) {
	for _, r := range []types.RequiresRecreation{types.RequiresRecreationNever, types.RequiresRecreationConditionally, "Sometimes"} {
		checkReplacementMode(t, types.ResourceChangeDetail{Target: &types.ResourceTargetDefinition{RequiresRecreation: r}, Evaluation: types.EvaluationTypeDynamic}, string(r))
	}
}

// modeImpact maps the three modes to their impacts, and no other.
func TestModeImpact(t *testing.T) {
	for mode, want := range map[string]ResourceImpact{modeAlways: WillReplace, modeNever: WillUpdate, modeConditionally: MayReplace} {
		if got, ok := modeImpact(mode); !ok || got != want {
			t.Errorf("modeImpact(%q) = %s, %t, want %s", mode, got, ok, want)
		}
	}
	for _, mode := range []string{"", "Sometimes", "always"} {
		if got, ok := modeImpact(mode); ok {
			t.Errorf("modeImpact(%q) = %s, want none", mode, got)
		}
	}
}

// A nil change set diffs the templates alone, where an empty one overlays its nothing.
func TestNilAndEmptyChangeSet(t *testing.T) {
	current, new := ssmBackedQueueTemplate, strings.Replace(ssmBackedQueueTemplate, `"QueueNameParam"}`, `"OtherParam"}`, 1)
	checkCount(t, "differenceCount, nil", diffTemplates(t, template(t, current), template(t, new), Options{}).DifferenceCount(), 1)
	checkCount(t, "differenceCount, empty", diffWithChangeSet(t, current, new, &cloudformation.DescribeChangeSetOutput{}).DifferenceCount(), 0)
}

// The overlay works on the changes the template diff found before it began: a resource whose difference the overlay hid isn't rebuilt from the change set.
func TestChangedResourcesCapturedFirst(t *testing.T) {
	current, new := ssmBackedQueueTemplate, strings.Replace(ssmBackedQueueTemplate, `"QueueNameParam"}`, `"OtherParam"}`, 1)
	d := diffWithChangeSet(t, current, new, changeSetOf(queueNameChange(func(rc *types.ResourceChange) { rc.Details = nil })))
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
}

// Properties only the change set knows are added in the order the change set names them, after the template's.
func TestAddedPropertiesOrder(t *testing.T) {
	tmpl := func(size string) string {
		return `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {"MaximumMessageSize": ` + size + `}}}}`
	}
	cs := changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("Q"),
		Details: []types.ResourceChangeDetail{
			propertyDetail("VisibilityTimeout", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil),
			propertyDetail("DelaySeconds", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil),
			propertyDetail("QueueName", types.RequiresRecreationAlways, types.EvaluationTypeStatic, nil),
		},
	}))
	for range 10 {
		d := diffWithChangeSet(t, tmpl("1"), tmpl("2"), cs)
		if got, want := strings.Join(names(getResource(t, d, "Q").Properties.All()), ","), "MaximumMessageSize,VisibilityTimeout,DelaySeconds,QueueName"; got != want {
			t.Fatalf("properties = %s, want %s", got, want)
		}
	}
}

// The overlay reads only changes with a logical ID, and only the details whose target is a named property; a change with an empty logical ID is read, as upstream's is, but never added as a resource.
func TestOverlayIgnores(t *testing.T) {
	noID := types.ResourceChange{Action: types.ChangeActionModify, ResourceType: aws.String("AWS::SQS::Queue"), BeforeContext: aws.String(`{"Properties":{"QueueName":"a"}}`), AfterContext: aws.String(`{"Properties":{"QueueName":"b"}}`)}
	emptyID := noID
	emptyID.LogicalResourceId = aws.String("")
	details := types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("Queue"), Details: []types.ResourceChangeDetail{
		{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeMetadata, Name: aws.String("M"), RequiresRecreation: types.RequiresRecreationNever}},
		{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, RequiresRecreation: types.RequiresRecreationNever}},
		{Target: &types.ResourceTargetDefinition{Attribute: types.ResourceAttributeProperties, Name: aws.String(""), RequiresRecreation: types.RequiresRecreationNever}},
		propertyDetail("QueueName", types.RequiresRecreationNever, types.EvaluationTypeStatic, nil),
	}}
	cs := changeSetOf(resourceChange(noID), resourceChange(emptyID), resourceChange(details))
	o := newOverlay(cs)
	checkCount(t, "len(changeSetResources)", len(o.resources), 2)
	checkChangeSetResource(t, o, "", "AWS::SQS::Queue", `{}`)
	checkChangeSetResource(t, o, "Queue", unknownResourceType, `{"QueueName":"Never"}`)
	tmpl := `{"Resources": {"Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "P"}}}}}`
	d := diffWithChangeSet(t, tmpl, tmpl, cs)
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
	if _, ok := d.Resources.Get(""); ok {
		t.Error("a change with an empty logical ID was added as a resource")
	}
}

// addProperties does nothing for a resource whose modes are missing, upstream's undefined propertyReplacementModes.
func TestAddPropertiesWithoutModes(t *testing.T) {
	o := &overlay{resources: map[string]changeSetResource{"Queue": {}}}
	queue := greatQueue(t, "AWS::SQS::Queue", `"a"`, `"b"`, WillUpdate)
	o.addProperties("Queue", queue)
	if got := names(queue.Properties.All()); len(got) != 1 {
		t.Errorf("properties = %q, want only QueueName", got)
	}
}
