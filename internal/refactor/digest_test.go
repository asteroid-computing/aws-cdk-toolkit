// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

var testEnv = cloudassembly.MakeEnvironment("123456789012", "us-east-1")

// template reads a template written as JSON.
func template(t *testing.T, text string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(text))
	if err != nil {
		t.Fatalf("parsing %s: %v", text, err)
	}
	o, ok := v.(*cfntemplate.Object)
	if !ok {
		t.Fatalf("%s isn't an object", text)
	}
	return o
}

// makeStacks returns a stack for each template, named Stack1, Stack2 and so on, as upstream's test helper names them.
func makeStacks(t *testing.T, templates ...string) []*Stack {
	t.Helper()
	var stacks []*Stack
	for i, text := range templates {
		stacks = append(stacks, &Stack{Env: testEnv, Name: "Stack" + strconv.Itoa(i+1), Template: template(t, text)})
	}
	return stacks
}

// Upstream's computeResourceDigests tests, refactoring.test.ts:25-693, but the two below.
func TestDigests(t *testing.T) {
	tests := []struct {
		name      string
		templates []string
		count     int         // the number of digests, when not -1
		equal     [][2]string // pairs of resources with the same digest
		differ    [][2]string // pairs with different digests
		defined   []string    // resources with a digest
	}{
		{name: "returns empty map for empty stacks", templates: []string{`{}`}, count: 0},
		{name: "computes digest for single resource without properties", templates: []string{`{"Resources":{"MyResource":{"Type":"AWS::S3::Bucket"}}}`}, count: 1, defined: []string{"Stack1.MyResource"}},
		{name: "computes digest for single resource without dependencies", templates: []string{`{"Resources":{"MyResource":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"example-bucket"}}}}`}, count: 1, defined: []string{"Stack1.MyResource"}},
		{
			name:      "order of properties does not matter",
			templates: []string{`{"Resources":{"MyResource1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"example-bucket","AnotherProp":"another-value"}},"MyResource2":{"Type":"AWS::S3::Bucket","Properties":{"AnotherProp":"another-value","Prop":"example-bucket"}}}}`},
			count:     2,
			equal:     [][2]string{{"Stack1.MyResource1", "Stack1.MyResource2"}},
		},
		{
			name:      "computes digests with multiple resources referencing each other",
			templates: []string{`{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Topic":{"Type":"AWS::SNS::Topic","Properties":{"DisplayName":"my-topic","Subscription":[{"Endpoint":{"Ref":"Bucket"}}]}}}}`},
			count:     2,
			defined:   []string{"Stack1.Bucket", "Stack1.Topic"},
		},
		{
			name:      "computes different digests if top-level properties are different",
			templates: []string{`{"Resources":{"Q1":{"Type":"AWS::SQS::Queue","Properties":{"QueueName":"YYYYYYYYYY"},"UpdateReplacePolicy":"Retain","DeletionPolicy":"Retain"},"Q2":{"Type":"AWS::SQS::Queue","Properties":{"QueueName":"YYYYYYYYYY"},"UpdateReplacePolicy":"Delete","DeletionPolicy":"Retain"}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Q1", "Stack1.Q2"}},
		},
		{
			name:      "computes the same digest for identical resources",
			templates: []string{`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"XXXXXXXXX"}}}}`},
			count:     2,
			equal:     [][2]string{{"Stack1.Bucket1", "Stack1.Bucket2"}},
		},
		{
			name:      "identical resources up to dependency names",
			templates: []string{`{"Resources":{"Q1":{"Type":"AWS::SQS::Queue","Properties":{"QueueName":"YYYYYYYYYY"}},"Q2":{"Type":"AWS::SQS::Queue","Properties":{"QueueName":"YYYYYYYYYY"}},"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Dep":{"Ref":"Q1"}}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Dep":{"Ref":"Q2"}}}}}`},
			count:     -1,
			equal:     [][2]string{{"Stack1.Bucket1", "Stack1.Bucket2"}},
		},
		{
			name:      "identical resources up to dependency names - DependsOn",
			templates: []string{`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Topic1":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket1","Properties":{"DisplayName":"my-topic"}},"Topic2":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket2","Properties":{"DisplayName":"my-topic"}}}}`},
			count:     -1,
			equal:     [][2]string{{"Stack1.Topic1", "Stack1.Topic2"}},
		},
		{
			name:      "different resources - DependsOn plus Ref in properties",
			templates: []string{`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Bucket3":{"Type":"AWS::S3::Bucket","Properties":{"AnotherProp":"foobar"}},"Topic1":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket1","Properties":{"DisplayName":"my-topic"}},"Topic2":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket2","Properties":{"DisplayName":"my-topic","SomeRef":{"Ref":"Bucket3"}}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Topic1", "Stack1.Topic2"}},
		},
		{
			name:      "different resources - DependsOn",
			templates: []string{`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"foo"}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"bar"}},"Topic1":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket1","Properties":{"DisplayName":"my-topic"}},"Topic2":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket2","Properties":{"DisplayName":"my-topic"}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Topic1", "Stack1.Topic2"}},
		},
		{
			name:      "different resources - DependsOn with different properties",
			templates: []string{`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Topic1":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket1","Properties":{"DisplayName":"topic-one"}},"Topic2":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket1","Properties":{"DisplayName":"topic-two"}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Topic1", "Stack1.Topic2"}},
		},
		{
			name:      "different resources - DependsOn with different deletion policies",
			templates: []string{`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"}},"Q1":{"Type":"AWS::SQS::Queue","DependsOn":"Bucket1","Properties":{"QueueName":"my-queue"},"DeletionPolicy":"Retain"},"Q2":{"Type":"AWS::SQS::Queue","DependsOn":"Bucket1","Properties":{"QueueName":"my-queue"},"DeletionPolicy":"Delete"}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Q1", "Stack1.Q2"}},
		},
		{
			name:      "almost identical resources - dependency via different intrinsic functions",
			templates: []string{`{"Resources":{"Q1":{"Type":"AWS::SQS::Queue","Properties":{"QueueName":"YYYYYYYYYY"}},"Q2":{"Type":"AWS::SQS::Queue","Properties":{"QueueName":"YYYYYYYYYY"}},"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"Dep":{"Ref":"Q1"}}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"Dep":{"Fn::GetAtt":["Q2","QueueName"]}}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Bucket1", "Stack1.Bucket2"}},
		},
		{
			name:      "ignores references to unknown resources",
			templates: []string{`{"Resources":{"MyResource":{"Type":"AWS::SNS::Topic","Properties":{"DisplayName":"my-topic","Subscription":[{"Endpoint":{"Ref":"NonExistentResource"}}]}}}}`},
			count:     1,
			defined:   []string{"Stack1.MyResource"},
		},
		{
			name:      "ignores CDK construct path",
			templates: []string{`{"Resources":{"Q1":{"Type":"AWS::SQS::Queue","Properties":{"Foo":"Bar"},"Metadata":{"aws:cdk:path":"Stack/Q1/Resource"}},"Q2":{"Type":"AWS::SQS::Queue","Properties":{"Foo":"Bar"},"Metadata":{"aws:cdk:path":"Stack/Q2/Resource"}}}}`},
			count:     -1,
			equal:     [][2]string{{"Stack1.Q1", "Stack1.Q2"}},
		},
		// Upstream's next four mock the resource model's primaryIdentifier, which the digest no longer reads at the pinned commit.
		{
			name:      "different physical IDs lead to different digests",
			templates: []string{`{"Resources":{"Foo1":{"Type":"AWS::S3::Foo","Properties":{"FooName":"XXXXXXXXX","ShouldBeIgnored":true}},"Foo2":{"Type":"AWS::S3::Foo","Properties":{"FooName":"YYYYYYYYY","ShouldAlsoBeIgnored":true}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Foo1", "Stack1.Foo2"}},
		},
		{
			name:      "primaryIdentifier is a composite field - different values",
			templates: []string{`{"Resources":{"Foo1":{"Type":"AWS::S3::Foo","Properties":{"FooName":"XXXXXXXXX","BarName":"YYYYYYYYY","ShouldBeIgnored":true}},"Foo2":{"Type":"AWS::S3::Foo","Properties":{"FooName":"XXXXXXXXX","BarName":"ZZZZZZZZZ","ShouldAlsoBeIgnored":true}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Foo1", "Stack1.Foo2"}},
		},
		{
			name:      "resource properties does not contain primaryIdentifier - different values",
			templates: []string{`{"Resources":{"Foo1":{"Type":"AWS::S3::Foo","Properties":{"ShouldNotBeIgnored":true}},"Foo2":{"Type":"AWS::S3::Foo","Properties":{"ShouldNotBeIgnoredEither":true}}}}`},
			count:     -1,
			differ:    [][2]string{{"Stack1.Foo1", "Stack1.Foo2"}},
		},
		{
			name:      "resource properties does not contain primaryIdentifier - same value",
			templates: []string{`{"Resources":{"Foo1":{"Type":"AWS::S3::Foo","Properties":{"SomeProp":true}},"Foo2":{"Type":"AWS::S3::Foo","Properties":{"SomeProp":true}}}}`},
			count:     -1,
			equal:     [][2]string{{"Stack1.Foo1", "Stack1.Foo2"}},
		},
		{
			name: "identical resources from different stacks",
			templates: []string{
				`{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"SomeProp":{"Fn::ImportValue":"Stack2:Bar"}}}}}`,
				`{"Outputs":{"ExportForTheBarResource":{"Value":{"Ref":"Bar"},"Export":{"Name":"Stack2:Bar"}}},"Resources":{"Bar":{"Type":"AWS::X::Y","Properties":{"Banana":true}},"AnotherBucket":{"Type":"AWS::S3::Bucket","Properties":{"SomeProp":{"Ref":"Bar"}}}}}`,
			},
			count:   3,
			defined: []string{"Stack1.Bucket", "Stack2.Bar", "Stack2.AnotherBucket"},
			equal:   [][2]string{{"Stack1.Bucket", "Stack2.AnotherBucket"}},
		},
		{
			name: "resources with same final values via different sources have identical digests",
			templates: []string{
				`{"Resources":{"Bucket1":{"Type":"AWS::S3::Bucket","Properties":{"SomeProp":{"Fn::ImportValue":"Stack2:Bar"}}},"Bucket2":{"Type":"AWS::S3::Bucket","Properties":{"SomeProp":"SomeStringValue"}}}}`,
				`{"Outputs":{"PrimitiveExport":{"Value":"SomeStringValue","Export":{"Name":"Stack2:Bar"}}},"Resources":{"Dummy":{"Type":"AWS::X::Y","Properties":{"Banana":true}}}}`,
			},
			count: -1,
			equal: [][2]string{{"Stack1.Bucket1", "Stack1.Bucket2"}},
		},
		{
			name: "different resources from different stacks",
			templates: []string{
				`{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"SomeProp":{"Fn::ImportValue":"Stack2:Foo"}}}}}`,
				`{"Outputs":{"ExportForTheFooResource":{"Value":{"Ref":"Foo"},"Export":{"Name":"Stack2:Foo"}}},"Resources":{"Foo":{"Type":"AWS::S3::Foo"},"Bar":{"Type":"AWS::S3::Bar"},"AnotherBucket":{"Type":"AWS::S3::Bucket","Properties":{"SomeProp":{"Ref":"Bar"}}}}}`,
			},
			count:   4,
			defined: []string{"Stack1.Bucket", "Stack2.AnotherBucket"},
			differ:  [][2]string{{"Stack1.Bucket", "Stack2.AnotherBucket"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Digests(makeStacks(t, tt.templates...), false)
			if tt.count >= 0 && len(got) != tt.count {
				t.Errorf("Digests() has %d digests, want %d: %v", len(got), tt.count, got)
			}
			for _, id := range tt.defined {
				if got[id] == "" {
					t.Errorf("Digests() has no digest for %s", id)
				}
			}
			for _, p := range tt.equal {
				if got[p[0]] == "" || got[p[0]] != got[p[1]] {
					t.Errorf("digests of %s and %s = %q and %q, want equal", p[0], p[1], got[p[0]], got[p[1]])
				}
			}
			for _, p := range tt.differ {
				if got[p[0]] == got[p[1]] {
					t.Errorf("digests of %s and %s are both %q, want different", p[0], p[1], got[p[0]])
				}
			}
		})
	}
}

// Upstream's refactoring.test.ts:395: the property hashes a Context shares between the two directions don't change the digests.
func TestDigestsSharedPropertyHashes(t *testing.T) {
	stacks := makeStacks(t, `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"Prop":"my-bucket"},"Metadata":{"aws:cdk:path":"Stack/Bucket/Resource"}},"Topic":{"Type":"AWS::SNS::Topic","DependsOn":"Bucket","Properties":{"DisplayName":"my-topic","Sub":{"Ref":"Bucket"}}}}}`)
	for _, opposite := range []bool{false, true} {
		uncached := digests(stacks, opposite, propertyHashes{})
		hashes := propertyHashes{}
		digests(stacks, !opposite, hashes)
		if len(hashes) != 2 {
			t.Errorf("the first pass cached %d property hashes, want 2", len(hashes))
		}
		if cached := digests(stacks, opposite, hashes); !slices.Equal(cached, uncached) {
			t.Errorf("opposite %t: digests with shared property hashes = %v, want %v", opposite, cached, uncached)
		}
	}
}

// Upstream's refactoring.test.ts:424: Metadata other than the construct path is part of the digest, and computing it leaves the template as it was.
func TestDigestsOtherMetadata(t *testing.T) {
	makeTemplate := func(assetPath string) string {
		return `{"Resources":{"Q1":{"Type":"AWS::SQS::Queue","Properties":{"Foo":"Bar"},"Metadata":{"aws:cdk:path":"Stack/Q1/Resource","aws:asset:path":"` + assetPath + `"}}}}`
	}
	stacks := makeStacks(t, makeTemplate("asset.1234"))
	d := Digests(stacks, false)["Stack1.Q1"]
	if other := Digests(makeStacks(t, makeTemplate("asset.5678")), false)["Stack1.Q1"]; d == other {
		t.Errorf("digests with different asset paths are both %q", d)
	}
	if got, err := cfntemplate.FormatJSON(stacks[0].Template, ""); err != nil || string(got) != makeTemplate("asset.1234") {
		t.Errorf("template after Digests = %s, %v; want it unchanged", got, err)
	}
	if again := Digests(stacks, false)["Stack1.Q1"]; again != d {
		t.Errorf("second digest = %q, want %q", again, d)
	}
}

// A __proto__ member isn't hashed, at any depth, as upstream's copy of each object loses it, but its references are still dependencies.
func TestDigestsProtoMember(t *testing.T) {
	got := Digests(makeStacks(t, `{"Resources":{"A":{"Type":"T","Properties":{"__proto__":"s","P":1}},"B":{"Type":"T","Properties":{"P":1}}}}`), false)
	if got["Stack1.A"] == "" || got["Stack1.A"] != got["Stack1.B"] {
		t.Errorf("Digests() = %v, want A and B alike", got)
	}
	got = Digests(makeStacks(t, `{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","__proto__":{"x":1},"Metadata":{"__proto__":null},"Properties":{"N":[{"__proto__":{"Ref":"Q"},"P":1}]}},"B":{"Type":"T","Metadata":{},"Properties":{"N":[{"P":1}]}}}}`), false)
	if got["Stack1.A"] == got["Stack1.B"] {
		t.Errorf("Digests() = %v, want A's dependency on Q to count", got)
	}
	g := newGraph(makeStacks(t, `{"Resources":{"Q":{"Type":"Q"},"A":{"Type":"T","Properties":{"__proto__":{"Ref":"Q"}}}}}`))
	if deps := g.outNeighbors("Stack1.A"); !slices.Equal(deps, []string{"Stack1.Q"}) {
		t.Errorf("A depends on %v, want Q", deps)
	}
}

