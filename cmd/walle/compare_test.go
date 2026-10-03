package main

import (
	"strings"
	"testing"
)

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
