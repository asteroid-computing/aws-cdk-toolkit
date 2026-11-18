// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"maps"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/spec"
)

// names returns the names a sequence yields, in order.
func names[D any](seq func(func(string, D) bool)) []string {
	var n []string
	for name := range seq {
		n = append(n, name)
	}
	return n
}

// resource returns the resource's difference, changed or not, failing if there is none.
func resource(t *testing.T, d *TemplateDiff, id string) *ResourceDifference {
	t.Helper()
	r, ok := d.Resources.Get(id)
	if !ok {
		t.Fatalf("no difference for %s", id)
	}
	return r
}

func checkImpact(t *testing.T, what string, got, want ResourceImpact) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %s, want %s", what, got, want)
	}
}

// A property's impact comes from the specification's causesReplacement: yes replaces, maybe may replace, and anything else updates; a property or type the specification doesn't know has no impact however it changes (J.2-D5).
func TestPropertyImpact(t *testing.T) {
	tests := []struct {
		name, cfnType, property string
		propertyImpact          ResourceImpact
		resourceImpact          ResourceImpact
	}{
		{"yes", "AWS::SQS::Queue", "QueueName", WillReplace, WillReplace},
		{"maybe", "AWS::EC2::Instance", "EbsOptimized", MayReplace, MayReplace},
		{"unflagged", "AWS::SQS::Queue", "VisibilityTimeout", WillUpdate, WillUpdate},
		{"unknown property", "AWS::SQS::Queue", "NotAProperty", NoChange, NoChange},
		{"custom resource type", "Custom::Thing", "ServiceToken", NoChange, NoChange},
		{"registry type", "Acme::Widget::Thing", "Size", NoChange, NoChange},
		{"CustomResource ServiceToken", "AWS::CloudFormation::CustomResource", "ServiceToken", WillReplace, WillReplace},
		{"CustomResource ServiceTimeout", "AWS::CloudFormation::CustomResource", "ServiceTimeout", WillUpdate, WillUpdate},
		{"CustomResource other property", "AWS::CloudFormation::CustomResource", "Anything", NoChange, NoChange},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpl := func(v string) string {
				return `{"Resources": {"R": {"Type": "` + tt.cfnType + `", "Properties": {"` + tt.property + `": "` + v + `", "Same": "s"}}}}`
			}
			d := fullDiff(t, tmpl("one"), tmpl("two"))
			r := changedResource(t, d, "R")
			p, _ := r.Properties.Get(tt.property)
			checkImpact(t, "property impact", p.Impact, tt.propertyImpact)
			checkImpact(t, "resource impact", r.ChangeImpact(), tt.resourceImpact)
			if !p.Different || !r.IsUpdate() {
				t.Errorf("Different = %t, IsUpdate = %t; want both true", p.Different, r.IsUpdate())
			}
			// An unchanged property has no impact, known or not.
			same, _ := r.Properties.Get("Same")
			checkImpact(t, "unchanged property impact", same.Impact, NoChange)
		})
	}
	// An unchanged known property has no impact either.
	tmpl := `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "q", "DelaySeconds": 1}}}}`
	r := resource(t, fullDiff(t, tmpl, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "q", "DelaySeconds": 2}}}}`), "Q")
	q, _ := r.Properties.Get("QueueName")
	checkImpact(t, "unchanged QueueName", q.Impact, NoChange)
}

func TestReplacementImpact(t *testing.T) {
	for r, want := range map[string]ResourceImpact{"yes": WillReplace, "maybe": MayReplace, "no": WillUpdate, "": WillUpdate, "other": WillUpdate} {
		checkImpact(t, "replacementImpact("+r+")", replacementImpact(spec.Replacement(r)), want)
	}
}

// propagationTemplate is a template whose bucket is named name and whose queue's property refers to the bucket by ref.
func propagationTemplate(name, property, ref string) string {
	return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"` + property + `": ` + ref + `}}}, "Mappings": {"Bucket": {"a": {"b": "c"}}}}`
}

