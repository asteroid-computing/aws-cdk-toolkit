// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json/v2"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

var update = flag.Bool("update", false, "rewrite the golden file from the current output")

// TestRunGolden pins the toolkit's side of the comparison, independently of Node (L.4's tests): a selection, a selection that fails without a code, and a diff of one of cfndiff's golden cases.
// Run `go test ./internal/tools/diffcheck -update` to rewrite the golden file after an intended change, then review the diff.
func TestRunGolden(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stages")
	pair, err := filepath.Abs("../../../cfndiff/testdata/format/security-tables")
	if err != nil {
		t.Fatal(err)
	}
	cases := []testCase{
		{Name: "select", Select: &selectCase{Assembly: dir, Strategy: "pattern-must-match", Patterns: []string{"Dev/Service"}, Expand: "upstream"}},
		{Name: "select-brace", Select: &selectCase{Assembly: dir, Strategy: "pattern-match", Patterns: []string{"{Dev,Prod}/Service"}, Expand: "none"}},
		{Name: "select-none", Select: &selectCase{Assembly: dir, Strategy: "pattern-match", Patterns: []string{"NoSuchStack"}, Expand: "none"}},
		{Name: "diff", Diff: &diffCase{Old: filepath.Join(pair, "old.json"), New: filepath.Join(pair, "new.json")}},
	}
	in, err := json.Marshal(cases)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	if err := run(context.Background(), strings.NewReader(string(in)), &out); err != nil {
		t.Fatal(err)
	}
	golden := filepath.Join("testdata", "run.golden.jsonl")
	if *update {
		if err := os.WriteFile(golden, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run with -update to create it)", err)
	}
	if out.String() != string(want) {
		t.Errorf("output differs from %s\ngot:\n%s\nwant:\n%s", golden, out.String(), want)
	}
}

func TestInventory(t *testing.T) {
	dir := fixtures.CloudAssembly(t, "stages")
	missing := filepath.Join(t.TempDir(), "missing")
	var out strings.Builder
	if err := inventory([]string{dir, missing}, &out); err != nil {
		t.Fatal(err)
	}
	var got map[string]assembly
	if err := json.Unmarshal([]byte(out.String()), &got); err != nil {
		t.Fatal(err)
	}
	stacks := got[dir].Stacks
	if len(stacks) != 4 {
		t.Fatalf("stages has %d stacks, want 4: %+v", len(stacks), stacks)
	}
	if s := stacks[0]; s.HierarchicalID != "Dev/Network" || s.DisplayName != "Dev/Network (Dev-Network)" || !strings.HasPrefix(s.TemplateFile, dir+string(filepath.Separator)) {
		t.Errorf("the first stack is %+v", s)
	}
	if _, err := os.Stat(stacks[0].TemplateFile); err != nil {
		t.Errorf("the template file: %v", err)
	}
	if a := got[missing]; a.Error == "" || len(a.Stacks) != 0 {
		t.Errorf("a missing assembly gives %+v, want an error", a)
	}
}
