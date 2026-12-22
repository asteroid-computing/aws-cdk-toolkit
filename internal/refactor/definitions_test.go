// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// newExecutor returns an executor on a new fake, whose toolkit stack is named toolkitStackName, or CDKToolkit when it is empty, and the recorder of what it says.
func newExecutor(t *testing.T, toolkitStackName string) (*Executor, *awsfake.Server, *awsfake.CloudFormation, *toolkittest.Recorder) {
	t.Helper()
	f, m, p := newFake(t)
	rec := &toolkittest.Recorder{}
	io := iohelper.New(rec, iohost.ActionRefactor)
	return &Executor{IO: io, Provider: p, Registry: bootstrap.NewRegistry(toolkitStackName, io)}, f, m, rec
}

// givenToolkit creates the bootstrap stack named name at version.
func givenToolkit(m *awsfake.CloudFormation, name, version string) {
	m.CreateStackSync(awsfake.StackSetup{Name: name, Outputs: []types.Output{
		{OutputKey: aws.String("BucketName"), OutputValue: aws.String("staging")},
		{OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("staging.s3.amazonaws.com")},
		{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(version)},
	}})
}

// moveOf returns the mapping of source in from to destination in to.
func moveOf(from *Stack, source string, to *Stack, destination string) Mapping {
	return Mapping{Source: Location{Stack: from, LogicalID: source}, Destination: Location{Stack: to, LogicalID: destination}}
}

func definitionStrings(defs []types.StackDefinition) []string {
	var out []string
	for _, d := range defs {
		out = append(out, aws.ToString(d.StackName)+" "+aws.ToString(d.TemplateBody)+aws.ToString(d.TemplateURL))
	}
	return out
}