// A replacement is followed through a Ref or Fn::GetAtt that isn't inside another intrinsic function, and through any Fn:: list starting with the replaced ID (J.2-D7).
func TestReplacementPropagation(t *testing.T) {
	tests := []struct {
		name, ref string
		newValue  string // the queue's QueueName as the diff shows it; empty if the queue isn't changed
	}{
		{"Ref", `{"Ref": "Bucket"}`, `{"Ref":"Bucket (replaced)"}`},
		{"GetAtt long form", `{"Fn::GetAtt": ["Bucket", "Arn"]}`, `{"Fn::GetAtt":["Bucket(replaced)","Arn"]}`},
		{"GetAtt short form", `{"Fn::GetAtt": "Bucket.Arn"}`, `{"Fn::GetAtt":["Bucket(replaced)","Arn"]}`},
		{"Ref in a list", `[{"Ref": "Bucket"}, "x"]`, `[{"Ref":"Bucket (replaced)"},"x"]`},
		{"Ref in an object", `{"a": {"Ref": "Bucket"}, "b": 1}`, `{"a":{"Ref":"Bucket (replaced)"},"b":1}`},
		{"FindInMap of a mapping with the resource's name", `{"Fn::FindInMap": ["Bucket", "a", "b"]}`, `{"Fn::FindInMap":["Bucket(replaced)","a","b"]}`},
		{"Ref inside Fn::Join", `{"Fn::Join": ["", [{"Ref": "Bucket"}]]}`, ``},
		{"Fn::Sub string", `{"Fn::Sub": "${Bucket}-q"}`, ``},
		{"Fn::Sub list", `{"Fn::Sub": ["${B}-q", {"B": {"Ref": "Bucket"}}]}`, ``},
		{"Fn::Select", `{"Fn::Select": [0, [{"Ref": "Bucket"}]]}`, ``},
		{"Fn::If", `{"Fn::If": ["C", {"Ref": "Bucket"}, "x"]}`, ``},
		{"Fn::Base64", `{"Fn::Base64": {"Ref": "Bucket"}}`, ``},
		{"Ref to another resource", `{"Ref": "Other"}`, ``},
		{"GetAtt of another resource", `{"Fn::GetAtt": ["Other", "Bucket"]}`, ``},
		{"a two-member object isn't a reference", `{"Ref": "Bucket", "x": 1}`, ``},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			newTemplate := template(t, propagationTemplate("two", "QueueName", tt.ref))
			before := format(t, newTemplate)
			d := diffTemplates(t, template(t, propagationTemplate("one", "QueueName", tt.ref)), newTemplate, Options{})
			checkImpact(t, "bucket", resource(t, d, "Bucket").ChangeImpact(), WillReplace)
			q := resource(t, d, "Queue")
			if tt.newValue == "" {
				if q.IsDifferent() {
					t.Errorf("the queue changed: %v", propertyUpdates(t, q))
				}
				checkImpact(t, "queue", q.ChangeImpact(), NoChange)
				return
			}
			checkImpact(t, "queue", q.ChangeImpact(), WillReplace)
			// The model holds the normalized old value.
			old := parse(t, tt.ref)
			normalize(old)
			checkPropertyUpdates(t, q, map[string]string{"QueueName": "old=" + format(t, old) + " new=" + tt.newValue + " impact=WILL_REPLACE different=true"})
			if got := format(t, newTemplate); got != before {
				t.Errorf("the new template changed: %s", got)
			}
		})
	}
}

// Only a resource that will certainly be replaced is followed, and only replacing properties are copied back, and only to a resource whose own impact differs (J.2-D7).
func TestReplacementPropagationLimits(t *testing.T) {
	t.Run("may replace isn't followed", func(t *testing.T) {
		tmpl := func(v bool) string {
			b := map[bool]string{true: "true", false: "false"}[v]
			return `{"Resources": {"I": {"Type": "AWS::EC2::Instance", "Properties": {"EbsOptimized": ` + b + `}}, "Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "I"}}}}}`
		}
		d := fullDiff(t, tmpl(false), tmpl(true))
		checkImpact(t, "instance", resource(t, d, "I").ChangeImpact(), MayReplace)
		if q := resource(t, d, "Q"); q.IsDifferent() {
			t.Errorf("the queue changed: %v", propertyUpdates(t, q))
		}
	})
	t.Run("an updating property isn't shown", func(t *testing.T) {
		d := fullDiff(t, propagationTemplate("one", "VisibilityTimeout", `{"Ref": "Bucket"}`), propagationTemplate("two", "VisibilityTimeout", `{"Ref": "Bucket"}`))
		if q := resource(t, d, "Queue"); q.IsDifferent() {
			t.Errorf("the queue changed: %v", propertyUpdates(t, q))
		}
	})
	t.Run("a resource already replaced keeps its own differences", func(t *testing.T) {
		tmpl := func(bucket, queue string) string {
			return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + bucket + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "` + queue + `", "FifoQueue": {"Ref": "Bucket"}}}}}`
		}
		d := fullDiff(t, tmpl("one", "q1"), tmpl("two", "q2"))
		checkPropertyUpdates(t, resource(t, d, "Queue"), map[string]string{"QueueName": `old="q1" new="q2" impact=WILL_REPLACE different=true`})
	})
	t.Run("a resource that only updates gets the replacing property", func(t *testing.T) {
		tmpl := func(bucket, delay string) string {
			return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + bucket + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"DelaySeconds": ` + delay + `, "FifoQueue": {"Ref": "Bucket"}}}}}`
		}
		d := fullDiff(t, tmpl("one", "1"), tmpl("two", "2"))
		q := resource(t, d, "Queue")
		checkImpact(t, "queue", q.ChangeImpact(), WillReplace)
		checkPropertyUpdates(t, q, map[string]string{
			"DelaySeconds": `old=1 new=2 impact=WILL_UPDATE different=true`,
			"FifoQueue":    `old={"Ref":"Bucket"} new={"Ref":"Bucket (replaced)"} impact=WILL_REPLACE different=true`,
		})
	})
	t.Run("of an unchanged resource's references, only the replacing one is shown", func(t *testing.T) {
		tmpl := func(bucket string) string {
			return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + bucket + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"VisibilityTimeout": {"Ref": "Bucket"}, "FifoQueue": {"Ref": "Bucket"}}}}}`
		}
		d := fullDiff(t, tmpl("one"), tmpl("two"))
		checkPropertyUpdates(t, resource(t, d, "Queue"), map[string]string{"FifoQueue": `old={"Ref":"Bucket"} new={"Ref":"Bucket (replaced)"} impact=WILL_REPLACE different=true`})
	})
	t.Run("a property that may replace is shown", func(t *testing.T) {
		tmpl := func(bucket string) string {
			return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + bucket + `"}}, "I": {"Type": "AWS::EC2::Instance", "Properties": {"AdditionalInfo": {"Ref": "Bucket"}}}}}`
		}
		d := fullDiff(t, tmpl("one"), tmpl("two"))
		i := resource(t, d, "I")
		checkImpact(t, "instance", i.ChangeImpact(), MayReplace)
		checkPropertyUpdates(t, i, map[string]string{"AdditionalInfo": `old={"Ref":"Bucket"} new={"Ref":"Bucket (replaced)"} impact=MAY_REPLACE different=true`})
	})
	t.Run("chains to a fixed point", func(t *testing.T) {
		tmpl := func(name string) string {
			return `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "` + name + `"}}, "Queue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": {"Ref": "Bucket"}}}, "Topic": {"Type": "AWS::SNS::Topic", "Properties": {"TopicName": {"Fn::GetAtt": ["Queue", "QueueName"]}}}}}`
		}
		d := fullDiff(t, tmpl("one"), tmpl("two"))
		for _, id := range []string{"Bucket", "Queue", "Topic"} {
			checkImpact(t, id, resource(t, d, id).ChangeImpact(), WillReplace)
		}
		checkPropertyUpdates(t, resource(t, d, "Topic"), map[string]string{"TopicName": `old={"Fn::GetAtt":["Queue","QueueName"]} new={"Fn::GetAtt":["Queue(replaced)","QueueName"]} impact=WILL_REPLACE different=true`})
	})
}

