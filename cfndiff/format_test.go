// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"encoding/json/v2"
	"errors"
	"flag"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite the golden files from the current output")

// formatCase is a golden case's options.json: how its two templates are diffed and the diff written.
type formatCase struct {
	Paths        map[string]string `json:"paths"`
	ContextLines int               `json:"contextLines"`
	Color        bool              `json:"color"`
	Security     bool              `json:"security"` // write with FormatSecurity rather than Format
	Import       bool              `json:"import"`
	Moves        map[string]Move   `json:"moves"` // set on the diff's resources, as J.8 will
}

// runFormatCase diffs a golden case's old.json and new.json and writes the diff as its options say, followed by the error, if any, on a line of its own.
func runFormatCase(t *testing.T, dir string) string {
	t.Helper()
	var c formatCase
	switch b, err := os.ReadFile(filepath.Join(dir, "options.json")); {
	case err == nil:
		if err := json.Unmarshal(b, &c, json.RejectUnknownMembers(true)); err != nil {
			t.Fatalf("options.json: %v", err)
		}
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatal(err)
	}
	read := func(name string) *Object {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return template(t, string(b))
	}
	d := diffTemplates(t, read("old.json"), read("new.json"), Options{Import: c.Import})
	for id, m := range c.Moves {
		r, ok := d.Resources.Get(id)
		if !ok {
			t.Fatalf("no resource %s to move", id)
		}
		r.Move = &m
	}
	write := Format
	if c.Security {
		write = FormatSecurity
	}
	var b strings.Builder
	if err := write(&b, d, FormatOptions{Paths: c.Paths, ContextLines: c.ContextLines, Color: c.Color}); err != nil {
		b.WriteString("--- error: " + err.Error() + "\n")
	}
	return b.String()
}

// fixedGoldens are the golden cases whose text isn't upstream's rendering because they show an upstream defect this package fixes, with the decision each pins.
// Every other case differs from upstream's rendering only by the departures the package documentation lists (J.5-D3, J.5-D4, J.5-D5, J.5-D8).
var fixedGoldens = map[string]string{
	"d6-null-leaf":          "J.5-D6: null is written null, where upstream writes undefined",
	"d6-null-to-object":     "J.5-D6: null against an object is compared as JSON, where upstream's render fails",
	"d6-walks-keys":         "J.5-D6: booleans show their values and an object against a list is compared as JSON, where upstream shows no values and walks the list's indexes",
	"sso-conditional-list":  "J.4-D10: a list cell that isn't a list is written as its text, where upstream's printing fails",
	"security-tables-color": "J.5-D9: rows are coloured after sorting, where upstream puts every removal first",
	"color":                 "J.5-D9: rows are coloured after sorting, where upstream puts every removal first",
}

// TestFormatGolden writes each case in testdata/format and compares the text with the case's want.golden (EJ-6).
// Run `go test ./cfndiff -run TestFormatGolden -update` to rewrite the golden files after an intended change, then review the diff.
func TestFormatGolden(t *testing.T) {
	dirs, err := filepath.Glob("testdata/format/*")
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no cases in testdata/format: %v", err)
	}
	for name := range fixedGoldens {
		if !slices.Contains(dirs, filepath.Join("testdata/format", name)) {
			t.Errorf("fixedGoldens names %s, which isn't a case in testdata/format", name)
		}
	}
	for _, dir := range dirs {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			got := runFormatCase(t, dir)
			golden := filepath.Join(dir, "want.golden")
			if *update {
				if err := os.WriteFile(golden, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
				return
			}
			want, err := os.ReadFile(golden)
			if err != nil {
				t.Fatalf("%v (run with -update to create it)", err)
			}
			if got != string(want) {
				t.Errorf("output differs from %s\ngot:\n%s\nwant:\n%s", golden, got, want)
			}
		})
	}
}

