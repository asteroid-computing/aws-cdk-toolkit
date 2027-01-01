// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"errors"
	"regexp"
	"slices"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

func stack(t *testing.T, name, text string) *Stack {
	t.Helper()
	return &Stack{Env: testEnv, Name: name, Template: template(t, text)}
}

// mappingStrings writes mappings as "<source> -> <destination>", as upstream's tests compare their CloudFormation form.
func mappingStrings(ms []Mapping) []string {
	var out []string
	for _, m := range ms {
		out = append(out, m.Source.String()+" -> "+m.Destination.String())
	}
	return out
}

const (
	bucketX   = `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}}}}`
	noBuckets = `{"Resources":{}}`
	mismatch  = "A refactor operation cannot add, remove or update resources"
)

// Upstream's context.test.ts, its 15 tests.
func TestNewContext(t *testing.T) {
	env := cloudassembly.Environment{Name: "prod", Account: "123456789012", Region: "us-east-1"}
	tests := []struct {
		name          string
		deployed      []*Stack
		local         []*Stack
		wantErr       []string // patterns the RefactorResourceMismatch error's message matches
		notErr        []string // patterns it doesn't match
		wantMappings  []string
		wantAmbiguous [][2][]string
	}{
		{name: "returns empty mappings for identical sets of stacks", deployed: []*Stack{stack(t, "Foo", bucketX)}, local: []*Stack{stack(t, "Foo", bucketX)}},
		{name: "resource removal is not allowed", deployed: []*Stack{stack(t, "Foo", bucketX)}, local: []*Stack{stack(t, "Foo", noBuckets)}, wantErr: []string{mismatch}},
		{name: "resource addition is not allowed", deployed: []*Stack{stack(t, "Foo", noBuckets)}, local: []*Stack{stack(t, "Foo", bucketX)}, wantErr: []string{mismatch}},
		{
			name:     "resource update is not allowed",
			deployed: []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"old value"}}}}`)},
			local:    []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"new value"}}}}`)},
			wantErr:  []string{mismatch},
		},
		{name: "moving resources across stacks", deployed: []*Stack{stack(t, "Foo", bucketX)}, local: []*Stack{stack(t, "Bar", bucketX)}, wantMappings: []string{"Foo.Bucket1 -> Bar.Bucket1"}},
		{
			name:         "renaming resources in the same stack",
			deployed:     []*Stack{stack(t, "Foo", `{"Resources":{"OldName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}}}}`)},
			local:        []*Stack{stack(t, "Foo", `{"Resources":{"NewName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}}}}`)},
			wantMappings: []string{"Foo.OldName -> Foo.NewName"},
		},
		{
			name:         "moving and renaming resources across stacks",
			deployed:     []*Stack{stack(t, "Foo", `{"Resources":{"OldName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}}}}`)},
			local:        []*Stack{stack(t, "Bar", `{"Resources":{"NewName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}}}}`)},
			wantMappings: []string{"Foo.OldName -> Bar.NewName"},
		},
		{
			name:     "type is also part of the resources contents",
			deployed: []*Stack{stack(t, "Foo", `{"Resources":{"OldName":{"Type":"AWS::S3::Bucket","Properties":{"Xyz":123}}}}`)},
			local:    []*Stack{stack(t, "Bar", `{"Resources":{"NewName":{"Type":"AWS::EC2::Instance","Properties":{"Xyz":123}}}}`)},
			wantErr:  []string{mismatch},
		},
		{
			name:     "ambiguous resources from multiple stacks",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{}}}}`), stack(t, "Stack2", `{"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{}}}}`)},
			local:    []*Stack{stack(t, "Stack3", `{"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket","Properties":{}}}}`)},
			wantErr:  []string{mismatch},
		},
		{
			name:          "ambiguous pairs",
			deployed:      []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{}}}}`)},
			local:         []*Stack{stack(t, "Bar", `{"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket","Properties":{}},"Bucket4":{"Type":"AWS::S3::Bucket","Properties":{}}}}`)},
			wantAmbiguous: [][2][]string{{{"Foo.Bucket1", "Foo.Bucket2"}, {"Bar.Bucket3", "Bar.Bucket4"}}},
		},
		{
			name:         "ambiguous pairs that can be disambiguated by the structure",
			deployed:     []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{}},"Depender1":{"Type":"AWS::Foo::Foo","Properties":{"SomeProp":{"Ref":"Bucket1"}}},"Depender2":{"Type":"AWS::Bar::Bar","Properties":{"SomeProp":{"Ref":"Bucket2"}}}}}`)},
			local:        []*Stack{stack(t, "Bar", `{"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket","Properties":{}},"Bucket4":{"Type":"AWS::S3::Bucket","Properties":{}},"Depender1":{"Type":"AWS::Foo::Foo","Properties":{"SomeProp":{"Ref":"Bucket3"}}},"Depender2":{"Type":"AWS::Bar::Bar","Properties":{"SomeProp":{"Ref":"Bucket4"}}}}}`)},
			wantMappings: []string{"Foo.Bucket1 -> Bar.Bucket3", "Foo.Bucket2 -> Bar.Bucket4", "Foo.Depender1 -> Bar.Depender1", "Foo.Depender2 -> Bar.Depender2"},
		},
		{
			name:     "resource update error message lists updated resources separately",
			deployed: []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"old value"}}}}`)},
			local:    []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"new value"}}}}`)},
			wantErr:  []string{`The following resources are different in your CDK application and the AWS environment:\n {2}\[~] Foo\.Bucket1`},
		},
		{
			name:     "resource update error message does not list updated resources as only-deployed or only-local",
			deployed: []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"old value"}}}}`)},
			local:    []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"new value"}}}}`)},
			wantErr:  []string{mismatch},
			notErr:   []string{"present only in the AWS environment", "present only in your CDK application"},
		},
		{
			name:     "combines addition, deletion, update, and rename",
			deployed: []*Stack{stack(t, "Foo", `{"Resources":{"OldName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"OldBucket"}},"ToBeDeleted":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"DeleteMe"}},"ToBeUpdated":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"UpdateMe"}}}}`)},
			local:    []*Stack{stack(t, "Foo", `{"Resources":{"NewName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"OldBucket"}},"ToBeAdded":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"NewBucket"}},"ToBeUpdated":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"UpdatedBucket"}}}}`)},
			wantErr:  []string{mismatch},
		},
		{
			name:     "error message separates updated, only-deployed, and only-local resources",
			deployed: []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"old"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"deployed-only"}}}}`)},
			local:    []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"new"}},"Bucket3":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"local-only"}}}}`)},
			wantErr: []string{
				`present only in the AWS environment:\n {2}\[-] Foo\.Bucket2`,
				`present only in your CDK application:\n {2}\[\+] Foo\.Bucket3`,
				`different in your CDK application and the AWS environment:\n {2}\[~] Foo\.Bucket1`,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := NewContext(env, tt.deployed, tt.local, nil, false)
			if tt.wantErr != nil {
				e, ok := errors.AsType[*cdkerr.Error](err)
				if !ok || e.Kind != cdkerr.KindToolkit || e.Code != "RefactorResourceMismatch" {
					t.Fatalf("NewContext() error = %v, want RefactorResourceMismatch", err)
				}
				for _, p := range tt.wantErr {
					if !regexp.MustCompile(p).MatchString(e.Msg) {
						t.Errorf("message %q doesn't match %q", e.Msg, p)
					}
				}
				for _, p := range tt.notErr {
					if regexp.MustCompile(p).MatchString(e.Msg) {
						t.Errorf("message %q matches %q", e.Msg, p)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := mappingStrings(c.Mappings()); !slices.Equal(got, tt.wantMappings) {
				t.Errorf("Mappings() = %q, want %q", got, tt.wantMappings)
			}
			if got := c.Ambiguous(); !slices.EqualFunc(got, tt.wantAmbiguous, func(a, b [2][]string) bool {
				return slices.Equal(a[0], b[0]) && slices.Equal(a[1], b[1])
			}) {
				t.Errorf("Ambiguous() = %q, want %q", got, tt.wantAmbiguous)
			}
			if c.Env() != env {
				t.Errorf("Env() = %v, want %v", c.Env(), env)
			}
		})
	}
}