func TestReplaceReference(t *testing.T) {
	tests := []struct {
		in           string
		isRef, wrote bool
		out          string
	}{
		{`{"Ref": "B"}`, true, true, `{"Ref":"B (replaced)"}`},
		{`{"Ref": "C"}`, true, false, `{"Ref":"C"}`},
		{`{"Ref": ["B"]}`, true, false, `{"Ref":["B"]}`},
		{`{"Fn::GetAtt": ["B", "Arn"]}`, true, true, `{"Fn::GetAtt":["B(replaced)","Arn"]}`},
		{`{"Fn::GetAtt": ["C", "B"]}`, true, false, `{"Fn::GetAtt":["C","B"]}`},
		{`{"Fn::GetAtt": []}`, true, false, `{"Fn::GetAtt":[]}`},
		{`{"Fn::GetAtt": "B.Arn"}`, true, false, `{"Fn::GetAtt":"B.Arn"}`},
		{`{"Fn::Anything": ["B"]}`, true, true, `{"Fn::Anything":["B(replaced)"]}`},
		{`{"Condition": "B"}`, false, false, `{"Condition":"B"}`},
		{`{"Fn:GetAtt": ["B"]}`, false, false, `{"Fn:GetAtt":["B"]}`},
		{`{"Ref": "B", "x": 1}`, false, false, `{"Ref":"B","x":1}`},
		{`{}`, false, false, `{}`},
	}
	for _, tt := range tests {
		o := template(t, tt.in)
		isRef, wrote := replaceReference(o, "B")
		if isRef != tt.isRef || wrote != tt.wrote || format(t, o) != tt.out {
			t.Errorf("replaceReference(%s) = %t, %t, %s; want %t, %t, %s", tt.in, isRef, wrote, format(t, o), tt.isRef, tt.wrote, tt.out)
		}
	}
}

// splitGetAtt splits the short form at the first dot (J.2-D6).
// The rows with upstream set are those upstream's normalize, which splits at every dot, gets wrong.
func TestSplitGetAtt(t *testing.T) {
	tests := []struct {
		in, want, upstream string
	}{
		{"Bucket.Arn", `["Bucket","Arn"]`, ""},
		{"Bucket", `["Bucket"]`, ""},
		{"", `[""]`, ""},
		{"DB.Endpoint.Address", `["DB","Endpoint.Address"]`, `["DB","Endpoint","Address"]`},
		{"a..b", `["a",".b"]`, `["a","","b"]`},
		{"a.", `["a",""]`, ""},
	}
	for _, tt := range tests {
		if got := format(t, splitGetAtt(tt.in)); got != tt.want {
			t.Errorf("splitGetAtt(%q) = %s, want %s (upstream's: %s)", tt.in, got, tt.want, tt.upstream)
		}
	}
}

