// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package drift

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The formatStackDrift tests of upstream's api/drift/drift.test.ts, against uncoloured text (K.5-D4), then tests of what they leave out.

// funcTemplate is upstream's mockNewTemplate: one Lambda function.
const funcTemplate = `{"Resources":{"Func":{"Type":"AWS::Lambda::Function","Properties":{"Code":{"S3Bucket":"BuckChuckets","S3Key":"some-key"},"Handler":"index.handler","Runtime":"nodejs20.x","Description":"Some description"}}}}`

// logicalIDEntry is a metadata entry that maps the construct at a path to its logical ID.
type logicalIDEntry struct{ path, logicalID string }

// format formats drifts for the stack test-stack, whose template is template and whose assembly metadata holds entries.
func format(t *testing.T, template string, drifts []types.StackResourceDrift, entries ...logicalIDEntry) Formatted {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(template))
	if err != nil {
		t.Fatal(err)
	}
	s := &cloudassembly.Stack{StackName: "test-stack"}
	for _, e := range entries {
		list, _ := s.Metadata.Get(e.path)
		s.Metadata.Set(e.path, append(list, cloudassembly.MetadataEntry{Type: cloudassembly.MetadataTypeLogicalID, Data: []byte(`"` + e.logicalID + `"`)}))
	}
	return Format(s, v.(*cfntemplate.Object), drifts)
}

func record(logicalID, resourceType string, status types.StackResourceDriftStatus, diffs ...types.PropertyDifference) types.StackResourceDrift {
	return types.StackResourceDrift{StackId: aws.String("some:stack:arn"), LogicalResourceId: aws.String(logicalID), ResourceType: aws.String(resourceType), StackResourceDriftStatus: status, PropertyDifferences: diffs}
}

func notEqual(path, expected, actual string) types.PropertyDifference {
	return types.PropertyDifference{PropertyPath: aws.String(path), ExpectedValue: aws.String(expected), ActualValue: aws.String(actual), DifferenceType: types.DifferenceTypeNotEqual}
}

func wantContains(t *testing.T, name, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("%s = %q, want it to contain %q", name, got, w)
		}
	}
}

