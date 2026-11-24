// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.
// Portions derived from yaml (github.com/eemeli/yaml), Copyright Eemeli Aro <eemeli@gmail.com>, licensed under the ISC License, and modified; see the LICENSE-yaml file beside this one.

package cfntemplate

import (
	"encoding/json/jsontext"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// FormatYAML returns v as upstream's toYAML writes it: yaml.stringify from the yaml package at 2.9.1, with the yaml-1.1 schema and lineWidth 0, which turns off line folding.
//
// Go has no YAML library that writes what that package writes, and the bytes matter: they are the template body sent to CloudFormation, the YAML Synth reports, and the input to the hash in the S3 key of an uploaded template.
// So this is a port of the package's stringifier, for template values only:
//
//   - Mappings and sequences are in block style, indented by two spaces, with a sequence indented under its key; empty ones are {} and [].
//     A null value is written null, so a mapping whose values are all null is not written as a set, as the package at 1.x wrote it.
//   - A string is plain unless YAML 1.1 would read it as something else, such as "yes", "0777" or "2024-01-01", or it holds an indicator, or edge spaces; then it is double-quoted, or single-quoted when it holds a " and no '.
//     A key of the top-level mapping that starts with --- or ... is quoted too; flow indicators such as "," don't make a key quoted.
//   - A string with control characters is double-quoted, with the package's escapes.
//   - A multi-line string is a block literal, |, with the package's indentation and chomping indicators, in that order, unless its last line is spaces and tabs, even when it is only whitespace, such as "\n".
//   - A key longer than 1024 characters is an explicit key, "? key".
//   - Numbers are written as JSON.stringify writes them, except -0, which is -0, and infinities and NaN, which are .inf, -.inf and .nan.
//
// Unlike the package, it never writes anchors and aliases: a value that appears twice is written twice.
// It fails if v, or anything in it, is not a template value.
func FormatYAML(v any) ([]byte, error) {
	s, err := emit(v, emitContext{})
	if err != nil {
		return nil, err
	}
	return []byte(s + "\n"), nil
}

// emitContext is the part of the yaml package's stringify context that template values use.
type emitContext struct {
	indent      string // the indentation of the node's lines after its first
	implicitKey bool   // the node is a mapping key
}

// indentStep is the yaml package's default indentation step.
const indentStep = "  "

func emit(v any, c emitContext) (string, error) {
	switch v := v.(type) {
	case nil:
		return "null", nil
	case bool:
		return strconv.FormatBool(v), nil
	case float64:
		return emitNumber(v), nil
	case string:
		return emitString(v, c), nil
	case []any:
		items := make([]string, len(v))
		itemContext := emitContext{indent: c.indent + indentStep}
		for i, e := range v {
			s, err := emit(e, itemContext)
			if err != nil {
				return "", err
			}
			items[i] = "- " + s
		}
		return joinItems(items, c.indent, "[]"), nil
	case *Object:
		keys := v.Keys()
		items := make([]string, len(keys))
		for i, k := range keys {
			s, err := emitPair(k, v.values[k], c.indent)
			if err != nil {
				return "", err
			}
			items[i] = s
		}
		return joinItems(items, c.indent, "{}"), nil
	}
	return "", fmt.Errorf("%T is not a template value", v)
}

// emitNumber writes a number as the yaml package's stringifyNumber does.
func emitNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return ".nan"
	case math.IsInf(f, 1):
		return ".inf"
	case math.IsInf(f, -1):
		return "-.inf"
	case f == 0 && math.Signbit(f):
		return "-0"
	}
	return jsNumberString(f)
}

// joinItems joins a collection's items in block style, each line after the first starting with indent, or returns empty for no items.
func joinItems(items []string, indent, empty string) string {
	if len(items) == 0 {
		return empty
	}
	return strings.Join(items, "\n"+indent)
}

// emitPair writes a mapping member, as the yaml package's stringifyPair does, for a mapping whose lines after its first start with indent.
func emitPair(key string, value any, indent string) (string, error) {
	inner := indent + indentStep
	s := emitString(key, emitContext{indent: inner, implicitKey: true})
	explicitKey := utf16Len(s) > 1024
	if explicitKey {
		s = "? " + s + "\n" + indent + ":"
	} else {
		s += ":"
	}
	vs, err := emit(value, emitContext{indent: inner})
	if err != nil {
		return "", err
	}
	ws := " "
	switch value := value.(type) {
	case []any:
		if !explicitKey && (len(value) > 0 || strings.Contains(vs, "\n")) {
			ws = "\n" + inner
		}
	case *Object:
		if !explicitKey && (value.Len() > 0 || strings.Contains(vs, "\n")) {
			ws = "\n" + inner
		}
	}
	return s + ws + vs, nil
}

// emitString writes a string scalar, as the yaml package's stringifyString does for a string with no style of its own.
func emitString(s string, c emitContext) string {
	if strings.ContainsFunc(s, isControl) {
		return doubleQuoted(s, c)
	}
	return plainString(s, c)
}

