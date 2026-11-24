// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"slices"
	"strings"
	"testing"
)

// The tests below are upstream's cloud-assembly-api stack-trace.test.ts.

func TestFirstUserFrame(t *testing.T) {
	tests := []struct {
		name  string
		trace []string
		want  stackFrame
	}{
		{"simple trace", []string{"...new Queue in aws-cdk-lib...", "myFunction (/path/to/project/myfile.ts:10:5)", "...jsii runtime..."}, stackFrame{fileName: "/path/to/project/myfile.ts", sourceLocation: "10:5", functionName: "myFunction"}},
		{"jsii client trace", []string{"...aws-cdk-lib...", "(no user code in 10 frames, use --stack-trace-limit to capture more)", "<module> (/Users/otaviom/jsii/fubanga/app.py:28)"}, stackFrame{fileName: "/Users/otaviom/jsii/fubanga/app.py", sourceLocation: "28", functionName: "<module>"}},
		{"a captured trace's message line", []string{"Error: boom", "...aws-cdk-lib...", "myFunction (/p/app.ts:3:7)"}, stackFrame{fileName: "/p/app.ts", sourceLocation: "3:7", functionName: "myFunction"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, ok := firstUserFrame(strings.Join(tt.trace, "\n")); !ok || got != tt.want {
				t.Errorf("firstUserFrame = %+v, %v, want %+v", got, ok, tt.want)
			}
		})
	}
	t.Run("none when no frame looks like user code", func(t *testing.T) {
		for _, trace := range []string{"...aws-cdk-lib...\nat internal", ""} {
			if got, ok := firstUserFrame(trace); ok {
				t.Errorf("firstUserFrame(%q) = %+v", trace, got)
			}
		}
	})
}

func TestIsUserCodeFrame(t *testing.T) {
	for frame, want := range map[string]bool{
		"myFunction (/p/app.ts:1:1)":  true,
		"new MyStack (/p/app.ts:1:1)": true,
		"...aws-cdk-lib...":           false,
		// The redaction placeholder must not be mistaken for a frame; the '(' is not preceded by a space.
		"(no user code in 10 frames, use --stack-trace-limit to capture more)": false,
		"/p/app.ts:1:1": false,
	} {
		if got := isUserCodeFrame(frame); got != want {
			t.Errorf("isUserCodeFrame(%q) = %v, want %v", frame, got, want)
		}
	}
}

func TestParseFrame(t *testing.T) {
	tests := []struct {
		name, frame string
		want        stackFrame
	}{
		{"prefers a function's alias over its name", "SomeClass.fruit [as banana] (/Users/otaviom/jsii/fubanga/app.ts:28)", stackFrame{fileName: "/Users/otaviom/jsii/fubanga/app.ts", sourceLocation: "28", functionName: "SomeClass.banana"}},
		{"renames Object.<anonymous> to <anonymous>", "Object.<anonymous> (/p/app.ts:1:2)", stackFrame{fileName: "/p/app.ts", sourceLocation: "1:2", functionName: "<anonymous>"}},
		{"keeps a Windows drive letter in the file name", `f (C:\proj\app.ts:10:5)`, stackFrame{fileName: `C:\proj\app.ts`, sourceLocation: "10:5", functionName: "f"}},
		{"a line without a column", "<module> (/p/app.py:28)", stackFrame{fileName: "/p/app.py", sourceLocation: "28", functionName: "<module>"}},
		// As upstream, a frame without a line has no file name either.
		{"no source location", "someFunction ()", stackFrame{functionName: "someFunction"}},
		{"a file without a line", "someFunction (/p/app.ts)", stackFrame{functionName: "someFunction"}},
		// Upstream takes "/p/app.ts:10" as the function and leaves the file empty; the port takes it as the frame of a file.
		{"a frame without parentheses", "/p/app.ts:10:5", stackFrame{fileName: "/p/app.ts", sourceLocation: "10:5", functionName: "<entry>"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseFrame(tt.frame); got != tt.want {
				t.Errorf("parseFrame(%q) = %+v, want %+v", tt.frame, got, tt.want)
			}
		})
	}
}

// frames renders frames as the constructs library records them.
func frames(fs ...stackFrame) []string {
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.functionName + " (" + f.fileName + ":" + f.sourceLocation + ")"
	}
	return out
}

