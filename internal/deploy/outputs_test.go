// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// The outputs file's expected contents are written by hand as JSON.stringify(outputs, null, 2) and fs-extra's final newline write them (G.11-D8), as jsonjs_test.go's are, since Node can't be run here.

func writeOutputs(t *testing.T, add func(f *OutputsFile)) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "outputs.json")
	f := NewOutputsFile(path)
	add(f)
	if err := f.Write(); err != nil {
		t.Fatalf("Write() = %v", err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestOutputsFile(t *testing.T) {
	for _, tc := range []struct {
		name string
		add  func(f *OutputsFile)
		want string
	}{
		{
			name: "no stacks",
			add:  func(*OutputsFile) {},
			want: "{}\n",
		},
		{
			// The CLI's cdk-toolkit.test.ts "noOp deploy still writes outputs-file": a no-op result carries the stack's outputs, which are written.
			name: "one stack",
			add:  func(f *OutputsFile) { f.Add("Test-Stack-A", map[string]string{"BucketName": "my-bucket"}) },
			want: "{\n  \"Test-Stack-A\": {\n    \"BucketName\": \"my-bucket\"\n  }\n}\n",
		},
		{
			// The shape of the CLI's integration test "deploy wildcard with outputs", with the stacks added in the order they might finish.
			name: "stacks in the order of their names",
			add: func(f *OutputsFile) {
				f.Add("prefix-outputs-test-2", map[string]string{"TopicName": "prefix-outputs-test-2MyOtherTopic"})
				f.Add("prefix-outputs-test-1", map[string]string{"TopicName": "prefix-outputs-test-1MyTopic"})
			},
			want: `{
  "prefix-outputs-test-1": {
    "TopicName": "prefix-outputs-test-1MyTopic"
  },
  "prefix-outputs-test-2": {
    "TopicName": "prefix-outputs-test-2MyOtherTopic"
  }
}
`,
		},
		{
			name: "outputs in the order of their keys, digits only first, as JavaScript orders them",
			add: func(f *OutputsFile) {
				f.Add("S", map[string]string{"Name": "a", "10": "b", "2": "c", "Bucket": "d", "007": "e"})
			},
			// "007" isn't an array index, so it keeps its place among the others.
			want: "{\n  \"S\": {\n    \"2\": \"c\",\n    \"10\": \"b\",\n    \"007\": \"e\",\n    \"Bucket\": \"d\",\n    \"Name\": \"a\"\n  }\n}\n",
		},
		{
			name: "values escaped as JSON.stringify escapes them",
			add: func(f *OutputsFile) {
				f.Add("S", map[string]string{"V": "say \"hi\"\nline\t2 \\ <a&b> café 日本 \u0001\u001f   😀 /"})
			},
			want: "{\n  \"S\": {\n    \"V\": \"say \\\"hi\\\"\\nline\\t2 \\\\ <a&b> café 日本 \\u0001\\u001f   😀 /\"\n  }\n}\n",
		},
		{
			name: "a stack without outputs is left out",
			add: func(f *OutputsFile) {
				f.Add("Empty", map[string]string{})
				f.Add("Nil", nil)
				f.Add("S", map[string]string{"K": "v"})
			},
			want: "{\n  \"S\": {\n    \"K\": \"v\"\n  }\n}\n",
		},
		{
			name: "a stack added again is replaced",
			add: func(f *OutputsFile) {
				f.Add("S", map[string]string{"Old": "v"})
				f.Add("S", map[string]string{"New": "v"})
			},
			want: "{\n  \"S\": {\n    \"New\": \"v\"\n  }\n}\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := writeOutputs(t, tc.add); got != tc.want {
				t.Errorf("outputs file =\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}

func TestOutputsFileKeepsItsOwnCopy(t *testing.T) {
	outputs := map[string]string{"K": "v"}
	got := writeOutputs(t, func(f *OutputsFile) {
		f.Add("S", outputs)
		outputs["K"] = "changed"
	})
	if want := "{\n  \"S\": {\n    \"K\": \"v\"\n  }\n}\n"; got != want {
		t.Errorf("outputs file =\n%s\nwant\n%s", got, want)
	}
}

func TestOutputsFileConcurrentAdds(t *testing.T) {
	f := NewOutputsFile(filepath.Join(t.TempDir(), "outputs.json"))
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Go(func() { f.Add(fmt.Sprintf("Stack%02d", i), map[string]string{"K": "v"}) })
		wg.Go(func() { f.format() })
	}
	wg.Wait()
	if n := len(f.outputs); n != 50 {
		t.Errorf("%d stacks recorded, want 50", n)
	}
}

func TestOutputsFileWrite(t *testing.T) {
	t.Run("missing directories are created", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "a", "b", "outputs.json")
		if err := NewOutputsFile(path).Write(); err != nil {
			t.Fatalf("Write() = %v", err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != "{}\n" {
			t.Errorf("outputs file = %q, %v; want {}", b, err)
		}
	})
	t.Run("an earlier file is replaced, not merged", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "outputs.json")
		if err := os.WriteFile(path, []byte(`{"Old": {"K": "v"}, "padding": "a longer file than the new one"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		f := NewOutputsFile(path)
		f.Add("New", map[string]string{"K": "v"})
		if err := f.Write(); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(path); string(b) != "{\n  \"New\": {\n    \"K\": \"v\"\n  }\n}\n" {
			t.Errorf("outputs file = %q, want only the new outputs", b)
		}
	})
	t.Run("a symbolic link is written through, and the file keeps its mode", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "target.json")
		link := filepath.Join(dir, "outputs.json")
		if err := os.WriteFile(target, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, link); err != nil {
			t.Skip("can't make a symbolic link:", err)
		}
		if err := NewOutputsFile(link).Write(); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Lstat(link); err != nil || fi.Mode()&os.ModeSymlink == 0 {
			t.Errorf("outputs file is no longer a symbolic link")
		}
		if b, _ := os.ReadFile(target); string(b) != "{}\n" {
			t.Errorf("target = %q, want {}", b)
		}
		if fi, err := os.Stat(target); err != nil {
			t.Error(err)
		} else if fi.Mode().Perm() != 0o600 {
			t.Errorf("target's mode = %v, want 0600 kept", fi.Mode().Perm())
		}
	})
	t.Run("a failure is OutputsFileWriteFailed", func(t *testing.T) {
		path := t.TempDir() // a directory can't be written as a file
		err := NewOutputsFile(path).Write()
		e, ok := errors.AsType[*cdkerr.Error](err)
		if !ok || e.Kind != cdkerr.KindToolkit || e.Code != "OutputsFileWriteFailed" || e.Err == nil {
			t.Fatalf("Write() = %#v, want OutputsFileWriteFailed wrapping the file system's error", err)
		}
		if _, ok := errors.AsType[*os.PathError](err); !ok {
			t.Errorf("Write() = %v, want it to wrap the *os.PathError", err)
		}
	})
}

func TestOutputsText(t *testing.T) {
	if got := OutputsText("Stack", nil); got != "" {
		t.Errorf("OutputsText() with no outputs = %q, want \"\"", got)
	}
	// Upstream's lines, from toolkit.ts, without chalk's colour.
	got := OutputsText("MyStage/MyStack", map[string]string{"TopicName": "topic", "BucketName": "bucket"})
	if want := "Outputs:\nMyStage/MyStack.BucketName = bucket\nMyStage/MyStack.TopicName = topic"; got != want {
		t.Errorf("OutputsText() = %q, want %q", got, want)
	}
}
