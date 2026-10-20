// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"encoding/json/jsontext"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

func readContext(t *testing.T, s ContextStore) map[string]jsontext.Value {
	t.Helper()
	got, err := s.Read(t.Context())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return got
}

func updateContext(t *testing.T, s ContextStore, updates ...ContextUpdate) {
	t.Helper()
	if err := s.Update(t.Context(), updates); err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func writeTestFile(t *testing.T, file, contents string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantValue(t *testing.T, got map[string]jsontext.Value, key, want string) {
	t.Helper()
	v, ok := got[key]
	if want == "" {
		if ok {
			t.Errorf("context[%q] = %s, want no value", key, v)
		}
		return
	}
	w := jsontext.Value(want)
	if err := w.Compact(); err != nil {
		t.Fatal(err)
	}
	c := jsontext.Value(append([]byte(nil), v...))
	if !ok || c.Compact() != nil || string(c) != string(w) {
		t.Errorf("context[%q] = %s, want %s", key, v, want)
	}
}

// stores returns a factory for each kind of store, each making a fresh store over the same directory.
func stores() map[string]func(dir string) ContextStore {
	return map[string]func(string) ContextStore{
		"memory": func(string) ContextStore { return MemoryContext(nil) },
		"file":   func(dir string) ContextStore { return FileContext(filepath.Join(dir, "file.json")) },
		"app":    func(dir string) ContextStore { return AppContext(dir, AppContextOptions{}) },
	}
}

// Ported from upstream's context-store.test.ts, with the in-memory case checking the same store, since a new one is always empty.
func TestTransientValuesAreNotSaved(t *testing.T) {
	transient := ContextUpdate{"do-not-store", jsontext.Value(`{"$dontSaveContext": true, "message": "Something went wrong"}`)}
	for name, newStore := range stores() {
		dir := t.TempDir()
		s := newStore(dir)
		updateContext(t, s, transient)
		wantValue(t, readContext(t, s), "do-not-store", string(transient.Value))
		if name != "memory" {
			wantValue(t, readContext(t, newStore(dir)), "do-not-store", "")
		}
	}
}

// Ported from upstream's context-store.test.ts.
func TestSavedValuesAreRead(t *testing.T) {
	for name, newStore := range stores() {
		if name == "memory" {
			continue
		}
		dir := t.TempDir()
		updateContext(t, newStore(dir), ContextUpdate{"some-key", jsontext.Value(`"some-value"`)})
		wantValue(t, readContext(t, newStore(dir)), "some-key", `"some-value"`)
	}
}

func TestRemove(t *testing.T) {
	for name, newStore := range stores() {
		dir := t.TempDir()
		s := newStore(dir)
		updateContext(t, s, ContextUpdate{"a", jsontext.Value(`1`)}, ContextUpdate{"b", jsontext.Value(`2`)})
		updateContext(t, s, ContextUpdate{Key: "a"})
		got := readContext(t, s)
		wantValue(t, got, "a", "")
		wantValue(t, got, "b", "2")
		if name != "memory" {
			wantValue(t, readContext(t, newStore(dir)), "a", "")
		}
	}
}

func TestAppContextLayers(t *testing.T) {
	dir := t.TempDir()
	user := filepath.Join(t.TempDir(), ".cdk.json")
	writeTestFile(t, filepath.Join(dir, "cdk.json"), `{"app": "go run .", "context": {"shared": "cdk.json", "obj": {"fromProject": 1, "both": "project"}, "projectOnly": true}}`)
	writeTestFile(t, filepath.Join(dir, "cdk.context.json"), `{"shared": "cdk.context.json", "obj": {"fromFile": 1, "both": "file"}, "fileOnly": true, "cli": "file"}`)
	writeTestFile(t, user, `{"context": {"shared": "user", "userOnly": true, "obj": {"fromUser": 1}}}`)

	s := AppContext(dir, AppContextOptions{CommandLine: map[string]jsontext.Value{"cli": jsontext.Value(`"command line"`)}, UserFile: user})
	got := readContext(t, s)
	wantValue(t, got, "shared", `"cdk.json"`)
	wantValue(t, got, "cli", `"command line"`)
	wantValue(t, got, "projectOnly", `true`)
	wantValue(t, got, "fileOnly", `true`)
	wantValue(t, got, "userOnly", `true`)
	// Objects merge across the layers, as upstream's deep merge does.
	wantValue(t, got, "obj", `{"fromUser": 1, "fromFile": 1, "both": "project", "fromProject": 1}`)

	// An update goes to cdk.context.json, but a higher layer still wins.
	updateContext(t, s, ContextUpdate{"shared", jsontext.Value(`"updated"`)}, ContextUpdate{"new", jsontext.Value(`"value"`)})
	got = readContext(t, s)
	wantValue(t, got, "shared", `"cdk.json"`)
	wantValue(t, got, "new", `"value"`)
	b, err := os.ReadFile(filepath.Join(dir, "cdk.context.json"))
	if err != nil {
		t.Fatal(err)
	}
	const want = "{\n  \"shared\": \"updated\",\n  \"obj\": {\n    \"fromFile\": 1,\n    \"both\": \"file\"\n  },\n  \"fileOnly\": true,\n  \"cli\": \"file\",\n  \"new\": \"value\"\n}\n"
	if string(b) != want {
		t.Errorf("cdk.context.json =\n%s\nwant\n%s", b, want)
	}
	for _, f := range []string{filepath.Join(dir, "cdk.json"), user} {
		if b, _ := os.ReadFile(f); len(b) == 0 || string(b) == want {
			t.Errorf("%s was rewritten", f)
		}
	}

	// Without UserFile, no user file is read.
	wantValue(t, readContext(t, AppContext(dir, AppContextOptions{})), "userOnly", "")
}

// The bytes written match what the TypeScript CLI writes from the same file and updates; see testdata/context/README.md.
func TestContextFileFormat(t *testing.T) {
	before, err := os.ReadFile("testdata/context/before.json")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/context/after.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"app", "file"} {
		dir := t.TempDir()
		file := filepath.Join(dir, "cdk.context.json")
		writeTestFile(t, file, string(before))
		s := AppContext(dir, AppContextOptions{})
		if name == "file" {
			s = FileContext(file)
		}
		updateContext(t, s,
			ContextUpdate{"a", jsontext.Value(`{"k": 2.50, "0": null}`)},
			ContextUpdate{"new", jsontext.Value(`[1e21, 0.1]`)},
			ContextUpdate{"2", jsontext.Value(`true`)},
			ContextUpdate{Key: "b"},
			ContextUpdate{"t", jsontext.Value(`{"$dontSaveContext": true, "$providerError": "boom"}`)},
			ContextUpdate{"f", jsontext.Value(`{"$dontSaveContext": 0, "kept": true}`)},
		)
		got, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: wrote\n%s\nwant\n%s", name, got, want)
		}
	}
}

