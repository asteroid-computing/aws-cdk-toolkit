// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfntemplate

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"regexp"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v4"
)

// ParseYAML parses b, a template as YAML or JSON, as upstream's deserializeStructure does: with the yaml package's YAML 1.2 core schema, as at 2.9.1, and CloudFormation's short-form tags.
//
// Plain scalars resolve as the core schema resolves them: null, true and false, integers, including 0o and 0x forms, and floats; yes, on, 0777 and .iNf are strings.
// A scalar that is quoted, or a block scalar, is a string.
//
// The short forms !Base64, !Cidr, !FindInMap, !GetAZs, !ImportValue, !Join, !Sub, !Select, !Split, !Transform, !And, !Equals, !If, !Not, !Or and !GetAtt become {"Fn::<Name>": value}, and !Ref and !Condition become {"Ref": value} and {"Condition": value}.
// On a collection, the value is the collection; on a scalar, it is the scalar's string, as the yaml package hands it to the tag, so !Ref 123 is {"Ref": "123"}, a bare !GetAZs is {"Fn::GetAZs": ""}, and !GetAtt A.B is {"Fn::GetAtt": "A.B"}, not CloudFormation's ["A", "B"].
// The standard tags !!str, !!null, !!bool, !!int and !!float resolve a scalar as the core schema defines them, and a scalar they don't match is a string.
// Any other tag is ignored on a collection, and makes a scalar a string, as the yaml package's fallback does.
// That includes the yaml-1.1 tags that the package at 2.9.1 still resolves under the core schema, which ParseYAML reads with this fallback, as the package at 1.10.3 did, because what upstream reads is not a template value:
// !!binary is a Buffer; !!timestamp is a Date, or an error when the scalar isn't a date; !!set is a Set and !!omap a Map, both {} to JSON.stringify; !!pairs makes each item a single-member object, so [1, 2] is [{"1": null}, {"2": null}]; and !!merge makes its member a merge key, which drops the member.
//
// Because upstream writes YAML with the yaml-1.1 schema but reads it with the core schema, a string such as "0o17" is written plain and read back as a number, here as upstream (ADR 0001 lists it among the upstream defects mirrored).
// Upstream also writes a string of only spaces and newlines, such as " \n", as a block literal whose lines of only spaces read back as empty lines, so the spaces are lost, here as upstream.
//
// A duplicate key takes its first position and its last value, as it does upstream, which reads templates as CloudFormation does; an empty document is nil.
// An alias is the value of its anchor, the same *Object or slice where the anchor is a collection.
// A collection as a key is an error, where the yaml package would use its YAML text.
//
// The yaml package reads U+0085, U+2028 and U+2029 as ordinary characters, as YAML 1.2 does, but the parser reads them as line breaks, as YAML 1.1 does: in a plain scalar it fails, and in a double-quoted one, which is how upstream writes U+0085, it silently reads a space.
// So before parsing, ParseYAML replaces each of them with a Private Use character that b doesn't hold, which both YAML 1.2 and the parser read as an ordinary character, and puts the original back in every string afterwards.
// The escapes \N, \L and \P still give the characters themselves.
//
// Unlike the yaml package, the parser rejects the escape \/, which upstream's writer never writes.
// It also rejects a block literal without an indentation indicator whose first line with content starts with a tab after its indentation, which is valid YAML, and which upstream's writer, and [FormatYAML], write for a string such as "\t\n" or "\tx\ny".
func ParseYAML(b []byte) (any, error) {
	b, restore := substituteYAML11Breaks(b)
	l, err := yaml.NewLoader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var doc yaml.Node
	if err := l.Load(&doc); err == io.EOF {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var next yaml.Node
	if err := l.Load(&next); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("source contains multiple documents")
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	r := reader{anchors: map[*yaml.Node]any{}, restore: restore}
	return r.value(doc.Content[0])
}

// isYAML11Break reports whether r is a line break in YAML 1.1 but not in YAML 1.2.
func isYAML11Break(r rune) bool {
	return r == 0x85 || r == 0x2028 || r == 0x2029
}

// substituteYAML11Breaks returns b with each of U+0085, U+2028 and U+2029 replaced by a character from the Private Use Area that b doesn't hold, and a function that puts them back in a string.
// When b holds none of them, it returns b itself, and restore returns its argument.
func substituteYAML11Breaks(b []byte) ([]byte, func(string) string) {
	if bytes.IndexFunc(b, isYAML11Break) < 0 {
		return b, func(s string) string { return s }
	}
	used := map[rune]bool{}
	for _, r := range string(b) {
		used[r] = true
	}
	var forward, back []string
	next := rune(0xe000)
	for _, r := range []rune{0x85, 0x2028, 0x2029} {
		if !used[r] {
			continue
		}
		for used[next] {
			next++
		}
		forward = append(forward, string(r), string(next))
		back = append(back, string(next), string(r))
		next++
	}
	return []byte(strings.NewReplacer(forward...).Replace(string(b))), strings.NewReplacer(back...).Replace
}

// shortForms maps each of CloudFormation's short-form tags to the key of its long form.
var shortForms = map[string]string{"!Ref": "Ref", "!Condition": "Condition"}

func init() {
	for _, name := range []string{"Base64", "Cidr", "FindInMap", "GetAZs", "ImportValue", "Join", "Sub", "Select", "Split", "Transform", "And", "Equals", "If", "Not", "Or", "GetAtt"} {
		shortForms["!"+name] = "Fn::" + name
	}
}

type reader struct {
	anchors map[*yaml.Node]any  // the values of anchored nodes, for their aliases
	restore func(string) string // puts back the characters ParseYAML substituted
}

func (r reader) value(n *yaml.Node) (any, error) {
	if n.Kind == yaml.AliasNode {
		if v, ok := r.anchors[n.Alias]; ok {
			return v, nil
		}
		return r.value(n.Alias)
	}
	v, err := r.tagged(n)
	if err != nil {
		return nil, err
	}
	if n.Anchor != "" {
		r.anchors[n] = v
	}
	return v, nil
}

// tagged returns the value of n, resolved by its tag when it has one.
func (r reader) tagged(n *yaml.Node) (any, error) {
	if n.Style&yaml.TaggedStyle == 0 && n.Tag != "!" {
		return r.untagged(n)
	}
	if key, ok := shortForms[n.Tag]; ok {
		var v any = r.restore(n.Value) // a scalar is its string, as the yaml package hands it to the tag
		if n.Kind != yaml.ScalarNode {
			var err error
			if v, err = r.untagged(n); err != nil {
				return nil, err
			}
		}
		o := &Object{}
		o.Set(key, v)
		return o, nil
	}
	if n.Kind != yaml.ScalarNode {
		return r.untagged(n) // any other tag on a collection is ignored
	}
	if tests, ok := coreTagTests[n.Tag]; ok {
		return resolveCore(r.restore(n.Value), tests), nil
	}
	return r.restore(n.Value), nil // !!str, and the fallback for any other tag
}

func (r reader) untagged(n *yaml.Node) (any, error) {
	switch n.Kind {
	case yaml.MappingNode:
		o := &Object{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, err := r.value(n.Content[i])
			if err != nil {
				return nil, err
			}
			name, err := propertyKey(k)
			if err != nil {
				return nil, fmt.Errorf("line %d: %w", n.Content[i].Line, err)
			}
			v, err := r.value(n.Content[i+1])
			if err != nil {
				return nil, err
			}
			o.Set(name, v)
		}
		return o, nil
	case yaml.SequenceNode:
		a := []any{}
		for _, c := range n.Content {
			v, err := r.value(c)
			if err != nil {
				return nil, err
			}
			a = append(a, v)
		}
		return a, nil
	case yaml.ScalarNode:
		if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			return r.restore(n.Value), nil
		}
		return resolveCore(r.restore(n.Value), coreTests), nil
	}
	return nil, fmt.Errorf("line %d: unexpected YAML node kind %v", n.Line, n.Kind)
}

