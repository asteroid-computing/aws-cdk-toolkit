// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package resourceimport

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

const queue = `{"ResourceType": "AWS::SQS::Queue", "LogicalResourceId": "Queue", "ResourceIdentifier": {"QueueUrl": "https://sqs.us-east-1.amazonaws.com/123456789012/q"}}`

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "migrate.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadMigrateFile(t *testing.T) {
	path := writeFile(t, `{"Source": "localfile", "Resources": [`+queue+`]}`)
	f, err := ReadMigrateFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Path != path || f.Source != "localfile" || len(f.Resources) != 1 {
		t.Fatalf("ReadMigrateFile() = %+v", f)
	}
	r := f.Resources[0]
	if aws.ToString(r.ResourceType) != "AWS::SQS::Queue" || aws.ToString(r.LogicalResourceId) != "Queue" || r.ResourceIdentifier["QueueUrl"] != "https://sqs.us-east-1.amazonaws.com/123456789012/q" {
		t.Errorf("resource = %+v", r)
	}
}

func TestReadMigrateFileInvalid(t *testing.T) {
	tests := map[string]struct {
		content string // empty means no file
		want    string
	}{
		"a missing file":                  {"", "doesn't exist"},
		"invalid JSON":                    {`{"Source":`, "isn't valid JSON"},
		"no Source":                       {`{"Resources": [` + queue + `]}`, "has no Source string"},
		"a Source that isn't a string":    {`{"Source": 1, "Resources": [` + queue + `]}`, "has no Source string"},
		"no Resources":                    {`{"Source": "localfile"}`, "has no Resources to import"},
		"empty Resources":                 {`{"Source": "localfile", "Resources": []}`, "has no Resources to import"},
		"Resources that aren't a list":    {`{"Source": "localfile", "Resources": {}}`, "has no Resources to import"},
		"an entry that isn't an object":   {`{"Source": "localfile", "Resources": ["x"]}`, "invalid resource at index 0: it isn't an object"},
		"an entry without ResourceType":   {`{"Source": "localfile", "Resources": [{"LogicalResourceId": "Q", "ResourceIdentifier": {"K": "v"}}]}`, "no ResourceType string"},
		"an entry without a logical ID":   {`{"Source": "localfile", "Resources": [{"ResourceType": "T", "ResourceIdentifier": {"K": "v"}}]}`, "no LogicalResourceId string"},
		"an entry without an identifier":  {`{"Source": "localfile", "Resources": [{"ResourceType": "T", "LogicalResourceId": "Q"}]}`, "no ResourceIdentifier object"},
		"an identifier that isn't string": {`{"Source": "localfile", "Resources": [` + queue + `, {"ResourceType": "T", "LogicalResourceId": "Q", "ResourceIdentifier": {"K": 1}}]}`, "index 1: its ResourceIdentifier's K isn't a string"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "migrate.json")
			if tt.content != "" {
				path = writeFile(t, tt.content)
			}
			_, err := ReadMigrateFile(path)
			ce, ok := errors.AsType[*cdkerr.Error](err)
			if !ok || ce.Kind != cdkerr.KindToolkit || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("ReadMigrateFile() = %v, want a toolkit error naming %s and saying %q", err, path, tt.want)
			}
		})
	}
}

func TestResourcesFor(t *testing.T) {
	env := cloudassembly.Environment{Account: "123456789012", Region: "us-east-1"}
	tests := map[string]bool{
		"localfile": true,
		"arn:aws:cloudformation:us-east-1:123456789012:stack/Source/1234":   true,
		"arn:aws:cloudformation:eu-west-1:123456789012:stack/Source/1234":   false,
		"arn:aws:cloudformation:us-east-1:210987654321:stack/Source/1234":   false,
		"arn:aws:cloudformation:us-east-1":                                  false,
		"somewhere else":                                                    false,
		"localfile:anything after it, as upstream compares the first field": true,
	}
	for source, want := range tests {
		f := &MigrateFile{Source: source, Resources: make([]types.ResourceToImport, 1)}
		if got := f.ResourcesFor(env) != nil; got != want {
			t.Errorf("ResourcesFor() with Source %q = %v, want %v", source, got, want)
		}
	}
}