// A dotted attribute in the short form is the same reference as the long form, so a template with one and a template with the other don't differ, where upstream's report a replacement of the queue (J.2-D6).
func TestGetAttDottedAttribute(t *testing.T) {
	short := `{"Fn::GetAtt": "DB.Endpoint.Address"}`
	long := `{"Fn::GetAtt": ["DB", "Endpoint.Address"]}`
	tmpl := func(ref string) string {
		return `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": ` + ref + `}}}}`
	}
	for _, pair := range [][2]string{{short, long}, {long, short}} {
		checkCount(t, "differenceCount", fullDiff(t, tmpl(pair[0]), tmpl(pair[1])).DifferenceCount(), 0)
	}
	// Upstream's split, at every dot, differs from the long form, and the queue's name requires replacement.
	d := fullDiff(t, tmpl(long), tmpl(`{"Fn::GetAtt": ["DB", "Endpoint", "Address"]}`))
	checkImpact(t, "queue", resource(t, d, "Q").ChangeImpact(), WillReplace)
	// A single dot is the same reference either way.
	checkCount(t, "differenceCount", fullDiff(t, tmpl(`{"Fn::GetAtt": "DB.Endpoint"}`), tmpl(`{"Fn::GetAtt": ["DB", "Endpoint"]}`)).DifferenceCount(), 0)
}

func TestNormalize(t *testing.T) {
	tests := []struct{ in, want string }{
		{`{"DependsOn": "A"}`, `{"DependsOn":["A"]}`},
		{`{"DependsOn": ["b", "B", "a", "A", "￿", "😀"]}`, `{"DependsOn":["A","B","a","b","😀","` + "￿" + `"]}`},
		{`{"DependsOn": ["10", 9, "1", null, true]}`, `{"DependsOn":["1","10",9,null,true]}`},
		{`{"DependsOn": 5}`, `{"DependsOn":5}`},
		{`{"DependsOn": [{"DependsOn": "A", "Fn::GetAtt": "X.Y"}]}`, `{"DependsOn":[{"DependsOn":"A","Fn::GetAtt":"X.Y"}]}`},
		{`{"Fn::GetAtt": "A.B"}`, `{"Fn::GetAtt":["A","B"]}`},
		{`{"Fn::GetAtt": ["A", {"Fn::GetAtt": "B.C"}]}`, `{"Fn::GetAtt":["A",{"Fn::GetAtt":["B","C"]}]}`},
		{`{"Properties": {"DependsOn": ["b", "a"], "x": [[{"Fn::GetAtt": "A.B"}]]}}`, `{"Properties":{"DependsOn":["a","b"],"x":[[{"Fn::GetAtt":["A","B"]}]]}}`},
		{`{"getatt": "A.B", "dependsOn": ["b", "a"]}`, `{"getatt":"A.B","dependsOn":["b","a"]}`},
	}
	for _, tt := range tests {
		v := parse(t, tt.in)
		normalize(v)
		if got := format(t, v); got != tt.want {
			t.Errorf("normalize(%s) = %s, want %s", tt.in, got, tt.want)
		}
	}
}

// The model holds the normalized values, so a DependsOn shows sorted, while the templates given keep their order.
func TestDependsOnShownSorted(t *testing.T) {
	current := template(t, `{"Resources": {"B": {"Type": "AWS::S3::Bucket", "DependsOn": ["Z", "Y"]}}}`)
	new := template(t, `{"Resources": {"B": {"Type": "AWS::S3::Bucket", "DependsOn": "X"}}}`)
	d := diffTemplates(t, current, new, Options{})
	dep, _ := resource(t, d, "B").Other.Get("DependsOn")
	if got := describe(t, dep); got != `old=["Y","Z"] new=["X"] impact= different=true` {
		t.Errorf("DependsOn = %s", got)
	}
	if got := format(t, current); got != `{"Resources":{"B":{"Type":"AWS::S3::Bucket","DependsOn":["Z","Y"]}}}` {
		t.Errorf("current template = %s", got)
	}
	if got := format(t, new); got != `{"Resources":{"B":{"Type":"AWS::S3::Bucket","DependsOn":"X"}}}` {
		t.Errorf("new template = %s", got)
	}
}

// DiffTemplate doesn't normalize, so two objects holding the same DependsOn string differ, as upstream's deepEqual has it, unless the two templates are the same object.
// A resource's own DependsOn is compared as a value, and two equal strings are equal; one in an entry's value, such as a metadata entry or a property, makes the entry differ.
func TestDiffTemplateDoesNotNormalize(t *testing.T) {
	src := `{"Metadata": {"M": {"DependsOn": "A"}}, "Resources": {"B": {"Type": "AWS::S3::Bucket", "DependsOn": "A", "Properties": {"X": {"DependsOn": "A"}, "Y": {"Fn::GetAtt": "R.Arn"}}}}}`
	a := template(t, src)
	d := DiffTemplate(a, template(t, src))
	if got := names(d.Metadata.Changes()); !slices.Equal(got, []string{"M"}) {
		t.Errorf("changed metadata = %q, want M", got)
	}
	b := resource(t, d, "B")
	if got := names(b.Properties.Changes()); !slices.Equal(got, []string{"X"}) {
		t.Errorf("changed properties = %q, want X", got)
	}
	if got := names(b.Other.Changes()); len(got) != 0 {
		t.Errorf("changed other keys = %q, want none", got)
	}
	if !DiffTemplate(a, a).IsEmpty() {
		t.Error("a template diffed against itself has differences")
	}
	if !diffTemplates(t, a, template(t, src), Options{}).IsEmpty() {
		t.Error("FullDiff of two equal templates has differences")
	}
	if got := format(t, a); got != format(t, template(t, src)) {
		t.Errorf("DiffTemplate changed its argument: %s", got)
	}
}