// Where upstream fails with a TypeError, detection reads the template as J.4-D10 reads null: as holding nothing.
func TestDigestsBeyondUpstream(t *testing.T) {
	t.Run("a null resource has no type", func(t *testing.T) {
		got := Digests(makeStacks(t, `{"Resources":{"A":null,"B":{"Type":"T","DependsOn":"A"}}}`), false)
		if got["Stack1.A"] == "" || got["Stack1.B"] == "" {
			t.Errorf("Digests() = %v, want a digest for each resource", got)
		}
	})
	t.Run("a Fn::GetAtt neither a list nor a string names no resource", func(t *testing.T) {
		got := Digests(makeStacks(t, `{"Resources":{"Q":{"Type":"Q"},"R":{"Type":"R"},"A":{"Type":"T","Properties":{"P":{"Fn::GetAtt":5,"Ref":"Q"}}},"B":{"Type":"T","Properties":{"P":{"Fn::GetAtt":null}}},"C":{"Type":"T","Properties":{"P":{"Fn::GetAtt":{"Ref":"R"}}}},"D":{"Type":"T","Properties":{"P":{"Fn::GetAtt":true}}}}}`), false)
		// A's Ref comes first, so it depends on Q; the others depend on nothing, and their properties hash alike.
		if got["Stack1.A"] == got["Stack1.B"] || got["Stack1.B"] != got["Stack1.C"] || got["Stack1.C"] != got["Stack1.D"] {
			t.Errorf("Digests() = %v", got)
		}
		g := newGraph(makeStacks(t, `{"Resources":{"R":{"Type":"R"},"C":{"Type":"T","Properties":{"P":{"Fn::GetAtt":{"Ref":"R"}}}}}}`))
		if deps := g.outNeighbors("Stack1.C"); len(deps) != 0 {
			t.Errorf("C depends on %v, want nothing", deps)
		}
	})
	t.Run("an export's null output", func(t *testing.T) {
		got := Digests(makeStacks(t, `{"Outputs":{"O":null},"Resources":{"A":{"Type":"T"}}}`), false)
		if got["Stack1.A"] == "" {
			t.Errorf("Digests() = %v", got)
		}
	})
	t.Run("sections that aren't objects are empty", func(t *testing.T) {
		for _, text := range []string{`{"Resources":[{"Type":"T"}]}`, `{"Resources":"ab"}`} {
			if got := Digests(makeStacks(t, text), false); len(got) != 0 {
				t.Errorf("Digests(%s) = %v, want none", text, got)
			}
		}
		withOutputs := Digests(makeStacks(t, `{"Outputs":[{"Export":{"Name":"x"},"Value":"v"}],"Resources":{"A":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"x"}}}}}`), false)
		without := Digests(makeStacks(t, `{"Resources":{"A":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"x"}}}}}`), false)
		if withOutputs["Stack1.A"] != without["Stack1.A"] {
			t.Errorf("an import of an output in an array of outputs = %q, want %q, as of no export", withOutputs["Stack1.A"], without["Stack1.A"])
		}
	})
	t.Run("a name only Object.prototype has isn't an export", func(t *testing.T) {
		got := Digests(makeStacks(t, `{"Resources":{"A":{"Type":"T","Properties":{"P":{"Fn::ImportValue":"toString"}}},"B":{"Type":"T","Properties":{"P":null}}}}`), false)
		if got["Stack1.A"] == got["Stack1.B"] {
			t.Errorf("an import of toString hashes as null: %v", got)
		}
	})
}

