// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// loadStack writes an assembly holding one stack, with the given manifest entry, and returns the loaded stack.
func loadStack(t *testing.T, a ArtifactManifest) *Stack {
	t.Helper()
	m := Manifest{Version: SchemaVersion}
	m.Artifacts.Set("Stack", a)
	asm, err := Load(writeAssembly(t, m), LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return asm.Stacks()[0]
}

// stackBase is upstream's stackBase in stack-artifact.test.ts.
func stackBase(properties string) ArtifactManifest {
	return ArtifactManifest{Type: ArtifactTypeStack, Environment: "aws://1222344/us-east-1", Properties: []byte(properties)}
}

// The tests below port upstream's stack-artifact.test.ts.

func TestStackNotificationARNs(t *testing.T) {
	s := loadStack(t, stackBase(`{"templateFile":"bla.json","notificationArns":["arn:aws:sns:bermuda-triangle-1337:123456789012:MyTopic"]}`))
	if want := []string{"arn:aws:sns:bermuda-triangle-1337:123456789012:MyTopic"}; !slices.Equal(s.NotificationARNs, want) {
		t.Errorf("NotificationARNs = %q, want %q", s.NotificationARNs, want)
	}
}

func TestStackTags(t *testing.T) {
	s := loadStack(t, stackBase(`{"templateFile":"bla.json","tags":{"foo":"bar"}}`))
	if want := map[string]string{"foo": "bar"}; !reflect.DeepEqual(s.Tags, want) {
		t.Errorf("Tags = %v, want %v", s.Tags, want)
	}

	// Tags are no longer read from stack-tags metadata.
	a := stackBase(`{"templateFile":"bla.json"}`)
	a.Metadata.Set("/Stack", []MetadataEntry{{Type: MetadataTypeStackTags, Data: []byte(`[{"key":"foo","value":"bar"}]`)}})
	if s := loadStack(t, a); len(s.Tags) != 0 {
		t.Errorf("Tags from metadata = %v, want none", s.Tags)
	}
}

func TestStackHierarchicalID(t *testing.T) {
	a := stackBase(`{"templateFile":"bla.json"}`)
	if s := loadStack(t, a); s.HierarchicalID() != "Stack" {
		t.Errorf("HierarchicalID() without a display name = %q, want the ID", s.HierarchicalID())
	}
	a.DisplayName = "some/path/to/the/stack"
	if s := loadStack(t, a); s.HierarchicalID() != "some/path/to/the/stack" {
		t.Errorf("HierarchicalID() = %q, want the display name", s.HierarchicalID())
	}
}

// The tests below port the parts of upstream's cloud-assembly.test.ts about stacks.

func TestStackDisplayName(t *testing.T) {
	nested := loadFixture(t, "cloud-assembly-api/nested-stacks")
	for id, want := range map[string]string{
		"topLevelStackNestedStackDAC87084":              "topLevelStack/nestedStack",
		"topLevelStackNestedStackWithStackName6D28EAEF": "topLevelStack/nestedStackWithStackName (explicitStackName)",
	} {
		s, err := nested.StackByID(id)
		if err != nil {
			t.Fatal(err)
		}
		if s.DisplayName != want {
			t.Errorf("%s: DisplayName = %q, want %q", id, s.DisplayName, want)
		}
	}

	same := loadFixture(t, "cloud-assembly-api/multiple-stacks-same-name")
	for _, id := range []string{"stack1", "stack2"} {
		s, _ := same.StackByID(id)
		if want := id + " (the-physical-name-of-the-stack)"; s.DisplayName != want {
			t.Errorf("%s: DisplayName = %q, want %q", id, s.DisplayName, want)
		}
	}

	single, _ := loadFixture(t, "cloud-assembly-api/single-stack").StackByID("MyStackName")
	if single.DisplayName != "MyStackName" {
		t.Errorf("single-stack: DisplayName = %q, want MyStackName", single.DisplayName)
	}
}

func TestStackEnvironmentAndTemplate(t *testing.T) {
	s := loadFixture(t, "cloud-assembly-api/single-stack").Stacks()[0]
	if want := (Environment{Name: "aws://37736633/us-region-1", Account: "37736633", Region: "us-region-1"}); s.Environment != want {
		t.Errorf("Environment = %+v, want %+v", s.Environment, want)
	}
	tmpl, err := s.ReadTemplate()
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"Resources": map[string]any{"MyBucket": map[string]any{"Type": "AWS::S3::Bucket"}}}; !reflect.DeepEqual(tmpl, want) {
		t.Errorf("ReadTemplate() = %v, want %v", tmpl, want)
	}
	if len(s.Assets) != 0 {
		t.Errorf("Assets = %+v, want none", s.Assets)
	}

	missing := loadStack(t, stackBase(`{"templateFile":"missing.json"}`))
	if _, err := missing.ReadTemplate(); !errors.Is(err, cdkerr.ErrAssembly) {
		t.Errorf("ReadTemplate() of a missing file: error = %v, want an assembly error", err)
	}
}

