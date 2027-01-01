// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Package codes generates the iohost message codes, and the span definitions built on them, from upstream's message registry.
//
// The input is upstream's messages.ts at the pinned commit, kept in this directory as messages.ts so that `./walle check` can verify the generated files without a network.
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

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/licence"
)

const (
	// UpstreamPath is the registry's path in the upstream repository.
	UpstreamPath = "packages/@aws-cdk/toolkit-lib/lib/api/io/private/messages.ts"

	// SnapshotPath is where the copy of the registry lives, relative to this repository's root.
	SnapshotPath = "cmd/walle/internal/codes/messages.ts"

	// CodesPath is the generated file of message codes, relative to this repository's root.
	CodesPath = "iohost/codes_gen.go"

	// SpansPath is the generated file of span definitions, relative to this repository's root.
	SpansPath = "internal/iohelper/spans_gen.go"
)

// payloads maps an upstream payload type, as written in the maker's type parameter, to its Go type in package iohost.
// A payload missing from this table is not ported yet, and its code is generated with an untyped payload.
// Porting a payload means adding its row here and running `./walle upstream codes`.
var payloads = map[string]string{
	"Duration":                           "SpanEnd",
	"ContextProviderMessageSource":       "ContextProviderMessageSource",
	"ErrorPayload":                       "ErrorPayload",
	"MissingContext":                     "MissingContext",
	"UpdatedContext":                     "UpdatedContext",
	"Operation":                          "Operation",
	"StackActivity":                      "StackActivity",
	"StackMonitoringControlEvent":        "StackMonitoringControlEvent",
	"SdkTrace":                           "SDKTrace",
	"MfaTokenRequest":                    "MFATokenRequest",
	"StackSelectionDetails":              "StackSelectionDetails",
	"StackAndAssemblyData":               "StackAndAssemblyData",
	"AssemblyData":                       "AssemblyData",
	"StackDetailsPayload":                "StackDetailsPayload",
	"ValidateResult":                     "ValidateResult",
	"DiagnosedStack":                     "DiagnosedStack",
	"BootstrapEnvironmentProgress":       "BootstrapEnvironmentProgress",
	"{ environment: cxapi.Environment }": "EnvironmentPayload",
	"ConfirmationRequest":                "ConfirmationRequest",
	"StackDestroy":                       "StackDestroy",
	"StackDestroyProgress":               "StackDestroyProgress",
	"StackDeployProgress":                "StackDeployProgress",
	"DeployConfirmationRequest":          "DeployConfirmationRequest",
	"SuccessfulDeployStackResult":        "DeployStackResult",
	"StackRollbackProgress":              "StackRollbackProgress",
	"cxapi.CloudFormationStackArtifact":  "StackArtifact",
	"BuildAsset":                         "BuildAsset",
	"PublishAsset":                       "PublishAsset",
	"PublishAssetEvent":                  "PublishAssetEvent",
	"DriftResultPayload":                 "DriftResultPayload",
	"SingleStack":                        "SingleStack",
	"AssetsPayload":                      "AssetsPayload",
	"DiffResult":                         "DiffResult",
	"StackDiff":                          "StackDiff",
	"HotswapDeploymentAttempt":           "HotswapDeploymentAttempt",
	"HotswapDeploymentDetails":           "HotswapDeploymentDetails",
	"HotswappableChange":                 "HotswappableChange",
	"HotswapResult":                      "HotswapResult",
	"CloudWatchLogMonitorControlEvent":   "CloudWatchLogMonitorControlEvent",
	"CloudWatchLogEvent":                 "CloudWatchLogEvent",
	"WatchSettings":                      "WatchSettings",
	"FileWatchEvent":                     "FileWatchEvent",
	"ResourceImportRequest":              "ResourceImportRequest",
	"ResourceIdentificationRequest":      "ResourceIdentificationRequest",
	"RefactorResult":                     "RefactorResult",
}