// The whole of the RefactorResourceMismatch message, as upstream writes it: each list sorted, a changed resource listed from both sides, and the stacks compared.
func TestNewContextMismatchMessage(t *testing.T) {
	deployed := []*Stack{
		stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"old"},"Metadata":{"aws:cdk:path":"Foo/Bucket1/Resource"}},"Gone":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"b"}},"Also":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"a"}}}}`),
		stack(t, "Baz", noBuckets),
	}
	local := []*Stack{stack(t, "Foo", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"new"},"Metadata":{"aws:cdk:path":"Foo/Bucket1/Resource"}},"New":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"n"}}}}`)}
	_, err := NewContext(testEnv, deployed, local, nil, false)
	want := `A refactor operation cannot add, remove or update resources. Only resource moves and renames are allowed.
The following resources are present only in the AWS environment:
  [-] Foo.Also
  [-] Foo.Gone

The following resources are present only in your CDK application:
  [+] Foo.New

The following resources are different in your CDK application and the AWS environment:
  [~] Foo/Bucket1/Resource
  [~] Foo/Bucket1/Resource

The following stacks were used in the comparison:
  - Deployed: Baz, Foo
  - Local: Foo

Hint: by default, only deployed stacks that have the same name as a local stack are included.
If you want to include additional deployed stacks for comparison, re-run the command with the option '--additional-stack-name=<STACK>' for each stack.`
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Msg != want {
		t.Errorf("NewContext() error = %v, want message\n%s", err, want)
	}
	if _, err := NewContext(testEnv, nil, nil, nil, false); err != nil {
		t.Errorf("NewContext() of no stacks = %v", err)
	}
	_, err = NewContext(testEnv, nil, local, nil, false)
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || !regexp.MustCompile(`Deployed: NONE\n`).MatchString(e.Msg) {
		t.Errorf("NewContext() of no deployed stacks = %v, want Deployed: NONE", err)
	}
}