func TestStackAssets(t *testing.T) {
	s := loadFixture(t, "cloud-assembly-api/assets").Stacks()[0]
	want := []AssetMetadata{
		{Packaging: "zip", ID: "logical-id-of-the-asset", SourceHash: "xoxoxox", Path: "asset-dir", ArtifactHashParameter: "hashParameter", S3BucketParameter: "bucketParameter", S3KeyParameter: "keyParameter"},
		{Packaging: "container-image", ID: "logical-id-of-the-asset-x1234", SourceHash: "docker-asset-source", Path: "docker-asset"},
	}
	if !reflect.DeepEqual(s.Assets, want) {
		t.Errorf("Assets =\n%+v\nwant\n%+v", s.Assets, want)
	}
}

func TestStackFields(t *testing.T) {
	a := loadFixture(t, "cross-stack-references")
	s, err := a.StackByName("consumer-with-its-own-name")
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "Consumer" || s.DisplayName != "Consumer (consumer-with-its-own-name)" || s.Environment.Account != "123456789012" || s.Environment.Region != "us-east-1" {
		t.Errorf("Consumer = ID %q, display name %q, environment %+v", s.ID, s.DisplayName, s.Environment)
	}
	if s.RequiresBootstrapStackVersion != 6 || s.LookupRole == nil || s.LookupRole.RequiresBootstrapStackVersion != 8 || !strings.HasPrefix(s.AssumeRoleARN, "arn:${AWS::Partition}:iam::123456789012:role/cdk-hnb659fds-deploy-role") {
		t.Errorf("Consumer = %+v", s)
	}
	if s.TemplatePath() != filepath.Join(a.Dir, "Consumer.template.json") {
		t.Errorf("TemplatePath() = %q", s.TemplatePath())
	}
}

// The tests below port upstream's environment.test.ts.

func TestFormatEnvironment(t *testing.T) {
	if got := FormatEnvironment("my-account", "my-region"); got != "aws://my-account/my-region" {
		t.Errorf("FormatEnvironment = %q", got)
	}
	if got, want := MakeEnvironment("my-account", "my-region"), (Environment{Name: "aws://my-account/my-region", Account: "my-account", Region: "my-region"}); got != want {
		t.Errorf("MakeEnvironment = %+v, want %+v", got, want)
	}
}

func TestParseEnvironment(t *testing.T) {
	for in, want := range map[string]Environment{
		"aws://123456789/us-east-1": {Name: "aws://123456789/us-east-1", Account: "123456789", Region: "us-east-1"},
		// The parser is not strict, on purpose.
		"aws://boom@voom.com/ok-x-x-123": {Name: "aws://boom@voom.com/ok-x-x-123", Account: "boom@voom.com", Region: "ok-x-x-123"},
		// Nor anchored, as upstream's regular expression isn't.
		"xaws://1/r/extra": {Name: "xaws://1/r/extra", Account: "1", Region: "r"},
	} {
		if got, err := ParseEnvironment(in); err != nil || got != want {
			t.Errorf("ParseEnvironment(%q) = %+v, %v; want %+v", in, got, err, want)
		}
	}
	for _, in := range []string{"boom", "boom://boom/boom", "boom://xx//xz/x/boom", "aws:://998988383/fu-x-x"} {
		if _, err := ParseEnvironment(in); !errors.Is(err, cdkerr.ErrAssembly) || !strings.Contains(err.Error(), "unable to parse environment specification") {
			t.Errorf("ParseEnvironment(%q) error = %v, want an assembly error", in, err)
		}
	}
}