// Upstream's tests render without indentation; the port renders only as the toolkit does, indented.
func TestRenderJustMyCode(t *testing.T) {
	hint := "    (no user code in 10 frames, use --stack-trace-limit to capture more)"
	tests := []struct {
		name  string
		trace []string
		want  []string
	}{
		{
			"renders namespaced packages correctly",
			frames(
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/core/lib/asset-staging.js", functionName: "AssetStaging.bundle", sourceLocation: "2:512"},
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/aws-lambda/lib/function.js", functionName: "new Function2", sourceLocation: "1:16236"},
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/core/lib/prop-injectable.js", functionName: "new Function2", sourceLocation: "1:726"},
				stackFrame{fileName: "/path/to/project/node_modules/@aws-cdk/aws-lambda-python-alpha/lib/function.ts", functionName: "new PythonFunction", sourceLocation: "70:5"},
				stackFrame{fileName: "/path/to/project/myfile.js", functionName: "new PythonFunction", sourceLocation: "70:5"},
			),
			[]string{
				"    ...aws-cdk-lib, new PythonFunction in @aws-cdk/aws-lambda-python-alpha...",
				"    at new PythonFunction (/path/to/project/myfile.js:70:5)",
			},
		},
		{
			"hides decorator files",
			frames(
				stackFrame{fileName: "/path/to/project/aws-cdk-lib/aws-s3/lib/bucket.js", functionName: "new Bucket2", sourceLocation: "2:512"},
				stackFrame{fileName: "/path/to/project/aws-cdk-lib/core/lib/prop-injectable.js", functionName: "new Bucket2", sourceLocation: "2:512"},
				stackFrame{fileName: "/path/to/project/aws-cdk-lib/aws-lambda/lib/private/no-box-stack-traces.js", functionName: "new Bucket2", sourceLocation: "1:16236"},
				stackFrame{fileName: "/path/to/project/myfile.js", functionName: "main", sourceLocation: "70:5"},
			),
			[]string{
				"    at new Bucket2 (/path/to/project/aws-cdk-lib/aws-s3/lib/bucket.js:2:512)",
				"    at main (/path/to/project/myfile.js:70:5)",
			},
		},
		{
			// Upstream's function collapses these only in the jsii kernel's process, which sets the global it finds them by; in the toolkit's, as here, they are user code.
			"keeps the jsii kernel's frames, as upstream's toolkit does",
			frames(
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/aws-sqs/lib/queue.js", functionName: "new Queue", sourceLocation: "2:512"},
				stackFrame{fileName: "/path/to/project/myfile.ts", functionName: "myFunction", sourceLocation: "10:5"},
				stackFrame{fileName: "/private/var/folders/zv/tmpjph88goj/lib/program.js", functionName: "Kernel._Kernel_create", sourceLocation: "1:61224"},
			),
			[]string{
				"    ...new Queue in aws-cdk-lib...",
				"    at myFunction (/path/to/project/myfile.ts:10:5)",
				"    at Kernel._Kernel_create (/private/var/folders/zv/tmpjph88goj/lib/program.js:1:61224)",
			},
		},
		{
			"does not filter user bundled code (e.g. esbuild output)",
			frames(
				stackFrame{fileName: "/path/to/project/dist/bundle.js", functionName: "MyStack.constructor", sourceLocation: "1:84320"},
				stackFrame{fileName: "/path/to/project/dist/bundle.js", functionName: "createApp", sourceLocation: "1:91000"},
			),
			[]string{
				"    at MyStack.constructor (/path/to/project/dist/bundle.js:1:84320)",
				"    at createApp (/path/to/project/dist/bundle.js:1:91000)",
			},
		},
		{
			"adds a hint if there are not enough stack frames to see Just My Code",
			frames(
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/core/lib/asset-staging.js", functionName: "AssetStaging.bundle", sourceLocation: "2:512"},
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/aws-lambda/lib/function.js", functionName: "new Function2", sourceLocation: "1:16236"},
				stackFrame{fileName: "/path/to/project/node_modules/aws-cdk-lib/core/lib/prop-injectable.js", functionName: "new Function2", sourceLocation: "1:726"},
				stackFrame{fileName: "/path/to/project/node_modules/@aws-cdk/aws-lambda-python-alpha/lib/function.ts", functionName: "new PythonFunction", sourceLocation: "70:5"},
			),
			[]string{"    ...aws-cdk-lib, @aws-cdk/aws-lambda-python-alpha...", hint},
		},
		{
			"collapses node internals",
			[]string{"processTicksAndRejections (node:internal/process/task_queues:95:5)", "Module._compile (node:internal/modules/cjs/loader:1256:14)", "main (/p/app.js:1:1)"},
			[]string{"    ...node internals...", "    at main (/p/app.js:1:1)"},
		},
		{"an empty trace", []string{}, []string{hint}},
		// Frames without parentheses are file-only frames, where upstream renders them as "at node:internal/x:1 (:)" and "at /app/x.js:10 (:)".
		{"a bare frame of node's internals", []string{"node:internal/x:1:2", "main (/p/app.js:1:1)"}, []string{"    ...node internals...", "    at main (/p/app.js:1:1)"}},
		{"a bare frame of the user's code", []string{"/app/x.js:10:5"}, []string{"    at <entry> (/app/x.js:10:5)"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := renderJustMyCode(tt.trace); !slices.Equal(got, tt.want) {
				t.Errorf("renderJustMyCode =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}
