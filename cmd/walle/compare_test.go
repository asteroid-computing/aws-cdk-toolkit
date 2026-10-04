package main

import (
	"encoding/json/jsontext"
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
