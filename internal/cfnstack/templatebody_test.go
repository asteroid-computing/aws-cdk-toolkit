// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

var testEnv = cloudassembly.Environment{Name: "aws://123456789012/us-east-1", Account: "123456789012", Region: "us-east-1"}

func TestRestURL(t *testing.T) {
	// The first two are upstream's tests in template-body-parameter.test.ts.
	t.Run("restUrlFromManifest ignores AWS_ENDPOINT_URL_S3", func(t *testing.T) {
		t.Setenv("AWS_ENDPOINT_URL_S3", "https://boop.com/")
		t.Setenv(EndpointForCloudFormationEnv, "")
		got, err := RestURL("s3://my-bucket/object", testEnv)
		if want := "https://s3.us-east-1.amazonaws.com/my-bucket/object"; got != want || err != nil {
			t.Errorf("RestURL() = %q, %v; want %q", got, err, want)
		}
	})
	t.Run("restUrlFromManifest respects AWS_ENDPOINT_URL_S3_FOR_CLOUDFORMATION", func(t *testing.T) {
		t.Setenv(EndpointForCloudFormationEnv, "https://boop.com/")
		got, err := RestURL("s3://my-bucket/object", testEnv)
		if want := "https://boop.com/my-bucket/object"; got != want || err != nil {
			t.Errorf("RestURL() = %q, %v; want %q", got, err, want)
		}
	})

	t.Run("partitions and placeholders", func(t *testing.T) {
		t.Setenv(EndpointForCloudFormationEnv, "")
		for _, tc := range []struct {
			url, account, region, want string
		}{
			{"s3://my-bucket/object", "123456789012", "eu-west-2", "https://s3.eu-west-2.amazonaws.com/my-bucket/object"},
			{"s3://my-bucket/object", "123456789012", "cn-north-1", "https://s3.cn-north-1.amazonaws.com.cn/my-bucket/object"},
			{"s3://my-bucket/object", "123456789012", "us-gov-west-1", "https://s3.us-gov-west-1.amazonaws.com/my-bucket/object"},
			{"s3://cdk-hnb659fds-assets-${AWS::AccountId}-${AWS::Region}/a/b.json", "111111111111", "cn-northwest-1", "https://s3.cn-northwest-1.amazonaws.com.cn/cdk-hnb659fds-assets-111111111111-cn-northwest-1/a/b.json"},
			{"https://example.com/${AWS::Region}/template.json", "123456789012", "us-east-1", "https://example.com/us-east-1/template.json"},
		} {
			got, err := RestURL(tc.url, cloudassembly.Environment{Account: tc.account, Region: tc.region})
			if got != tc.want || err != nil {
				t.Errorf("RestURL(%q) in %s = %q, %v; want %q", tc.url, tc.region, got, err, tc.want)
			}
		}
	})

	t.Run("partition placeholder", func(t *testing.T) {
		_, err := RestURL("s3://bucket-${AWS::Partition}/object", testEnv)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "PartitionPlaceholderNotSupported" {
			t.Errorf("RestURL() error = %v, want code PartitionPlaceholderNotSupported", err)
		}
	})
}

// fakeAssets is an AssetManifest that records the assets added to it.
type fakeAssets []addedAsset

type addedAsset struct {
	id          string
	source      cloudassembly.FileSource
	destination cloudassembly.FileDestination
}

func (f *fakeAssets) AddFileAsset(id string, source cloudassembly.FileSource, destination cloudassembly.FileDestination) {
	*f = append(*f, addedAsset{id, source, destination})
}

type fakeToolkit struct {
	found                 bool
	bucketName, bucketURL string
}

func (f fakeToolkit) Found() bool                 { return f.found }
func (f fakeToolkit) BucketName() (string, error) { return f.bucketName, nil }
func (f fakeToolkit) BucketURL() (string, error)  { return f.bucketURL, nil }

var bootstrapped = fakeToolkit{true, "bootstrap-bucket", "https://bootstrap-bucket.s3.amazonaws.com"}