// The tests below port upstream's placeholders.test.ts, and test the position-0 fix.

// fakeResolver resolves placeholders to fixed values and records which it was asked for.
type fakeResolver struct {
	asked []string
	err   error
}

func (f *fakeResolver) Region(context.Context) (string, error) {
	f.asked = append(f.asked, "region")
	return "current_region", f.err
}

func (f *fakeResolver) AccountID(context.Context) (string, error) {
	f.asked = append(f.asked, "account")
	return "current_account", f.err
}

func (f *fakeResolver) Partition(context.Context) (string, error) {
	f.asked = append(f.asked, "partition")
	return "current_partition", f.err
}

func destinations(role, bucket, key string) map[string]any {
	return map[string]any{"destinations": map[string]any{"theDestination": map[string]any{
		"assumeRoleArn": role,
		"bucketName":    bucket,
		"objectKey":     key,
	}}}
}

func TestResolvePlaceholders(t *testing.T) {
	in := destinations("arn:${AWS::Partition}:role-${AWS::AccountId}", "some_bucket-${AWS::AccountId}-${AWS::Region}", "some_key-${AWS::AccountId}-${AWS::Region}")
	want := destinations("arn:current_partition:role-current_account", "some_bucket-current_account-current_region", "some_key-current_account-current_region")

	got, err := ResolvePlaceholders(t.Context(), in, &fakeResolver{})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("ResolvePlaceholders = %v, %v; want %v", got, err, want)
	}
	if got := ReplacePlaceholders(in, PlaceholderValues{Region: "current_region", AccountID: "current_account", Partition: "current_partition"}); !reflect.DeepEqual(got, want) {
		t.Errorf("ReplacePlaceholders = %v, want %v", got, want)
	}
	if in["destinations"].(map[string]any)["theDestination"].(map[string]any)["bucketName"] != "some_bucket-${AWS::AccountId}-${AWS::Region}" {
		t.Error("the input was changed; it must be copied")
	}
}

// TestResolvePlaceholdersAtTheStart checks the fix for upstream's indexOf(...) > 1, which turned a placeholder at position 0 or 1 into WONTHAPPEN.
func TestResolvePlaceholdersAtTheStart(t *testing.T) {
	for in, want := range map[string]string{
		"${AWS::Region}.amazonaws.com": "current_region.amazonaws.com",
		"x${AWS::AccountId}":           "xcurrent_account",
		"${AWS::Partition}":            "current_partition",
	} {
		got, err := ResolvePlaceholders(t.Context(), in, &fakeResolver{})
		if err != nil || got != want {
			t.Errorf("ResolvePlaceholders(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
}

func TestResolvePlaceholdersAsksOnlyForWhatItNeeds(t *testing.T) {
	r := &fakeResolver{}
	got, err := ResolvePlaceholders(t.Context(), []string{"arn:aws:iam::${AWS::AccountId}:role/x", "no placeholders"}, r)
	if err != nil || !slices.Equal(got, []string{"arn:aws:iam::current_account:role/x", "no placeholders"}) {
		t.Errorf("ResolvePlaceholders = %q, %v", got, err)
	}
	if !slices.Equal(r.asked, []string{"account"}) {
		t.Errorf("resolver asked for %q, want only the account", r.asked)
	}

	failing := &fakeResolver{err: errors.New("no credentials")}
	if _, err := ResolvePlaceholders(t.Context(), "${AWS::Region}", failing); err == nil || err.Error() != "no credentials" {
		t.Errorf("ResolvePlaceholders with a failing resolver: error = %v", err)
	}

	// Values of other types pass through untouched, including nil.
	if got, err := ResolvePlaceholders[any](t.Context(), nil, r); err != nil || got != nil {
		t.Errorf("ResolvePlaceholders(nil) = %v, %v", got, err)
	}
	if got := ReplacePlaceholders(42, PlaceholderValues{}); got != 42 {
		t.Errorf("ReplacePlaceholders(42) = %v", got)
	}
	if got := ReplacePlaceholders(map[string]string{"k": "${AWS::Region}"}, PlaceholderValues{Region: "r"}); got["k"] != "r" {
		t.Errorf("ReplacePlaceholders of a map[string]string = %v", got)
	}
}
