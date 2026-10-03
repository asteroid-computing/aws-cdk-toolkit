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

func TestFormatYAMLRejectsOtherValues(t *testing.T) {
	o := &Object{}
	o.Set("a", 1)
	for _, v := range []any{1, map[string]any{}, []any{struct{}{}}, o} {
		if got, err := FormatYAML(v); err == nil {
			t.Errorf("FormatYAML(%#v) = %s; want an error", v, got)
		}
	}
}

// The expected values are what upstream's deserializeStructure returns, from yaml-cfn.ts run with the yaml package at 1.10.3, as JSON.stringify writes them.
func TestParseYAML(t *testing.T) {
	tests := []struct{ in, want string }{
		// short forms
		{"a: !Ref X\nb: !GetAtt A.B\nc: !GetAtt [A, B]\nd: !Sub \"x-${AWS::Region}\"\ne: !Join [\",\", [a, !Ref B]]\n", `{"a":{"Ref":"X"},"b":{"Fn::GetAtt":"A.B"},"c":{"Fn::GetAtt":["A","B"]},"d":{"Fn::Sub":"x-${AWS::Region}"},"e":{"Fn::Join":[",",["a",{"Ref":"B"}]]}}`},
		{"a: !Sub\n  - '${A}-${B}'\n  - A: !Ref X\n    B: y\n", `{"a":{"Fn::Sub":["${A}-${B}",{"A":{"Ref":"X"},"B":"y"}]}}`},
		{"a: !If [Cond, !Ref A, !Ref \"AWS::NoValue\"]\nb: !Condition C\nc: !GetAZs ''\nd: !GetAZs\ne: !Base64 |\n  #!/bin/bash\n  echo hi\n", `{"a":{"Fn::If":["Cond",{"Ref":"A"},{"Ref":"AWS::NoValue"}]},"b":{"Condition":"C"},"c":{"Fn::GetAZs":""},"d":{"Fn::GetAZs":null},"e":{"Fn::Base64":"#!/bin/bash\necho hi\n"}}`},
		{"a: !Equals [!Ref X, 'y']\nb: !Not [!Equals [1, 2]]\nc: !Select [0, !GetAZs '']\nd: !Split [',', 'a,b']\ne: !FindInMap [M, K, V]\nf: !ImportValue Exp\ng: !Cidr [10.0.0.0/16, 6, 5]\nh: !And [!Condition A, !Condition B]\ni: !Or [!Condition A, !Condition B]\nj: !Transform {Name: X}\n", `{"a":{"Fn::Equals":[{"Ref":"X"},"y"]},"b":{"Fn::Not":[{"Fn::Equals":[1,2]}]},"c":{"Fn::Select":[0,{"Fn::GetAZs":""}]},"d":{"Fn::Split":[",","a,b"]},"e":{"Fn::FindInMap":["M","K","V"]},"f":{"Fn::ImportValue":"Exp"},"g":{"Fn::Cidr":["10.0.0.0/16",6,5]},"h":{"Fn::And":[{"Condition":"A"},{"Condition":"B"}]},"i":{"Fn::Or":[{"Condition":"A"},{"Condition":"B"}]},"j":{"Fn::Transform":{"Name":"X"}}}`},
		// the core schema
		{"a: yes\nb: on\nc: 0777\nd: 0o17\ne: 0x1F\nf: 1e3\ng: .5\nh: 1.\ni: -0\nj: +12\nk: ~\nl: Null\nm: TRUE\nn: .inf\no: -.Inf\np: .NaN\nq: 12345678901234567890\nr: 60:30\ns: 2024-01-01\nt: 1_000\nu: 007\nv: 0b101\nw: '12'\nx: \"true\"\ny: \nz: null\n", `{"a":"yes","b":"on","c":777,"d":15,"e":31,"f":1000,"g":0.5,"h":1,"i":0,"j":12,"k":null,"l":null,"m":true,"n":null,"o":null,"p":null,"q":12345678901234567000,"r":"60:30","s":"2024-01-01","t":"1_000","u":7,"v":"0b101","w":"12","x":"true","y":null,"z":null}`},
		// explicit tags, and the fallback for others
		{"a: !!str 12\nb: !!int '12'\nc: !!int x\nd: !!float 1\ne: !!float 1.5\nf: !!null ''\ng: !!bool true\nh: !Foo 12\ni: !Foo null\nj: !Foo [1]\nk: !Foo {a: 1}\nl: ! 12\nm: !!binary aGk=\n", `{"a":"12","b":12,"c":"x","d":"1","e":1.5,"f":null,"g":true,"h":"12","i":"null","j":[1],"k":{"a":1},"l":"12","m":"aGk="}`},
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
		{"a: 1\na: 2\n", `Map keys must be unique; "a" is repeated`},
		{"~: 1\nnull: 2\n", `Map keys must be unique; "null" is repeated`},
		{"a: 1\n---\nb: 2\n", "multiple documents"},
		{"[a]: 1\n", "a collection can't be a key"},
		{"a: !!str [1]\n", "can't have the tag !!str"},
		{"a: !!seq x\n", "can't have the tag !!seq"},
		{"a: [\n", ""},
		{`a: "\/"`, ""}, // upstream reads it as "/"
		// upstream reads these as the characters they are, where the parser reads line breaks: U+0085 inside double quotes would silently become a space
		{"a: \"x\u0085y\"\n", "U+0085"},
		{"a: x\u2028y\n", "U+2028"},
		{"a: 'x\u2029y'\n", "U+2029"},
	}
	for _, tt := range tests {
		v, err := ParseYAML([]byte(tt.in))
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("ParseYAML(%q) = %v, %v; want an error containing %q", tt.in, v, err, tt.want)
		}
	}
}

// Every fixture template, and the corpus without the strings the parser can't read, read back as the values they were written from.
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
		corpus := withoutYAML11Breaks(readTemplate(t, "testdata/yaml-corpus.template.json")).(*Object)
		r, _ := corpus.Get("Resources")
		res, _ := r.(*Object).Get("R")
		props, _ := res.(*Object).Get("Properties")
		props.(*Object).Delete("octo") // see TestYAMLOctalString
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

// withoutYAML11Breaks returns v without the members and elements holding a string with U+0085, U+2028 or U+2029.
func withoutYAML11Breaks(v any) any {
	held := func(v any) bool {
		s, ok := v.(string)
		return ok && strings.ContainsFunc(s, isYAML11Break)
	}
	switch v := v.(type) {
	case []any:
		var out []any
		for _, e := range v {
			if !held(e) {
				out = append(out, withoutYAML11Breaks(e))
			}
		}
		return out
	case *Object:
		out := &Object{}
		for _, k := range v.Keys() {
			e, _ := v.Get(k)
			if !held(k) && !held(e) {
				out.Set(k, withoutYAML11Breaks(e))
			}
		}
		return out
	}
	return v
}

func readTemplate(t *testing.T, name string) *Object {
	t.Helper()
	o, err := ReadTemplateFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return o
}