// propertyKey returns the name a JavaScript object gives a member whose YAML key resolved to k, as the yaml package's stringifyKey does: String(k), or "" for null.
func propertyKey(k any) (string, error) {
	switch k := k.(type) {
	case nil:
		return "", nil
	case string:
		return k, nil
	case bool:
		return strconv.FormatBool(k), nil
	case float64:
		return jsNumberString(k), nil
	}
	return "", errors.New("a collection can't be a key")
}

// A coreTest is one of the yaml package's core schema tags for scalars: a pattern, and how a plain scalar it matches resolves.
type coreTest struct {
	re      *regexp.Regexp
	resolve func(m []string) any
}

// coreTests are the core schema's scalar tags, in the yaml package's order; a plain scalar that matches none is a string.
var coreTests = []coreTest{nullTest, boolTest, octTest, intTest, hexTest, nanTest, expTest, floatTest}

// coreTagTests are the tests an explicit standard tag selects; a scalar that matches none of them is a string.
var coreTagTests = map[string][]coreTest{
	"!!null":  {nullTest},
	"!!bool":  {boolTest},
	"!!int":   {octTest, intTest, hexTest},
	"!!float": {nanTest, expTest, floatTest},
}

var (
	nullTest  = coreTest{regexp.MustCompile(`^(?:~|[Nn]ull|NULL)?$`), func([]string) any { return nil }}
	boolTest  = coreTest{regexp.MustCompile(`^(?:[Tt]rue|TRUE|[Ff]alse|FALSE)$`), func(m []string) any { return m[0][0] == 't' || m[0][0] == 'T' }}
	octTest   = coreTest{regexp.MustCompile(`^0o([0-7]+)$`), func(m []string) any { return parseInt(m[1], 8) }}
	intTest   = coreTest{regexp.MustCompile(`^[-+]?[0-9]+$`), func(m []string) any { return parseInt(m[0], 10) }}
	hexTest   = coreTest{regexp.MustCompile(`^0x([0-9a-fA-F]+)$`), func(m []string) any { return parseInt(m[1], 16) }}
	nanTest   = coreTest{regexp.MustCompile(`^(?:[-+]?\.(?:inf|Inf|INF)|(\.nan|\.NaN|\.NAN))$`), resolveNaN}
	expTest   = coreTest{regexp.MustCompile(`^[-+]?(?:\.[0-9]+|[0-9]+(?:\.[0-9]*)?)[eE][-+]?[0-9]+$`), parseFloat}
	floatTest = coreTest{regexp.MustCompile(`^[-+]?(?:\.([0-9]+)|[0-9]+\.([0-9]*))$`), parseFloat}
)

func resolveCore(s string, tests []coreTest) any {
	for _, t := range tests {
		if m := t.re.FindStringSubmatch(s); m != nil {
			return t.resolve(m)
		}
	}
	return s
}

func resolveNaN(m []string) any {
	switch {
	case m[1] != "":
		return math.NaN()
	case m[0][0] == '-':
		return math.Inf(-1)
	}
	return math.Inf(1)
}

// parseFloat is JavaScript's parseFloat, for strings the patterns have already checked: too large a number is infinite.
func parseFloat(m []string) any {
	f, _ := strconv.ParseFloat(m[0], 64)
	return f
}

// parseInt is JavaScript's parseInt for strings the patterns have already checked, correctly rounded to a float64, and -0 for "-0".
func parseInt(s string, base int) float64 {
	i, _ := new(big.Int).SetString(strings.TrimPrefix(s, "+"), base)
	f, _ := new(big.Float).SetInt(i).Float64()
	if f == 0 && s[0] == '-' {
		return math.Copysign(0, -1)
	}
	return f
}