// A string written in YAML as "0o17" and read back as 15, as upstream's YAML reader does, compares equal to the string, so the mirrored YAML defect doesn't reach the diff (EJ-2).
func TestOctalStringEqualsYAMLNumber(t *testing.T) {
	tmpl := func(v string) string {
		return `{"Resources": {"P": {"Type": "AWS::SSM::Parameter", "Properties": {"Value": ` + v + `}}}}`
	}
	checkCount(t, "differenceCount", fullDiff(t, tmpl(`15`), tmpl(`"0o17"`)).DifferenceCount(), 0)
}

// An SSM parameter's value changing between two strings that read as the same number is a change, which upstream reports as none (J.2-D4); a number and the string that reads as it are still the same value.
func TestNumericStringsDiffer(t *testing.T) {
	tmpl := func(v string) string {
		return `{"Resources": {"P": {"Type": "AWS::SSM::Parameter", "Properties": {"Value": ` + v + `}}}}`
	}
	for _, pair := range [][2]string{{`"1.10"`, `"1.1"`}, {`"007"`, `"7"`}} {
		d := fullDiff(t, tmpl(pair[0]), tmpl(pair[1]))
		checkCount(t, pair[0]+" to "+pair[1], d.DifferenceCount(), 1)
		checkImpact(t, "parameter", resource(t, d, "P").ChangeImpact(), WillUpdate)
	}
	checkCount(t, "10 to \"10\"", fullDiff(t, tmpl(`10`), tmpl(`"10"`)).DifferenceCount(), 0)
}

// Options.Import marks every changed resource as an import, and leaves unchanged ones alone.
func TestImport(t *testing.T) {
	d := diffTemplates(t,
		template(t, `{"Resources": {"Same": {"Type": "AWS::SQS::Queue"}, "Gone": {"Type": "AWS::SQS::Queue"}, "Changed": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "a"}}}}`),
		template(t, `{"Resources": {"Same": {"Type": "AWS::SQS::Queue"}, "New": {"Type": "AWS::SQS::Queue"}, "Changed": {"Type": "AWS::IAM::Role"}}}`),
		Options{Import: true})
	for _, id := range []string{"Gone", "New", "Changed"} {
		r := resource(t, d, id)
		if !r.Import {
			t.Errorf("%s isn't marked as an import", id)
		}
		checkImpact(t, id, r.ChangeImpact(), WillImport)
	}
	if same := resource(t, d, "Same"); same.Import {
		t.Error("an unchanged resource is marked as an import")
	}
	if r := resource(t, fullDiff(t, `{"Resources": {}}`, `{"Resources": {"New": {"Type": "AWS::SQS::Queue"}}}`), "New"); r.Import {
		t.Error("a resource is marked as an import without Options.Import")
	}
}

