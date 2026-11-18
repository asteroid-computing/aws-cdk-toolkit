// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

// testdata/yaml-corpus.yaml is what the pinned CDK CLI's `cdk synth Corpus` prints for an assembly whose template is testdata/yaml-corpus.template.json, less the newline it adds after the template.
// `./walle compare actions` checks the same corpus against the CLI itself.
func TestFormatYAMLCorpus(t *testing.T) {
	v := readTemplate(t, "testdata/yaml-corpus.template.json")
	want, err := os.ReadFile("testdata/yaml-corpus.yaml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := FormatYAML(v)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("FormatYAML differs from the CDK CLI:\n%s", firstDifference(got, want))
	}
}

// The tests of upstream's yaml.test.ts and serialize.test.ts.
func TestFormatYAMLUpstream(t *testing.T) {
	long := strings.Repeat("Long string is long!", 1024)
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"quote the word ON", `{"notABoolean": "ON"}`, "notABoolean: \"ON\"\n"},
		{"quote number-like strings with a leading 0", `{"leadingZero": "012345"}`, "leadingZero: \"012345\"\n"},
		{"do not quote octal numbers that aren't really octal", `{"leadingZero": "0123456789"}`, "leadingZero: \"0123456789\"\n"},
		{"quoted colons in a list", `{"colons": ["arn", ":", "aws"]}`, "colons:\n  - arn\n  - \":\"\n  - aws\n"},
		{"does not wrap lines", `{"longString": "` + long + `"}`, "longString: " + long + "\n"},
	}
	for _, tt := range tests {
		v, err := ParseJSON([]byte(tt.in))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := FormatYAML(v); err != nil || string(got) != tt.want {
			t.Errorf("%s: FormatYAML = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}

	// validate emission of very long lines
	v, _ := ParseJSON([]byte(`{"Field": " very long line that starts with a space. very long line that starts with a space. start on a new line"}`))
	assertRoundTrip(t, v)
}

// Where the yaml package at 2.9.1 writes what it wrote differently at 1.10.3, from yaml-cfn.ts's serialize.
func TestFormatYAMLV2(t *testing.T) {
	long := strings.Repeat("k", 1025)
	tests := []struct{ in, want string }{
		{`{"a": " line1\nline2"}`, "a: |2-\n   line1\n  line2\n"}, // the indentation indicator before the chomping one
		{`{"a": "\n"}`, "a: |+\n  \n"},                            // only whitespace, as a block
		{`-0`, "-0\n"},                                            // -0 keeps its sign
		{`{"a": [-0]}`, "a:\n  - -0\n"},
		{`{"a": "nO", "b": "oFf", "c": ".iNf"}`, "a: nO\nb: oFf\nc: .iNf\n"}, // the yaml-1.1 tests are case-sensitive
		{`{"k,": 1, "[k]": 2}`, "k,: 1\n\"[k]\": 2\n"},                       // a flow indicator alone doesn't quote a key
		{`{"a": {"x": null, "y": null}}`, "a:\n  x: null\n  \"y\": null\n"},  // no set for all-null values
		{`[{"x": null}]`, "- x: null\n"},
		{`{"---": 1, "n": {"---": 2}}`, "\"---\": 1\n\"n\":\n  ---: 2\n"}, // a top-level key that is a document marker is quoted
		{`{"` + long + `": null}`, "? " + long + "\n: null\n"},            // a long key's null value is written
	}
	for _, tt := range tests {
		v, err := ParseJSON([]byte(tt.in))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := FormatYAML(v); err != nil || string(got) != tt.want {
			t.Errorf("FormatYAML(%.60s) = %q, %v; want %q", tt.in, got, err, tt.want)
		}
	}
}

func TestFormatYAMLRejectsOtherValues(t *testing.T) {
	o := &Object{}
	o.Set("a", 1)
	for _, v := range []any{1, map[string]any{}, []any{struct{}{}}, o} {
		if got, err := FormatYAML(v); err == nil {
			t.Errorf("FormatYAML(%#v) = %s; want an error", v, got)
		}
	}
}

// The expected values are what upstream's deserializeStructure returns, from yaml-cfn.ts run with the yaml package at 2.9.1, as JSON.stringify writes them.
func TestParseYAML(t *testing.T) {
	tests := []struct{ in, want string }{
		// short forms
		{"a: !Ref X\nb: !GetAtt A.B\nc: !GetAtt [A, B]\nd: !Sub \"x-${AWS::Region}\"\ne: !Join [\",\", [a, !Ref B]]\n", `{"a":{"Ref":"X"},"b":{"Fn::GetAtt":"A.B"},"c":{"Fn::GetAtt":["A","B"]},"d":{"Fn::Sub":"x-${AWS::Region}"},"e":{"Fn::Join":[",",["a",{"Ref":"B"}]]}}`},
		{"a: !Sub\n  - '${A}-${B}'\n  - A: !Ref X\n    B: y\n", `{"a":{"Fn::Sub":["${A}-${B}",{"A":{"Ref":"X"},"B":"y"}]}}`},
		{"a: !If [Cond, !Ref A, !Ref \"AWS::NoValue\"]\nb: !Condition C\nc: !GetAZs ''\nd: !GetAZs\ne: !Base64 |\n  #!/bin/bash\n  echo hi\n", `{"a":{"Fn::If":["Cond",{"Ref":"A"},{"Ref":"AWS::NoValue"}]},"b":{"Condition":"C"},"c":{"Fn::GetAZs":""},"d":{"Fn::GetAZs":""},"e":{"Fn::Base64":"#!/bin/bash\necho hi\n"}}`},
		{"a: !Equals [!Ref X, 'y']\nb: !Not [!Equals [1, 2]]\nc: !Select [0, !GetAZs '']\nd: !Split [',', 'a,b']\ne: !FindInMap [M, K, V]\nf: !ImportValue Exp\ng: !Cidr [10.0.0.0/16, 6, 5]\nh: !And [!Condition A, !Condition B]\ni: !Or [!Condition A, !Condition B]\nj: !Transform {Name: X}\n", `{"a":{"Fn::Equals":[{"Ref":"X"},"y"]},"b":{"Fn::Not":[{"Fn::Equals":[1,2]}]},"c":{"Fn::Select":[0,{"Fn::GetAZs":""}]},"d":{"Fn::Split":[",","a,b"]},"e":{"Fn::FindInMap":["M","K","V"]},"f":{"Fn::ImportValue":"Exp"},"g":{"Fn::Cidr":["10.0.0.0/16",6,5]},"h":{"Fn::And":[{"Condition":"A"},{"Condition":"B"}]},"i":{"Fn::Or":[{"Condition":"A"},{"Condition":"B"}]},"j":{"Fn::Transform":{"Name":"X"}}}`},
		// the core schema
		{"a: yes\nb: on\nc: 0777\nd: 0o17\ne: 0x1F\nf: 1e3\ng: .5\nh: 1.\ni: -0\nj: +12\nk: ~\nl: Null\nm: TRUE\nn: .inf\no: -.Inf\np: .NaN\nq: 12345678901234567890\nr: 60:30\ns: 2024-01-01\nt: 1_000\nu: 007\nv: 0b101\nw: '12'\nx: \"true\"\ny: \nz: null\n", `{"a":"yes","b":"on","c":777,"d":15,"e":31,"f":1000,"g":0.5,"h":1,"i":0,"j":12,"k":null,"l":null,"m":true,"n":null,"o":null,"p":null,"q":12345678901234567000,"r":"60:30","s":"2024-01-01","t":"1_000","u":7,"v":"0b101","w":"12","x":"true","y":null,"z":null}`},
		{"a: .iNf\nb: .nAn\nc: -.INF\nd: +.inf\ne: .NAN\nf: .Nan\n", `{"a":".iNf","b":".nAn","c":null,"d":null,"e":null,"f":".Nan"}`},
		// explicit tags, and the fallback for others
		{"a: !!str 12\nb: !!int '12'\nc: !!int x\nd: !!float 1\ne: !!float 1.5\nf: !!null ''\ng: !!bool true\nh: !Foo 12\ni: !Foo null\nj: !Foo [1]\nk: !Foo {a: 1}\nl: ! 12\n", `{"a":"12","b":12,"c":"x","d":"1","e":1.5,"f":null,"g":true,"h":"12","i":"null","j":[1],"k":{"a":1},"l":"12"}`},
		{"a: !!int [1]\nb: !!map x\nc: !!null {a: 1}\nd: !!bool yes\ne: !!float .iNf\nf: !!int 0x1F\ng: !!int 0o17\nh: !!null x\ni: !!str\nj: !!int\nk: !!float 1e3\nl: !!bool\nm: !!null\nn: !!seq {a: 1}\no: !!map [1]\np: !!float .Inf\nr: !!float 7\ns: !!int 1.5\nt: !!str [1]\nu: !!seq x\n", `{"a":[1],"b":"x","c":{"a":1},"d":"yes","e":".iNf","f":31,"g":15,"h":"x","i":"","j":"","k":1000,"l":"","m":null,"n":{"a":1},"o":[1],"p":null,"r":"7","s":"1.5","t":[1],"u":"x"}`},
		{"a: !<tag:yaml.org,2002:str> 12\nb: !<!Ref> x\nc: !!Ref x\nd: !<tag:yaml.org,2002:int> '7'\n", `{"a":"12","b":{"Ref":"x"},"c":"x","d":7}`},
		// a short form on a scalar is the scalar's string, whatever the scalar would be without the tag
		{"a: !Ref 123\nb: !GetAZs\nc: !Ref\nd: !GetAZs \"\"\ne: !Ref true\nf: !Ref null\ng: !Ref ~\nh: !Ref 0x10\ni: !Ref \"12\"\nj: !Ref |\n  x\nk: !Ref 1.5\nl: !Ref 'y'\nm: !Ref >\n  f\n  g\n", `{"a":{"Ref":"123"},"b":{"Fn::GetAZs":""},"c":{"Ref":""},"d":{"Fn::GetAZs":""},"e":{"Ref":"true"},"f":{"Ref":"null"},"g":{"Ref":"~"},"h":{"Ref":"0x10"},"i":{"Ref":"12"},"j":{"Ref":"x\n"},"k":{"Ref":"1.5"},"l":{"Ref":"y"},"m":{"Ref":"f g\n"}}`},
		{"a: !Ref\n  - 1\nb: !Ref [1, !Ref 2]\nc: !GetAtt {}\nd: !Ref []\n", `{"a":{"Ref":[1]},"b":{"Ref":[1,{"Ref":"2"}]},"c":{"Fn::GetAtt":{}},"d":{"Ref":[]}}`},
		{"- !Ref\n- x\n", `[{"Ref":""},"x"]`},
		{"{a: !Ref , b: !Sub}\n", `{"a":{"Ref":""},"b":{"Fn::Sub":""}}`},
		// the escape \/, which go.yaml.in/yaml/v4 rejected before v4.0.0 (F.2-D6)
		{`a: "\/"`, `{"a":"/"}`},
		{"!Ref\n", `{"Ref":""}`},
		{"a: !Ref &q Z\nb: *q\nc: &r !Ref W\nd: *r\n", `{"a":{"Ref":"Z"},"b":{"Ref":"Z"},"c":{"Ref":"W"},"d":{"Ref":"W"}}`},
		// duplicate keys: the first position and the last value
		{"a: 1\nb: 2\na: 3\n", `{"a":3,"b":2}`},
		{"1: a\n'1': b\n1: c\n", `{"1":"c"}`},
		{"~: 1\nnull: 2\n", `{"":2}`},
		{"a: {x: 1}\na: [2]\n", `{"a":[2]}`},
		{"a: &x 1\nb: *x\na: 2\n", `{"a":2,"b":1}`},
		// anchors and aliases
		{"a: &x [1, 2]\nb: *x\nc: &y {k: v}\nd: *y\ne: &s str\nf: *s\n", `{"a":[1,2],"b":[1,2],"c":{"k":"v"},"d":{"k":"v"},"e":"str","f":"str"}`},
		// keys that aren't strings, which differ from the strings they're named by
		{"1: a\n'1': b\n", `{"1":"b"}`},
		{"b: 1\n10: x\n2: y\n1.5: f\ntrue: t\n~: m\n", `{"2":"y","10":"x","b":1,"1.5":"f","true":"t","":"m"}`},
		// empty documents
		{"", `null`},
		{"# just a comment\n", `null`},
		{"---\n", `null`},
		// JSON, as CloudFormation returns a JSON template
		{`{"Resources": {"B": {"Type": "AWS::S3::Bucket", "Properties": {"N": 1.0, "E": "\u00e9\n", "L": [1, 2.50, 1e400]}}}, "10": 1, "2": 2}`, `{"2":2,"10":1,"Resources":{"B":{"Type":"AWS::S3::Bucket","Properties":{"N":1,"E":"é\n","L":[1,2.5,null]}}}}`},
		// block and flow scalars, and escapes
		{"a: >\n  folded\n  text\n\n  para\nb: |+\n  keep\n\nc: |2-\n    indented\nd: \"esc \\x41 \\u00e9 \\t \\N \\_ \\e \\v \\0 \\a \\L \\P\"\ne: 'it''s'\nf: plain\n  continued\ng: \"x\\ \\ny\"\nh: \"line\n\n  \\ second\"\n", "{\"a\":\"folded text\\npara\\n\",\"b\":\"keep\\n\\n\",\"c\":\"  indented\",\"d\":\"esc A é \\t \u0085 \u00a0 \\u001b \\u000b \\u0000 \\u0007 \u2028 \u2029\",\"e\":\"it's\",\"f\":\"plain continued\",\"g\":\"x \\ny\",\"h\":\"line\\n second\"}"},
		// a merge key is an ordinary key in the core schema
		{"<<: {a: 1}\nb: 2\n", `{"<<":{"a":1},"b":2}`},
		{"- 1\n- [a, b]\n- {c: d}\n", `[1,["a","b"],{"c":"d"}]`},
		{"\"\": empty\n? complex\n: v\n", `{"":"empty","complex":"v"}`},
		// U+0085, U+2028 and U+2029 are ordinary characters, in every style, and alongside the escapes for them and a Private Use character
		{"a: \"x\u0085y\"\nb: x\u2028y\nc: 'x\u2029y'\nd: |-\n  x\u2028y\ne: x\u0085y\n\"k\u2028\": v\n", "{\"a\":\"x\u0085y\",\"b\":\"x\u2028y\",\"c\":\"x\u2029y\",\"d\":\"x\u2028y\",\"e\":\"x\u0085y\",\"k\u2028\":\"v\"}"},
		{"a: \"\\L\u2028\\N\u0085\ue000\"\n", "{\"a\":\"\u2028\u2028\u0085\u0085\ue000\"}"},
	}
	for _, tt := range tests {
		v, err := ParseYAML([]byte(tt.in))
		if err != nil {
			t.Errorf("ParseYAML(%q): %v", tt.in, err)
			continue
		}
		if got, err := FormatJSON(v, ""); err != nil || string(got) != tt.want {
			t.Errorf("ParseYAML(%q) = %s, %v; want\n%s", tt.in, got, err, tt.want)
		}
	}
}

func TestParseYAMLErrors(t *testing.T) {
	tests := []struct{ in, want string }{
		{"a: 1\n---\nb: 2\n", "multiple documents"},
		{"[a]: 1\n", "a collection can't be a key"}, // upstream reads it as "[ a ]"
		{"a: [\n", ""},
	}
	for _, tt := range tests {
		v, err := ParseYAML([]byte(tt.in))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParseYAML(%q) = %v, %v; want an error containing %q", tt.in, v, err, tt.want)
		}
	}
}

// The tests of upstream's yaml.test.ts for reading, which CloudFormation's own reading of duplicate keys motivates: it takes the last value, in JSON and in YAML.
func TestParseYAMLUpstream(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"JSON: duplicate keys: the last value is accepted", `{"A":{"P":"Delete","P":"Retain"}}`, `{"A":{"P":"Retain"}}`},
		{"JSON: duplicate keys in a multi-line template with a UTF-8 BOM and leading whitespace", "\uFEFF  \n{\n  \"Resources\": {\n    \"Queue\": {\n      \"Type\": \"AWS::SQS::Queue\",\n      \"UpdateReplacePolicy\": \"Delete\",\n      \"UpdateReplacePolicy\": \"Retain\"\n    }\n  }\n}\n", `{"Resources":{"Queue":{"Type":"AWS::SQS::Queue","UpdateReplacePolicy":"Retain"}}}`},
		{"JSON: regular JSON is unchanged", "{\n  \"Resources\": {\n    \"Bucket\": {\n      \"Type\": \"AWS::S3::Bucket\",\n      \"Properties\": {\n        \"Size\": 12,\n        \"On\": true,\n        \"Nothing\": null\n      }\n    }\n  }\n}", `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"Size":12,"On":true,"Nothing":null}}}}`},
		{"YAML: block YAML is unchanged", "Resources:\n  Bucket:\n    Type: AWS::S3::Bucket\n", `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket"}}}`},
		{"YAML: short-form intrinsics are unchanged", "Resources:\n  Bucket:\n    Type: AWS::S3::Bucket\n    Properties:\n      BucketName: !Sub \"${AWS::StackName}-bucket\"\n      Tags:\n        - Key: ref\n          Value: !Ref Other\n        - Key: att\n          Value: !GetAtt Other.Arn", `{"Resources":{"Bucket":{"Type":"AWS::S3::Bucket","Properties":{"BucketName":{"Fn::Sub":"${AWS::StackName}-bucket"},"Tags":[{"Key":"ref","Value":{"Ref":"Other"}},{"Key":"att","Value":{"Fn::GetAtt":"Other.Arn"}}]}}}}`},
		{"YAML: short-form intrinsics on sequences and maps, including nesting", "A: !Join [\"\", [!Ref X, \"-\", !GetAtt Y.Arn]]\nB: !If\n  - Cond\n  - !Sub \"${Z}\"\n  - !Ref AWS::NoValue\nC: !Transform { Name: Foo, Parameters: { P: !Ref Q } }\nD: !Ref \"123\"", `{"A":{"Fn::Join":["",[{"Ref":"X"},"-",{"Fn::GetAtt":"Y.Arn"}]]},"B":{"Fn::If":["Cond",{"Fn::Sub":"${Z}"},{"Ref":"AWS::NoValue"}]},"C":{"Fn::Transform":{"Name":"Foo","Parameters":{"P":{"Ref":"Q"}}}},"D":{"Ref":"123"}}`},
		{"YAML: collection-form intrinsics directly wrapping other short-form tags", "A: !Select [0, !GetAZs \"\"]\nB: !Not [!Equals [!Ref Env, prod]]\nC: !Or [!Condition IsProd, !And [!Condition IsUs, !Not [!Condition IsTest]]]\nD: !Transform { Name: Foo, Parameters: { L: !Split [\",\", !ImportValue Bar] } }", `{"A":{"Fn::Select":[0,{"Fn::GetAZs":""}]},"B":{"Fn::Not":[{"Fn::Equals":[{"Ref":"Env"},"prod"]}]},"C":{"Fn::Or":[{"Condition":"IsProd"},{"Fn::And":[{"Condition":"IsUs"},{"Fn::Not":[{"Condition":"IsTest"}]}]}]},"D":{"Fn::Transform":{"Name":"Foo","Parameters":{"L":{"Fn::Split":[",",{"Fn::ImportValue":"Bar"}]}}}}}`},
		{"YAML: duplicate keys: the last value is accepted", "A:\n  P: Delete\n  P: Retain\n", `{"A":{"P":"Retain"}}`},
		// and a BOM before YAML
		{"YAML: a UTF-8 BOM", "\uFEFFa: 1\n", `{"a":1}`},
	}
	for _, tt := range tests {
		v, err := ParseYAML([]byte(tt.in))
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if got, err := FormatJSON(v, ""); err != nil || string(got) != tt.want {
			t.Errorf("%s: ParseYAML = %s, %v; want\n%s", tt.name, got, err, tt.want)
		}
	}
}

