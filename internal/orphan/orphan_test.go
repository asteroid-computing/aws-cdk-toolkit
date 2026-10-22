// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package orphan

import (
	"encoding/json/jsontext"
	"errors"
	"math"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// The tests from upstream's orphan.test.ts that test the template work, then tests of what the port adds; its execute tests that need deployments are toolkit's.

// deployedTemplate is upstream's DEPLOYED_TEMPLATE.
const deployedTemplate = `{
  "Resources": {
    "MyTable": {
      "Type": "AWS::DynamoDB::Table",
      "Metadata": {"aws:cdk:path": "TestStack/MyTable/Resource"},
      "Properties": {"TableName": "my-table", "KeySchema": [{"AttributeName": "PK", "KeyType": "HASH"}], "BillingMode": "PAY_PER_REQUEST"}
    },
    "MyTableReplica": {
      "Type": "Custom::DynamoDBReplica",
      "Metadata": {"aws:cdk:path": "TestStack/MyTable/Replicaeu-north-1/Default"},
      "Properties": {"TableName": {"Ref": "MyTable"}, "Region": "eu-north-1"},
      "DependsOn": ["MyTable"]
    },
    "MyFunction": {
      "Type": "AWS::Lambda::Function",
      "Metadata": {"aws:cdk:path": "TestStack/MyFunction/Resource"},
      "Properties": {
        "Environment": {
          "Variables": {
            "TABLE_NAME": {"Ref": "MyTable"},
            "TABLE_ARN": {"Fn::GetAtt": ["MyTable", "Arn"]},
            "STREAM_ARN": {"Fn::GetAtt": ["MyTable", "StreamArn"]},
            "ENDPOINT": {"Fn::Sub": "https://${MyTable}.dynamodb.amazonaws.com/${MyTable.Arn}"},
            "CONNECTION": {"Fn::Sub": ["arn:${AWS::Partition}:dynamodb:${AWS::Region}:${AWS::AccountId}:table/${MyTable}/${MyTable.StreamArn}", {}]}
          }
        }
      }
    }
  },
  "Outputs": {
    "TableName": {"Value": {"Ref": "MyTable"}},
    "TableArn": {"Value": {"Fn::GetAtt": ["MyTable", "Arn"]}}
  }
}`

const (
	tableArn  = "arn:aws:dynamodb:us-east-1:123456789012:table/my-table"
	streamArn = "arn:aws:dynamodb:us-east-1:123456789012:table/my-table/stream/2026-01-01T00:00:00.000"
)

// tableValues are the values upstream's execute tests resolve for MyTable and MyTableReplica.
var tableValues = map[string]Values{
	"MyTable":        {Ref: "my-table", Attrs: []Attr{{"Arn", tableArn}, {"StreamArn", streamArn}}},
	"MyTableReplica": {Ref: "eu-north-1"},
}

func parse(t *testing.T, s string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := cfntemplate.FormatJSON(v, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// at returns the value at path in v, following object members.
func at(v any, path ...string) any {
	for _, p := range path {
		o, _ := v.(*cfntemplate.Object)
		v = member(o, p)
	}
	return v
}

// testStack is upstream's STACK: TestStack, with the metadata of its three resources.
func testStack(entries ...[2]string) *cloudassembly.Stack {
	if entries == nil {
		entries = [][2]string{{"/TestStack/MyTable/Resource", "MyTable"}, {"/TestStack/MyTable/Replicaeu-north-1/Default", "MyTableReplica"}, {"/TestStack/MyFunction/Resource", "MyFunction"}}
	}
	var md cloudassembly.OrderedMap[[]cloudassembly.MetadataEntry]
	for _, e := range entries {
		existing, _ := md.Get(e[0])
		md.Set(e[0], append(existing, cloudassembly.MetadataEntry{Type: cloudassembly.MetadataTypeLogicalID, Data: jsontext.Value(`"` + e[1] + `"`)}))
	}
	return &cloudassembly.Stack{ArtifactInfo: cloudassembly.ArtifactInfo{ID: "TestStack", Metadata: md}, StackName: "TestStack"}
}

func wantCode(t *testing.T, err error, code, msg string) {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindToolkit || e.Code != code || (msg != "" && e.Msg != msg) {
		t.Errorf("error = %#v, want a toolkit error %s %q", err, code, msg)
	}
}

func TestMatch(t *testing.T) {
	deployed := parse(t, deployedTemplate)
	t.Run("returns orphaned resources with metadata", func(t *testing.T) {
		got, err := Match(testStack(), deployed, []string{"MyTable"})
		want := []Resource{{"MyTable", "AWS::DynamoDB::Table", "/TestStack/MyTable/Resource"}, {"MyTableReplica", "Custom::DynamoDBReplica", "/TestStack/MyTable/Replicaeu-north-1/Default"}}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("Match() = %v, %v; want %v", got, err, want)
		}
	})
	t.Run("throws if no resources match path", func(t *testing.T) {
		_, err := Match(testStack(), deployed, []string{"NonExistent"})
		wantCode(t, err, "OrphanNoResources", "No resources found under construct path 'NonExistent' in stack 'TestStack'")
	})
	t.Run("throws if construct path does not match any assembly metadata", func(t *testing.T) {
		s := testStack()
		s.Metadata = cloudassembly.OrderedMap[[]cloudassembly.MetadataEntry]{}
		_, err := Match(s, parse(t, `{"Resources":{"SomeResource":{"Type":"AWS::SNS::Topic","Properties":{}}}}`), []string{"MyTable"})
		wantCode(t, err, "OrphanNoResources", "")
	})
	t.Run("a resource the deployed template doesn't have isn't matched", func(t *testing.T) {
		got, err := Match(testStack(), parse(t, `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table"},"MyTableReplica":null}}`), []string{"MyTable"})
		if err != nil || len(got) != 1 || got[0].LogicalID != "MyTable" {
			t.Errorf("Match() = %v, %v; want MyTable alone", got, err)
		}
	})
	t.Run("a resource without a type is Unknown", func(t *testing.T) {
		got, err := Match(testStack(), parse(t, `{"Resources":{"MyFunction":{"Properties":{}}}}`), []string{"MyFunction"})
		if err != nil || len(got) != 1 || got[0].Type != "Unknown" {
			t.Errorf("Match() = %v, %v; want MyFunction of type Unknown", got, err)
		}
	})
	t.Run("a path's last logical ID wins, and other metadata is ignored", func(t *testing.T) {
		s := testStack([2]string{"/TestStack/MyTable/Resource", "Old"}, [2]string{"/TestStack/MyTable/Resource", "MyTable"})
		md, _ := s.Metadata.Get("/TestStack/MyTable/Resource")
		s.Metadata.Set("/TestStack/MyTable/Resource", append(md, cloudassembly.MetadataEntry{Type: cloudassembly.MetadataTypeInfo, Data: jsontext.Value(`"MyFunction"`)}, cloudassembly.MetadataEntry{Type: cloudassembly.MetadataTypeLogicalID, Data: jsontext.Value(`5`)}))
		s.Metadata.Set("/TestStack/MyTable/Info", []cloudassembly.MetadataEntry{{Type: cloudassembly.MetadataTypeInfo, Data: jsontext.Value(`"MyFunction"`)}})
		got, err := Match(s, deployed, []string{"MyTable"})
		if err != nil || len(got) != 1 || got[0].LogicalID != "MyTable" {
			t.Errorf("Match() = %v, %v; want MyTable alone", got, err)
		}
	})
	t.Run("a stage's stack is matched by its hierarchical ID", func(t *testing.T) {
		s := testStack([2]string{"/Stage/TestStack/MyTable/Resource", "MyTable"}, [2]string{"/TestStack/MyTable/Resource", "MyFunction"})
		s.Manifest.DisplayName = "Stage/TestStack"
		got, err := Match(s, deployed, []string{"MyTable"})
		if err != nil || len(got) != 1 || got[0].LogicalID != "MyTable" {
			t.Errorf("Match() = %v, %v; want MyTable alone", got, err)
		}
	})
	t.Run("the paths' matches are in the order of the paths, then of the metadata", func(t *testing.T) {
		got, err := Match(testStack(), deployed, []string{"MyFunction", "MyTable"})
		var ids []string
		for _, r := range got {
			ids = append(ids, r.LogicalID)
		}
		if err != nil || !slices.Equal(ids, []string{"MyFunction", "MyTable", "MyTableReplica"}) {
			t.Errorf("Match() = %q, %v; want MyFunction, MyTable, MyTableReplica", ids, err)
		}
	})
	t.Run("a path doesn't match a sibling that starts with it", func(t *testing.T) {
		got, err := Match(testStack([2]string{"/TestStack/MyTable2/Resource", "MyFunction"}, [2]string{"/TestStack/MyTable/Resource", "MyTable"}), deployed, []string{"MyTable"})
		if err != nil || len(got) != 1 || got[0].LogicalID != "MyTable" {
			t.Errorf("Match() = %v, %v; want MyTable alone", got, err)
		}
	})
}

// TestMatchFixes pins M.5-D6's fixes: a resource at exactly the path given matches, where upstream's fails with OrphanNoResources; and overlapping paths list each resource once, in the order of its first match, where upstream's list MyTable, MyTableReplica, MyTableReplica.
func TestMatchFixes(t *testing.T) {
	deployed := parse(t, deployedTemplate)
	ids := func(rs []Resource) []string {
		var out []string
		for _, r := range rs {
			out = append(out, r.LogicalID)
		}
		return out
	}
	t.Run("a resource at exactly the path given matches", func(t *testing.T) {
		got, err := Match(testStack(), deployed, []string{"MyTable/Resource"})
		if err != nil || !slices.Equal(ids(got), []string{"MyTable"}) || got[0].ConstructPath != "/TestStack/MyTable/Resource" {
			t.Errorf("Match() = %+v, %v; want MyTable at /TestStack/MyTable/Resource", got, err)
		}
	})
	t.Run("overlapping paths list a resource once", func(t *testing.T) {
		got, err := Match(testStack(), deployed, []string{"MyTable", "MyTable/Replicaeu-north-1"})
		if err != nil || !slices.Equal(ids(got), []string{"MyTable", "MyTableReplica"}) {
			t.Errorf("Match() = %q, %v; want MyTable and MyTableReplica, once each", ids(got), err)
		}
	})
	t.Run("in the order of the first match", func(t *testing.T) {
		got, err := Match(testStack(), deployed, []string{"MyTable/Replicaeu-north-1", "MyTable"})
		if err != nil || !slices.Equal(ids(got), []string{"MyTableReplica", "MyTable"}) {
			t.Errorf("Match() = %q, %v; want MyTableReplica, then MyTable", ids(got), err)
		}
	})
}

func TestAttributeRefs(t *testing.T) {
	t.Run("step 1 injects temporary outputs for GetAtt resolution, those in Fn::Sub included", func(t *testing.T) {
		got := AttributeRefs(parse(t, deployedTemplate), []string{"MyTable", "MyTableReplica"})
		want := []AttributeRef{{"CdkOrphanMyTableArn", "MyTable", "Arn"}, {"CdkOrphanMyTableStreamArn", "MyTable", "StreamArn"}}
		if !slices.Equal(got, want) {
			t.Errorf("AttributeRefs() = %v, want %v", got, want)
		}
	})
	t.Run("step 1 discovers GetAtt refs that only appear in Fn::Sub", func(t *testing.T) {
		got := AttributeRefs(parse(t, `{"Resources":{"MyTable":{"Type":"AWS::DynamoDB::Table","Properties":{"TableName":"my-table"}},"MyFunction":{"Type":"AWS::Lambda::Function","Properties":{"Environment":{"Variables":{"ENDPOINT":{"Fn::Sub":"https://${MyTable.Arn}/stream"}}}}}}}`), []string{"MyTable"})
		if want := []AttributeRef{{"CdkOrphanMyTableArn", "MyTable", "Arn"}}; !slices.Equal(got, want) {
			t.Errorf("AttributeRefs() = %v, want %v", got, want)
		}
	})
	t.Run("only the orphaned resources' attributes, keyed alphanumerically, the first of two keys kept", func(t *testing.T) {
		got := AttributeRefs(parse(t, `{"Resources":{"F":{"Properties":{
			"A":{"Fn::GetAtt":["Other","Arn"]},
			"B":{"Fn::GetAtt":["T","Endpoint.Address"]},
			"C":{"Fn::GetAtt":["T","EndpointAddress"]},
			"D":{"Fn::GetAtt":["T",{"Ref":"P"}]},
			"E":{"Fn::GetAtt":"T.Arn"},
			"G":{"Fn::Sub":["${T.Port} ${Other.X}",{"V":{"Fn::GetAtt":["T","Id"]}}]},
			"H":{"Fn::Sub":[{"x":1}]},
			"I":{"Fn::GetAtt":["T"]},
			"J":[{"Fn::GetAtt":["T","InList"]}]}}}}`), []string{"T"})
		want := []AttributeRef{{"CdkOrphanTEndpointAddress", "T", "Endpoint.Address"}, {"CdkOrphanTPort", "T", "Port"}, {"CdkOrphanTId", "T", "Id"}, {"CdkOrphanTInList", "T", "InList"}}
		if !slices.Equal(got, want) {
			t.Errorf("AttributeRefs() = %v, want %v", got, want)
		}
	})
	t.Run("none without references", func(t *testing.T) {
		if got := AttributeRefs(parse(t, deployedTemplate), []string{"MyFunction"}); got != nil {
			t.Errorf("AttributeRefs() = %v, want none", got)
		}
	})
}

func TestResolveTemplate(t *testing.T) {
	deployed := parse(t, deployedTemplate)
	before := jsonOf(t, deployed)
	refs := AttributeRefs(deployed, []string{"MyTable"})
	got := ResolveTemplate(deployed, refs)
	if want := `{"Fn::GetAtt":["MyTable","Arn"]}`; jsonOf(t, at(got, "Outputs", "CdkOrphanMyTableArn", "Value")) != want || at(got, "Outputs", "CdkOrphanMyTableArn").(*cfntemplate.Object).Len() != 1 {
		t.Errorf("CdkOrphanMyTableArn = %s, want {Value: %s}", jsonOf(t, at(got, "Outputs", "CdkOrphanMyTableArn")), want)
	}
	if want := `{"Fn::GetAtt":["MyTable","StreamArn"]}`; jsonOf(t, at(got, "Outputs", "CdkOrphanMyTableStreamArn", "Value")) != want {
		t.Errorf("CdkOrphanMyTableStreamArn = %s, want {Value: %s}", jsonOf(t, at(got, "Outputs", "CdkOrphanMyTableStreamArn")), want)
	}
	if keys := got.Keys(); !slices.Equal(keys, []string{"Resources", "Outputs"}) || !slices.Equal(at(got, "Outputs").(*cfntemplate.Object).Keys(), []string{"TableName", "TableArn", "CdkOrphanMyTableArn", "CdkOrphanMyTableStreamArn"}) {
		t.Errorf("template = %s, want the deployed one with the outputs added last", jsonOf(t, got))
	}
	if jsonOf(t, deployed) != before {
		t.Errorf("the deployed template was changed")
	}
	added := ResolveTemplate(parse(t, `{"Resources":{"T":{}}}`), []AttributeRef{{"K", "T", "Arn"}})
	if want := `{"Resources":{"T":{}},"Outputs":{"K":{"Value":{"Fn::GetAtt":["T","Arn"]}}}}`; jsonOf(t, added) != want {
		t.Errorf("template = %s, want %s", jsonOf(t, added), want)
	}
}

func TestDecoupleTemplate(t *testing.T) {
	deployed := parse(t, deployedTemplate)
	before := jsonOf(t, deployed)
	got, err := DecoupleTemplate(deployed, []string{"MyTable", "MyTableReplica"}, tableValues)
	if err != nil {
		t.Fatal(err)
	}
	vars := func(name string) any {
		return at(got, "Resources", "MyFunction", "Properties", "Environment", "Variables", name)
	}
	t.Run("step 2 sets RETAIN on matched resources", func(t *testing.T) {
		for _, id := range []string{"MyTable", "MyTableReplica"} {
			if at(got, "Resources", id, "DeletionPolicy") != "Retain" || at(got, "Resources", id, "UpdateReplacePolicy") != "Retain" {
				t.Errorf("%s = %s, want both policies Retain", id, jsonOf(t, at(got, "Resources", id)))
			}
		}
		if at(got, "Resources", "MyFunction", "DeletionPolicy") != nil {
			t.Errorf("MyFunction has a DeletionPolicy")
		}
	})
	t.Run("step 2 replaces Ref with physical resource ID", func(t *testing.T) {
		if vars("TABLE_NAME") != "my-table" || at(got, "Outputs", "TableName", "Value") != "my-table" {
			t.Errorf("TABLE_NAME = %v, TableName = %v, want my-table", vars("TABLE_NAME"), at(got, "Outputs", "TableName", "Value"))
		}
	})
	t.Run("step 2 replaces GetAtt with resolved literals", func(t *testing.T) {
		if vars("TABLE_ARN") != tableArn || vars("STREAM_ARN") != streamArn || at(got, "Outputs", "TableArn", "Value") != tableArn {
			t.Errorf("TABLE_ARN = %v, STREAM_ARN = %v", vars("TABLE_ARN"), vars("STREAM_ARN"))
		}
	})
	t.Run("step 2 replaces implicit Ref and GetAtt in Fn::Sub string form", func(t *testing.T) {
		if want := `{"Fn::Sub":"https://my-table.dynamodb.amazonaws.com/` + tableArn + `"}`; jsonOf(t, vars("ENDPOINT")) != want {
			t.Errorf("ENDPOINT = %s, want %s", jsonOf(t, vars("ENDPOINT")), want)
		}
	})
	t.Run("step 2 replaces implicit Ref and GetAtt in Fn::Sub array form", func(t *testing.T) {
		if want := `{"Fn::Sub":["arn:${AWS::Partition}:dynamodb:${AWS::Region}:${AWS::AccountId}:table/my-table/` + streamArn + `",{}]}`; jsonOf(t, vars("CONNECTION")) != want {
			t.Errorf("CONNECTION = %s, want %s", jsonOf(t, vars("CONNECTION")), want)
		}
	})
	t.Run("step 2 removes DependsOn references", func(t *testing.T) {
		if _, ok := at(got, "Resources", "MyTableReplica").(*cfntemplate.Object).Get("DependsOn"); ok {
			t.Errorf("MyTableReplica = %s, want no DependsOn", jsonOf(t, at(got, "Resources", "MyTableReplica")))
		}
	})
	t.Run("a resource's own references are left, and other resources' replaced", func(t *testing.T) {
		if at(got, "Resources", "MyTableReplica", "Properties", "TableName") != "my-table" {
			t.Errorf("MyTableReplica's TableName = %v, want my-table", at(got, "Resources", "MyTableReplica", "Properties", "TableName"))
		}
		self, err := DecoupleTemplate(parse(t, `{"Resources":{"T":{"Properties":{"Self":{"Ref":"T"}}}}}`), []string{"T"}, map[string]Values{"T": {Ref: "t"}})
		if err != nil || jsonOf(t, at(self, "Resources", "T", "Properties", "Self")) != `{"Ref":"T"}` {
			t.Errorf("T = %s, %v; want its own Ref left", jsonOf(t, at(self, "Resources", "T")), err)
		}
	})
	t.Run("the deployed template isn't changed", func(t *testing.T) {
		if jsonOf(t, deployed) != before {
			t.Errorf("the deployed template was changed")
		}
	})
	t.Run("Conditions are replaced, and Rules, Mappings and Metadata left", func(t *testing.T) {
		got, err := DecoupleTemplate(parse(t, `{"Conditions":{"C":{"Fn::Equals":[{"Ref":"T"},"x"]}},"Rules":{"R":{"Ref":"T"}},"Mappings":{"M":{"K":{"Ref":"T"}}},"Metadata":{"Ref":"T"},"Resources":{"T":{}}}`), []string{"T"}, map[string]Values{"T": {Ref: "t"}})
		if err != nil || jsonOf(t, got) != `{"Conditions":{"C":{"Fn::Equals":["t","x"]}},"Rules":{"R":{"Ref":"T"}},"Mappings":{"M":{"K":{"Ref":"T"}}},"Metadata":{"Ref":"T"},"Resources":{"T":{"DeletionPolicy":"Retain","UpdateReplacePolicy":"Retain"}}}` {
			t.Errorf("template = %s, %v", jsonOf(t, got), err)
		}
	})
	t.Run("DependsOn entries naming another resource stay, and an empty list goes", func(t *testing.T) {
		got, err := DecoupleTemplate(parse(t, `{"Resources":{"T":{},"A":{"DependsOn":["T","U"]},"B":{"DependsOn":"T"},"C":{"DependsOn":"U"},"D":{"DependsOn":[]},"E":"not a resource"}}`), []string{"T"}, map[string]Values{"T": {Ref: "t"}})
		if want := `{"Resources":{"T":{"DeletionPolicy":"Retain","UpdateReplacePolicy":"Retain"},"A":{"DependsOn":["U"]},"B":{},"C":{"DependsOn":"U"},"D":{},"E":"not a resource"}}`; err != nil || jsonOf(t, got) != want {
			t.Errorf("template = %s, %v; want %s", jsonOf(t, got), err, want)
		}
	})
	t.Run("an attribute name that isn't a regular expression fails", func(t *testing.T) {
		_, err := DecoupleTemplate(parse(t, `{"Resources":{"T":{},"F":{"Properties":{"S":{"Fn::Sub":"x"}}}}}`), []string{"T"}, map[string]Values{"T": {Ref: "t", Attrs: []Attr{{"Bad(", "v"}}}})
		if err == nil {
			t.Error("DecoupleTemplate() succeeded, want the pattern's error")
		}
		_, err = DecoupleTemplate(parse(t, `{"Resources":{"T(":{},"F":{"Properties":{"S":{"Fn::Sub":"x"}}}}}`), []string{"T("}, map[string]Values{"T(": {Ref: "t"}})
		if err == nil {
			t.Error("DecoupleTemplate() succeeded, want the logical ID pattern's error")
		}
		for _, in := range []string{`{"Resources":{"T":{},"F":{"Properties":{"L":[{"Fn::Sub":"x"}]}}}}`, `{"Resources":{"T":{},"F":{"Properties":{"S":{"Fn::Sub":["x",{}]}}}}}`, `{"Outputs":{"O":{"Value":{"Fn::Sub":"x"}}},"Resources":{"T":{}}}`} {
			if _, err := DecoupleTemplate(parse(t, in), []string{"T"}, map[string]Values{"T": {Ref: "t", Attrs: []Attr{{"Bad(", "v"}}}}); err == nil {
				t.Errorf("DecoupleTemplate(%s) succeeded, want the pattern's error", in)
			}
		}
	})
	t.Run("an output or condition named as the resource is replaced", func(t *testing.T) {
		got, err := DecoupleTemplate(parse(t, `{"Conditions":{"T":{"Fn::Equals":[{"Ref":"T"},"x"]}},"Outputs":{"T":{"Value":{"Ref":"T"}}},"Resources":{"T":{}}}`), []string{"T"}, map[string]Values{"T": {Ref: "t"}})
		if err != nil || at(got, "Outputs", "T", "Value") != "t" || jsonOf(t, at(got, "Conditions", "T")) != `{"Fn::Equals":["t","x"]}` {
			t.Errorf("template = %s, %v", jsonOf(t, got), err)
		}
	})
	t.Run("attributes are replaced before the Ref", func(t *testing.T) {
		got, err := DecoupleTemplate(parse(t, `{"Resources":{"T":{},"F":{"Properties":{"S":{"Fn::Sub":"${T}"}}}}}`), []string{"T"}, map[string]Values{"T": {Ref: "${T.Arn}", Attrs: []Attr{{"Arn", "arn"}}}})
		if err != nil || at(got, "Resources", "F", "Properties", "S", "Fn::Sub") != "${T.Arn}" {
			t.Errorf("template = %s, %v; want the Ref's value written last", jsonOf(t, got), err)
		}
	})
}

func TestClone(t *testing.T) {
	o := parse(t, `{"A":[{"B":[1]}],"C":{"D":"e"}}`)
	c := clone(o).(*cfntemplate.Object)
	at(c, "A").([]any)[0] = "x"
	at(c, "C").(*cfntemplate.Object).Set("D", "f")
	if jsonOf(t, o) != `{"A":[{"B":[1]}],"C":{"D":"e"}}` || jsonOf(t, c) != `{"A":["x"],"C":{"D":"f"}}` {
		t.Errorf("clone shares values: original %s, copy %s", jsonOf(t, o), jsonOf(t, c))
	}
}

// TestReplaceSubStringLiteral pins M.5-D5's fix: a resolved value is written into an Fn::Sub string as it is, where upstream's reads it as a JavaScript replacement pattern, as the upstream column shows for "a-${T}-b-${T}-c".
func TestReplaceSubStringLiteral(t *testing.T) {
	for _, tt := range []struct{ value, upstream string }{
		{"plain", "a-plain-b-plain-c"},
		{"x$&y", "a-x${T}y-b-x${T}y-c"},
		{"x$$y", "a-x$y-b-x$y-c"},
		{"x$`y", "a-xa-y-b-xa-${T}-b-y-c"},
		{"x$'y", "a-x-b-${T}-cy-b-x-cy-c"},
		{"x$1y$<z$", "a-x$1y$<z$-b-x$1y$<z$-c"},
	} {
		got, err := replaceSubString("a-${T}-b-${T}-c", "T", Values{Ref: tt.value})
		if want := "a-" + tt.value + "-b-" + tt.value + "-c"; err != nil || got != want {
			t.Errorf("replaceSubString(%q) = %q, %v; want %q, where upstream writes %q", tt.value, got, err, want, tt.upstream)
		}
	}
	got, err := replaceSubString("${T.Arn}", "T", Values{Attrs: []Attr{{"Arn", "arn:$$&"}}})
	if err != nil || got != "arn:$$&" {
		t.Errorf("replaceSubString of an attribute = %q, %v; want arn:$$&, where upstream writes arn:$&", got, err)
	}
	got2, err := DecoupleTemplate(parse(t, `{"Resources":{"T":{},"F":{"Properties":{"S":{"Fn::Sub":"id=${T}"},"R":{"Ref":"T"}}}}}`), []string{"T"}, map[string]Values{"T": {Ref: "a$&b"}})
	if err != nil || at(got2, "Resources", "F", "Properties", "S", "Fn::Sub") != "id=a$&b" || at(got2, "Resources", "F", "Properties", "R") != "a$&b" {
		t.Errorf("F = %s, %v; want the Fn::Sub's value and the Ref's as they are", jsonOf(t, at(got2, "Resources", "F")), err)
	}
}

// The tests of upstream's "replaceInObject - Fn::Sub handling", then the port's.
func TestReplaceInObject(t *testing.T) {
	values := Values{Ref: "my-table-physical", Attrs: []Attr{{"Arn", "arn:aws:dynamodb:us-east-1:123:table/t"}, {"StreamArn", "arn:stream"}}}
	for _, tt := range []struct{ name, in, want string }{
		{"replaces implicit Ref ${LogicalId} in Fn::Sub string", `{"Fn::Sub":"prefix-${MyTable}-suffix"}`, `{"Fn::Sub":"prefix-my-table-physical-suffix"}`},
		{"replaces implicit GetAtt ${LogicalId.Attr} in Fn::Sub string", `{"Fn::Sub":"arn=${MyTable.Arn}"}`, `{"Fn::Sub":"arn=arn:aws:dynamodb:us-east-1:123:table/t"}`},
		{"replaces both Ref and GetAtt in same Fn::Sub string", `{"Fn::Sub":"${MyTable}/${MyTable.Arn}/${MyTable.StreamArn}"}`, `{"Fn::Sub":"my-table-physical/arn:aws:dynamodb:us-east-1:123:table/t/arn:stream"}`},
		{"replaces in Fn::Sub array form", `{"Fn::Sub":["table=${MyTable}",{}]}`, `{"Fn::Sub":["table=my-table-physical",{}]}`},
		{"replaces explicit Fn::GetAtt in Fn::Sub array variables", `{"Fn::Sub":["${Var}",{"Var":{"Fn::GetAtt":["MyTable","Arn"]}}]}`, `{"Fn::Sub":["${Var}",{"Var":"arn:aws:dynamodb:us-east-1:123:table/t"}]}`},
		{"does not replace pseudo-references like ${AWS::StackName}", `{"Fn::Sub":"${AWS::StackName}-${MyTable}"}`, `{"Fn::Sub":"${AWS::StackName}-my-table-physical"}`},
		{"does not replace references to other logical IDs", `{"Fn::Sub":"${OtherResource}-${MyTable}"}`, `{"Fn::Sub":"${OtherResource}-my-table-physical"}`},
		{"leaves Fn::Sub unchanged when no references match", `{"Fn::Sub":"${OtherResource.Arn}"}`, `{"Fn::Sub":"${OtherResource.Arn}"}`},
		{"handles unresolved attr gracefully (leaves interpolation in place)", `{"Fn::Sub":"${MyTable.UnknownAttr}"}`, `{"Fn::Sub":"${MyTable.UnknownAttr}"}`},
		{"handles multiple occurrences of same reference", `{"Fn::Sub":"${MyTable}-${MyTable}-${MyTable.Arn}"}`, `{"Fn::Sub":"my-table-physical-my-table-physical-arn:aws:dynamodb:us-east-1:123:table/t"}`},
		{"a Ref alone is replaced", `{"Ref":"MyTable"}`, `"my-table-physical"`},
		{"a Ref beside another member isn't replaced", `{"Ref":"MyTable","X":1}`, `{"Ref":"MyTable","X":1}`},
		{"a Ref to another resource isn't replaced", `{"Ref":"Other"}`, `{"Ref":"Other"}`},
		{"a GetAtt beside another member isn't replaced", `{"Fn::GetAtt":["MyTable","Arn"],"X":1}`, `{"Fn::GetAtt":["MyTable","Arn"],"X":1}`},
		{"a GetAtt of an attribute unresolved, or of another resource, isn't replaced", `[{"Fn::GetAtt":["MyTable","Other"]},{"Fn::GetAtt":["Other","Arn"]},{"Fn::GetAtt":["MyTable"]},{"Fn::GetAtt":[]}]`, `[{"Fn::GetAtt":["MyTable","Other"]},{"Fn::GetAtt":["Other","Arn"]},{"Fn::GetAtt":["MyTable"]},{"Fn::GetAtt":[]}]`},
		{"an Fn::Sub keeps no other member", `{"Fn::Sub":"${MyTable}","X":{"Ref":"MyTable"}}`, `{"Fn::Sub":"my-table-physical"}`},
		{"an Fn::Sub list of one gets null variables, and falsy variables are left", `[{"Fn::Sub":["${MyTable}"]},{"Fn::Sub":["${MyTable}",""]},{"Fn::Sub":["${MyTable}",0]}]`, `[{"Fn::Sub":["my-table-physical",null]},{"Fn::Sub":["my-table-physical",""]},{"Fn::Sub":["my-table-physical",0]}]`},
		{"an Fn::Sub of something else is walked", `{"Fn::Sub":[{"Ref":"MyTable"}],"Y":{"Ref":"MyTable"}}`, `{"Fn::Sub":["my-table-physical"],"Y":"my-table-physical"}`},
		{"values inside lists and objects are replaced, and scalars kept", `{"A":[{"Ref":"MyTable"},1,true,null,"s"],"B":{"C":{"Fn::GetAtt":["MyTable","StreamArn"]}}}`, `{"A":["my-table-physical",1,true,null,"s"],"B":{"C":"arn:stream"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in, err := cfntemplate.ParseJSON([]byte(tt.in))
			if err != nil {
				t.Fatal(err)
			}
			got, err := replaceInObject(in, "MyTable", values)
			if err != nil || jsonOf(t, got) != tt.want {
				t.Errorf("replaceInObject(%s) = %s, %v; want %s", tt.in, jsonOf(t, got), err, tt.want)
			}
			if orig, _ := cfntemplate.ParseJSON([]byte(tt.in)); jsonOf(t, in) != jsonOf(t, orig) {
				t.Errorf("the input was changed to %s", jsonOf(t, in))
			}
		})
	}
	t.Run("an empty attribute value isn't written", func(t *testing.T) {
		got, err := replaceInObject(parse(t, `{"Fn::GetAtt":["MyTable","Empty"]}`), "MyTable", Values{Attrs: []Attr{{"Empty", ""}}})
		if err != nil || jsonOf(t, got) != `{"Fn::GetAtt":["MyTable","Empty"]}` {
			t.Errorf("replaceInObject() = %s, %v; want it left", jsonOf(t, got), err)
		}
	})
}

func TestRemovalTemplate(t *testing.T) {
	t.Run("step 3 removes orphaned resources", func(t *testing.T) {
		decoupled, err := DecoupleTemplate(parse(t, deployedTemplate), []string{"MyTable", "MyTableReplica"}, tableValues)
		if err != nil {
			t.Fatal(err)
		}
		before := jsonOf(t, decoupled)
		got := RemovalTemplate(decoupled, []string{"MyTable", "MyTableReplica"})
		if r := at(got, "Resources").(*cfntemplate.Object); !slices.Equal(r.Keys(), []string{"MyFunction"}) {
			t.Errorf("resources = %q, want MyFunction alone", r.Keys())
		}
		if jsonOf(t, decoupled) != before {
			t.Errorf("step 2's template was changed")
		}
	})
	t.Run("a placeholder takes the place of the last resource", func(t *testing.T) {
		for _, in := range []string{`{"Resources":{"T":{}},"Outputs":{}}`, `{"Outputs":{},"Resources":{}}`} {
			got := RemovalTemplate(parse(t, in), []string{"T"})
			if want := `{"Type":"AWS::CloudFormation::WaitConditionHandle"}`; jsonOf(t, at(got, "Resources", "CDKOrphanPlaceholder")) != want || at(got, "Resources").(*cfntemplate.Object).Len() != 1 {
				t.Errorf("RemovalTemplate(%s) = %s, want the placeholder alone", in, jsonOf(t, got))
			}
		}
		if got := RemovalTemplate(parse(t, `{"Outputs":{}}`), []string{"T"}); jsonOf(t, got) != `{"Outputs":{},"Resources":{"CDKOrphanPlaceholder":{"Type":"AWS::CloudFormation::WaitConditionHandle"}}}` {
			t.Errorf("RemovalTemplate() = %s, want Resources added last", jsonOf(t, got))
		}
	})
}

func TestResourceMapping(t *testing.T) {
	deployed := parse(t, deployedTemplate)
	physical := map[string]string{"MyTable": "my-table", "MyTableReplica": "eu-north-1", "MyFunction": "my-function-xyz"}
	summary := func(resourceType string, ids ...string) types.ResourceIdentifierSummary {
		return types.ResourceIdentifierSummary{ResourceType: aws.String(resourceType), ResourceIdentifiers: ids}
	}
	ids := []string{"MyTable", "MyTableReplica"}
	t.Run("returns resource mapping for all identifiable orphaned resources", func(t *testing.T) {
		got := ResourceMapping([]types.ResourceIdentifierSummary{summary("AWS::DynamoDB::Table", "TableName")}, ids, physical, deployed)
		if want := `{"MyTable":{"TableName":"my-table"}}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
	t.Run("includes all orphaned resources that have import identifiers", func(t *testing.T) {
		got := ResourceMapping([]types.ResourceIdentifierSummary{summary("AWS::DynamoDB::Table", "TableName"), summary("Custom::DynamoDBReplica", "Region")}, ids, physical, deployed)
		if want := `{"MyTable":{"TableName":"my-table"},"MyTableReplica":{"Region":"eu-north-1"}}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
	t.Run("a single identifier the template doesn't set as a string is the physical ID", func(t *testing.T) {
		got := ResourceMapping([]types.ResourceIdentifierSummary{summary("Custom::DynamoDBReplica", "TableName"), summary("AWS::Lambda::Function", "FunctionName")}, []string{"MyTableReplica", "MyFunction", "Missing"}, physical, deployed)
		if want := `{"MyTableReplica":{"TableName":"eu-north-1"},"MyFunction":{"FunctionName":"my-function-xyz"}}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
	t.Run("of several identifiers, only those the template sets as non-empty strings", func(t *testing.T) {
		tpl := parse(t, `{"Resources":{"P":{"Type":"AWS::IAM::RolePolicy","Properties":{"PolicyName":"p","RoleName":{"Ref":"R"}}},"Q":{"Type":"AWS::IAM::RolePolicy","Properties":{"PolicyName":""}},"N":{"Type":"AWS::IAM::RolePolicy"}}}`)
		got := ResourceMapping([]types.ResourceIdentifierSummary{summary("AWS::IAM::RolePolicy", "PolicyName", "RoleName")}, []string{"P", "Q", "N"}, map[string]string{"P": "p-1", "Q": "q-1"}, tpl)
		if want := `{"P":{"PolicyName":"p"}}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
	t.Run("a single identifier without a physical ID, a type without identifiers, and incomplete summaries give nothing", func(t *testing.T) {
		got := ResourceMapping([]types.ResourceIdentifierSummary{summary("Custom::DynamoDBReplica", "Missing"), {ResourceType: aws.String("AWS::DynamoDB::Table")}, {ResourceIdentifiers: []string{"TableName"}}, summary("AWS::Lambda::Function")}, []string{"MyTable", "MyTableReplica", "MyFunction"}, map[string]string{}, deployed)
		if want := `{}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
	t.Run("a summary without a type or identifiers is ignored", func(t *testing.T) {
		tpl := parse(t, `{"Resources":{"NoType":{"Properties":{"Name":"n"}},"MyTable":{"Type":"AWS::DynamoDB::Table","Properties":{"TableName":"my-table"}}}}`)
		got := ResourceMapping([]types.ResourceIdentifierSummary{{ResourceIdentifiers: []string{"Name"}}, summary("AWS::DynamoDB::Table", "TableName"), {ResourceType: aws.String("AWS::DynamoDB::Table")}}, []string{"NoType", "MyTable"}, nil, tpl)
		if want := `{"MyTable":{"TableName":"my-table"}}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
	t.Run("a type's last summary wins", func(t *testing.T) {
		got := ResourceMapping([]types.ResourceIdentifierSummary{summary("AWS::DynamoDB::Table", "Nope"), summary("AWS::DynamoDB::Table", "TableName")}, []string{"MyTable"}, nil, deployed)
		if want := `{"MyTable":{"TableName":"my-table"}}`; jsonOf(t, got) != want {
			t.Errorf("ResourceMapping() = %s, want %s", jsonOf(t, got), want)
		}
	})
}

func TestResolvePaths(t *testing.T) {
	for _, tt := range []struct {
		name     string
		paths    []string
		stackIDs []string
		stack    string
		want     []string
		code     string
		msg      string
	}{
		{name: "resolves a resource inside a stage using the longest matching stack ID", paths: []string{"MyStage/MyStack/MyBucket"}, stackIDs: []string{"MyStage/MyStack"}, stack: "MyStage/MyStack", want: []string{"MyBucket"}},
		{name: "resolves a non-staged stack", paths: []string{"MyStack/MyTable"}, stackIDs: []string{"MyStack"}, stack: "MyStack", want: []string{"MyTable"}},
		{name: "keeps slashes in a nested construct path", paths: []string{"MyStack/MyBucket/Resource"}, stackIDs: []string{"MyStack"}, stack: "MyStack", want: []string{"MyBucket/Resource"}},
		{name: "prefers the longest matching stack ID", paths: []string{"MyStage/MyStack/MyBucket"}, stackIDs: []string{"MyStage", "MyStage/MyStack"}, stack: "MyStage/MyStack", want: []string{"MyBucket"}},
		{name: "prefers the longest matching stack ID, listed first", paths: []string{"MyStage/MyStack/MyBucket"}, stackIDs: []string{"MyStage/MyStack", "MyStage"}, stack: "MyStage/MyStack", want: []string{"MyBucket"}},
		{name: "strips a leading slash", paths: []string{"/MyStack/MyTable"}, stackIDs: []string{"MyStack"}, stack: "MyStack", want: []string{"MyTable"}},
		{name: "keeps a construct path's own leading slash", paths: []string{"MyStack//MyTable"}, stackIDs: []string{"MyStack"}, stack: "MyStack", want: []string{"/MyTable"}},
		{name: "strips one leading slash only", paths: []string{"//MyStack/MyTable"}, stackIDs: []string{"MyStack"}, code: "StackNotFound"},
		{name: "accepts multiple paths that reference the same stack", paths: []string{"MyStack/MyTable", "MyStack/MyBucket"}, stackIDs: []string{"MyStack"}, stack: "MyStack", want: []string{"MyTable", "MyBucket"}},
		{name: "throws if paths reference different stacks", paths: []string{"MyStack/MyTable", "OtherStack/MyBucket"}, stackIDs: []string{"MyStack", "OtherStack"}, code: "MultipleStacks", msg: "All construct paths must reference the same stack, but got 'MyStack' and 'OtherStack'"},
		{name: "throws if no stack matches the path", paths: []string{"MyStage/MyBucket"}, stackIDs: []string{"MyStage/MyStack", "Other"}, code: "StackNotFound", msg: "No stack found for construct path 'MyStage/MyBucket'. Available stacks: MyStage/MyStack, Other"},
		{name: "a stack's ID is matched only as a whole path segment", paths: []string{"MyStackX/MyBucket"}, stackIDs: []string{"MyStack"}, code: "StackNotFound"},
		{name: "throws if the path is only a stack ID with no construct path", paths: []string{"/MyStack"}, stackIDs: []string{"MyStack"}, code: "InvalidConstructPath", msg: "Construct path '/MyStack' must include a construct path within the stack (e.g. MyStack/MyTable)"},
		{name: "throws if the path is a stack ID and a slash", paths: []string{"MyStack/"}, stackIDs: []string{"MyStack"}, code: "InvalidConstructPath"},
		{name: "throws if no paths are given", paths: nil, stackIDs: []string{"MyStack"}, code: "MissingConstructPath", msg: "At least one construct path is required (e.g. cdk orphan MyStack/MyTable)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stack, paths, err := ResolvePaths(tt.paths, tt.stackIDs)
			if tt.code != "" {
				wantCode(t, err, tt.code, tt.msg)
				return
			}
			if err != nil || stack != tt.stack || !slices.Equal(paths, tt.want) {
				t.Errorf("ResolvePaths() = %q, %q, %v; want %q, %q", stack, paths, err, tt.stack, tt.want)
			}
		})
	}
}

func TestTruthy(t *testing.T) {
	for _, v := range []any{nil, false, 0.0, "", math.NaN()} {
		if truthy(v) {
			t.Errorf("truthy(%v) = true", v)
		}
	}
	for _, v := range []any{true, 1.0, -1.0, "x", []any{}, &cfntemplate.Object{}} {
		if !truthy(v) {
			t.Errorf("truthy(%v) = false", v)
		}
	}
}