// The security tables with colour on are the tables with colour off, coloured: the same rows in the same order, with the same rules between them (J.5-D9).
// Upstream's differ, every removal first and a rule between the two rows of a resource.
func TestSecurityTablesColourMatchesPlain(t *testing.T) {
	colored := runFormatCase(t, "testdata/format/security-tables-color")
	if !strings.Contains(colored, "\x1b[") {
		t.Fatal("the colour case has no colour")
	}
	if got, want := plainText(colored), runFormatCase(t, "testdata/format/security-tables"); got != want {
		t.Errorf("the colour case without its colour differs from the plain case\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// formatText returns Format's text for the diff of two templates written as JSON, failing the test if Format fails.
func formatText(t *testing.T, current, new string, opts FormatOptions) string {
	t.Helper()
	var b strings.Builder
	if err := Format(&b, fullDiff(t, current, new), opts); err != nil {
		t.Fatalf("Format: %v", err)
	}
	return b.String()
}

// errWriter fails every write after the first n.
type errWriter struct{ n int }

var errWrite = errors.New("write failed")

func (w *errWriter) Write(p []byte) (int, error) {
	if w.n == 0 {
		return 0, errWrite
	}
	w.n--
	return len(p), nil
}

// Format and FormatSecurity return the writer's first error and write nothing after it.
func TestFormatWriteError(t *testing.T) {
	d := fullDiff(t, templateOf(), templateOf("Q", cfnResource("AWS::SQS::Queue", `{}`), "P", queuePolicy("Q", `{"Effect": "Allow", "Action": "sqs:*", "Resource": "*", "Principal": "*"}`)))
	for name, write := range map[string]func(*errWriter) error{
		"Format":         func(w *errWriter) error { return Format(w, d, FormatOptions{}) },
		"FormatSecurity": func(w *errWriter) error { return FormatSecurity(w, d, FormatOptions{}) },
	} {
		w := &errWriter{n: 1}
		if err := write(w); !errors.Is(err, errWrite) {
			t.Errorf("%s = %v, want the writer's error", name, err)
		}
	}
}

// A value that isn't a template value, which only a diff built by hand can hold, fails the render with the first such value's error.
func TestFormatNonTemplateValue(t *testing.T) {
	d := fullDiff(t, `{"Outputs": {"O": {"Value": "x"}}}`, `{"Outputs": {"O": {"Value": "y"}}}`)
	o, _ := d.Outputs.Get("O")
	o.Old, o.New = map[string]any{"Value": "x"}, []int{1}
	var b strings.Builder
	if err := Format(&b, d, FormatOptions{}); err == nil || err.Error() != "map[string]interface {} is not a template value" {
		t.Errorf("Format = %v, want the old value's error", err)
	}
}

// The Template section appears when any of its three entries is set, and shows those that differ.
func TestFormatTemplateSection(t *testing.T) {
	if got, want := formatText(t, `{"AWSTemplateFormatVersion": "2010-09-09"}`, `{}`, FormatOptions{}), "Template\n[-] AWSTemplateFormatVersion AWSTemplateFormatVersion: 2010-09-09\n\n"; got != want {
		t.Errorf("version only:\ngot  %q\nwant %q", got, want)
	}
	d := fullDiff(t, `{"Description": "a"}`, `{"Description": "b"}`)
	d.Description.Different = false
	var b strings.Builder
	if err := Format(&b, d, FormatOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := "Template\n\n"; b.String() != want {
		t.Errorf("description not different: got %q, want %q", b.String(), want)
	}
}

// A simple entry's name is written with its construct path, as a resource's is, as upstream's formatLogicalId does for every entry.
func TestFormatEntryPath(t *testing.T) {
	got := formatText(t, `{}`, `{"Outputs": {"Url": {"Value": "x"}}}`, FormatOptions{Paths: map[string]string{"Url": "Stack/Site/Url"}})
	if want := "Outputs\n[+] Output Site/Url Url: {\"Value\":\"x\"}\n\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// Only an update shows a tree of its changes, as upstream's formatResourceDifference decides, even when a diff built by hand gives an addition changed properties.
func TestFormatTreeOnlyForUpdates(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("Q", cfnResource("AWS::SQS::Queue", `{"QueueName": "q"}`)))
	r, _ := d.Resources.Get("Q")
	r.Properties.Set("QueueName", newDifference(nil, false, "q", true))
	var b strings.Builder
	if err := Format(&b, d, FormatOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := "Resources\n[+] AWS::SQS::Queue Q\n\n"; b.String() != want {
		t.Errorf("got %q, want %q", b.String(), want)
	}
}

// The impact words, in their styles.
func TestImpactWords(t *testing.T) {
	f := &formatter{color: true}
	for impact, want := range map[ResourceImpact]string{
		MayReplace:  "\x1b[3m\x1b[33mmay be replaced\x1b[39m\x1b[23m",
		WillReplace: "\x1b[3m\x1b[1m\x1b[31mreplace\x1b[39m\x1b[22m\x1b[23m",
		WillDestroy: "\x1b[3m\x1b[1m\x1b[31mdestroy\x1b[39m\x1b[22m\x1b[23m",
		WillOrphan:  "\x1b[3m\x1b[33morphan\x1b[39m\x1b[23m",
		WillImport:  "\x1b[3m\x1b[34mimport\x1b[39m\x1b[23m",
		WillUpdate:  "",
		WillCreate:  "",
		NoChange:    "",
	} {
		if got := f.impact(impact); got != want {
			t.Errorf("impact(%s) = %q, want %q", impact, got, want)
		}
	}
}

// J.5-D6: walksKeys walks the keys only of two objects, neither a list nor null; upstream's walks two values of the same JavaScript type unless the old one is a list, a string or a number, so it walks booleans, null against an object, and an object against a list.
func TestWalksKeys(t *testing.T) {
	obj, list := &Object{}, []any{}
	for _, tt := range []struct {
		name   string
		old    any
		hasOld bool
		new    any
		hasNew bool
		want   bool
	}{
		{"two objects", obj, true, obj, true, true},
		// Upstream walks the next four.
		{"two booleans", true, true, false, true, false},
		{"null and object", nil, true, obj, true, false},
		{"object and null", obj, true, nil, true, false},
		{"object and list", obj, true, list, true, false},
		{"list and object", list, true, obj, true, false},
		{"two lists", list, true, list, true, false},
		{"two strings", "a", true, "b", true, false},
		{"two numbers", 1.0, true, 2.0, true, false},
		{"string and number", "1", true, 2.0, true, false},
		{"boolean and object", true, true, obj, true, false},
		{"missing and object", nil, false, obj, true, false},
		{"object and missing", obj, true, nil, false, false},
	} {
		if got := walksKeys(tt.old, tt.hasOld, tt.new, tt.hasNew); got != tt.want {
			t.Errorf("%s: walksKeys = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// J.5-D6: a changed boolean shows its two values, at the top of a property and nested in one, and null against an object, either way round, is compared as JSON, line by line.
// Upstream shows the boolean's name and no values, and fails the render on null against an object after what came before it is written.
func TestFormatObjectDiff(t *testing.T) {
	got := formatText(t,
		templateOf("B", cfnResource("AWS::S3::Bucket", `{"ObjectLockEnabled": true, "VersioningConfiguration": {"MfaDelete": false}}`)),
		templateOf("B", cfnResource("AWS::S3::Bucket", `{"ObjectLockEnabled": false, "VersioningConfiguration": {"MfaDelete": true}}`)), FormatOptions{})
	if want := "Resources\n[~] AWS::S3::Bucket B replace\n ├─ [~] ObjectLockEnabled (requires replacement)\n │   ├─ [-] true\n │   └─ [+] false\n └─ [~] VersioningConfiguration\n     └─ [~] .MfaDelete:\n         ├─ [-] false\n         └─ [+] true\n\n"; got != want {
		t.Errorf("boolean changes:\ngot  %q\nwant %q", got, want)
	}
	for _, tt := range []struct{ old, new, want string }{
		{`{"IndexDocument": "i"}`, `null`, "Resources\n[~] AWS::S3::Bucket B\n └─ [~] WebsiteConfiguration\n     └─ @@ -1,3 +1,1 @@\n        [-] {\n        [-]   \"IndexDocument\": \"i\"\n        [-] }\n        [+] null\n\n"},
		{`null`, `{"IndexDocument": "i"}`, "Resources\n[~] AWS::S3::Bucket B\n └─ [~] WebsiteConfiguration\n     └─ @@ -1,1 +1,3 @@\n        [-] null\n        [+] {\n        [+]   \"IndexDocument\": \"i\"\n        [+] }\n\n"},
		// Null against a value that isn't a list or an object is compared as JSON, as upstream's typeof makes it, and as before the fix.
		{`null`, `"x"`, "Resources\n[~] AWS::S3::Bucket B\n └─ [~] WebsiteConfiguration\n     └─ @@ -1,1 +1,1 @@\n        [-] null\n        [+] \"x\"\n\n"},
	} {
		d := fullDiff(t, templateOf("B", cfnResource("AWS::S3::Bucket", `{"WebsiteConfiguration": `+tt.old+`}`)), templateOf("B", cfnResource("AWS::S3::Bucket", `{"WebsiteConfiguration": `+tt.new+`}`)))
		var b strings.Builder
		if err := Format(&b, d, FormatOptions{}); err != nil {
			t.Errorf("%s to %s: %v", tt.old, tt.new, err)
		}
		if b.String() != tt.want {
			t.Errorf("%s to %s:\ngot  %q\nwant %q", tt.old, tt.new, b.String(), tt.want)
		}
	}
}

// J.5-D6: formatValue writes a missing value as undefined and null as null, and other values as upstream's formatValue does; upstream writes null as undefined too.
func TestFormatValue(t *testing.T) {
	f := &formatter{}
	for _, tt := range []struct {
		v    any
		has  bool
		want string
	}{
		{nil, false, "undefined"},
		{nil, true, "null"},
		{"text", true, "text"},
		{1.5, true, "1.5"},
		{false, true, "false"},
		{[]any{"a", nil}, true, `["a",null]`},
	} {
		if got := f.formatValue(tt.v, tt.has, red); got != tt.want {
			t.Errorf("formatValue(%#v, %t) = %q, want %q", tt.v, tt.has, got, tt.want)
		}
	}
	if got, want := (&formatter{color: true}).formatValue("x", true, red), "\x1b[31mx\x1b[39m"; got != want {
		t.Errorf("coloured formatValue = %q, want %q", got, want)
	}
	if got, want := (&formatter{color: true}).formatValue(nil, true, red), "\x1b[31mnull\x1b[39m"; got != want {
		t.Errorf("coloured formatValue(null) = %q, want %q", got, want)
	}
	if got := (&formatter{color: true}).formatValue(nil, false, red); got != "undefined" {
		t.Errorf("coloured formatValue(missing) = %q, want undefined without colour", got)
	}
}

// J.5-D7: the paths shown are the caller's, and, for each resource the caller gives none for, changed or not, the aws:cdk:path in its old metadata, then its new; upstream reads the changed resources' alone.
func TestConstructPaths(t *testing.T) {
	queue := func(path string) string {
		return `{"Type": "AWS::SQS::Queue", "Metadata": {"aws:cdk:path": "` + path + `"}}`
	}
	d := fullDiff(t,
		templateOf("Q", queue("Stack/Old/Resource"), "Same", queue("Stack/Same/Resource"), "Gone", queue("Stack/Gone/Resource"), "None", `{"Type": "AWS::SQS::Queue", "Metadata": {"aws:cdk:path": 5}}`),
		templateOf("Q", queue("Stack/New/Resource"), "Same", queue("Stack/Same/Resource"), "Added", queue("Stack/Added/Resource"), "None", `{"Type": "AWS::SQS::Queue", "Metadata": {"aws:cdk:path": ""}}`),
	)
	given := map[string]string{"X": "Stack/X", "Same": "Stack/Given"}
	got := constructPaths(given, d)
	want := map[string]string{"X": "Stack/X", "Same": "Stack/Given", "Q": "Stack/Old/Resource", "Gone": "Stack/Gone/Resource", "Added": "Stack/Added/Resource"}
	if !maps.Equal(got, want) {
		t.Errorf("constructPaths = %v, want %v", got, want)
	}
	if len(given) != 2 {
		t.Errorf("constructPaths changed the caller's paths: %v", given)
	}
	if got := constructPaths(nil, d); got["Same"] != "Stack/Same/Resource" {
		t.Errorf("constructPaths(nil) = %v, want the metadata's paths", got)
	}
	var b strings.Builder
	if err := Format(&b, d, FormatOptions{}); err != nil {
		t.Fatal(err)
	}
	if want := "[+] AWS::SQS::Queue Stack/Added Added\n"; !strings.Contains(b.String(), want) {
		t.Errorf("Format wrote %q, want the line %q", b.String(), want)
	}
	b.Reset()
	if err := Format(&b, d, FormatOptions{Paths: map[string]string{"Added": "Stack/Given/Resource"}}); err != nil {
		t.Fatal(err)
	}
	if want := "[+] AWS::SQS::Queue Stack/Given Added\n"; !strings.Contains(b.String(), want) {
		t.Errorf("Format with Paths wrote %q, want the line %q", b.String(), want)
	}
}

// The tests of upstream's format-resource-reference.test.ts.

func TestReferencePath(t *testing.T) {
	for in, want := range map[string]string{
		"/MyStack/MyBucket/Resource": "MyStack/MyBucket",
		"/MyStack/MyTopic/Default":   "MyStack/MyTopic",
		"MyStack/MyBucket/Resource":  "MyStack/MyBucket",
		"/MyStack/Resource":          "MyStack/Resource",
		"/MyStack/MyBucket/Policy":   "MyStack/MyBucket/Policy",
		"/MyStack/Resource/Default":  "MyStack/Resource",
		"Single":                     "Single",
		"":                           "",
	} {
		if got := referencePath(in); got != want {
			t.Errorf("referencePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResourceLines(t *testing.T) {
	bucket, queue, topic := `{"Type": "AWS::S3::Bucket"}`, `{"Type": "AWS::SQS::Queue"}`, `{"Type": "AWS::SNS::Topic"}`
	got := formatText(t, `{}`, templateOf("Bucket", bucket, "Queue", queue, "Topic", topic, "Direct", bucket, "None", bucket), FormatOptions{Paths: map[string]string{
		"Bucket": "/MyStack/MyBucket/Resource",
		"Queue":  "MyStack/MyConstruct/Queue/Default",
		"Topic":  "MyStack/MyTopic",
		"Direct": "MyStack/Resource",
	}})
	for _, want := range []string{
		"[+] AWS::S3::Bucket MyStack/MyBucket Bucket\n",
		"[+] AWS::SQS::Queue MyStack/MyConstruct/Queue Queue\n",
		"[+] AWS::SNS::Topic MyStack/MyTopic Topic\n",
		"[+] AWS::S3::Bucket MyStack/Resource Direct\n",
		"[+] AWS::S3::Bucket None\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("Format wrote %q, want the line %q", got, want)
		}
	}
}

// securityRows returns the cells of the rows FormatSecurity writes, without the table's headers.
func securityRows(t *testing.T, old, new string, opts FormatOptions) [][]string {
	t.Helper()
	var b strings.Builder
	if err := FormatSecurity(&b, fullDiff(t, old, new), opts); err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for line := range strings.Lines(b.String()) {
		cells := strings.Split(strings.TrimSpace(line), "│")
		if len(cells) < 3 {
			continue
		}
		cells = cells[1 : len(cells)-1]
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		if cells[0] == "+" || cells[0] == "-" {
			rows = append(rows, cells)
		} else if cells[1] != "" && cells[len(cells)-1] != "Defined in" {
			t.Errorf("header = %q, want Defined in last", cells)
		}
	}
	return rows
}

func TestSecurityTablesShowSources(t *testing.T) {
	document := func(action string) string {
		return `{"Version": "2012-10-17", "Statement": [{"Effect": "Allow", "Action": "` + action + `", "Resource": "*", "Principal": {"AWS": "arn:aws:iam::123456789012:root"}}]}`
	}
	role := func(action, managed string) string {
		return cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": `+document("sts:AssumeRole")+`, "Policies": [{"PolicyName": "Inline", "PolicyDocument": `+document(action)+`}], "ManagedPolicyArns": [`+managed+`]}`)
	}
	sources := func(rows [][]string) []string {
		var out []string
		for _, r := range rows {
			out = append(out, r[0]+r[len(r)-1])
		}
		slices.Sort(out)
		return out
	}
	t.Run("show the construct path of the resource that defines each change", func(t *testing.T) {
		group := cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [{"IpProtocol": "tcp", "FromPort": 22, "ToPort": 22, "CidrIp": "0.0.0.0/0"}]}`)
		opts := FormatOptions{Paths: map[string]string{"Role": "/MyStack/MyFunction/ServiceRole/Resource", "Group": "MyStack/MyGroup/Resource"}}
		rows := securityRows(t, templateOf("Role", role("s3:GetObject", "")), templateOf("Role", role("s3:*", `"arn:aws:iam::aws:policy/ReadOnlyAccess"`), "Group", group), opts)
		want := []string{"+MyStack/MyFunction/ServiceRole", "+MyStack/MyFunction/ServiceRole", "+MyStack/MyGroup", "-MyStack/MyFunction/ServiceRole"}
		if got := sources(rows); !slices.Equal(got, want) {
			t.Errorf("sources = %q, want %q", got, want)
		}
	})
	t.Run("show the logical ID without a construct path", func(t *testing.T) {
		rows := securityRows(t, templateOf("Role", role("s3:GetObject", "")), templateOf("Role", role("s3:*", "")), FormatOptions{})
		if got, want := sources(rows), []string{"+Role", "-Role"}; !slices.Equal(got, want) {
			t.Errorf("sources = %q, want %q", got, want)
		}
	})
	withPath := func(typ, properties, path string) string {
		return `{"Type": "` + typ + `", "Properties": ` + properties + `, "Metadata": {"aws:cdk:path": "` + path + `"}}`
	}
	for name, resource := range map[string][2]string{
		"an IAM policy":                 {"AWS::IAM::Policy", `{"PolicyName": "p", "Roles": ["r"], "PolicyDocument": ` + document("s3:*") + `}`},
		"a bucket policy":               {"AWS::S3::BucketPolicy", `{"Bucket": "b", "PolicyDocument": ` + document("s3:GetObject") + `}`},
		"a Lambda permission":           {"AWS::Lambda::Permission", `{"FunctionName": "f", "Action": "lambda:InvokeFunction", "Principal": "s3.amazonaws.com"}`},
		"a security group ingress rule": {"AWS::EC2::SecurityGroupIngress", `{"GroupId": "sg-1", "IpProtocol": "tcp", "FromPort": 22, "ToPort": 22, "CidrIp": "0.0.0.0/0"}`},
		"a security group egress rule":  {"AWS::EC2::SecurityGroupEgress", `{"GroupId": "sg-1", "IpProtocol": "tcp", "FromPort": 22, "ToPort": 22, "CidrIp": "0.0.0.0/0"}`},
	} {
		t.Run(name+" that is added or removed", func(t *testing.T) {
			with := templateOf("Thing", withPath(resource[0], resource[1], "MyStack/MyConstruct/Thing/Resource"))
			if got, want := sources(securityRows(t, templateOf(), with, FormatOptions{})), []string{"+MyStack/MyConstruct/Thing"}; !slices.Equal(got, want) {
				t.Errorf("added: sources = %q, want %q", got, want)
			}
			if got, want := sources(securityRows(t, with, templateOf(), FormatOptions{})), []string{"-MyStack/MyConstruct/Thing"}; !slices.Equal(got, want) {
				t.Errorf("removed: sources = %q, want %q", got, want)
			}
		})
	}
	t.Run("the same statement defined by two resources", func(t *testing.T) {
		policy := `{"Bucket": "b", "PolicyDocument": ` + document("s3:GetObject") + `}`
		rows := securityRows(t, templateOf(), templateOf("A", withPath("AWS::S3::BucketPolicy", policy, "MyStack/A/Resource"), "B", withPath("AWS::S3::BucketPolicy", policy, "MyStack/B/Resource")), FormatOptions{})
		if got, want := sources(rows), []string{"+MyStack/A", "+MyStack/B"}; !slices.Equal(got, want) {
			t.Errorf("sources = %q, want %q", got, want)
		}
	})
}

// J.5-D9: with colour, the rows are coloured by their mark and kept in the order J.4 sorted them on their plain text, so additions and removals interleave as they do without colour.
// Upstream sorts the coloured rows, so with colour on every removal comes first: -b -d +a +b +c for the rows below.
func TestColorRows(t *testing.T) {
	header := []string{"", "Resource"}
	plain := [][]string{header, {"+", "a"}, {"+", "b"}, {"-", "b"}, {"+", "c"}, {"-", "d"}}
	var order []string
	for _, row := range colorRows(plain)[1:] {
		order = append(order, row[0]+row[1])
	}
	want := []string{
		"\x1b[32m+\x1b[39m\x1b[32ma\x1b[39m",
		"\x1b[32m+\x1b[39m\x1b[32mb\x1b[39m",
		"\x1b[31m-\x1b[39m\x1b[31mb\x1b[39m",
		"\x1b[32m+\x1b[39m\x1b[32mc\x1b[39m",
		"\x1b[31m-\x1b[39m\x1b[31md\x1b[39m",
	}
	if !slices.Equal(order, want) {
		t.Errorf("colorRows order = %q, want %q", order, want)
	}
	if got := colorRows(plain)[0]; !slices.Equal(got, header) {
		t.Errorf("header = %q, want it uncoloured", got)
	}
	if got := colorRows([][]string{header, {"+", ""}})[1][1]; got != "" {
		t.Errorf("empty cell = %q, want it left empty, as chalk leaves it", got)
	}
	if got := colorRows([][]string{{"", "Resource", "Action"}, {"+", "e", "z"}, {"+", "e", "y"}}); plainText(got[1][2]) != "z" {
		t.Errorf("tied rows = %q, want their order kept", got)
	}

	// Rows in SecurityGroupChanges.Summarize's order keep it: for each group, ingress before egress, as upstream's second sort key puts them, where upstream's coloured sort gives -In -Out +In +Out.
	d := fullDiff(t,
		templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [{"IpProtocol": "tcp", "FromPort": 1, "ToPort": 1, "CidrIp": "1.0.0.0/8"}], "SecurityGroupEgress": [{"IpProtocol": "tcp", "FromPort": 2, "ToPort": 2, "CidrIp": "2.0.0.0/8"}]}`)),
		templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [{"IpProtocol": "tcp", "FromPort": 3, "ToPort": 3, "CidrIp": "3.0.0.0/8"}], "SecurityGroupEgress": [{"IpProtocol": "tcp", "FromPort": 4, "ToPort": 4, "CidrIp": "4.0.0.0/8"}]}`)))
	var dirs []string
	for _, row := range colorRows(d.SecurityGroups.Summarize())[1:] {
		dirs = append(dirs, plainText(row[0]+row[2]))
	}
	if want := []string{"+In", "-In", "+Out", "-Out"}; !slices.Equal(dirs, want) {
		t.Errorf("security-group order = %q, want %q", dirs, want)
	}
}

// J.5-D9: a rule goes between rows whose resource cells differ as plain text, so the rules are the same with colour on or off.
// Upstream compares the cells as it holds them, so with colour on, coloured cells of opposite marks for the same resource differ and have a rule between them.
func TestRuleBetween(t *testing.T) {
	if ruleBetween([]string{"+", "a"}, []string{"-", "a"}) {
		t.Error("plain rows of the same resource have a rule between them")
	}
	if !ruleBetween([]string{"+", "a"}, []string{"+", "b"}) {
		t.Error("rows of different resources have no rule between them")
	}
	colored := colorRows([][]string{{"", "Resource"}, {"+", "a"}, {"-", "a"}, {"-", "b"}})
	if colored[1][1] == colored[2][1] {
		t.Fatal("coloured cells of opposite marks are the same, so the test shows nothing")
	}
	if ruleBetween(colored[1], colored[2]) {
		t.Error("coloured rows of opposite marks for the same resource have a rule between them")
	}
	if !ruleBetween(colored[2], colored[3]) {
		t.Error("coloured rows of different resources have no rule between them")
	}
}

func TestPlainText(t *testing.T) {
	for s, want := range map[string]string{
		"":                                  "",
		"abc":                               "abc",
		"\x1b[31mä\x1b[39m":                 "ä",
		"\x1b[4m\x1b[1mx\x1b[22m\x1b[24m y": "x y",
		"\x1b[31munterminated \x1b[":        "unterminated \x1b[",
	} {
		if got := plainText(s); got != want {
			t.Errorf("plainText(%q) = %q, want %q", s, got, want)
		}
	}
}

// formatTable sizes each column to its widest line in runes, without colour codes, and draws rules under the header and between rows for different resources.
func TestFormatTable(t *testing.T) {
	got := formatTable([][]string{{"", "Resource", "Note"}, {"+", "ä", "one\ntwo lines"}, {"-", "ä", ""}, {"+", "b", "x"}}, false)
	want := strings.Join([]string{
		"┌───┬──────────┬───────────┐",
		"│   │ Resource │ Note      │",
		"├───┼──────────┼───────────┤",
		"│ + │ ä        │ one       │",
		"│   │          │ two lines │",
		"│ - │ ä        │           │",
		"├───┼──────────┼───────────┤",
		"│ + │ b        │ x         │",
		"└───┴──────────┴───────────┘",
	}, "\n")
	if got != want {
		t.Errorf("formatTable:\n%s\nwant:\n%s", got, want)
	}
	colored := formatTable([][]string{{"", "R"}, {paint(true, "+", green), paint(true, "a", green)}}, true)
	if lines := strings.Split(colored, "\n"); lines[3] != "\x1b[90m│\x1b[39m \x1b[32m+\x1b[39m \x1b[90m│\x1b[39m \x1b[32ma\x1b[39m \x1b[90m│\x1b[39m" || lines[0] != "\x1b[90m┌───┬───┐\x1b[39m" {
		t.Errorf("coloured formatTable = %q", colored)
	}
}

func TestVisibleWidth(t *testing.T) {
	for s, want := range map[string]int{"": 0, "abc": 3, "ä→": 2, "\x1b[31mab\x1b[39m": 2, "\x1b[": 2, "\x1bxm": 3, "\x1b[1m\x1b[31m\x1b[39m\x1b[22m": 0} {
		if got := visibleWidth(s); got != want {
			t.Errorf("visibleWidth(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestPaint(t *testing.T) {
	for _, tt := range []struct {
		color  bool
		s      string
		styles []style
		want   string
	}{
		{false, "x", []style{red}, "x"},
		{true, "", []style{red}, ""},
		{true, "x", []style{red}, "\x1b[31mx\x1b[39m"},
		{true, "x", []style{underline, bold}, "\x1b[4m\x1b[1mx\x1b[22m\x1b[24m"},
		{true, "a\nb", []style{green}, "\x1b[32ma\x1b[39m\n\x1b[32mb\x1b[39m"},
	} {
		if got := paint(tt.color, tt.s, tt.styles...); got != tt.want {
			t.Errorf("paint(%v, %q) = %q, want %q", tt.color, tt.s, got, tt.want)
		}
	}
}

// The construct paths drop their first component and a final Resource or Default, and replace logical IDs in braces, as upstream's normalizedLogicalIdPath and substituteBracedLogicalIds do.
func TestPaths(t *testing.T) {
	f := &formatter{paths: map[string]string{
		"A": "/Stack/Construct/Resource",
		"B": "Stack/Construct/Default",
		"C": "Stack/Resource",
		"D": "Single",
		"E": "/",
		"F": "Stack/Deep/Inner/Other",
	}}
	for id, want := range map[string]string{"A": "Construct", "B": "Construct", "C": "Resource", "D": "Single", "E": "", "F": "Deep/Inner/Other", "G": ""} {
		if got := f.path(id); got != want {
			t.Errorf("path(%s) = %q, want %q", id, got, want)
		}
	}
	for in, want := range map[string]string{
		"${A}":                   "${Construct}",
		"${A.Arn}":               "${Construct.Arn}",
		"x ${A} y ${G.Arn} ${D}": "x ${Construct} y ${G.Arn} ${Single}",
		"${E}":                   "${E}",
		"${A}x}":                 "${Construct}x}",
		"${}":                    "${}",
		"AWS:${A}":               "AWS:${Construct}",
		"no braces":              "no braces",
		"${A.Arn}/* and ${B}":    "${Construct.Arn}/* and ${Construct}",
		"${A}${B}":               "${Construct}${B}", // the unescaped dot takes "}${B" as A's suffix, as upstream's does
	} {
		if got := f.substituteLogicalIDs(in); got != want {
			t.Errorf("substituteLogicalIDs(%q) = %q, want %q", in, got, want)
		}
	}
	if got, want := f.logicalID("A"), "Construct A"; got != want {
		t.Errorf("logicalID = %q, want %q", got, want)
	}
	if got, want := f.logicalID("E"), "E"; got != want {
		t.Errorf("logicalID with an empty path = %q, want %q", got, want)
	}
}

// diffLines finds a shortest edit script, removing before adding where it can, and structuredPatch groups it into hunks with jsdiff's context rule.
func TestStructuredPatch(t *testing.T) {
	lines := func(s string) []string { return strings.Split(s, "") }
	for _, tt := range []struct {
		name, a, b string
		context    int
		want       []hunk
	}{
		{"equal", "abc", "abc", 3, nil},
		{"replace one", "abc", "axc", 3, []hunk{{1, 3, 1, 3, []string{" a", "-b", "+x", " c"}}}},
		{"insert at start", "bc", "abc", 1, []hunk{{1, 1, 1, 2, []string{"+a", " b"}}}},
		{"delete at end", "abc", "ab", 1, []hunk{{2, 2, 2, 1, []string{" b", "-c"}}}},
		{"all different", "ab", "xy", 3, []hunk{{1, 2, 1, 2, []string{"-a", "-b", "+x", "+y"}}}},
		{"from nothing", "", "ab", 3, []hunk{{1, 0, 1, 2, []string{"+a", "+b"}}}},
		{"two hunks", "a1234567b", "x1234567y", 1, []hunk{{1, 2, 1, 2, []string{"-a", "+x", " 1"}}, {8, 2, 8, 2, []string{" 7", "-b", "+y"}}}},
		{"merged at twice the context", "a12b", "x12y", 1, []hunk{{1, 4, 1, 4, []string{"-a", "+x", " 1", " 2", "-b", "+y"}}}},
		{"split beyond twice the context", "a123b", "x123y", 1, []hunk{{1, 2, 1, 2, []string{"-a", "+x", " 1"}}, {4, 2, 4, 2, []string{" 3", "-b", "+y"}}}},
		{"context before", "123456a", "123456x", 2, []hunk{{5, 3, 5, 3, []string{" 5", " 6", "-a", "+x"}}}},
		{"moved line", "abcd", "bcda", 3, []hunk{{1, 4, 1, 4, []string{"-a", " b", " c", " d", "+a"}}}},
		{"tie removes, as jsdiff's does", "aa", "ba", 3, []hunk{{1, 2, 1, 2, []string{"+b", " a", "-a"}}}},
	} {
		got := structuredPatch(lines(tt.a), lines(tt.b), tt.context)
		if tt.a == "" {
			got = structuredPatch(nil, lines(tt.b), tt.context)
		}
		if !slices.EqualFunc(got, tt.want, func(x, y hunk) bool {
			return x.oldStart == y.oldStart && x.oldLines == y.oldLines && x.newStart == y.newStart && x.newLines == y.newLines && slices.Equal(x.lines, y.lines)
		}) {
			t.Errorf("%s: structuredPatch = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// diffLines' script turns a into b, and is as short as any, on inputs where the shortest length is known.
func TestDiffLinesShortest(t *testing.T) {
	for _, tt := range []struct {
		a, b  string
		edits int
	}{
		{"abcabba", "cbabac", 5},
		{"", "", 0},
		{"abc", "", 3},
		{"", "abc", 3},
		{"aaaa", "aa", 2},
		{"abcdef", "badcfe", 6},
	} {
		a, b := strings.Split(tt.a, ""), strings.Split(tt.b, "")
		if tt.a == "" {
			a = nil
		}
		if tt.b == "" {
			b = nil
		}
		var gotA, gotB []string
		edits := 0
		for _, p := range diffLines(a, b) {
			if p.op != '+' {
				gotA = append(gotA, p.lines...)
			}
			if p.op != '-' {
				gotB = append(gotB, p.lines...)
			}
			if p.op != ' ' {
				edits += len(p.lines)
			}
		}
		if !slices.Equal(gotA, a) || !slices.Equal(gotB, b) || edits != tt.edits {
			t.Errorf("diffLines(%q, %q) = %v: %d edits, want %d that turn one into the other", tt.a, tt.b, diffLines(a, b), edits, tt.edits)
		}
	}
}

// diffLines' script turns a into b with as few edits as a longest common subsequence allows, on pseudo-random inputs.
func TestDiffLinesMinimal(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	random := func() []string {
		s := make([]string, r.IntN(10))
		for i := range s {
			s[i] = string(rune('a' + r.IntN(3)))
		}
		return s
	}
	for range 2000 {
		a, b := random(), random()
		lcs := make([][]int, len(a)+1)
		for i := range lcs {
			lcs[i] = make([]int, len(b)+1)
		}
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				if a[i] == b[j] {
					lcs[i][j] = lcs[i+1][j+1] + 1
				} else {
					lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
				}
			}
		}
		var gotA, gotB []string
		edits := 0
		for _, p := range diffLines(a, b) {
			if p.op != '+' {
				gotA = append(gotA, p.lines...)
			}
			if p.op != '-' {
				gotB = append(gotB, p.lines...)
			}
			if p.op != ' ' {
				edits += len(p.lines)
			}
		}
		if want := len(a) + len(b) - 2*lcs[0][0]; !slices.Equal(gotA, a) || !slices.Equal(gotB, b) || edits != want {
			t.Fatalf("diffLines(%q, %q) = %v: %d edits, want %d that turn one into the other", a, b, diffLines(a, b), edits, want)
		}
	}
}

// The ForEach formatter's edges, beyond upstream's tests: the key's prefix includes its colons, a null new value is a removal written from the old value, as upstream's ?? reads it, five elements are written in full, the first entry of the fragment is the one compared, and an old fragment with no entries has no properties.
func TestForEachEdges(t *testing.T) {
	if isForEachKey("Fn::ForEach") {
		t.Error(`isForEachKey("Fn::ForEach") = true`)
	}
	if got := forEachLines(t, "Fn::ForEach::Env", forEachValue, "null"); got[0] != "[-] Fn::ForEach::Env (expands to 2 resources at deploy time)" {
		t.Errorf("null new value: %q", got)
	}
	five := `[["a", "b", "c", "d", "e"], {"B${X}": {"Type": "T"}}]`
	if got := forEachLines(t, "Fn::ForEach::X", "", five); got[2] != `    Collection: ["a","b","c","d","e"]` {
		t.Errorf("five elements: %q", got)
	}
	twoEntries := func(first, second string) string {
		return `[["a"], {"A${X}": {"Type": "T", "Properties": {"P": "` + first + `"}}, "B${X}": {"Type": "T", "Properties": {"P": "` + second + `"}}}]`
	}
	got := forEachLines(t, "Fn::ForEach::X", twoEntries("1", "same"), twoEntries("2", "same"))
	if want := []string{"[~] Fn::ForEach::X (expands to 1 resources at deploy time)", "    Loop variable: X", `    Collection: ["a"]`, "    └── A${X} T", "        [~] P: 1 → 2"}; !slices.Equal(got, want) {
		t.Errorf("two entries:\ngot  %q\nwant %q", got, want)
	}
	got = forEachLines(t, "Fn::ForEach::X", `[["a"], {}]`, twoEntries("1", "2"))
	if want := "        [+] P: 1"; got[len(got)-1] != want {
		t.Errorf("from an empty fragment: %q, want a last line %q", got, want)
	}
}

// commonIndent counts the spaces every line shares after its mark.
func TestCommonIndent(t *testing.T) {
	for _, tt := range []struct {
		lines []string
		want  int
	}{
		{[]string{"   a", "-  b", "+    c"}, 2},
		{[]string{" a", "+  b"}, 0},
		{[]string{"+    x"}, 4},
	} {
		if got := commonIndent(tt.lines); got != tt.want {
			t.Errorf("commonIndent(%q) = %d, want %d", tt.lines, got, tt.want)
		}
	}
}