func TestFormatUpstream(t *testing.T) {
	t.Run("detects drift", func(t *testing.T) {
		got := format(t, funcTemplate, []types.StackResourceDrift{record("GiveUpTheFunc", "AWS::Lambda::Function", types.StackResourceDriftStatusModified, notEqual("/Description", "Some description", "Tear the Roof Off the Sucker"))})
		if got.NumResourcesWithDrift != 1 {
			t.Errorf("NumResourcesWithDrift = %d, want 1", got.NumResourcesWithDrift)
		}
		wantContains(t, "modified", got.Sections.Modified, "Modified Resources", "AWS::Lambda::Function", "GiveUpTheFunc", "Description", "Some description", "Tear the Roof Off the Sucker")
		wantContains(t, "summary", got.Summary, "1 resource has drifted")
	})
	t.Run("detects multiple drifts", func(t *testing.T) {
		got := format(t, funcTemplate, []types.StackResourceDrift{
			record("MyVpc", "AWS::EC2::VPC", types.StackResourceDriftStatusModified, notEqual("/CidrBlock", "10.0.0.0/16", "10.0.0.1/16")),
			record("SomeRoute", "AWS::EC2::Route", types.StackResourceDriftStatusDeleted),
		})
		if got.NumResourcesWithDrift != 2 {
			t.Errorf("NumResourcesWithDrift = %d, want 2", got.NumResourcesWithDrift)
		}
		wantContains(t, "modified", got.Sections.Modified, "Modified Resources", "AWS::EC2::VPC", "MyVpc", "CidrBlock", "10.0.0.0/16", "10.0.0.1/16")
		wantContains(t, "deleted", got.Sections.Deleted, "AWS::EC2::Route", "SomeRoute")
		wantContains(t, "summary", got.Summary, "2 resources have drifted")
	})
	t.Run("no drift detected", func(t *testing.T) {
		got := format(t, funcTemplate, []types.StackResourceDrift{})
		if got.NumResourcesWithDrift != 0 || got.Summary != "No drift detected\n" {
			t.Errorf("Format() = %+v, want no drift detected", got)
		}
	})
	t.Run("formatting with verbose should show unchecked resources", func(t *testing.T) {
		got := format(t, `{"Resources":{"SomeID":{"Type":"AWS::Lambda::Function"},"AnotherID":{"Type":"AWS::Lambda::Function"},"OneMoreID":{"Type":"AWS::Lambda::Function"}}}`, []types.StackResourceDrift{
			record("SomeID", "AWS::Lambda::Function", types.StackResourceDriftStatusModified, notEqual("/Description", "Understand Understand", "The Concept of Love")),
			record("OneMoreID", "AWS::Lambda::Function", types.StackResourceDriftStatusInSync),
		})
		if got.NumResourcesWithDrift != 1 || !strings.Contains(got.Summary, "1 resource has drifted") {
			t.Errorf("Format() = %+v, want 1 drifted", got)
		}
		wantContains(t, "unchanged", got.Sections.Unchanged, "Resources In Sync")
		wantContains(t, "unchecked", got.Sections.Unchecked, "Unchecked Resources")
	})
	t.Run("formatting with different drift statuses", func(t *testing.T) {
		got := format(t, funcTemplate, []types.StackResourceDrift{
			record("Resource1", "AWS::S3::Bucket", types.StackResourceDriftStatusModified, notEqual("/BucketName", "expected-name", "actual-name")),
			record("Resource2", "AWS::IAM::Role", types.StackResourceDriftStatusDeleted),
			record("Resource3", "AWS::Lambda::Function", types.StackResourceDriftStatusInSync),
			record("Resource4", "AWS::DynamoDB::Table", types.StackResourceDriftStatusNotChecked),
		})
		if got.NumResourcesWithDrift != 2 {
			t.Errorf("NumResourcesWithDrift = %d, want 2: only MODIFIED and DELETED", got.NumResourcesWithDrift)
		}
		wantContains(t, "modified", got.Sections.Modified, "Modified Resources", "AWS::S3::Bucket", "Resource1")
		wantContains(t, "deleted", got.Sections.Deleted, "Deleted Resources", "AWS::IAM::Role", "Resource2")
		wantContains(t, "summary", got.Summary, "2 resources have drifted")
	})
	t.Run("formatting with UNKNOWN drift status", func(t *testing.T) {
		got := format(t, `{"Resources":{"Resource1":{"Type":"AWS::S3::Bucket"},"Resource2":{"Type":"AWS::IAM::Role"},"Resource3":{"Type":"AWS::Lambda::Function"}}}`, []types.StackResourceDrift{
			record("Resource1", "AWS::S3::Bucket", types.StackResourceDriftStatusModified, notEqual("/BucketName", "expected-name", "actual-name")),
			record("Resource2", "AWS::IAM::Role", types.StackResourceDriftStatusUnknown),
			record("Resource3", "AWS::Lambda::Function", types.StackResourceDriftStatusInSync),
		})
		if got.NumResourcesWithDrift != 1 || got.NumResourcesUnchecked != 1 {
			t.Errorf("Format() = %+v, want 1 drifted and the UNKNOWN resource unchecked", got)
		}
		wantContains(t, "modified", got.Sections.Modified, "Modified Resources", "AWS::S3::Bucket", "Resource1")
		wantContains(t, "summary", got.Summary, "1 resource has drifted")
		wantContains(t, "unchecked", got.Sections.Unchecked, "AWS::IAM::Role", "Resource2")
	})
	t.Run("formatting with only UNKNOWN drift status", func(t *testing.T) {
		got := format(t, `{"Resources":{"Resource1":{"Type":"AWS::S3::Bucket"},"Resource2":{"Type":"AWS::IAM::Role"}}}`, []types.StackResourceDrift{
			record("Resource1", "AWS::S3::Bucket", types.StackResourceDriftStatusUnknown),
			record("Resource2", "AWS::IAM::Role", types.StackResourceDriftStatusUnknown),
		})
		if got.NumResourcesWithDrift != 0 || got.NumResourcesUnchecked != 2 || !strings.Contains(got.Summary, "No drift detected") {
			t.Errorf("Format() = %+v, want no drift and 2 unchecked", got)
		}
		wantContains(t, "unchecked", got.Sections.Unchecked, "AWS::S3::Bucket", "Resource1", "AWS::IAM::Role", "Resource2")
	})
	t.Run("filters out AWS::CDK::Metadata resources from drift count", func(t *testing.T) {
		got := format(t, `{"Resources":{"MyBucket":{"Type":"AWS::S3::Bucket"},"CDKMetadata":{"Type":"AWS::CDK::Metadata","Properties":{"Analytics":"placeholder-string"}}}}`, []types.StackResourceDrift{
			record("MyBucket", "AWS::S3::Bucket", types.StackResourceDriftStatusModified, notEqual("/BucketName", "test-bucket", "actual-bucket-name")),
			record("CDKMetadata", "AWS::CDK::Metadata", types.StackResourceDriftStatusModified, notEqual("/Analytics", "placeholder-string", "different-analytics-value")),
		})
		if got.NumResourcesWithDrift != 1 || !strings.Contains(got.Summary, "1 resource has drifted") {
			t.Errorf("Format() = %+v, want 1 drifted", got)
		}
		wantContains(t, "modified", got.Sections.Modified, "AWS::S3::Bucket", "MyBucket")
		if strings.Contains(got.Sections.Modified, "AWS::CDK::Metadata") || strings.Contains(got.Sections.Modified, "CDKMetadata") {
			t.Errorf("modified = %q, want no metadata resource", got.Sections.Modified)
		}
	})
	t.Run("filters out AWS::CDK::Metadata resources from deleted resources section", func(t *testing.T) {
		got := format(t, `{"Resources":{"MyRole":{"Type":"AWS::IAM::Role"},"CDKMetadata":{"Type":"AWS::CDK::Metadata"}}}`, []types.StackResourceDrift{
			record("MyRole", "AWS::IAM::Role", types.StackResourceDriftStatusDeleted),
			record("CDKMetadata", "AWS::CDK::Metadata", types.StackResourceDriftStatusDeleted),
		})
		if got.NumResourcesWithDrift != 1 || !strings.Contains(got.Summary, "1 resource has drifted") {
			t.Errorf("Format() = %+v, want 1 drifted", got)
		}
		wantContains(t, "deleted", got.Sections.Deleted, "AWS::IAM::Role", "MyRole")
		if strings.Contains(got.Sections.Deleted, "AWS::CDK::Metadata") || strings.Contains(got.Sections.Deleted, "CDKMetadata") {
			t.Errorf("deleted = %q, want no metadata resource", got.Sections.Deleted)
		}
	})
	t.Run("handles empty resource drift results", func(t *testing.T) {
		got := format(t, `{"Resources":{"MyBucket":{"Type":"AWS::S3::Bucket"}}}`, []types.StackResourceDrift{})
		// No records at all: the bucket counts as unchecked, but no section lists it, as upstream's formatStackDriftChanges returns none.
		if got.NumResourcesWithDrift != 0 || got.NumResourcesUnchecked != 1 || got.Summary != "No drift detected\n" || got.Sections != (iohost.FormattedDrift{}) {
			t.Errorf("Format() = %+v, want no drift, 1 unchecked and no sections", got)
		}
	})
	t.Run("formatTreeDiff handles ADDITION and REMOVAL differences", func(t *testing.T) {
		got := format(t, `{"Resources":{"MyResource":{"Type":"AWS::S3::Bucket","Properties":{}}}}`, []types.StackResourceDrift{
			record("MyResource", "AWS::S3::Bucket", types.StackResourceDriftStatusModified,
				types.PropertyDifference{PropertyPath: aws.String("/AddedProperty"), ActualValue: aws.String("new-value"), DifferenceType: types.DifferenceTypeAdd},
				types.PropertyDifference{PropertyPath: aws.String("/RemovedProperty"), ExpectedValue: aws.String("old-value"), DifferenceType: types.DifferenceTypeRemove},
			),
		})
		want := "Modified Resources\n[~] AWS::S3::Bucket MyResource\n ├─ [+] /AddedProperty\n └─ [-] /RemovedProperty\n\n"
		if got.NumResourcesWithDrift != 1 || got.Sections.Modified != want {
			t.Errorf("modified = %q, want %q", got.Sections.Modified, want)
		}
	})
	t.Run("formatLogicalId handles path normalization", func(t *testing.T) {
		got := format(t, `{"Resources":{"MyResource":{"Type":"AWS::S3::Bucket","Properties":{}}}}`, []types.StackResourceDrift{
			record("MyResource", "AWS::S3::Bucket", types.StackResourceDriftStatusModified, notEqual("/BucketName", "old-name", "new-name")),
		}, logicalIDEntry{"/MyStack/MyConstruct/Resource", "MyResource"}, logicalIDEntry{"/MyStack/AnotherConstruct/Default", "AnotherResource"})
		if got.NumResourcesWithDrift != 1 || !strings.Contains(got.Sections.Modified, "[~] AWS::S3::Bucket MyConstruct MyResource\n") {
			t.Errorf("modified = %q, want MyConstruct MyResource", got.Sections.Modified)
		}
	})
}