// Entry is one code in upstream's registry.
type Entry struct {
	Key         string // the registry key, such as "CDK_TOOLKIT_I4509"
	Code        string // the code messages carry, which is the key except where upstream made a mistake
	Maker       string // trace, debug, info, warn, error, result, confirm or question
	Payload     string // the maker's type parameter; empty when the code has no payload
	Interface   string // the payload interface upstream's documentation links to
	Description string
}

// Span is one span definition in upstream's registry.
type Span struct {
	Key   string // the registry key, such as "SYNTH_ASSEMBLY"
	Name  string // upstream's name for the operation, such as "Synthesis"
	Start Entry
	End   Entry
}

var (
	entryRE = regexp.MustCompile(`(?m)^  (CDK_[A-Z]+_[EWI]\d{4}): make\.(\w+)(?:<(.*)>)?\(\{\n((?:    .*\n)*?)  \}\),$`)
	fieldRE = regexp.MustCompile(`^    (code|description|interface): '([^'\\]*)',$`)
	codeRE  = regexp.MustCompile(`^CDK_([A-Z]+)_([EWI]\d{4})$`)
	spanRE  = regexp.MustCompile(`(?m)^  ([A-Z][A-Z_]*): \{\n    name: '([^'\\]*)',\n    start: IO\.(CDK_[A-Z]+_[EWI]\d{4}),\n    end: IO\.(CDK_[A-Z]+_[EWI]\d{4}),\n  \},$`)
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

// block returns the text between open and the first end after it, and fails if either is missing.
func block(text, name, open, end string) (string, error) {
	start := strings.Index(text, open)
	if start < 0 {
		return "", fmt.Errorf("no %q in the registry", strings.TrimSpace(open))
	}
	b := text[start+len(open):]
	stop := strings.Index(b, end)
	if stop < 0 {
		return "", fmt.Errorf("the %s registry never closes with %q", name, strings.TrimSpace(end))
	}
	return b[:stop+1], nil
}

// leftovers fails if anything but blank lines and comments remains in b once re's matches are removed.
func leftovers(b, name string, re *regexp.Regexp) error {
	for _, line := range strings.Split(re.ReplaceAllString(b, ""), "\n") {
		if l := strings.TrimSpace(line); l != "" && !strings.HasPrefix(l, "//") {
			return fmt.Errorf("unrecognised line in the %s registry: %q", name, line)
		}
	}
	return nil
}

// Parse returns the entries of the IO registry in src, in upstream's order.
func Parse(src []byte) ([]Entry, error) {
	b, err := block(string(src), "IO", "export const IO = {\n", "\n};\n")
	if err != nil {
		return nil, err
	}

	var entries []Entry
	seen := map[string]string{}
	for _, m := range entryRE.FindAllStringSubmatch(b, -1) {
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
	if err := leftovers(b, "IO", entryRE); err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, fmt.Errorf("the IO registry has no entries")
	}
	return entries, nil
}

// ParseSpans returns the span definitions in src, in upstream's order, resolving their codes against entries.
func ParseSpans(src []byte, entries []Entry) ([]Span, error) {
	b, err := block(string(src), "SPAN", "export const SPAN = {\n", "\n} satisfies ")
	if err != nil {
		return nil, err
	}
	byKey := map[string]Entry{}
	for _, e := range entries {
		byKey[e.Key] = e
	}

	var spans []Span
	for _, m := range spanRE.FindAllStringSubmatch(b, -1) {
		s := Span{Key: m[1], Name: m[2]}
		for _, ref := range []struct {
			key string
			to  *Entry
		}{{m[3], &s.Start}, {m[4], &s.End}} {
			e, ok := byKey[ref.key]
			if !ok {
				return nil, fmt.Errorf("span %s: no code %s in the IO registry", s.Key, ref.key)
			}
			if e.Maker == "confirm" || e.Maker == "question" {
				return nil, fmt.Errorf("span %s: %s is a request, not a message", s.Key, ref.key)
			}
			*ref.to = e
		}
		spans = append(spans, s)
	}
	if err := leftovers(b, "SPAN", spanRE); err != nil {
		return nil, err
	}
	if len(spans) == 0 {
		return nil, fmt.Errorf("the SPAN registry has no entries")
	}
	return spans, nil
}

// Files parses the registry in src and returns the generated files, keyed by their paths relative to the repository root, recording repository and commit as their origin.
func Files(src []byte, repository, commit string) (map[string][]byte, error) {
	entries, err := Parse(src)
	if err != nil {
		return nil, err
	}
	spans, err := ParseSpans(src, entries)
	if err != nil {
		return nil, err
	}
	// The files are generated from upstream's source, so their licence header has the derivation line.
	header := licence.Header(true) + fmt.Sprintf("\n// Code generated by \"./walle upstream codes\" from %s@%s. DO NOT EDIT.\n\n", repository, commit)

	codes, err := format.Source(generateCodes(header, entries))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", CodesPath, err)
	}
	spanSrc, err := format.Source(generateSpans(header, spans))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", SpansPath, err)
	}
	return map[string][]byte{CodesPath: codes, SpansPath: spanSrc}, nil
}

