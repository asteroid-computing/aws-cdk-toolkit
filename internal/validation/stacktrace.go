// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// stackFrame is one frame of a stack trace: upstream's StackFrame.
type stackFrame struct {
	fileName     string
	functionName string

	// sourceLocation is "<line>[:<column>]", or empty.
	sourceLocation string
}

// sourceLocationPattern is at most two groups of digits at the end of a frame, each after a colon: the line and column, since a file name can itself hold colons.
var sourceLocationPattern = regexp.MustCompile(`(:[0-9]+){0,2}$`)

// parseFrame parses one frame of a stack trace, a Node-flavoured line such as "<function> (<file>:<line>:<col>)" without Node's leading "at": upstream's StackFrame.parse.
//
// Two of upstream's quirks are kept: a frame that starts with "(" is taken to have no function, and a file without a line has no file name either.
// A frame without parentheses, such as "<file>:<line>:<col>", is a file-only frame, as upstream's documentation of the function says.
// Upstream's code takes all but its last two characters as the function and leaves the file empty, so that "/p/app.ts:10:5" renders as "at /p/app.ts:10 (:)", a defect the port fixes.
func parseFrame(frame string) stackFrame {
	functionName := "<entry>"
	if paren := strings.Index(frame, "("); paren > 0 {
		functionName = frame[:paren-1]
		frame = jsSlice(frame, paren+1, len(frame)-1)
	}
	if functionName == "Object.<anonymous>" {
		functionName = "<anonymous>"
	}
	if as := strings.Index(functionName, " [as "); as > -1 {
		end := strings.Index(functionName[as:], "]")
		if end == -1 {
			end = len(functionName) - 1 // upstream's slice to -1
		} else {
			end += as
		}
		lastPeriod := strings.LastIndex(functionName[:as], ".")
		functionName = functionName[:lastPeriod+1] + jsSlice(functionName, as+5, end)
	}

	// The pattern always matches, perhaps only the empty string, which upstream's slice(0, -0) turns into an empty file name.
	loc := sourceLocationPattern.FindString(frame)
	f := stackFrame{functionName: functionName}
	if loc != "" {
		f.fileName = frame[:len(frame)-len(loc)]
		f.sourceLocation = loc[1:]
	}
	return f
}

// jsSlice returns s[start:end], or the empty string when end is before start, as JavaScript's slice does.
func jsSlice(s string, start, end int) string {
	if end <= start {
		return ""
	}
	return s[start:end]
}

// isUserCodeFrame reports whether a frame of a rendered trace is a call frame, by its containing " (" and ending in ")": upstream's DEFAULT_USER_CODE_FINDER.
// The library's frames were already collapsed by [renderJustMyCode] when the trace was captured.
func isUserCodeFrame(frame string) bool {
	return strings.Contains(frame, " (") && strings.HasSuffix(frame, ")")
}

// firstUserFrame parses the first frame of a newline-separated trace that [isUserCodeFrame] accepts: upstream's StackTrace.findFirstUserFrame.
func firstUserFrame(trace string) (stackFrame, bool) {
	for frame := range strings.SplitSeq(trace, "\n") {
		if isUserCodeFrame(frame) {
			return parseFrame(frame), true
		}
	}
	return stackFrame{}, false
}

var (
	// modulePattern finds "/node_modules/" followed by a scoped package's two path segments, or an unscoped package's one.
	modulePattern = regexp.MustCompile(`(/|\\)node_modules(/|\\)(@[^/\\]+[/\\][^/\\]+|[^@][^/\\]*)`)

	// decoratorPattern finds the constructor decorators aws-cdk-lib wraps constructs in, which hide what's interesting.
	decoratorPattern = regexp.MustCompile(`(/|\\)(prop-injectable|no-box-stack-traces)\.`)
)

// stackTraceLimit is the number of frames the hint for a trace without user code names.
// Upstream names the toolkit process's Error.stackTraceLimit, which a Go process doesn't have, so the port names Node's default.
const stackTraceLimit = 10

// renderJustMyCode renders a trace's frames as Node does, with the frames that aren't the user's own collapsed: upstream's StackTrace.renderJustMyCode, indented.
//
// Frames in node_modules collapse into the package's name, with the function the user's code called into; Node's internals collapse into "node internals"; aws-cdk-lib's decorator frames are dropped.
// Upstream's function also collapses the frames of a jsii runtime, which it finds through a global that only the jsii kernel's own process sets, never the toolkit's, so the port, like upstream's toolkit, leaves them.
// A Go app's annotation traces therefore get a location in the jsii kernel's program.js, as they do in upstream's CLI.
func renderJustMyCode(trace []string) []string {
	stack := make([]stackFrame, len(trace))
	for i, f := range trace {
		stack[i] = parseFrame(f)
	}

	type skippedFrame struct{ functionName, fileName string }
	var lines []string
	var skipped []skippedFrame
	skip := func(s skippedFrame) {
		if !slices.Contains(skipped, s) {
			skipped = append(skipped, s)
		}
	}
	reportSkipped := func(includeFunction bool) {
		if len(skipped) == 0 {
			return
		}
		rendered := make([]string, len(skipped))
		for j, s := range skipped {
			rendered[j] = s.fileName
			// Only the last frame before the user's code shows its function.
			if j == len(skipped)-1 && s.functionName != "" && includeFunction {
				rendered[j] = s.functionName + " in " + s.fileName
			}
		}
		lines = append(lines, "    ..."+strings.Join(rendered, ", ")+"...")
		skipped = nil
	}

	sawMyCode := false
	for i := 0; i < len(stack); {
		frame := stack[i]
		i++
		if decoratorPattern.MatchString(frame.fileName) {
			continue
		}
		if m := modulePattern.FindStringSubmatch(frame.fileName); m != nil {
			for i < len(stack) && strings.Contains(stack[i].fileName, m[0]) {
				i++
			}
			// The last of the package's frames has the function the user's code called into.
			skip(skippedFrame{functionName: stack[i-1].functionName, fileName: m[3]})
		} else if strings.Contains(frame.fileName, "node:") {
			skip(skippedFrame{fileName: "node internals"})
			for i < len(stack) && strings.Contains(stack[i].fileName, "node:") {
				i++
			}
		} else {
			reportSkipped(true)
			lines = append(lines, "    at "+frame.functionName+" ("+frame.fileName+":"+frame.sourceLocation+")")
			sawMyCode = true
		}
	}
	reportSkipped(false)

	if !sawMyCode {
		lines = append(lines, "    (no user code in "+strconv.Itoa(stackTraceLimit)+" frames, use --stack-trace-limit to capture more)")
	}
	return lines
}