// Tests of the formatter's exact text and of the rules upstream's tests leave out.
func TestFormat(t *testing.T) {
	t.Run("every section and the summary, uncoloured (K.5-D4)", func(t *testing.T) {
		got := format(t, `{"Resources":{"Synced":{"Type":"AWS::SNS::Topic","Metadata":{"aws:cdk:path":"Stack/Synced/Resource"}},"Changed":{"Type":"AWS::S3::Bucket"},"Gone":{"Type":"AWS::IAM::Role"},"Unknown":{"Type":"AWS::SQS::Queue"},"Missing":{"Type":"AWS::SQS::Queue"},"CDKMetadata":{"Type":"AWS::CDK::Metadata"}}}`, []types.StackResourceDrift{
			record("Synced", "AWS::SNS::Topic", types.StackResourceDriftStatusInSync),
			record("Changed", "AWS::S3::Bucket", types.StackResourceDriftStatusModified, notEqual("/BucketName", "a", "b"), notEqual("/Tags", "[]", "[{}]")),
			record("Gone", "AWS::IAM::Role", types.StackResourceDriftStatusDeleted),
			record("Unknown", "AWS::SQS::Queue", types.StackResourceDriftStatusUnknown),
			// The in-sync section lists the metadata resource, as upstream's does; only the drift sections leave it out.
			record("CDKMetadata", "AWS::CDK::Metadata", types.StackResourceDriftStatusInSync),
		})
		want := Formatted{
			NumResourcesWithDrift: 2,
			NumResourcesUnchecked: 2,
			Sections: iohost.FormattedDrift{
				Unchanged: "Resources In Sync\n[ ] AWS::SNS::Topic Synced Synced\n[ ] AWS::CDK::Metadata CDKMetadata\n\n",
				Unchecked: "Unchecked Resources\n[ ] AWS::SQS::Queue Unknown\n[ ] AWS::SQS::Queue Missing\n\n",
				Modified:  "Modified Resources\n[~] AWS::S3::Bucket Changed\n ├─ [~] /BucketName\n     ├─ [-] a\n     └─ [+] b\n └─ [~] /Tags\n     ├─ [-] []\n     └─ [+] [{}]\n\n",
				Deleted:   "Deleted Resources\n[-] AWS::IAM::Role Gone\n\n",
			},
			StackHeader: "Stack test-stack\n",
			Summary:     "\n2 resources have drifted from their expected configuration\n",
		}
		if got != want {
			t.Errorf("Format() =\n%#v\nwant\n%#v", got, want)
		}
	})
	t.Run("with no drift, only the unchecked section is kept, which leaves out the metadata resource", func(t *testing.T) {
		got := format(t, `{"Resources":{"Synced":{"Type":"AWS::SNS::Topic"},"Missing":{"Type":"AWS::SQS::Queue"},"CDKMetadata":{"Type":"AWS::CDK::Metadata"}}}`, []types.StackResourceDrift{record("Synced", "AWS::SNS::Topic", types.StackResourceDriftStatusInSync)})
		want := iohost.FormattedDrift{Unchecked: "Unchecked Resources\n[ ] AWS::SQS::Queue Missing\n\n"}
		if got.Sections != want || got.NumResourcesUnchecked != 1 || got.Summary != "No drift detected\n" {
			t.Errorf("Format() = %+v, want only the unchecked section", got)
		}
	})
	t.Run("the header names the display name, or else the stack name", func(t *testing.T) {
		v, _ := cfntemplate.ParseJSON([]byte(`{}`))
		if got := Format(&cloudassembly.Stack{StackName: "name", DisplayName: "Stage/Stack (name)"}, v.(*cfntemplate.Object), nil).StackHeader; got != "Stack Stage/Stack (name)\n" {
			t.Errorf("header = %q, want the display name", got)
		}
		if got := Format(&cloudassembly.Stack{StackName: "name"}, v.(*cfntemplate.Object), nil).StackHeader; got != "Stack name\n" {
			t.Errorf("header = %q, want the stack name", got)
		}
	})
	t.Run("a record counts whether or not its resource is in the template, and the metadata filter follows the record's type", func(t *testing.T) {
		got := format(t, `{"Resources":{"Meta":{"Type":"AWS::CDK::Metadata"}}}`, []types.StackResourceDrift{
			record("Elsewhere", "AWS::S3::Bucket", types.StackResourceDriftStatusDeleted),
			// Named like the metadata resource, but of another type, so it counts.
			record("Meta", "AWS::S3::Bucket", types.StackResourceDriftStatusModified),
		})
		if got.NumResourcesWithDrift != 2 || got.NumResourcesUnchecked != 0 || got.Sections.Modified != "Modified Resources\n[~] AWS::S3::Bucket Meta\n\n" {
			t.Errorf("Format() = %+v, want both records drifted and nothing unchecked", got)
		}
	})
	t.Run("records without a logical ID or a type, and differences without a path, are left out of the sections", func(t *testing.T) {
		got := format(t, `{"Resources":{"R":{"Type":"AWS::S3::Bucket"}}}`, []types.StackResourceDrift{
			{StackResourceDriftStatus: types.StackResourceDriftStatusModified, ResourceType: aws.String("AWS::S3::Bucket"), PropertyDifferences: []types.PropertyDifference{notEqual("/X", "1", "2")}},
			{StackResourceDriftStatus: types.StackResourceDriftStatusDeleted, LogicalResourceId: aws.String("NoType")},
			{StackResourceDriftStatus: types.StackResourceDriftStatusInSync, LogicalResourceId: aws.String("Synced")},
			record("R", "AWS::S3::Bucket", types.StackResourceDriftStatusModified, types.PropertyDifference{ExpectedValue: aws.String("1"), ActualValue: aws.String("2")}, notEqual("/Y", "1", "2"), types.PropertyDifference{ActualValue: aws.String("3")}),
		})
		want := iohost.FormattedDrift{
			Unchanged: "Resources In Sync\n\n",
			Modified:  "Modified Resources\n[~] AWS::S3::Bucket R\n ├─ [~] /Y\n     ├─ [-] 1\n     └─ [+] 2\n\n",
			Deleted:   "Deleted Resources\n\n",
		}
		if got.NumResourcesWithDrift != 3 || got.Sections != want {
			t.Errorf("Format() = %#v, want the records counted and the incomplete ones left out", got)
		}
	})
	t.Run("a resource's first record decides whether it is unchecked", func(t *testing.T) {
		got := format(t, `{"Resources":{"A":{"Type":"AWS::S3::Bucket"},"B":{"Type":"AWS::S3::Bucket"}}}`, []types.StackResourceDrift{
			record("A", "AWS::S3::Bucket", types.StackResourceDriftStatusUnknown),
			record("A", "AWS::S3::Bucket", types.StackResourceDriftStatusInSync),
			record("B", "AWS::S3::Bucket", types.StackResourceDriftStatusInSync),
			record("B", "AWS::S3::Bucket", types.StackResourceDriftStatusUnknown),
		})
		if got.NumResourcesUnchecked != 1 || got.Sections.Unchecked != "Unchecked Resources\n[ ] AWS::S3::Bucket A\n\n" {
			t.Errorf("Format() = %+v, want only A unchecked", got)
		}
	})
}