// goldenDigests is a row of digest.golden.json: the digests upstream gives a set of stacks, in its order, in each direction.
type goldenDigests struct {
	Dir       string      `json:"dir"`
	Files     []string    `json:"files"`
	Hashes    []string    `json:"hashes"`
	Name      string      `json:"name"`
	Names     []string    `json:"names"`
	Templates []string    `json:"templates"`
	Direct    [][2]string `json:"direct"`
	Opposite  [][2]string `json:"opposite"`
}

// The digests agree with upstream's, in upstream's order, on every directory of templates in the fixture corpus and every case in the oracle's table, which runs upstream's own code under Node; regenerate it with digest.mjs (J.8-D4).
func TestDigestsMatchUpstream(t *testing.T) {
	b, err := os.ReadFile("testdata/digest/digest.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Corpus []goldenDigests `json:"corpus"`
		Cases  []goldenDigests `json:"cases"`
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	corpus := fixtures.Templates(t)
	var nonEmpty []string
	for name, b := range corpus {
		if len(b) > 0 {
			nonEmpty = append(nonEmpty, name)
		}
	}
	var listed []string
	changed := false
	for _, row := range golden.Corpus {
		listed = append(listed, row.Files...)
		for i, f := range row.Files {
			sum := sha256.Sum256(corpus[f])
			changed = changed || i >= len(row.Hashes) || hex.EncodeToString(sum[:]) != row.Hashes[i]
		}
	}
	slices.Sort(nonEmpty)
	slices.Sort(listed)
	if changed || !slices.Equal(nonEmpty, listed) {
		t.Fatalf("the oracle's corpus templates differ from the corpus's; regenerate digest.golden.json with digest.mjs")
	}
	check := func(t *testing.T, stacks []*Stack, row goldenDigests) {
		t.Helper()
		for _, dir := range []struct {
			opposite bool
			want     [][2]string
		}{{false, row.Direct}, {true, row.Opposite}} {
			var got [][2]string
			for _, d := range digests(stacks, dir.opposite, propertyHashes{}) {
				got = append(got, [2]string{d.id, d.digest})
			}
			if !slices.Equal(got, dir.want) {
				t.Errorf("opposite %t: digests = %v, want %v", dir.opposite, got, dir.want)
			}
			m := Digests(stacks, dir.opposite)
			if len(m) != len(dir.want) || !maps.EqualFunc(m, toMap(dir.want), func(a, b string) bool { return a == b }) {
				t.Errorf("opposite %t: Digests() = %v, want %v", dir.opposite, m, dir.want)
			}
		}
	}
	for _, row := range golden.Corpus {
		t.Run(row.Dir, func(t *testing.T) {
			var stacks []*Stack
			for i, f := range row.Files {
				stacks = append(stacks, &Stack{Env: testEnv, Name: "Stack" + strconv.Itoa(i+1), Template: template(t, string(corpus[f]))})
			}
			check(t, stacks, row)
		})
	}
	if len(golden.Cases) < 20 {
		t.Fatalf("the oracle has %d cases", len(golden.Cases))
	}
	for _, row := range golden.Cases {
		t.Run(row.Name, func(t *testing.T) {
			var stacks []*Stack
			for i, text := range row.Templates {
				stacks = append(stacks, &Stack{Env: testEnv, Name: row.Names[i], Template: template(t, text)})
			}
			check(t, stacks, row)
		})
	}
}

func toMap(pairs [][2]string) map[string]string {
	m := map[string]string{}
	for _, p := range pairs {
		m[p[0]] = p[1]
	}
	return m
}
