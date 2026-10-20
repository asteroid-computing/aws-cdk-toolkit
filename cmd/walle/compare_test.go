// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/jsontext"
	"reflect"
	"strings"
	"testing"
)

// flagsTable is the CLI's flags table as it prints it, with colour: a grey border, and the module rows in bold.
const flagsTable = "All feature flags\n" +
	"\x1b[90m┌\x1b[39m\x1b[90m───────────────\x1b[39m\x1b[90m┬\x1b[39m\x1b[90m─────────────\x1b[39m\x1b[90m┬\x1b[39m\x1b[90m─────────\x1b[39m\x1b[90m┬\x1b[39m\x1b[90m───────────\x1b[39m\x1b[90m┐\x1b[39m\n" +
	"\x1b[90m│\x1b[39m Feature Flag  \x1b[90m│\x1b[39m Recommended \x1b[90m│\x1b[39m User    \x1b[90m│\x1b[39m Effective \x1b[90m│\x1b[39m\n" +
	"\x1b[90m├\x1b[39m\x1b[90m───────────────\x1b[39m\x1b[90m┼\x1b[39m\x1b[90m─────────────\x1b[39m\x1b[90m┼\x1b[39m\x1b[90m─────────\x1b[39m\x1b[90m┼\x1b[39m\x1b[90m───────────\x1b[39m\x1b[90m┤\x1b[39m\n" +
	"\x1b[90m│\x1b[39m \x1b[1mModule: lib-a\x1b[22m \x1b[90m│\x1b[39m             \x1b[90m│\x1b[39m         \x1b[90m│\x1b[39m           \x1b[90m│\x1b[39m\n" +
	"\x1b[90m│\x1b[39m   set         \x1b[90m│\x1b[39m true        \x1b[90m│\x1b[39m false   \x1b[90m│\x1b[39m false     \x1b[90m│\x1b[39m\n" +
	"\x1b[90m│\x1b[39m   partitions  \x1b[90m│\x1b[39m aws,aws-cn  \x1b[90m│\x1b[39m <unset> \x1b[90m│\x1b[39m false     \x1b[90m│\x1b[39m\n" +
	"│ Module: lib-b │             │         │           │\n" +
	"│   set         │ true        │ <unset> │ true      │\n" +
	"\x1b[90m└\x1b[39m\x1b[90m───────────────\x1b[39m\x1b[90m┴\x1b[39m\x1b[90m─────────────\x1b[39m\x1b[90m┴\x1b[39m\x1b[90m─────────\x1b[39m\x1b[90m┴\x1b[39m\x1b[90m───────────\x1b[39m\x1b[90m┘\x1b[39m\n"

func TestParseFlagsTable(t *testing.T) {
	got, err := parseFlagsTable(flagsTable)
	if err != nil {
		t.Fatal(err)
	}
	want := []flagRow{
		{Module: "lib-a", Name: "set", Recommended: "true", User: "false", Effective: "false"},
		{Module: "lib-a", Name: "partitions", Recommended: "aws,aws-cn", User: "<unset>", Effective: "false"},
		{Module: "lib-b", Name: "set", Recommended: "true", User: "<unset>", Effective: "true"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("parseFlagsTable() = %+v,\nwant %+v", got, want)
	}

	if rows, err := parseFlagsTable("The 'cdk flags' command is not compatible with the AWS CDK library used by your application.\n"); err != nil || len(rows) != 0 {
		t.Errorf("no table: parseFlagsTable() = %+v, %v; want no rows", rows, err)
	}
	if _, err := parseFlagsTable("│ name │ a│b │ c │ d │\n"); err == nil {
		t.Error("a row with a fifth cell: parseFlagsTable() succeeded")
	}
}

func TestFlagRowsDiff(t *testing.T) {
	a := flagRow{Module: "m", Name: "a", Recommended: "true", User: "<unset>", Effective: "false"}
	b := flagRow{Module: "m", Name: "b", Recommended: "true", User: "<unset>", Effective: "false"}
	c := flagRow{Module: "m", Name: "c", Recommended: " x ", User: "<unset>", Effective: "false"}
	trimmedC := flagRow{Module: "m", Name: "c", Recommended: "x", User: "<unset>", Effective: "false"}

	if onlyCLI, onlyToolkit := flagRowsDiff([]flagRow{b, a, trimmedC}, []flagRow{a, b, c}); onlyCLI != nil || onlyToolkit != nil {
		t.Errorf("same rows in another order: only the CLI's %v, only the toolkit's %v", onlyCLI, onlyToolkit)
	}
	onlyCLI, onlyToolkit := flagRowsDiff([]flagRow{a, a, b}, []flagRow{a, trimmedC})
	if !reflect.DeepEqual(onlyCLI, []flagRow{a, b}) || !reflect.DeepEqual(onlyToolkit, []flagRow{trimmedC}) {
		t.Errorf("only the CLI's %v, only the toolkit's %v; want [a b] and [c]", onlyCLI, onlyToolkit)
	}
	if onlyCLI, onlyToolkit := flagRowsDiff(nil, []flagRow{a}); onlyCLI != nil || !reflect.DeepEqual(onlyToolkit, []flagRow{a}) {
		t.Errorf("no CLI rows: only the CLI's %v, only the toolkit's %v; want the toolkit's row reported", onlyCLI, onlyToolkit)
	}
}

func TestCompareContext(t *testing.T) {
	theirs := `{"az": ["a", "b"], "vpc": {"vpcId": "vpc-1", "subnetGroups": []}, "cli-only": 1}`
	ours := `{"vpc": {"subnetGroups": [], "vpcId": "vpc-1"}, "az": ["b", "a"], "toolkit-only": {"$providerError": "x", "$dontSaveContext": true}}`
	diffs, keys, err := compareContext([]byte(theirs), []byte(ours))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(diffs, "\n")
	want := "az differs:\n  CLI:     [\"a\",\"b\"]\n  toolkit: [\"b\",\"a\"]\nonly the CLI has cli-only: 1\nonly the toolkit has toolkit-only: {\"$providerError\": \"x\", \"$dontSaveContext\": true}"
	if got != want || keys != 4 {
		t.Errorf("diffs over %d keys =\n%s\nwant over 4 keys\n%s", keys, got, want)
	}

	if diffs, _, err := compareContext([]byte(`{"k": {"a": 1, "b": 2}}`), []byte(`{"k": {"b": 2, "a": 1}}`)); err != nil || len(diffs) != 0 {
		t.Errorf("member order: diffs = %q, %v", diffs, err)
	}
}

func TestJSONDiff(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{`[{"id": "A", "environment": {"account": "1", "region": "r"}}]`, `[{"environment":{"region":"r","account":"1"},"id":"A"}]`, false},
		{`[{"id": "A"}, {"id": "B"}]`, `[{"id": "B"}, {"id": "A"}]`, true},
		{`[{"id": "A", "dependencies": []}]`, `[{"id": "A"}]`, true},
	}
	for _, tt := range tests {
		d, err := jsonDiff(tt.a, jsontext.Value(tt.b))
		if err != nil || (d != "") != tt.want {
			t.Errorf("jsonDiff(%s, %s) = %q, %v; want differ = %v", tt.a, tt.b, d, err, tt.want)
		}
	}
}