// lookup returns a toolkit lookup that answers with info, and counts its calls in *calls.
func lookup(info ToolkitInfo, calls *int) func(context.Context) (ToolkitInfo, error) {
	return func(context.Context) (ToolkitInfo, error) {
		*calls++
		return info, nil
	}
}

// writeAssembly writes an assembly with the stack MyStack, whose template is template and whose properties are extra, as JSON members, and the named files beside it, and returns the stack.
// The stack depends on an asset manifest artifact when assets is set, with that manifest.
func writeAssembly(t *testing.T, template, extra, assets string) *cloudassembly.Stack {
	t.Helper()
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("MyStack.template.json", template)
	props := `"templateFile": "MyStack.template.json"` + extra
	artifacts := `"MyStack": {"type": "aws:cloudformation:stack", "environment": "aws://123456789012/us-east-1", "properties": {` + props + `}}`
	if assets != "" {
		write("MyStack.assets.json", assets)
		artifacts = `"MyStack.assets": {"type": "cdk:asset-manifest", "properties": {"file": "MyStack.assets.json"}}, "MyStack": {"type": "aws:cloudformation:stack", "environment": "aws://123456789012/us-east-1", "properties": {` + props + `}, "dependencies": ["MyStack.assets"]}`
	}
	write("manifest.json", `{"version": "54.0.0", "artifacts": {`+artifacts+`}}`)
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return a.Stacks()[0]
}

// templateOfSize returns a JSON template whose YAML is n bytes long, padded with a description of pad repeated.
func templateOfSize(t *testing.T, n int, pad string) string {
	t.Helper()
	base := yamlSize(t, `{"Description": "", "Resources": {}}`)
	desc := strings.Repeat(pad, (n-base+2)/len(pad)) // the empty description is written as ""
	template := `{"Description": "` + desc + `", "Resources": {}}`
	if got := yamlSize(t, template); got != n {
		t.Fatalf("template's YAML is %d bytes, want %d", got, n)
	}
	return template
}

func yamlSize(t *testing.T, template string) int {
	t.Helper()
	return len(toYAML(t, template))
}