// goName returns the Go name of an entry's code, such as ToolkitI5502 for CDK_TOOLKIT_I5502.
func goName(e Entry) string {
	c := codeRE.FindStringSubmatch(e.Code)
	return categories[c[1]] + c[2]
}

// goPayload returns the Go type of an entry's payload, written with qualifier (such as "iohost."), and whether it is typed.
func goPayload(e Entry, qualifier string) (string, bool) {
	if t, ok := payloads[e.Payload]; ok {
		return qualifier + t, true
	}
	return "any", false
}

func generateCodes(header string, entries []Entry) []byte {
	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("package iohost\n")
	for _, e := range entries {
		payload, typed := goPayload(e, "")
		kind := "Code"
		switch e.Maker {
		case "confirm":
			kind = "ConfirmCode"
		case "question":
			kind = "QuestionCode"
		}

		fmt.Fprintf(&b, "\n// %s is %s: %s\n//\n", goName(e), e.Code, e.Description)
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
		fmt.Fprintf(&b, "var %s = %s[%s]{ID: %q, Level: %s, Description: %s}\n", goName(e), kind, payload, e.Code, levels[e.Maker], strconv.Quote(e.Description))
	}
	return b.Bytes()
}

func generateSpans(header string, spans []Span) []byte {
	starts := map[string][]string{}
	for _, s := range spans {
		starts[s.Start.Code] = append(starts[s.Start.Code], spanName(s))
	}

	var b bytes.Buffer
	b.WriteString(header)
	b.WriteString("package iohelper\n\nimport \"github.com/asteroid-computing/aws-cdk-toolkit/iohost\"\n")
	for _, s := range spans {
		start, _ := goPayload(s.Start, "iohost.")
		end, _ := goPayload(s.End, "iohost.")
		fmt.Fprintf(&b, "\n// %s is upstream's %s span, %q.\n", spanName(s), s.Key, s.Name)
		fmt.Fprintf(&b, "// It starts with %s and ends with %s.\n", s.Start.Code, s.End.Code)
		for _, other := range starts[s.Start.Code] {
			if other != spanName(s) {
				fmt.Fprintf(&b, "// Its start code is shared with %s, as upstream's is.\n", other)
			}
		}
		fmt.Fprintf(&b, "var %s = SpanDef[%s, %s]{Name: %q, Start: iohost.%s, End: iohost.%s}\n", spanName(s), start, end, s.Name, goName(s.Start), goName(s.End))
	}
	return b.Bytes()
}

// spanName returns the Go name of a span, such as SpanSynthAssembly for SYNTH_ASSEMBLY.
func spanName(s Span) string {
	var b strings.Builder
	b.WriteString("Span")
	for _, word := range strings.Split(s.Key, "_") {
		if word == "" {
			continue
		}
		b.WriteString(word[:1] + strings.ToLower(word[1:]))
	}
	return b.String()
}