// Collections are in JavaScript's key order: integer-like names first, in ascending order, then the old template's names, then the new one's.
func TestKeyOrder(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"b": {"Type": "AWS::SQS::Queue"}, "10": {"Type": "AWS::SQS::Queue"}, "c": {"Type": "AWS::SQS::Queue"}}}`,
		`{"Resources": {"a": {"Type": "AWS::SQS::Queue"}, "2": {"Type": "AWS::SQS::Queue"}, "c": {"Type": "AWS::SQS::Queue"}, "b": {"Type": "AWS::SQS::Queue"}}}`)
	if got, want := names(d.Resources.All()), []string{"2", "10", "b", "c", "a"}; !slices.Equal(got, want) {
		t.Errorf("All = %q, want %q", got, want)
	}
	if got, want := names(d.Resources.Changes()), []string{"2", "10", "a"}; !slices.Equal(got, want) {
		t.Errorf("Changes = %q, want %q", got, want)
	}
	// Removals, then additions, then updates.
	if got, want := names(d.Resources.Ordered()), []string{"10", "2", "a"}; !slices.Equal(got, want) {
		t.Errorf("Ordered = %q, want %q", got, want)
	}
}

// AWSTemplateFormatVersion, Description and Transform are strings: a string as it is, null as missing, and any other value as JSON.stringify writes it.
func TestAttributes(t *testing.T) {
	d := fullDiff(t,
		`{"AWSTemplateFormatVersion": "2010-09-09", "Description": 5, "Transform": ["AWS::Serverless-2016-10-31"]}`,
		`{"AWSTemplateFormatVersion": null, "Description": {"a": [true, null]}, "Transform": "AWS::Serverless-2016-10-31"}`)
	for _, tt := range []struct {
		name string
		d    *Difference
		want string
	}{
		{"AWSTemplateFormatVersion", d.AWSTemplateFormatVersion, `old="2010-09-09" new=undefined impact= different=true`},
		{"Description", d.Description, `old="5" new="{\"a\":[true,null]}" impact= different=true`},
		{"Transform", d.Transform, `old="[\"AWS::Serverless-2016-10-31\"]" new="AWS::Serverless-2016-10-31" impact= different=true`},
	} {
		if tt.d == nil {
			t.Errorf("%s is nil", tt.name)
			continue
		}
		if got := describe(t, tt.d); got != tt.want {
			t.Errorf("%s = %s, want %s", tt.name, got, tt.want)
		}
	}
	checkCount(t, "differenceCount", d.DifferenceCount(), 3)

	// Equal sections, and a null against a missing one, make no difference.
	d = fullDiff(t, `{"Description": "x", "Transform": null}`, `{"Description": "x"}`)
	if d.Description != nil || d.Transform != nil || !d.IsEmpty() {
		t.Errorf("Description = %v, Transform = %v; want neither", d.Description, d.Transform)
	}
	// Values the numeric rule makes equal make no difference either.
	if d := fullDiff(t, `{"Description": 5}`, `{"Description": "5"}`); d.Description != nil {
		t.Errorf("Description = %s", describe(t, d.Description))
	}
}

// Sections the diff doesn't know go into Unknown, in the order JavaScript sorts their names, and the known ones into their collections.
func TestSections(t *testing.T) {
	d := fullDiff(t,
		`{"Zeta": 1, "Rules": {"R": {}}, "Alpha": "a", "Conditions": {"C": {"Fn::Equals": [1, 1]}}, "Mappings": {"M": {"k": {"v": 1}}}, "Metadata": {"K": 1}, "Outputs": {"O": {"Value": 1}}, "Parameters": {"P": {"Type": "String"}}}`,
		`{"Rules": {"R": {"x": 1}}, "Alpha": "b", "Beta": null, "Conditions": {"C": {"Fn::Equals": [1, 2]}}, "Mappings": {"M": {"k": {"v": 2}}}, "Metadata": {"K": 2}, "Outputs": {"O": {"Value": 2}}, "Parameters": {"P": {"Type": "Number"}}}`)
	if got, want := names(d.Unknown.All()), []string{"Alpha", "Beta", "Rules", "Zeta"}; !slices.Equal(got, want) {
		t.Errorf("Unknown = %q, want %q", got, want)
	}
	beta, _ := d.Unknown.Get("Beta")
	if got := describe(t, beta); got != `old=undefined new=null impact= different=true` {
		t.Errorf("Unknown Beta = %s", got)
	}
	for name, c := range map[string]*Collection[*Difference]{"Conditions": d.Conditions, "Mappings": d.Mappings, "Metadata": d.Metadata, "Outputs": d.Outputs, "Parameters": d.Parameters} {
		if got := names(c.Changes()); len(got) != 1 {
			t.Errorf("%s changes = %q, want one", name, got)
		}
	}
	checkCount(t, "differenceCount", d.DifferenceCount(), 9)
}

// A section or Properties that isn't an object reads as an empty one, where upstream reads a string's or an array's indices as keys (J.2-D8).
func TestNonObjects(t *testing.T) {
	d := fullDiff(t, `{"Resources": "abc"}`, `{"Resources": {}}`)
	if got := names(d.Resources.All()); len(got) != 0 {
		t.Errorf("Resources = %q, want none", got)
	}
	d = fullDiff(t, `{"Resources": {"B": {"Type": "AWS::S3::Bucket", "Properties": ["x"]}}}`, `{"Resources": {"B": {"Type": "AWS::S3::Bucket", "Properties": {"BucketName": "n"}}}}`)
	checkPropertyUpdates(t, resource(t, d, "B"), map[string]string{"BucketName": `old=undefined new="n" impact=WILL_REPLACE different=true`})
}

// Keys JavaScript objects inherit from Object.prototype, on which upstream's diff fails or misreads, compare and diff as any other key (J.2-D8).
func TestPrototypeKeys(t *testing.T) {
	t.Run("hasOwnProperty in properties and metadata", func(t *testing.T) {
		tmpl := func(v string) string {
			return `{"Resources": {"C": {"Type": "Custom::Thing", "Properties": {"hasOwnProperty": "` + v + `", "ServiceToken": "arn"}, "Metadata": {"hasOwnProperty": "m"}}}}`
		}
		checkCount(t, "differenceCount of equal templates", fullDiff(t, tmpl("a"), tmpl("a")).DifferenceCount(), 0)
		d := fullDiff(t, tmpl("a"), tmpl("b"))
		checkPropertyUpdates(t, changedResource(t, d, "C"), map[string]string{"hasOwnProperty": `old="a" new="b" impact=NO_CHANGE different=true`})
	})
	t.Run("constructor as a property of a known type", func(t *testing.T) {
		tmpl := func(v string) string {
			return `{"Resources": {"B": {"Type": "AWS::S3::Bucket", "Properties": {"constructor": "` + v + `", "toString": "s"}}}}`
		}
		d := fullDiff(t, tmpl("a"), tmpl("b"))
		r := changedResource(t, d, "B")
		checkPropertyUpdates(t, r, map[string]string{"constructor": `old="a" new="b" impact=NO_CHANGE different=true`})
		checkImpact(t, "bucket", r.ChangeImpact(), NoChange)
	})
	t.Run("constructor as a section", func(t *testing.T) {
		d := fullDiff(t, `{"constructor": 1, "toString": "a"}`, `{"constructor": 2, "toString": "a"}`)
		if got := names(d.Unknown.Changes()); !slices.Equal(got, []string{"constructor"}) {
			t.Errorf("Unknown = %q, want constructor", got)
		}
	})
	t.Run("hasOwnProperty as a resource", func(t *testing.T) {
		d := fullDiff(t, `{"Resources": {}}`, `{"Resources": {"hasOwnProperty": {"Type": "AWS::SQS::Queue"}}}`)
		checkImpact(t, "resource", changedResource(t, d, "hasOwnProperty").ChangeImpact(), WillCreate)
	})
	// A resource that is null on one side reads as absent, so it is created or destroyed, where upstream counts null as present and gives WILL_REPLACE.
	t.Run("null resource", func(t *testing.T) {
		d := fullDiff(t, `{"Resources": {"Q": null}}`, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue"}}}`)
		checkImpact(t, "null to a queue", changedResource(t, d, "Q").ChangeImpact(), WillCreate)
		d = fullDiff(t, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue"}}}`, `{"Resources": {"Q": null}}`)
		checkImpact(t, "a queue to null", changedResource(t, d, "Q").ChangeImpact(), WillDestroy)
	})
}

