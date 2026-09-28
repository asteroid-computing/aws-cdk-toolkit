// Package codes generates the iohost message codes from upstream's message registry.
//
// The input is upstream's messages.ts at the pinned commit, kept in this directory as messages.ts so that `./walle check` can verify the generated file without a network.
// That file is a verbatim copy of Apache-2.0 upstream source (copyright Amazon.com, Inc. or its affiliates) and is refreshed only by `./walle upstream codes`.
//
// The parser is deliberately strict: anything in the registry it does not recognise is an error, so a change of shape upstream fails loudly instead of silently dropping codes.
package codes

import (
	"bytes"
	"fmt"
	"go/format"
	"regexp"
	"strconv"
	"strings"
)

const (
	// UpstreamPath is the registry's path in the upstream repository.
	UpstreamPath = "packages/@aws-cdk/toolkit-lib/lib/api/io/private/messages.ts"

	// SnapshotPath is where the copy of the registry lives, relative to this repository's root.
	SnapshotPath = "cmd/walle/internal/codes/messages.ts"

	// OutputPath is the generated file, relative to this repository's root.
	OutputPath = "iohost/codes_gen.go"
)

// payloads maps an upstream payload type, as written in the maker's type parameter, to its Go type in package iohost.
// A payload missing from this table is not ported yet, and its code is generated with an untyped payload.
// Porting a payload means adding its row here and running `./walle upstream codes`.
var payloads = map[string]string{}

// Entry is one code in upstream's registry.
type Entry struct {
	Key         string // the registry key, such as "CDK_TOOLKIT_I4509"
	Code        string // the code messages carry, which is the key except where upstream made a mistake
	Maker       string // trace, debug, info, warn, error, result, confirm or question
	Payload     string // the maker's type parameter; empty when the code has no payload
	Interface   string // the payload interface upstream's documentation links to
	Description string
}

var (
	entryRE = regexp.MustCompile(`(?m)^  (CDK_[A-Z]+_[EWI]\d{4}): make\.(\w+)(?:<(.*)>)?\(\{\n((?:    .*\n)*?)  \}\),$`)
	fieldRE = regexp.MustCompile(`^    (code|description|interface): '([^'\\]*)',$`)
	codeRE  = regexp.MustCompile(`^CDK_([A-Z]+)_([EWI]\d{4})$`)
)

// levels maps each maker to the iohost level constant its messages are sent at; requests are sent at info, as upstream does.
var levels = map[string]string{
	"trace":    "LevelTrace",
	"debug":    "LevelDebug",
	"info":     "LevelInfo",
	"warn":     "LevelWarn",
	"error":    "LevelError",
	"result":   "LevelResult",
	"confirm":  "LevelInfo",
	"question": "LevelInfo",
}

// categories maps each code category to the prefix of its Go names.
var categories = map[string]string{
	"TOOLKIT":  "Toolkit",
	"SDK":      "SDK",
	"ASSETS":   "Assets",
	"ASSEMBLY": "Assembly",
}

// Parse returns the entries of the IO registry in src, in upstream's order.
func Parse(src []byte) ([]Entry, error) {
	text := string(src)
	const open, end = "export const IO = {\n", "\n};\n"
	start := strings.Index(text, open)
	if start < 0 {
		return nil, fmt.Errorf("no %q in the registry", strings.TrimSpace(open))
	}
	block := text[start+len(open):]
	stop := strings.Index(block, end)
	if stop < 0 {
		return nil, fmt.Errorf("the IO registry never closes with %q", strings.TrimSpace(end))
	}
	block = block[:stop+1]

	var entries []Entry
	seen := map[string]string{}
	for _, m := range entryRE.FindAllStringSubmatch(block, -1) {
		e := Entry{Key: m[1], Maker: m[2], Payload: m[3]}
		if _, ok := levels[e.Maker]; !ok {
			return nil, fmt.Errorf("%s: unknown maker make.%s", e.Key, e.Maker)
		}
		if e.Payload == "never" {
			e.Payload = ""
		}
		for _, line := range strings.Split(strings.TrimSuffix(m[4], "\n"), "\n") {
			f := fieldRE.FindStringSubmatch(line)
			if f == nil {
				return nil, fmt.Errorf("%s: unrecognised line %q", e.Key, line)
			}
			switch f[1] {
			case "code":
				e.Code = f[2]
			case "description":
				e.Description = f[2]
			case "interface":
				e.Interface = f[2]
			}
		}
		c := codeRE.FindStringSubmatch(e.Code)
		if c == nil {
			return nil, fmt.Errorf("%s: malformed code %q", e.Key, e.Code)
		}
		if _, ok := categories[c[1]]; !ok {
			return nil, fmt.Errorf("%s: unknown category %s", e.Key, c[1])
		}
		if e.Description == "" {
			return nil, fmt.Errorf("%s: no description", e.Key)
		}
		if prev, dup := seen[e.Code]; dup {
			return nil, fmt.Errorf("%s: code %s is already used by %s", e.Key, e.Code, prev)
		}
		seen[e.Code] = e.Key
		entries = append(entries, e)
	}

	// Everything the entries didn't match must be blank lines or comments.
	for _, line := range strings.Split(entryRE.ReplaceAllString(block, ""), "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "//") {
			return nil, fmt.Errorf("unrecognised line in the IO registry: %q", line)
		}
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("the IO registry has no entries")
	}
	return entries, nil
}

// Generate parses the registry in src and returns the Go source of OutputPath, recording commit as its origin.
func Generate(src []byte, repository, commit string) ([]byte, error) {
	entries, err := Parse(src)
	if err != nil {
		return nil, err
	}

	var b bytes.Buffer
	fmt.Fprintf(&b, "// Code generated by \"./walle upstream codes\" from %s@%s. DO NOT EDIT.\n\n", repository, commit)
	b.WriteString("package iohost\n")
	for _, e := range entries {
		c := codeRE.FindStringSubmatch(e.Code)
		name := categories[c[1]] + c[2]

		payload, typed := payloads[e.Payload]
		if !typed {
			payload = "any"
		}
		kind := "Code"
		switch e.Maker {
		case "confirm":
			kind = "ConfirmCode"
		case "question":
			kind = "QuestionCode"
		}

		fmt.Fprintf(&b, "\n// %s is %s: %s\n//\n", name, e.Code, e.Description)
		switch e.Maker {
		case "confirm":
			b.WriteString("// It is a yes/no request, sent at info level, which defaults to yes.\n")
		case "question":
			b.WriteString("// It is a request for a free-text answer, sent at info level.\n")
		default:
			fmt.Fprintf(&b, "// It is sent at %s level.\n", e.Maker)
		}
		switch {
		case e.Payload == "":
			b.WriteString("// It has no payload.\n")
		case typed:
			fmt.Fprintf(&b, "// Its payload is [%s].\n", payload)
		default:
			fmt.Fprintf(&b, "// Its payload is upstream's %s, which is not ported yet, so Data is untyped.\n", strings.Join(strings.Fields(e.Payload), " "))
		}
		if e.Key != e.Code {
			fmt.Fprintf(&b, "// Upstream declares it as %s but sends %s, which is the code hosts see.\n", e.Key, e.Code)
		}
		fmt.Fprintf(&b, "var %s = %s[%s]{ID: %q, Level: %s, Description: %s}\n", name, kind, payload, e.Code, levels[e.Maker], strconv.Quote(e.Description))
	}
	return format.Source(b.Bytes())
}