// isControl reports whether r is one the yaml package forces into double quotes: C0 controls but tab and newline, DEL, and C1 controls.
// The package also forces lone surrogates into double quotes, which a Go string can't hold.
func isControl(r rune) bool {
	return r <= 0x08 || (r >= 0x0b && r <= 0x1f) || (r >= 0x7f && r <= 0x9f)
}

// plainString writes s plain if it can be, as the yaml package's plainString does, and otherwise quoted or as a block literal.
func plainString(s string, c emitContext) string {
	multiline := strings.Contains(s, "\n")
	if c.implicitKey && multiline {
		return quoted(s, c)
	}
	if notPlain.MatchString(s) {
		if c.implicitKey || !multiline {
			return quoted(s, c)
		}
		return blockLiteral(s, c)
	}
	if multiline {
		return blockLiteral(s, c)
	}
	if containsDocumentMarker(s) {
		if c.indent == "" {
			return blockLiteral(s, c) // which indents it, as the package's forceBlockIndent does
		}
		if c.implicitKey && c.indent == indentStep {
			return quoted(s, c)
		}
	}
	for _, re := range yaml11Scalars {
		if re.MatchString(s) {
			return quoted(s, c)
		}
	}
	return s
}

// notPlain matches the strings that can't be written as plain scalars: starting with an indicator or with "- " or "? ", "-" or "?" alone, holding ": ", " #", or a newline next to a space, or ending in a space, newline or ":".
var notPlain = regexp.MustCompile("^[\n\t ,\\[\\]{}#&*!|>'\"%@`]|^[?-]$|^[?-][ \t]|[\n:][ \t]|[ \t]\n|[\n\t ]#|[\n\t :]$")

// yaml11Scalars are the tests of the yaml-1.1 schema's tags other than strings, in the yaml package's order: a plain string that matches one is quoted.
var yaml11Scalars = []*regexp.Regexp{
	regexp.MustCompile(`^(?:~|[Nn]ull|NULL)?$`),
	regexp.MustCompile(`^(?:Y|y|[Yy]es|YES|[Tt]rue|TRUE|[Oo]n|ON)$`),
	regexp.MustCompile(`^(?:N|n|[Nn]o|NO|[Ff]alse|FALSE|[Oo]ff|OFF)$`),
	regexp.MustCompile(`^[-+]?0b[0-1_]+$`),
	regexp.MustCompile(`^[-+]?0[0-7_]+$`),
	regexp.MustCompile(`^[-+]?[0-9][0-9_]*$`),
	regexp.MustCompile(`^[-+]?0x[0-9a-fA-F_]+$`),
	regexp.MustCompile(`^(?:[-+]?\.(?:inf|Inf|INF)|\.nan|\.NaN|\.NAN)$`),
	regexp.MustCompile(`^[-+]?(?:[0-9][0-9_]*)?(?:\.[0-9_]*)?[eE][-+]?[0-9]+$`),
	regexp.MustCompile(`^[-+]?(?:[0-9][0-9_]*)?\.[0-9_]*$`),
	regexp.MustCompile(`^[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+$`),
	regexp.MustCompile(`^[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*$`),
	regexp.MustCompile(`^([0-9]{4})-([0-9]{1,2})-([0-9]{1,2})(?:(?:t|T|[ \t]+)([0-9]{1,2}):([0-9]{1,2}):([0-9]{1,2}(\.[0-9]+)?)(?:[ \t]*(Z|[-+][012]?[0-9](?::[0-9]{2})?))?)?$`),
}