// A nil template is an empty one.
func TestNilTemplates(t *testing.T) {
	tmpl := template(t, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue"}}}`)
	checkImpact(t, "added", resource(t, diffTemplates(t, nil, tmpl, Options{}), "Q").ChangeImpact(), WillCreate)
	checkImpact(t, "removed", resource(t, DiffTemplate(tmpl, nil), "Q").ChangeImpact(), WillDestroy)
	if !diffTemplates(t, nil, nil, Options{}).IsEmpty() {
		t.Error("two nil templates differ")
	}
}

// A Fn::ForEach entry has the type Fn::ForEach on each side present, and one difference, Value, when its two values differ.
func TestForEach(t *testing.T) {
	entry := func(envs string) string {
		return `"Fn::ForEach::Env": [` + envs + `, {"B${Env}": {"Type": "AWS::S3::Bucket"}}]`
	}
	d := fullDiff(t, forEachTemplate(entry(`["a"]`)), forEachTemplate(entry(`["a", "b"]`)))
	r := changedResource(t, d, "Fn::ForEach::Env")
	if r.OldType != "Fn::ForEach" || r.NewType != "Fn::ForEach" {
		t.Errorf("types = %q, %q", r.OldType, r.NewType)
	}
	if got := names(r.Other.Changes()); !slices.Equal(got, []string{"Value"}) {
		t.Errorf("other changes = %q, want Value", got)
	}
	checkImpact(t, "update", r.ChangeImpact(), WillUpdate)
	checkImpact(t, "addition", changedResource(t, fullDiff(t, forEachTemplate(``), forEachTemplate(entry(`["a"]`))), "Fn::ForEach::Env").ChangeImpact(), WillCreate)
	removed := changedResource(t, fullDiff(t, forEachTemplate(entry(`["a"]`)), forEachTemplate(``)), "Fn::ForEach::Env")
	checkImpact(t, "removal", removed.ChangeImpact(), WillDestroy)
	if removed.OldType != "Fn::ForEach" || removed.NewType != "" {
		t.Errorf("removal types = %q, %q", removed.OldType, removed.NewType)
	}
	same := resource(t, fullDiff(t, forEachTemplate(entry(`["a"]`)+`, "X": {"Type": "AWS::SQS::Queue"}`), forEachTemplate(entry(`["a"]`)+`, "X": {"Type": "AWS::SNS::Topic"}`)), "Fn::ForEach::Env")
	if same.IsDifferent() || len(names(same.Other.All())) != 0 {
		t.Errorf("an unchanged ForEach entry differs: %q", names(same.Other.All()))
	}
}

func TestTruthy(t *testing.T) {
	for _, tt := range []struct {
		v    any
		want bool
	}{{nil, false}, {false, false}, {true, true}, {0.0, false}, {1.0, true}, {"", false}, {"x", true}, {[]any{}, true}, {&Object{}, true}} {
		if got := truthy(tt.v); got != tt.want {
			t.Errorf("truthy(%#v) = %t", tt.v, got)
		}
	}
}

// propertyMap returns a collection's differences, described, by name.
func propertyMap(t *testing.T, c *Collection[*Difference]) map[string]string {
	m := map[string]string{}
	for name, d := range c.All() {
		m[name] = describe(t, d)
	}
	return m
}

// Properties and other keys are compared only when the resource has a type, the same on both sides.
func TestTypes(t *testing.T) {
	d := fullDiff(t,
		`{"Resources": {"NoType": {"Properties": {"A": 1}}, "Changed": {"Type": "AWS::SQS::Queue", "Properties": {"A": 1}}, "NotString": {"Type": 5, "Properties": {"A": 1}}}}`,
		`{"Resources": {"NoType": {"Properties": {"A": 2}}, "Changed": {"Type": "AWS::SNS::Topic", "Properties": {"A": 2}}, "NotString": {"Type": 5, "Properties": {"A": 2}}}}`)
	for _, id := range []string{"NoType", "Changed", "NotString"} {
		r := resource(t, d, id)
		if m := propertyMap(t, r.Properties); len(m) != 0 {
			t.Errorf("%s properties = %v, want none", id, m)
		}
	}
	checkImpact(t, "Changed", resource(t, d, "Changed").ChangeImpact(), WillReplace)
	if !resource(t, d, "Changed").TypeChanged() {
		t.Error("Changed: TypeChanged = false")
	}
	if r := resource(t, d, "NoType"); r.IsDifferent() {
		t.Error("a resource without a type differs")
	}
	// An added resource without a type isn't a change, as upstream has it.
	if r := resource(t, fullDiff(t, `{"Resources": {}}`, `{"Resources": {"X": {"Properties": {}}}}`), "X"); r.IsDifferent() || !r.IsAddition() {
		t.Errorf("IsDifferent = %t, IsAddition = %t", r.IsDifferent(), r.IsAddition())
	}
	// Type is among the other keys, Properties isn't.
	r := resource(t, fullDiff(t, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {}, "Condition": "A"}}}`, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "Properties": {}, "Condition": "B"}}}`), "Q")
	if got := maps.Collect(func(yield func(string, string) bool) {
		for name, d := range r.Other.All() {
			if !yield(name, describe(t, d)) {
				return
			}
		}
	}); !maps.Equal(got, map[string]string{"Type": `old="AWS::SQS::Queue" new="AWS::SQS::Queue" impact= different=false`, "Condition": `old="A" new="B" impact= different=true`}) {
		t.Errorf("other = %v", got)
	}
	checkImpact(t, "Condition changed", r.ChangeImpact(), WillUpdate)
}