// Upstream's tests of generateStackDefinitions in refactoring.test.ts whose templates are small, then the port's own.
func TestStackDefinitions(t *testing.T) {
	const metadata = `"CDKMetadata":{"Type":"AWS::CDK::Metadata","Properties":{"Analytics":"v2:deflate64:%s"}}`
	tests := []struct {
		name            string
		deployed, local []*Stack
		moves           [][4]string // source stack and ID, destination stack and ID
		want            []string
	}{
		{
			name:     "moves a resource to another stack that has already been deployed",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket"},"A":{"Type":"AWS::A::A"}}}`), stack(t, "Stack2", `{"Resources":{"B":{"Type":"AWS::B::B"}}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"A":{"Type":"AWS::A::A"}}}`), stack(t, "Stack2", `{"Resources":{"B":{"Type":"AWS::B::B"},"Bucket2":{"Type":"AWS::S3::Bucket"}}}`)},
			moves:    [][4]string{{"Stack1", "Bucket1", "Stack2", "Bucket2"}},
			want:     []string{`Stack1 {"Resources":{"A":{"Type":"AWS::A::A"}}}`, `Stack2 {"Resources":{"B":{"Type":"AWS::B::B"},"Bucket2":{"Type":"AWS::S3::Bucket"}}}`},
		},
		{
			name:     "with cross-stack references",
			deployed: []*Stack{stack(t, "StackX", `{"Resources":{"A":{"Type":"AWS::A::A","Properties":{"Props":{"Fn::ImportValue":"BFromOtherStack"}}}}}`), stack(t, "StackY", `{"Outputs":{"Bout":{"Value":{"Ref":"B"},"Export":{"Name":"BFromOtherStack"}}},"Resources":{"B":{"Type":"AWS::B::B"}}}`)},
			local:    []*Stack{stack(t, "StackX", `{"Resources":{"A":{"Type":"AWS::A::A","Properties":{"Props":{"Ref":"B"}}},"B":{"Type":"AWS::B::B"}}}`), stack(t, "StackY", `{"Resources":{}}`)},
			moves:    [][4]string{{"StackY", "B", "StackX", "B"}},
			want:     []string{`StackX {"Resources":{"A":{"Type":"AWS::A::A","Properties":{"Props":{"Ref":"B"}}},"B":{"Type":"AWS::B::B"}}}`, `StackY {"Resources":{}}`},
		},
		{
			name:     "moves a resource to another stack that has not been deployed",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket"},"A":{"Type":"AWS::A::A"}}}`)},
			local:    []*Stack{stack(t, "Stack2", `{"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket"},`+fmt.Sprintf(metadata, "AAA")+`}}`), stack(t, "Stack1", `{"Resources":{"A":{"Type":"AWS::A::A"}}}`)},
			moves:    [][4]string{{"Stack1", "Bucket1", "Stack2", "Bucket2"}},
			want:     []string{`Stack2 {"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket"}}}`, `Stack1 {"Resources":{"A":{"Type":"AWS::A::A"}}}`},
		},
		{
			name:     "multiple mappings",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket"},"Bucket2":{"Type":"AWS::S3::Bucket"}}}`), stack(t, "Stack2", `{"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket"}}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket6":{"Type":"AWS::S3::Bucket"}}}`), stack(t, "Stack2", `{"Resources":{"Bucket4":{"Type":"AWS::S3::Bucket"},"Bucket5":{"Type":"AWS::S3::Bucket"}}}`)},
			moves:    [][4]string{{"Stack1", "Bucket1", "Stack2", "Bucket4"}, {"Stack1", "Bucket2", "Stack2", "Bucket5"}, {"Stack2", "Bucket3", "Stack1", "Bucket6"}},
			want:     []string{`Stack1 {"Resources":{"Bucket6":{"Type":"AWS::S3::Bucket"}}}`, `Stack2 {"Resources":{"Bucket4":{"Type":"AWS::S3::Bucket"},"Bucket5":{"Type":"AWS::S3::Bucket"}}}`},
		},
		{
			name:     "deployed stacks that are not in any mapping",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket"}}}`), stack(t, "Stack2", `{"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket"}}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket"}}}`), stack(t, "Stack2", `{"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket"}}}`)},
			moves:    [][4]string{{"Stack1", "Bucket1", "Stack1", "Bucket3"}},
			want:     []string{`Stack1 {"Resources":{"Bucket3":{"Type":"AWS::S3::Bucket"}}}`},
		},
		{
			name:     "stack definitions come from the local templates",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Bar"}},`+fmt.Sprintf(metadata, "deployed")+`}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Bar"}},`+fmt.Sprintf(metadata, "local")+`}}`)},
			moves:    [][4]string{{"Stack1", "Bucket1", "Stack1", "Bucket2"}},
			want:     []string{`Stack1 {"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Bar"}},` + fmt.Sprintf(metadata, "deployed") + `}}`},
		},
		{
			name:     "Rules and Parameters are removed for new stacks",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Bar"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Zee"}}}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Bar"}}}}`), stack(t, "Stack2", `{"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Zee"}}},"Rules":{"CheckBootstrapVersion":{"Assertions":[]}},"Parameters":{"BootstrapVersion":{"Type":"AWS::SSM::Parameter::Value<String>","Default":"/cdk-bootstrap/hnb659fds/version"}}}`)},
			moves:    [][4]string{{"Stack1", "Bucket2", "Stack2", "Bucket2"}},
			want:     []string{`Stack1 {"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Bar"}}}}`, `Stack2 {"Resources":{"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Foo":"Zee"}}}}`},
		},
		{
			name:     "uses TemplateBody for small templates",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket"}}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"my-bucket"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"my-other-bucket"}}}}`)},
			want:     []string{`Stack1 {"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"my-bucket"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":"my-other-bucket"}}}}`},
		},
		{
			name:     "a source stack with no local one keeps what doesn't move, without its Outputs",
			deployed: []*Stack{stack(t, "Old", `{"Resources":{"A":{"Type":"AWS::A::A"},"B":{"Type":"AWS::B::B"},"C":{"Type":"AWS::C::C"}},"Outputs":{"Out":{"Value":{"Ref":"A"}}},"Parameters":{"P":{"Type":"String"}}}`), stack(t, "New", `{"Resources":{"D":{"Type":"AWS::D::D"}}}`)},
			local:    []*Stack{stack(t, "New", `{"Resources":{"A":{"Type":"AWS::A::A"},"B":{"Type":"AWS::B::B"},"D":{"Type":"AWS::D::D"}}}`)},
			moves:    [][4]string{{"Old", "A", "New", "A"}, {"Old", "B", "New", "B"}},
			want:     []string{`New {"Resources":{"A":{"Type":"AWS::A::A"},"B":{"Type":"AWS::B::B"},"D":{"Type":"AWS::D::D"}}}`, `Old {"Resources":{"C":{"Type":"AWS::C::C"}},"Parameters":{"P":{"Type":"String"}}}`},
		},
		{
			name:     "a stack that differs only in its CDKMetadata, or in the order of its members, isn't changed",
			deployed: []*Stack{stack(t, "Stack1", `{"Description":"d","Resources":{"A":{"Type":"AWS::A::A","Properties":{"L":[1,"2",null,true]}},`+fmt.Sprintf(metadata, "deployed")+`}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{`+fmt.Sprintf(metadata, "local")+`,"A":{"Properties":{"L":[1,"2",null,true]},"Type":"AWS::A::A"}},"Description":"d"}`)},
		},
		{
			name:     "values that differ only in their type are a change",
			deployed: []*Stack{stack(t, "Stack1", `{"Resources":{"A":{"Type":"AWS::A::A","Properties":{"N":1}}}}`)},
			local:    []*Stack{stack(t, "Stack1", `{"Resources":{"A":{"Type":"AWS::A::A","Properties":{"N":"1"}}}}`)},
			want:     []string{`Stack1 {"Resources":{"A":{"Type":"AWS::A::A","Properties":{"N":"1"}}}}`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			x, f, _, _ := newExecutor(t, "")
			find := func(name string, of ...[]*Stack) *Stack {
				all := slices.Concat(of...)
				return all[slices.IndexFunc(all, func(s *Stack) bool { return s.Name == name })]
			}
			var mappings []Mapping
			for _, mv := range tt.moves {
				mappings = append(mappings, moveOf(find(mv[0], tt.deployed), mv[1], find(mv[2], tt.local), mv[3]))
			}
			before := templates(t, tt.deployed, tt.local)
			defs, err := x.StackDefinitions(t.Context(), testEnv, mappings, tt.deployed, tt.local)
			if err != nil {
				t.Fatal(err)
			}
			if got := definitionStrings(defs); !slices.Equal(got, tt.want) {
				t.Errorf("StackDefinitions() =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
			if after := templates(t, tt.deployed, tt.local); !slices.Equal(after, before) {
				t.Errorf("StackDefinitions() changed the stacks' templates to %q, from %q", after, before)
			}
			if calls := f.Calls(); len(calls) != 0 {
				t.Errorf("StackDefinitions() made %d calls for small templates, want none", len(calls))
			}
		})
	}
}