func TestContextFileErrors(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "cdk.context.json")
	for _, contents := range []string{`[1, 2]`, `{"a": `, `null`} {
		writeTestFile(t, file, contents)
		for _, s := range []ContextStore{FileContext(file), AppContext(dir, AppContextOptions{})} {
			_, err := s.Read(t.Context())
			var e *cdkerr.Error
			if !errors.As(err, &e) || e.Kind != cdkerr.KindToolkit || e.Code != "InvalidContextFile" {
				t.Errorf("%q: Read error = %v, want an InvalidContextFile error", contents, err)
			}
		}
	}

	// A cdk.json without a context member, or with one that is not an object, has no context.
	writeTestFile(t, file, `{}`)
	writeTestFile(t, filepath.Join(dir, "cdk.json"), `{"app": "x", "context": "not an object"}`)
	if got := readContext(t, AppContext(dir, AppContextOptions{})); len(got) != 0 {
		t.Errorf("context = %v, want none", got)
	}
}

// A missing directory is an empty store until the first update, which fails because there is nowhere to write.
func TestMissingFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "missing")
	s := AppContext(dir, AppContextOptions{UserFile: filepath.Join(dir, ".cdk.json")})
	if got := readContext(t, s); len(got) != 0 {
		t.Errorf("context = %v, want none", got)
	}
	if err := s.Update(t.Context(), []ContextUpdate{{"a", jsontext.Value(`1`)}}); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Update into a missing directory: error = %v", err)
	}
}

func TestMemoryContextCopies(t *testing.T) {
	initial := map[string]jsontext.Value{"a": jsontext.Value(`1`)}
	s := MemoryContext(initial)
	updateContext(t, s, ContextUpdate{"b", jsontext.Value(`2`)})
	if _, ok := initial["b"]; ok {
		t.Error("MemoryContext changed the caller's map")
	}
	got := readContext(t, s)
	got["c"] = jsontext.Value(`3`)
	wantValue(t, readContext(t, s), "c", "")
}