// The yaml package at 2.9.1 resolves some yaml-1.1 tags under the core schema too, to values that are not template values.
// Upstream reads this as {"a":{"type":"Buffer","data":[104,105]},"b":"2024-01-01T00:00:00.000Z","c":{},"d":{},"e":[{"1":null},{"2":null}]} to JSON.stringify, with no member f, which !!merge drops; ParseYAML treats the tags as it does any tag it doesn't know.
func TestParseYAMLYAML11Tags(t *testing.T) {
	in := "a: !!binary aGk=\nb: !!timestamp 2024-01-01\nc: !!set {x: null}\nd: !!omap [{x: 1}]\ne: !!pairs [1, 2]\nf: !!merge <<\n"
	want := `{"a":"aGk=","b":"2024-01-01","c":{"x":null},"d":[{"x":1}],"e":[1,2],"f":"<<"}`
	v, err := ParseYAML([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FormatJSON(v, ""); err != nil || string(got) != want {
		t.Errorf("ParseYAML = %s, %v; want\n%s", got, err, want)
	}
}

// Every fixture template, and the corpus, read back as the values they were written from.
func TestYAMLRoundTrip(t *testing.T) {
	for name, b := range fixtures.Templates(t) {
		if len(b) == 0 {
			continue
		}
		v, err := ParseJSON(b)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		t.Run(name, func(t *testing.T) { assertRoundTrip(t, v) })
	}
	t.Run("corpus", func(t *testing.T) {
		corpus := readTemplate(t, "testdata/yaml-corpus.template.json")
		r, _ := corpus.Get("Resources")
		res, _ := r.(*Object).Get("R")
		props, _ := res.(*Object).Get("Properties")
		props.(*Object).Delete("octo") // see TestYAMLOctalString
		multi, _ := corpus.Get("Multi")
		for _, k := range []string{"sp_nl", "nl_sp_nl"} {
			multi.(*Object).Delete(k) // see TestYAMLBlankLines
		}
		assertRoundTrip(t, corpus)
	})
}

// Upstream writes YAML with the yaml-1.1 schema, which has no 0o octal form, so the string "0o17" is written plain; it reads YAML with the core schema, which has one, so it reads 0o17 back as 15.
// The toolkit does as upstream does, both ways.
func TestYAMLOctalString(t *testing.T) {
	o := &Object{}
	o.Set("a", "0o17")
	y, err := FormatYAML(o)
	if err != nil || string(y) != "a: 0o17\n" {
		t.Fatalf("FormatYAML = %q, %v", y, err)
	}
	back, err := ParseYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := back.(*Object).Get("a"); got != 15.0 {
		t.Errorf("ParseYAML(%q) read a as %#v; want 15", y, got)
	}
}

// The yaml package at 2.9.1 writes a string of only newlines and spaces as a block literal, whose lines of only spaces it reads back as empty lines, so the spaces are lost.
// The toolkit does as upstream does, both ways.
func TestYAMLBlankLines(t *testing.T) {
	for in, want := range map[string]string{" \n": "\n", "\n \n": "\n\n"} {
		o := &Object{}
		o.Set("a", in)
		y, err := FormatYAML(o)
		if err != nil {
			t.Fatal(err)
		}
		back, err := ParseYAML(y)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := back.(*Object).Get("a"); got != want {
			t.Errorf("%q, written as %q, read back as %q; want %q", in, y, got, want)
		}
	}
}

// A block literal without an indentation indicator whose first line with content starts with a tab after its indentation, which upstream's writer, and FormatYAML, write for a string such as "\t\n" or "\tx\ny", reads as upstream reads it (F.2-D7); go.yaml.in/yaml/v4 rejected it before v4.0.0.
func TestParseYAMLTabIndentation(t *testing.T) {
	tests := []struct{ in, want string }{
		{"a: |+\n  \t\n", "\t\n"},
		{"a: |-\n  \tx\n  y\n", "\tx\ny"},
		{"a: |-\n  \n  \ta\n", "\n\ta"},
	}
	for _, tt := range tests {
		v, err := ParseYAML([]byte(tt.in))
		if err != nil {
			t.Errorf("ParseYAML(%q): %v", tt.in, err)
			continue
		}
		if got, _ := v.(*Object).Get("a"); got != tt.want {
			t.Errorf("ParseYAML(%q) read a as %q; want %q", tt.in, got, tt.want)
		}
	}
}

// assertRoundTrip checks that v, written as YAML and read back, is unchanged.
func assertRoundTrip(t *testing.T, v any) {
	t.Helper()
	y, err := FormatYAML(v)
	if err != nil {
		t.Fatal(err)
	}
	back, err := ParseYAML(y)
	if err != nil {
		t.Fatalf("reading back:\n%s\n%v", y, err)
	}
	want, _ := FormatJSON(v, "")
	if got, _ := FormatJSON(back, ""); !bytes.Equal(got, want) {
		t.Errorf("round trip differs:\n%s", firstDifference(got, want))
	}
}

func readTemplate(t *testing.T, name string) *Object {
	t.Helper()
	o, err := ReadTemplateFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return o
}
