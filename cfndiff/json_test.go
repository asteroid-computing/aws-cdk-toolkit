// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package cfndiff

import (
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// The diff model's JSON encoding: a diff of testdata/json's old.json and new.json, which touches every section, a property's impact, an unchanged resource, a move, each kind of IAM change and both directions of security-group rule, against template-diff.json, written with encoding/json/v2 and rewritten with -update.

// jsonDiff returns the diff of testdata/json's two templates, with a move set on its added topic.
func jsonDiff(t *testing.T) *TemplateDiff {
	t.Helper()
	read := func(name string) *Object {
		b, err := os.ReadFile(filepath.Join("testdata", "json", name))
		if err != nil {
			t.Fatal(err)
		}
		return template(t, string(b))
	}
	d := FullDiff(read("old.json"), read("new.json"), Options{})
	added, ok := d.Resources.Get("Added")
	if !ok {
		t.Fatal("no difference of Added")
	}
	added.Move = &Move{Direction: "from", StackName: "OtherStack", LogicalID: "OldTopic"}
	return d
}

func TestTemplateDiffJSON(t *testing.T) {
	got, err := json.Marshal(jsonDiff(t), jsontext.WithIndent("  "))
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "json", "template-diff.json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("the diff encodes differently from %s; got:\n%s", path, got)
	}
}

// encoding/json writes the same sections, collections and template values as encoding/json/v2; the two differ only where v1 writes a nil slice, such as an empty Additions, as null.
func TestTemplateDiffJSONv1(t *testing.T) {
	d := jsonDiff(t)
	decode := func(b []byte, err error) map[string]any {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v1, v2 := decode(jsonv1.Marshal(d)), decode(json.Marshal(d))
	for _, key := range []string{"AWSTemplateFormatVersion", "Description", "Transform", "Conditions", "Mappings", "Metadata", "Outputs", "Parameters", "Unknown", "Resources"} {
		if !reflect.DeepEqual(v1[key], v2[key]) {
			t.Errorf("%s: encoding/json wrote %v, encoding/json/v2 %v", key, v1[key], v2[key])
		}
	}
	if r, _ := v1["Resources"].(map[string]any); len(r) == 0 {
		t.Errorf("encoding/json wrote Resources %v, want its differences", v1["Resources"])
	}
}