func TestLogicalIDs(t *testing.T) {
	t.Run("construct paths are shortened as upstream's formatLogicalId shortens them", func(t *testing.T) {
		f := formatter{paths: map[string]string{
			"Plain":    "Stack/Bucket/Resource",
			"Slash":    "/Stack/Bucket/Default",
			"Deep":     "/Stage/Stack/Construct/Resource",
			"Two":      "/Stack/Resource",
			"One":      "Single",
			"Middle":   "/Stack/Resource/Child",
			"Trailing": "/Stack/Bucket/Other",
		}}
		for id, want := range map[string]string{
			"Plain":    "Bucket Plain",
			"Slash":    "Bucket Slash",
			"Deep":     "Stack/Construct Deep",
			"Two":      "Resource Two",
			"One":      "Single One",
			"Middle":   "Resource/Child Middle",
			"Trailing": "Bucket/Other Trailing",
			"None":     "None",
		} {
			if got := f.logicalID(id); got != want {
				t.Errorf("logicalID(%q) = %q, want %q", id, got, want)
			}
		}
	})
	t.Run("the template's path metadata comes first, then the assembly's entries for the template's own logical IDs", func(t *testing.T) {
		v, err := cfntemplate.ParseJSON([]byte(`{"Resources":{"WithPath":{"Type":"T","Metadata":{"aws:cdk:path":"Stack/FromTemplate/Resource"}},"NoPath":{"Type":"T","Metadata":{"aws:cdk:path":""}},"Bare":{"Type":"T"}},"Parameters":{"Param":{}},"Conditions":{"Cond":{}},"Outputs":{"Out":{}},"Rules":{"Rule":{}},"Mappings":{"Map":{}}}`))
		if err != nil {
			t.Fatal(err)
		}
		s := &cloudassembly.Stack{}
		for _, e := range []logicalIDEntry{
			{"/Stack/FromAssembly/Resource", "WithPath"},
			{"/Stack/NoPath/Resource", "NoPath"},
			{"/Stack/Param", "Param"},
			{"/Stack/Cond", "Cond"},
			{"/Stack/Out", "Out"},
			{"/Stack/Rule", "Rule"},
			{"/Stack/Map", "Map"},
			{"/Stack/Nested/Inner/Resource", "Inner"},
			{"/Stack/Second/Resource", "Param"},
		} {
			list, _ := s.Metadata.Get(e.path)
			s.Metadata.Set(e.path, append(list, cloudassembly.MetadataEntry{Type: cloudassembly.MetadataTypeLogicalID, Data: []byte(`"` + e.logicalID + `"`)}))
		}
		s.Metadata.Set("/Stack/Other", []cloudassembly.MetadataEntry{{Type: cloudassembly.MetadataTypeInfo, Data: []byte(`"Bare"`)}, {Type: cloudassembly.MetadataTypeLogicalID, Data: []byte(`42`)}})
		got := logicalIDPaths(s, v.(*cfntemplate.Object))
		want := map[string]string{
			"WithPath": "Stack/FromTemplate/Resource",
			"NoPath":   "/Stack/NoPath/Resource",
			"Param":    "/Stack/Param",
			"Cond":     "/Stack/Cond",
			"Out":      "/Stack/Out",
			"Rule":     "/Stack/Rule",
			"Map":      "/Stack/Map",
		}
		if len(got) != len(want) {
			t.Errorf("logicalIDPaths() = %v, want %v", got, want)
		}
		for id, p := range want {
			if got[id] != p {
				t.Errorf("path of %s = %q, want %q", id, got[id], p)
			}
		}
	})
}