func templates(t *testing.T, of ...[]*Stack) []string {
	t.Helper()
	var out []string
	for _, s := range slices.Concat(of...) {
		b, err := cfntemplate.FormatJSON(s.Template, "")
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

// sizedStack returns a stack whose template, written without spaces, is size bytes long, padded with as many of pad as fit, and x for the rest.
func sizedStack(t *testing.T, name string, size int, pad string) *Stack {
	t.Helper()
	const before, after = `{"Description":"`, `","Resources":{"B":{"Type":"AWS::S3::Bucket"}}}`
	n := size - len(before) - len(after)
	return stack(t, name, before+strings.Repeat("x", n%len(pad))+strings.Repeat(pad, n/len(pad))+after)
}

// Upstream's tests of large templates in refactoring.test.ts: "uploads large templates to S3 and uses TemplateURL", "looks up the toolkit stack under the given custom name" and "falls back to the default toolkit stack name when none is given".
func TestStackDefinitionsLarge(t *testing.T) {
	for _, tt := range []struct{ name, toolkitStackName, lookedUp string }{
		{"falls back to the default toolkit stack name when none is given", "", "CDKToolkit"},
		{"looks up the toolkit stack under the given custom name", "MyCustomToolkit", "MyCustomToolkit"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x, f, m, rec := newExecutor(t, tt.toolkitStackName)
			givenToolkit(m, tt.lookedUp, "28")
			f.On("PutObject", "")
			local := []*Stack{sizedStack(t, "Stack1", 51_201, "x"), sizedStack(t, "Stack2", 60_000, "x"), stack(t, "Stack3", bucketX)}
			defs, err := x.StackDefinitions(t.Context(), testEnv, nil, nil, local)
			if err != nil {
				t.Fatal(err)
			}
			puts := f.CallsTo("PutObject")
			if len(defs) != 3 || len(puts) != 2 {
				t.Fatalf("StackDefinitions() = %q with %d uploads, want 3 definitions and 2 uploads", definitionStrings(defs), len(puts))
			}
			for i, name := range []string{"Stack1", "Stack2"} {
				key := puts[i].Params.Get("Key")
				if puts[i].Params.Get("Bucket") != "staging" || !strings.HasPrefix(key, "cdk-refactor/"+name+"/") || !strings.HasSuffix(key, ".json") || len(key) != len("cdk-refactor/"+name+"/.json")+64 {
					t.Errorf("upload %d went to %q in bucket %q", i, key, puts[i].Params.Get("Bucket"))
				}
				if want := "https://staging.s3.amazonaws.com/" + key; aws.ToString(defs[i].TemplateURL) != want || defs[i].TemplateBody != nil {
					t.Errorf("definition %d = %q, want the URL %q alone", i, definitionStrings(defs[i:i+1]), want)
				}
				if ct := puts[i].Header.Get("Content-Type"); ct != "application/json" {
					t.Errorf("upload %d has content type %q", i, ct)
				}
				if puts[i].Header.Get("X-Amz-Checksum-Sha256") == "" && puts[i].Header.Get("X-Amz-Sdk-Checksum-Algorithm") != "SHA256" {
					t.Errorf("upload %d has no SHA-256 checksum: %v", i, puts[i].Header)
				}
			}
			if defs[2].TemplateBody == nil || defs[2].TemplateURL != nil {
				t.Errorf("small definition = %q, want a body alone", definitionStrings(defs[2:]))
			}
			var said bool
			for _, msg := range rec.Messages() {
				said = said || msg.Text == "Storing template for stack Stack1 in S3 at: "+aws.ToString(defs[0].TemplateURL)
			}
			if !said {
				t.Error("no message says where Stack1's template was stored")
			}
		})
	}
}

// A template's size is its length in bytes, so text outside ASCII counts for more than its characters.
func TestStackDefinitionsMeasuresBytes(t *testing.T) {
	for _, tt := range []struct {
		name   string
		stack  *Stack
		upload bool
	}{
		{"exactly the limit", sizedStack(t, "S", 51_200, "x"), false},
		{"exactly the limit outside ASCII", sizedStack(t, "S", 51_200, "é"), false},
		{"over the limit in bytes alone", sizedStack(t, "S", 51_202, "é"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			x, f, m, _ := newExecutor(t, "")
			givenToolkit(m, "CDKToolkit", "28")
			f.On("PutObject", "")
			if _, err := x.StackDefinitions(t.Context(), testEnv, nil, nil, []*Stack{tt.stack}); err != nil {
				t.Fatal(err)
			}
			if got := len(f.CallsTo("PutObject")) == 1; got != tt.upload {
				t.Errorf("uploaded = %t, want %t", got, tt.upload)
			}
		})
	}
}

func TestStackDefinitionsLargeWithoutBootstrap(t *testing.T) {
	x, f, _, rec := newExecutor(t, "")
	_, err := x.StackDefinitions(t.Context(), testEnv, nil, nil, []*Stack{sizedStack(t, "Stack1", 60_000, "x")})
	wantCode(t, err, "TemplateTooLargeToRefactor", `Template too large to refactor ("cdk bootstrap" is required)`)
	want := "The template for stack \"Stack1\" is 59KiB. Templates larger than 50KiB must be uploaded to S3.\nRun the following command in order to setup an S3 bucket in this environment, and then re-refactor:\n\n \t$ cdk bootstrap aws://123456789012/us-east-1\n"
	if !slices.ContainsFunc(rec.Messages(), func(m iohost.Message) bool { return m.Level == iohost.LevelError && m.Text == want }) {
		t.Errorf("messages = %+v, want an error saying %q", rec.Messages(), want)
	}
	if n := len(f.CallsTo("PutObject")); n != 0 {
		t.Errorf("%d uploads, want none", n)
	}
}

func TestStackDefinitionsUploadFails(t *testing.T) {
	x, f, m, _ := newExecutor(t, "")
	givenToolkit(m, "CDKToolkit", "28")
	f.OnError("PutObject", http.StatusForbidden, `<Error><Code>AccessDenied</Code><Message>no</Message></Error>`)
	_, err := x.StackDefinitions(t.Context(), testEnv, nil, nil, []*Stack{sizedStack(t, "Stack1", 60_000, "x")})
	if err == nil || !strings.Contains(err.Error(), "uploading the template of stack Stack1") || !strings.Contains(err.Error(), "AccessDenied") {
		t.Errorf("StackDefinitions() = %v, want the upload's failure", err)
	}
}

func wantCode(t *testing.T, err error, code, message string) {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindToolkit || e.Code != code || e.Msg != message {
		t.Errorf("error = %#v, want a toolkit error with Code %q saying %q", err, code, message)
	}
}