// With ignoreModifications set, as diff detects moves, additions, removals and changes are allowed beside the moves, and ambiguous moves are left out of the mappings.
func TestNewContextIgnoringModifications(t *testing.T) {
	// The twins are identical: a construct path is left out of the digest, but the Metadata holding it isn't.
	deployed := []*Stack{stack(t, "Foo", `{"Resources":{"OldName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"OldBucket"}},"ToBeDeleted":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"DeleteMe"}},"ToBeUpdated":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"UpdateMe"}},"Twin1":{"Type":"AWS::SQS::Queue","Metadata":{}},"Twin2":{"Type":"AWS::SQS::Queue","Metadata":{"aws:cdk:path":"Foo/Twin2"}}}}`)}
	local := []*Stack{
		stack(t, "Foo", `{"Resources":{"NewName":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"OldBucket"}},"ToBeAdded":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"NewBucket"}},"ToBeUpdated":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"UpdatedBucket"}}}}`),
		stack(t, "Bar", `{"Resources":{"Twin3":{"Type":"AWS::SQS::Queue","Metadata":{"aws:cdk:path":"Bar/Twin3/Resource"}},"Twin4":{"Type":"AWS::SQS::Queue","Metadata":{"aws:cdk:path":"Bar/Twin4"}}}}`),
	}
	c, err := NewContext(testEnv, deployed, local, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := mappingStrings(c.Mappings()), []string{"Foo.OldName -> Foo.NewName"}; !slices.Equal(got, want) {
		t.Errorf("Mappings() = %q, want %q", got, want)
	}
	want := [2][]string{{"Foo.Twin1", "Foo/Twin2"}, {"Bar/Twin3/Resource", "Bar/Twin4"}}
	if got := c.Ambiguous(); len(got) != 1 || !slices.Equal(got[0][0], want[0]) || !slices.Equal(got[0][1], want[1]) {
		t.Errorf("Ambiguous() = %q, want [%q]", got, want)
	}
}

// A resource moved together with what depends on it keeps the mapping, and a renamed dependency doesn't change its dependents' digests.
func TestNewContextMovesWithDependencies(t *testing.T) {
	deployed := []*Stack{
		stack(t, "Producer", `{"Outputs":{"O":{"Value":{"Ref":"Topic"},"Export":{"Name":"topic"}}},"Resources":{"Topic":{"Type":"AWS::SNS::Topic"}}}`),
		stack(t, "Consumer", `{"Resources":{"Sub":{"Type":"AWS::SNS::Subscription","Properties":{"TopicArn":{"Fn::ImportValue":"topic"}}}}}`),
	}
	local := []*Stack{
		stack(t, "Producer", `{"Resources":{"RenamedTopic":{"Type":"AWS::SNS::Topic"},"Sub":{"Type":"AWS::SNS::Subscription","Properties":{"TopicArn":{"Ref":"RenamedTopic"}}}}}`),
		stack(t, "Consumer", noBuckets),
	}
	c, err := NewContext(testEnv, deployed, local, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := mappingStrings(c.Mappings()), []string{"Producer.Topic -> Producer.RenamedTopic", "Consumer.Sub -> Producer.Sub"}; !slices.Equal(got, want) {
		t.Errorf("Mappings() = %q, want %q", got, want)
	}
}