// containsDocumentMarker reports whether a line of s starts with %, --- or ..., as the yaml package checks with a JavaScript multiline regular expression, whose lines also end at \r, U+2028 and U+2029.
func containsDocumentMarker(s string) bool {
	for {
		if strings.HasPrefix(s, "%") || strings.HasPrefix(s, "---") || strings.HasPrefix(s, "...") {
			return true
		}
		i := strings.IndexAny(s, "\n\r\u2028\u2029")
		if i < 0 {
			return false
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		s = s[i+size:]
	}
}

// quoted writes s single-quoted when it holds a " and no ', and double-quoted otherwise, as the yaml package's quotedString does.
func quoted(s string, c emitContext) string {
	if strings.Contains(s, `"`) && !strings.Contains(s, "'") {
		return singleQuoted(s, c)
	}
	return doubleQuoted(s, c)
}

// doubleQuoted writes s double-quoted, as the yaml package's doubleQuotedString does with folding turned off.
func doubleQuoted(s string, c emitContext) string {
	json := string(appendString(nil, s))
	at := func(i int) byte {
		if i < len(json) {
			return json[i]
		}
		return 0
	}
	indent := c.indent
	if indent == "" && containsDocumentMarker(s) {
		indent = "  "
	}
	short := utf16Len(json) < 40
	var b strings.Builder
	start := 0
	for i := 0; i < len(json); i++ {
		ch := json[i]
		if ch == ' ' && at(i+1) == '\\' && at(i+2) == 'n' {
			// a space before a newline is escaped, so that it isn't folded
			b.WriteString(json[start:i])
			b.WriteString(`\ `)
			i++
			start = i
			ch = '\\'
		}
		if ch != '\\' {
			continue
		}
		switch at(i + 1) {
		case 'u':
			b.WriteString(json[start:i])
			code := json[i+2 : i+6]
			switch code {
			case "0000":
				b.WriteString(`\0`)
			case "0007":
				b.WriteString(`\a`)
			case "000b":
				b.WriteString(`\v`)
			case "001b":
				b.WriteString(`\e`)
			case "0085":
				b.WriteString(`\N`)
			case "00a0":
				b.WriteString(`\_`)
			case "2028":
				b.WriteString(`\L`)
			case "2029":
				b.WriteString(`\P`)
			default:
				if code[:2] == "00" {
					b.WriteString(`\x` + code[2:])
				} else {
					b.WriteString(json[i : i+6])
				}
			}
			i += 5
			start = i + 1
		case 'n':
			if c.implicitKey || at(i+2) == '"' || short {
				i++
				break
			}
			// a newline is written as a line break, doubled because folding eats one
			b.WriteString(json[start:i])
			b.WriteString("\n\n")
			for at(i+2) == '\\' && at(i+3) == 'n' && at(i+4) != '"' {
				b.WriteString("\n")
				i += 2
			}
			b.WriteString(indent)
			if at(i+2) == ' ' {
				// a space after a newline is escaped, so that it isn't folded
				b.WriteString(`\`)
			}
			i++
			start = i + 1
		default:
			i++
		}
	}
	if start == 0 {
		return json
	}
	return b.String() + json[start:]
}

// singleQuoted writes s single-quoted, as the yaml package's singleQuotedString does with folding turned off.
func singleQuoted(s string, c emitContext) string {
	if (c.implicitKey && strings.Contains(s, "\n")) || spaceAroundNewline.MatchString(s) {
		return doubleQuoted(s, c)
	}
	indent := c.indent
	if indent == "" && containsDocumentMarker(s) {
		indent = "  "
	}
	s = strings.ReplaceAll(s, "'", "''")
	return "'" + newlineRuns.ReplaceAllString(s, "$0\n"+indent) + "'"
}

var (
	spaceAroundNewline = regexp.MustCompile(`[ \t]\n|\n[ \t]`)
	newlineRuns        = regexp.MustCompile(`\n+`)
	lastLineBlank      = regexp.MustCompile(`\n[\t ]+$`)
)

// blockLiteral writes s as a block literal, as the yaml package's blockString does when folding is turned off.
func blockLiteral(s string, c emitContext) string {
	// A block can't end in whitespace unless its last line has other text.
	// The yaml package at 2.9.1 lets everything else through, a string of only spaces and newlines such as " \n" included, though the lines of only spaces it writes for one read back as empty lines, losing the spaces.
	// That is mirrored upstream behaviour, approved on #216: the bytes match the CDK CLI's, and the value reads back as upstream reads it (TestYAMLBlankLines).
	if lastLineBlank.MatchString(s) {
		return quoted(s, c)
	}
	indent := c.indent
	if indent == "" && containsDocumentMarker(s) {
		indent = "  "
	}

	// chomping, from the trailing whitespace
	value := strings.TrimRight(s, "\n\t ")
	end := s[len(value):]
	chomp := ""
	if n := strings.IndexByte(end, '\n'); n == -1 {
		chomp = "-"
	} else if s == end || n != len(end)-1 {
		chomp = "+"
	}
	end = indentNewlineRuns(strings.TrimSuffix(end, "\n"), indent, false)

	// the indentation indicator, from the leading spaces and newlines
	lead := value[:len(value)-len(strings.TrimLeft(value, "\n "))]
	header := chomp
	if strings.Contains(lead, " ") {
		indentSize := "1" // the root is at -1
		if indent != "" {
			indentSize = "2"
		}
		header = indentSize + chomp
	}
	start := lead[:strings.LastIndexByte(lead, '\n')+1]
	value = indentNewlineRuns(value[len(start):], indent, true)
	start = indentNewlineRuns(start, indent, true)
	return "|" + header + "\n" + indent + start + value + end
}

// indentNewlineRuns follows each run of newlines in s with indent, except a run at the end of s when atEnd is false.
func indentNewlineRuns(s, indent string, atEnd bool) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '\n' {
			b.WriteByte(s[i])
			i++
			continue
		}
		j := i
		for j < len(s) && s[j] == '\n' {
			j++
		}
		b.WriteString(s[i:j])
		if atEnd || j < len(s) {
			b.WriteString(indent)
		}
		i = j
	}
	return b.String()
}

// utf16Len returns the length of s in UTF-16 code units, as JavaScript measures a string.
func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// jsNumberString returns f as JavaScript's String(f) writes it.
func jsNumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	out, err := jsonjs.Stringify(jsontext.Value(strconv.AppendFloat(nil, f, 'g', -1, 64)), "")
	if err != nil {
		panic(err) // a finite float64 is always a valid JSON number
	}
	return string(out)
}
