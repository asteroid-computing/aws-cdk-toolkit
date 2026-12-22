// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package codes

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/licence"
)

// TestFilesLicenceHeader checks that the generated files start with the licence header and its derivation line, and that Go still recognises them as generated.
func TestFilesLicenceHeader(t *testing.T) {
	files, err := Files(snapshot(t), "aws/aws-cdk-cli", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	for path, src := range files {
		if !strings.HasPrefix(string(src), licence.Header(true)+"\n// Code generated ") {
			t.Errorf("%s doesn't start with the licence header, then the generated comment:\n%.400s", path, src)
		}
		if err := licence.Check(src, path); err != nil {
			t.Errorf("%s: %v", path, err)
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, src, parser.ParseComments|parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		if !ast.IsGenerated(f) {
			t.Errorf("%s isn't recognised as generated", path)
		}
		if f.Doc != nil {
			t.Errorf("%s has a package comment, %q", path, f.Doc.Text())
		}
	}
}

func snapshot(t *testing.T) []byte {
	t.Helper()
	src, err := os.ReadFile("messages.ts")
	if err != nil {
		t.Fatal(err)
	}
	return src
}

// TestParseSnapshot pins what the registry at the pinned commit contains; moving the pin will fail it until the counts are reviewed and updated.
func TestParseSnapshot(t *testing.T) {
	entries, err := Parse(snapshot(t))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 121 {
		t.Errorf("parsed %d codes, want 121", len(entries))
	}

	makers := map[string]int{}
	cats := map[string]int{}
	mismatched := map[string]string{}
	for _, e := range entries {
		makers[e.Maker]++
		cats[strings.Split(e.Code, "_")[1]]++
		if e.Key != e.Code {
			mismatched[e.Key] = e.Code
		}
	}
	for maker, want := range map[string]int{"confirm": 6, "question": 3} {
		if makers[maker] != want {
			t.Errorf("%d %s entries, want %d", makers[maker], maker, want)
		}
	}
	for cat, want := range map[string]int{"TOOLKIT": 99, "ASSEMBLY": 16, "ASSETS": 4, "SDK": 2} {
		if cats[cat] != want {
			t.Errorf("%d %s codes, want %d", cats[cat], cat, want)
		}
	}
	if len(mismatched) != 1 || mismatched["CDK_TOOLKIT_I4509"] != "CDK_TOOLKIT_I4592" {
		t.Errorf("keys that differ from their codes = %v, want only CDK_TOOLKIT_I4509 → CDK_TOOLKIT_I4592", mismatched)
	}
}

func TestParseEntry(t *testing.T) {
	entries, err := Parse(snapshot(t))
	if err != nil {
		t.Fatal(err)
	}
	byCode := map[string]Entry{}
	for _, e := range entries {
		byCode[e.Code] = e
	}
	tests := []Entry{
		{Key: "CDK_TOOLKIT_W0100", Code: "CDK_TOOLKIT_W0100", Maker: "warn", Description: "Credential plugin warnings"},
		{Key: "CDK_TOOLKIT_I9900", Code: "CDK_TOOLKIT_I9900", Maker: "result", Payload: "{ environment: cxapi.Environment }", Interface: "cxapi.Environment", Description: "Bootstrap results on success"},
		{Key: "CDK_ASSEMBLY_I0150", Code: "CDK_ASSEMBLY_I0150", Maker: "debug", Description: "Indicates the use of a pre-synthesized cloud assembly directory"},
		{Key: "CDK_SDK_I1100", Code: "CDK_SDK_I1100", Maker: "question", Payload: "MfaTokenRequest", Interface: "MfaTokenRequest", Description: "Get an MFA token for an MFA device."},
	}
	for _, want := range tests {
		if got := byCode[want.Code]; got != want {
			t.Errorf("entry %s = %+v, want %+v", want.Code, got, want)
		}
	}
}

func TestParseRejectsTheUnexpected(t *testing.T) {
	const good = "  CDK_TOOLKIT_I1000: make.info<Operation>({\n    code: 'CDK_TOOLKIT_I1000',\n    description: 'Provides synthesis times.',\n    interface: 'Operation',\n  }),\n"
	registry := func(body string) []byte {
		return []byte("import * as make from './message-maker';\n\nexport const IO = {\n" + body + "};\n\nexport const SPAN = {};\n")
	}
	tests := []struct {
		name    string
		src     []byte
		wantErr string
	}{
		{"no registry", []byte("export const X = {};\n"), "no \"export const IO = {\""},
		{"never closes", []byte("export const IO = {\n" + good), "never closes"},
		{"empty", registry("  // nothing yet\n"), "no entries"},
		{"unknown maker", registry(strings.Replace(good, "make.info", "make.notice", 1)), "unknown maker make.notice"},
		{"unknown field", registry(strings.Replace(good, "    interface: 'Operation',\n", "    interface: 'Operation',\n    defaultResponse: 'y',\n", 1)), "unrecognised line"},
		{"unknown category", registry(strings.ReplaceAll(good, "CDK_TOOLKIT_I1000", "CDK_CLI_I1000")), "unknown category CLI"},
		{"duplicate code", registry(good + strings.Replace(good, "  CDK_TOOLKIT_I1000:", "  CDK_TOOLKIT_I1001:", 1)), "already used by CDK_TOOLKIT_I1000"},
		{"stray line", registry(good + "  ...OTHER_CODES,\n"), "unrecognised line in the IO registry"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.src)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("Parse error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestGenerateTypesMappedPayloads(t *testing.T) {
	files, err := Files(snapshot(t), "aws/aws-cdk-cli", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	src := string(files[CodesPath])
	for _, want := range []string{
		"// Code generated by \"./walle upstream codes\" from aws/aws-cdk-cli@abc123. DO NOT EDIT.\n",
		"// Its payload is [Operation].\nvar ToolkitI1000 = Code[Operation]{",
		"// Its payload is [StackSelectionDetails].\nvar ToolkitI1001 = Code[StackSelectionDetails]{",
		"var ToolkitI1002 = Code[any]{",
		"// Its payload is [DeployConfirmationRequest].\nvar ToolkitI5060 = ConfirmCode[DeployConfirmationRequest]{",
		"// Its payload is [ResourceImportRequest].\nvar ToolkitI3100 = ConfirmCode[ResourceImportRequest]{",
		"// Its payload is [MFATokenRequest].\nvar SDKI1100 = QuestionCode[MFATokenRequest]{",
		"// Its payload is [ResourceIdentificationRequest].\nvar ToolkitI3110 = QuestionCode[ResourceIdentificationRequest]{",
		"var ToolkitI9210 = QuestionCode[any]{",
		"var AssemblyI0150 = Code[any]{",
		"// Its payload is [PublishAssetEvent].\nvar AssetsE5279 = Code[PublishAssetEvent]{",
		"// Its payload is [WatchSettings].\nvar ToolkitI5310 = Code[WatchSettings]{",
		"// Its payload is [RefactorResult].\nvar ToolkitI8900 = Code[RefactorResult]{",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated source does not contain %q", want)
		}
	}
}

// TestParseSpansSnapshot pins upstream's span table at the pinned commit, with the codes each span starts and ends with.
func TestParseSpansSnapshot(t *testing.T) {
	src := snapshot(t)
	entries, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	spans, err := ParseSpans(src, entries)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ key, name, start, end string }{
		{"SYNTH_ASSEMBLY", "Synthesis", "CDK_TOOLKIT_I1001", "CDK_TOOLKIT_I1000"},
		{"DEPLOY_STACK", "Deployment", "CDK_TOOLKIT_I5100", "CDK_TOOLKIT_I5001"},
		{"ROLLBACK_STACK", "Rollback", "CDK_TOOLKIT_I6100", "CDK_TOOLKIT_I6000"},
		{"DIFF_STACK", "Diff", "CDK_TOOLKIT_I4000", "CDK_TOOLKIT_I4001"},
		{"DRIFT_APP", "Drift", "CDK_TOOLKIT_I4000", "CDK_TOOLKIT_I4592"},
		{"DESTROY_STACK", "Destroy", "CDK_TOOLKIT_I7100", "CDK_TOOLKIT_I7001"},
		{"DESTROY_ACTION", "Destroy", "CDK_TOOLKIT_I7101", "CDK_TOOLKIT_I7000"},
		{"BOOTSTRAP_SINGLE", "Bootstrap", "CDK_TOOLKIT_I9100", "CDK_TOOLKIT_I9000"},
		{"BUILD_ASSET", "Build Asset", "CDK_TOOLKIT_I5210", "CDK_TOOLKIT_I5211"},
		{"PUBLISH_ASSET", "Publish Asset", "CDK_TOOLKIT_I5220", "CDK_TOOLKIT_I5221"},
		{"HOTSWAP", "hotswap-deployment", "CDK_TOOLKIT_I5400", "CDK_TOOLKIT_I5410"},
	}
	if len(spans) != len(want) {
		t.Fatalf("parsed %d spans, want %d", len(spans), len(want))
	}
	for i, w := range want {
		s := spans[i]
		if s.Key != w.key || s.Name != w.name || s.Start.Code != w.start || s.End.Code != w.end {
			t.Errorf("span %d = %s %q %s→%s, want %s %q %s→%s", i, s.Key, s.Name, s.Start.Code, s.End.Code, w.key, w.name, w.start, w.end)
		}
	}
}

func TestParseSpansRejectsTheUnexpected(t *testing.T) {
	entries := []Entry{
		{Key: "CDK_TOOLKIT_I1000", Code: "CDK_TOOLKIT_I1000", Maker: "info"},
		{Key: "CDK_TOOLKIT_I1001", Code: "CDK_TOOLKIT_I1001", Maker: "trace"},
		{Key: "CDK_TOOLKIT_I5060", Code: "CDK_TOOLKIT_I5060", Maker: "confirm"},
	}
	span := func(start, end string) string {
		return "  SYNTH_ASSEMBLY: {\n    name: 'Synthesis',\n    start: IO." + start + ",\n    end: IO." + end + ",\n  },\n"
	}
	registry := func(body string) []byte {
		return []byte("export const SPAN = {\n" + body + "} satisfies Record<string, SpanDefinition<any, any>>;\n")
	}
	tests := []struct {
		name    string
		src     []byte
		wantErr string
	}{
		{"no registry", []byte("export const IO = {};\n"), "no \"export const SPAN = {\""},
		{"unknown code", registry(span("CDK_TOOLKIT_I1001", "CDK_TOOLKIT_I9999")), "no code CDK_TOOLKIT_I9999"},
		{"request", registry(span("CDK_TOOLKIT_I5060", "CDK_TOOLKIT_I1000")), "is a request"},
		{"stray line", registry(span("CDK_TOOLKIT_I1001", "CDK_TOOLKIT_I1000") + "  ...MORE,\n"), "unrecognised line in the SPAN registry"},
		{"empty", registry("  // nothing yet\n"), "no entries"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := ParseSpans(tt.src, entries)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("ParseSpans error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestGenerateSpans(t *testing.T) {
	files, err := Files(snapshot(t), "aws/aws-cdk-cli", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	src := string(files[SpansPath])
	for _, want := range []string{
		"package iohelper\n",
		"var SpanSynthAssembly = SpanDef[iohost.StackSelectionDetails, iohost.Operation]{Name: \"Synthesis\", Start: iohost.ToolkitI1001, End: iohost.ToolkitI1000}",
		"var SpanDeployStack = SpanDef[iohost.StackDeployProgress, iohost.SpanEnd]{",
		"// Its start code is shared with SpanDiffStack, as upstream's is.\nvar SpanDriftApp = SpanDef[iohost.StackSelectionDetails, iohost.SpanEnd]{Name: \"Drift\", Start: iohost.ToolkitI4000, End: iohost.ToolkitI4592}",
		"var SpanHotswap = SpanDef[iohost.HotswapDeploymentAttempt, iohost.HotswapResult]{Name: \"hotswap-deployment\",",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("generated spans do not contain %q", want)
		}
	}
}