// PropertiesHiddenByChangeSet returns exactly the changed properties FullDiff with the change set hides, in the changed resources' order, then their properties', and changes neither template.
// An added resource, a removed one, a SAM resource and one whose type changed have none, since the overlay doesn't read their properties; a nil change set hides nothing, as FullDiff without one overlays nothing, where an empty one hides every difference resolved at deploy time.
func TestPropertiesHiddenByChangeSet(t *testing.T) {
	tmpl := func(value, swapType string) *Object {
		return template(t, `{"Resources": {`+
			`"B": {"Type": "AWS::SSM::Parameter", "Properties": {"Value": `+value+`, "Name": `+value+`, "Type": "String"}}, `+
			`"A": {"Type": "AWS::SSM::Parameter", "Properties": {"Value": `+value+`}}, `+
			`"Fn": {"Type": "AWS::Serverless::Function", "Properties": {"CodeUri": `+value+`}}, `+
			`"Swap": {"Type": "`+swapType+`", "Properties": {"Value": `+value+`}}`+
			`}}`)
	}
	current, newTmpl := tmpl(`{"Fn::Sub": "${AWS::StackName}-1"}`, "AWS::SSM::Parameter"), tmpl(`{"Fn::Sub": "${AWS::StackName}-2"}`, "AWS::SNS::Topic")
	one := template(t, `{"Resources": {"New": {"Type": "AWS::SSM::Parameter", "Properties": {"Value": {"Ref": "P"}}}}}`)
	if got := PropertiesHiddenByChangeSet(&Object{}, one, changeSetOf()); got != nil {
		t.Errorf("an added resource = %v, want none", got)
	}
	if got := PropertiesHiddenByChangeSet(one, &Object{}, changeSetOf()); got != nil {
		t.Errorf("a removed resource = %v, want none", got)
	}
	before, after := format(t, current), format(t, newTmpl)
	nameChange := changeSetOf(resourceChange(types.ResourceChange{
		Action:            types.ChangeActionModify,
		LogicalResourceId: aws.String("B"),
		ResourceType:      aws.String("AWS::SSM::Parameter"),
		Details:           []types.ResourceChangeDetail{propertyDetail("Name", types.RequiresRecreationAlways, types.EvaluationTypeStatic, nil)},
	}))
	for _, tt := range []struct {
		name string
		cs   *cloudformation.DescribeChangeSetOutput
		want []HiddenProperty
	}{
		{"a nil change set", nil, nil},
		{"an empty change set", changeSetOf(), []HiddenProperty{{"B", "Value"}, {"B", "Name"}, {"A", "Value"}}},
		{"a change set naming one", nameChange, []HiddenProperty{{"B", "Value"}, {"A", "Value"}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := PropertiesHiddenByChangeSet(current, newTmpl, tt.cs)
			if !slices.Equal(got, tt.want) {
				t.Errorf("PropertiesHiddenByChangeSet = %v, want %v", got, tt.want)
			}
			// What FullDiff hides is what differs without the change set and doesn't with it.
			overlaid := FullDiff(current, newTmpl, Options{ChangeSet: tt.cs})
			var hidden []HiddenProperty
			for id, r := range FullDiff(current, newTmpl, Options{}).Resources.Changes() {
				for name := range r.Properties.Changes() {
					if p, _ := resource(t, overlaid, id).Properties.Get(name); !p.Different {
						hidden = append(hidden, HiddenProperty{id, name})
					}
				}
			}
			if !slices.Equal(hidden, tt.want) {
				t.Errorf("FullDiff hides %v, want %v", hidden, tt.want)
			}
		})
	}
	if format(t, current) != before || format(t, newTmpl) != after {
		t.Error("PropertiesHiddenByChangeSet changed a template")
	}
}