func toYAML(t *testing.T, template string) string {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(template))
	if err != nil {
		t.Fatal(err)
	}
	b, err := cfntemplate.FormatYAML(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestBodyParameterInline(t *testing.T) {
	t.Run("template is sent as YAML", func(t *testing.T) {
		const template = `{"Resources": {"Bucket": {"Type": "AWS::S3::Bucket"}}, "Description": "on"}`
		io, _ := testHelper()
		var assets fakeAssets
		var calls int
		got, err := BodyParameter(t.Context(), io, writeAssembly(t, template, "", ""), testEnv, &assets, lookup(bootstrapped, &calls), nil)
		if want := (TemplateBody{Body: "Resources:\n  Bucket:\n    Type: AWS::S3::Bucket\nDescription: \"on\"\n"}); got != want || err != nil {
			t.Errorf("BodyParameter() = %+v, %v; want %+v", got, err, want)
		}
		if calls != 0 || len(assets) != 0 {
			t.Errorf("looked up the toolkit %d times and added %d assets, want neither", calls, len(assets))
		}
	})
	t.Run("at the limit", func(t *testing.T) {
		template := templateOfSize(t, LargeTemplateSize, "x")
		io, _ := testHelper()
		var assets fakeAssets
		var calls int
		got, err := BodyParameter(t.Context(), io, writeAssembly(t, template, "", ""), testEnv, &assets, lookup(bootstrapped, &calls), nil)
		if err != nil || got.Body != toYAML(t, template) || got.URL != "" {
			t.Errorf("BodyParameter() = %d-byte body, URL %q, %v; want the template as the body", len(got.Body), got.URL, err)
		}
		if calls != 0 || len(assets) != 0 {
			t.Errorf("looked up the toolkit %d times and added %d assets, want neither", calls, len(assets))
		}
	})
	t.Run("published template is passed by URL", func(t *testing.T) {
		t.Setenv(EndpointForCloudFormationEnv, "")
		stack := writeAssembly(t, `{"Resources": {}}`, `, "stackTemplateAssetObjectUrl": "s3://cdk-hnb659fds-assets-${AWS::AccountId}-${AWS::Region}/abc.json"`, "")
		io, _ := testHelper()
		var calls int
		got, err := BodyParameter(t.Context(), io, stack, testEnv, &fakeAssets{}, lookup(bootstrapped, &calls), nil)
		if want := (TemplateBody{URL: "https://s3.us-east-1.amazonaws.com/cdk-hnb659fds-assets-123456789012-us-east-1/abc.json"}); got != want || err != nil {
			t.Errorf("BodyParameter() = %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("override is sent instead of a published template", func(t *testing.T) {
		stack := writeAssembly(t, `{"Resources": {}}`, `, "stackTemplateAssetObjectUrl": "s3://bucket/abc.json"`, "")
		override := &cfntemplate.Object{}
		override.Set("Description", "override")
		io, _ := testHelper()
		var calls int
		got, err := BodyParameter(t.Context(), io, stack, testEnv, &fakeAssets{}, lookup(bootstrapped, &calls), override)
		if want := (TemplateBody{Body: "Description: override\n"}); got != want || err != nil {
			t.Errorf("BodyParameter() = %+v, %v; want %+v", got, err, want)
		}
	})
}

func TestBodyParameterUpload(t *testing.T) {
	t.Run("one byte over the limit", func(t *testing.T) {
		template := templateOfSize(t, LargeTemplateSize+1, "x")
		io, rec := testHelper()
		var assets fakeAssets
		var calls int
		got, err := BodyParameter(t.Context(), io, writeAssembly(t, template, "", ""), testEnv, &assets, lookup(bootstrapped, &calls), nil)
		hash := sha(toYAML(t, template))
		key := "cdk/MyStack/" + hash + ".yml"
		if want := (TemplateBody{URL: "https://bootstrap-bucket.s3.amazonaws.com/" + key}); got != want || err != nil {
			t.Errorf("BodyParameter() = %+v, %v; want %+v", got, err, want)
		}
		want := fakeAssets{{hash, cloudassembly.FileSource{Path: "MyStack.template.json"}, cloudassembly.FileDestination{BucketName: "bootstrap-bucket", ObjectKey: key}}}
		if !reflect.DeepEqual(assets, want) {
			t.Errorf("assets = %+v, want %+v", assets, want)
		}
		if calls != 1 {
			t.Errorf("looked up the toolkit %d times, want once", calls)
		}
		if !hasMessage(rec.Messages(), iohost.LevelDebug, "Storing template in S3 at: https://bootstrap-bucket.s3.amazonaws.com/"+key) {
			t.Errorf("messages = %+v, want the debug message naming the URL", rec.Messages())
		}
	})
	t.Run("limit is in bytes", func(t *testing.T) {
		// 26,000 characters, under the limit in UTF-16 code units, as upstream measures it, but 52,000 bytes.
		template := `{"Description": "` + strings.Repeat("é", 26000) + `"}`
		if units := len(utf16.Encode([]rune(toYAML(t, template)))); units > LargeTemplateSize {
			t.Fatalf("template's YAML is %d UTF-16 code units, want at most %d", units, LargeTemplateSize)
		}
		io, _ := testHelper()
		var assets fakeAssets
		var calls int
		got, err := BodyParameter(t.Context(), io, writeAssembly(t, template, "", ""), testEnv, &assets, lookup(bootstrapped, &calls), nil)
		if err != nil || got.URL == "" || len(assets) != 1 {
			t.Errorf("BodyParameter() = %d-byte body, URL %q, %v, %d assets; want it uploaded", len(got.Body), got.URL, err, len(assets))
		}
	})
	t.Run("not bootstrapped", func(t *testing.T) {
		template := templateOfSize(t, LargeTemplateSize+1, "x")
		io, rec := testHelper()
		var assets fakeAssets
		var calls int
		_, err := BodyParameter(t.Context(), io, writeAssembly(t, template, "", ""), testEnv, &assets, lookup(fakeToolkit{}, &calls), nil)
		if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Kind != cdkerr.KindToolkit || e.Code != "TemplateTooLargeToDeploy" || e.Msg != `Template too large to deploy ("cdk bootstrap" is required)` {
			t.Errorf("BodyParameter() error = %#v, want TemplateTooLargeToDeploy", err)
		}
		const text = "The template for stack \"MyStack\" is 50KiB. Templates larger than 50KiB must be uploaded to S3.\nRun the following command in order to setup an S3 bucket in this environment, and then re-deploy:\n\n \t$ cdk bootstrap aws://123456789012/us-east-1\n"
		if !hasMessage(rec.Messages(), iohost.LevelError, text) {
			t.Errorf("messages = %+v, want the error message saying to bootstrap", rec.Messages())
		}
		if len(assets) != 0 {
			t.Errorf("added %d assets, want none", len(assets))
		}
	})
	t.Run("large override template asset uses stack template asset publishing role", func(t *testing.T) {
		// Upstream's test in template-body-parameter.test.ts.
		const manifest = `{"version": "54.0.0", "files": {"StackTemplate": {"source": {"path": "MyStack.template.json"}, "destinations": {"current": {
			"bucketName": "manifest-bucket", "objectKey": "original-template-object-key",
			"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-file-publishing-role", "assumeRoleExternalId": "publishing-external-id",
			"assumeRoleAdditionalOptions": {"TransitiveTagKeys": ["aws-cdk:test"]}, "region": "${AWS::Region}"}}}}}`
		stack := writeAssembly(t, `{"Resources": {}}`, `, "stackTemplateAssetObjectUrl": "s3://manifest-bucket/original-template-object-key"`, manifest)
		bucket := &cfntemplate.Object{}
		bucket.Set("Type", "AWS::S3::Bucket")
		padding := &cfntemplate.Object{}
		padding.Set("Padding", strings.Repeat("x", 60*1024))
		bucket.Set("Metadata", padding)
		resources := &cfntemplate.Object{}
		resources.Set("LargeResource", bucket)
		override := &cfntemplate.Object{}
		override.Set("Resources", resources)

		io, _ := testHelper()
		var assets fakeAssets
		var calls int
		got, err := BodyParameter(t.Context(), io, stack, testEnv, &assets, lookup(bootstrapped, &calls), override)
		if err != nil || !regexp.MustCompile(`^https://bootstrap-bucket\.s3\.amazonaws\.com/cdk/MyStack/.*\.yml$`).MatchString(got.URL) {
			t.Fatalf("BodyParameter() = %+v, %v; want a URL in the bootstrap bucket", got, err)
		}
		if len(assets) != 1 {
			t.Fatalf("added %d assets, want 1", len(assets))
		}
		hash := assets[0].id
		want := cloudassembly.FileDestination{
			AWSDestination: cloudassembly.AWSDestination{
				Region:                      "${AWS::Region}",
				AssumeRoleARN:               "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-file-publishing-role",
				AssumeRoleExternalID:        "publishing-external-id",
				AssumeRoleAdditionalOptions: map[string]any{"TransitiveTagKeys": []any{"aws-cdk:test"}},
			},
			BucketName: "bootstrap-bucket",
			ObjectKey:  "cdk/MyStack/" + hash + ".yml",
		}
		if !reflect.DeepEqual(assets[0].destination, want) {
			t.Errorf("destination = %+v, want %+v", assets[0].destination, want)
		}

		// The override is written beside the template, for the asset to name.
		file := "MyStack.template.json-" + hash + ".yaml"
		if !reflect.DeepEqual(assets[0].source, cloudassembly.FileSource{Path: file}) {
			t.Errorf("source = %+v, want %s", assets[0].source, file)
		}
		b, err := os.ReadFile(filepath.Join(stack.Assembly.Dir, file))
		if err != nil || sha(string(b)) != hash {
			t.Errorf("override file has hash %s, %v; want %s", sha(string(b)), err, hash)
		}
	})
}

func hasMessage(msgs []iohost.Message, level iohost.Level, text string) bool {
	for _, m := range msgs {
		if m.Level == level && m.Text == text {
			return true
		}
	}
	return false
}