func TestStripForImport(t *testing.T) {
	const template = `{"Parameters": {"P": {"Type": "String"}}, "Rules": {"R": {}}, "Resources": {"Queue": {"Type": "AWS::SQS::Queue"}, "CDKMetadata": {"Type": "AWS::CDK::Metadata"}}, "Outputs": {"O": {"Value": "v"}}}`
	v, err := cfntemplate.ParseJSON([]byte(template))
	if err != nil {
		t.Fatal(err)
	}
	original := v.(*cfntemplate.Object)
	stripped := StripForImport(original)
	got, err := cfntemplate.FormatJSON(stripped, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"Parameters":{"P":{"Type":"String"}},"Rules":{"R":{}},"Resources":{"Queue":{"Type":"AWS::SQS::Queue"}}}`; string(got) != want {
		t.Errorf("StripForImport() = %s, want %s", got, want)
	}
	if again, _ := cfntemplate.FormatJSON(original, ""); !strings.Contains(string(again), "CDKMetadata") || !strings.Contains(string(again), "Outputs") {
		t.Errorf("StripForImport changed its argument: %s", again)
	}
	if out := StripForImport(&cfntemplate.Object{}); out.Len() != 0 {
		t.Errorf("StripForImport(empty) = %v, want an empty template", out)
	}
}

func mustParse(t *testing.T, s string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

func mustFormat(t *testing.T, o *cfntemplate.Object) string {
	t.Helper()
	b, err := cfntemplate.FormatJSON(o, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The discovery tests of upstream's import.test.ts, and the two of aws/aws-cdk-cli#1575.

func TestDiscover(t *testing.T) {
	stack := mustParse(t, `{"Resources": {"MyQueue": {"Type": "AWS::SQS::Queue", "Properties": {}, "Metadata": {"aws:cdk:path": "Stack/MyQueue/Resource"}}, "CDKMetadata": {"Type": "AWS::CDK::Metadata"}}}`)
	t.Run("discovers importable resources", func(t *testing.T) {
		d := Discover(mustParse(t, `{"Resources": {}}`), stack)
		if len(d.Additions) != 1 || d.Additions[0].LogicalID != "MyQueue" || d.Additions[0].Type != "AWS::SQS::Queue" || d.Additions[0].Name != "Stack/MyQueue/Resource" || len(d.NonAdditions) != 0 {
			t.Fatalf("Discover() = %+v, want MyQueue alone, CDKMetadata left out", d)
		}
		if got := mustFormat(t, d.Additions[0].Definition); got != `{"Type":"AWS::SQS::Queue","Properties":{},"Metadata":{"aws:cdk:path":"Stack/MyQueue/Resource"},"DeletionPolicy":"Retain"}` {
			t.Errorf("definition = %s, want DeletionPolicy Retain added", got)
		}
	})
	t.Run("non-addition changes are reported but do not throw", func(t *testing.T) {
		d := Discover(mustParse(t, `{"Resources": {"SomethingThatDisappeared": {"Type": "AWS::S3::Bucket"}}}`), stack)
		if len(d.Additions) != 1 || d.Additions[0].LogicalID != "MyQueue" || len(d.NonAdditions) != 1 || d.NonAdditions[0] != "SomethingThatDisappeared" {
			t.Errorf("Discover() = %+v", d)
		}
	})
	t.Run("a DeletionPolicy the template sets is kept", func(t *testing.T) {
		d := Discover(nil, mustParse(t, `{"Resources": {"Q": {"Type": "AWS::SQS::Queue", "DeletionPolicy": "Delete"}}}`))
		if v, _ := d.Additions[0].Definition.Get("DeletionPolicy"); v != "Delete" {
			t.Errorf("DeletionPolicy = %v, want Delete", v)
		}
	})
}

func TestTemplateWithAdditions(t *testing.T) {
	t.Run("issue 1575: importing resources does not mutate the cached deployed template", func(t *testing.T) {
		deployed := mustParse(t, `{"Resources": {}}`)
		stack := mustParse(t, `{"Resources": {"MyQueue": {"Type": "AWS::SQS::Queue"}}}`)
		d := Discover(deployed, stack)
		plan := Plan{Resources: d.Additions, Mapping: map[string]map[string]string{"MyQueue": {"QueueName": "TheQueueName"}}}
		if got := mustFormat(t, plan.TemplateWithAdditions(deployed)); got != `{"Resources":{"MyQueue":{"Type":"AWS::SQS::Queue","DeletionPolicy":"Retain"}}}` {
			t.Errorf("TemplateWithAdditions() = %s", got)
		}
		if again := Discover(deployed, stack); len(again.Additions) != 1 || again.Additions[0].LogicalID != "MyQueue" {
			t.Errorf("a second discovery = %+v, want MyQueue still an addition", again)
		}
	})
	t.Run("issue 1575: IMPORT change set preserves DependsOn order of non-imported resources", func(t *testing.T) {
		existing := `{"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "ExistingQueue"}, "DependsOn": ["MyFnServiceRoleDefaultPolicy", "MyFnServiceRole"]}`
		deployed := mustParse(t, `{"Resources": {"Existing": `+existing+`}}`)
		stack := mustParse(t, `{"Resources": {"Existing": `+existing+`, "MyQueue": {"Type": "AWS::SQS::Queue", "Properties": {"QueueName": "TheQueueName"}}}}`)
		d := Discover(deployed, stack)
		got := mustFormat(t, Plan{Resources: d.Additions}.TemplateWithAdditions(deployed))
		if !strings.Contains(got, `"DependsOn":["MyFnServiceRoleDefaultPolicy","MyFnServiceRole"]`) {
			t.Errorf("TemplateWithAdditions() = %s, want the deployed DependsOn order", got)
		}
	})
	t.Run("a deployed template without Resources gets them", func(t *testing.T) {
		d := Discover(nil, mustParse(t, `{"Resources": {"Q": {"Type": "T"}}}`))
		if got := mustFormat(t, Plan{Resources: d.Additions}.TemplateWithAdditions(&cfntemplate.Object{})); got != `{"Resources":{"Q":{"Type":"T","DeletionPolicy":"Retain"}}}` {
			t.Errorf("TemplateWithAdditions() = %s", got)
		}
	})
}
