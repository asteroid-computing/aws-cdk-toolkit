// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"fmt"
	"slices"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
)

// The parseLambdaLogEvents tests from upstream's resource-investigation.test.ts.

func messages(lines ...string) []types.FilteredLogEvent {
	var out []types.FilteredLogEvent
	for _, l := range lines {
		out = append(out, types.FilteredLogEvent{Message: aws.String(l)})
	}
	return out
}

func TestLambdaLogLines(t *testing.T) {
	for _, tt := range []struct {
		name   string
		events []types.FilteredLogEvent
		want   []string
	}{
		{
			"strips the timestamp and request ID of text-format lines and aligns the level",
			messages("2026-06-19T18:25:11.112Z\treq-1\tERROR\tBoom: it failed", "2026-06-19T18:25:11.113Z\treq-1\tINFO\tall good"),
			[]string{"ERROR Boom: it failed", "INFO  all good"},
		},
		{
			"drops Lambda's platform lines",
			messages("INIT_START Runtime Version: nodejs:20.v101", "START RequestId: req-1 Version: $LATEST", "2026-06-19T18:25:11.112Z\treq-1\tERROR\tthe real error", "END RequestId: req-1", "REPORT RequestId: req-1\tDuration: 1009 ms"),
			[]string{"ERROR the real error"},
		},
		{
			"keeps INFO-level output",
			messages("2026-06-19T18:25:11.113Z\treq-1\tINFO\tResponse body: {\"Status\":\"FAILED\",\"Data\":{\"error\":\"x\"}}"),
			[]string{`INFO  Response body: {"Status":"FAILED","Data":{"error":"x"}}`},
		},
		{
			"normalizes JSON-format events",
			messages(`{"timestamp":"2026-06-19T18:25:11.112Z","level":"ERROR","requestId":"req-1","message":"Boom: it failed"}`, `{"level":"INFO","message":"all good"}`),
			[]string{"ERROR Boom: it failed", "INFO  all good"},
		},
		{
			"drops JSON platform events",
			messages(`{"time":"2026-06-19T18:25:11Z","type":"platform.report","record":{"metrics":{"maxMemoryUsedMB":74}}}`, `{"level":"ERROR","message":"kept"}`),
			[]string{"ERROR kept"},
		},
		{
			"writes a JSON error with its stack trace",
			messages(`{"level":"ERROR","errorMessage":"KeyError: foo","stackTrace":["  at a","  at b"]}`),
			[]string{"ERROR KeyError: foo\n  at a\n  at b"},
		},
		{"keeps malformed JSON as it is", messages("{not valid json"), []string{"{not valid json"}},
		{
			"keeps plain lines as they are",
			messages("a plain stdout line with no structure", "  at SomeStackFrame (file.js:1:2)"),
			[]string{"a plain stdout line with no structure", "  at SomeStackFrame (file.js:1:2)"},
		},
		{
			"handles text, JSON, platform and plain lines together",
			messages("START RequestId: req-1 Version: $LATEST", "2026-06-19T18:25:11.112Z\treq-1\tWARN\ttext line", `{"level":"ERROR","message":"json line"}`, "bare line"),
			[]string{"WARN  text line", "ERROR json line", "bare line"},
		},
		{"skips events without a message", []types.FilteredLogEvent{{}, {Message: aws.String("kept")}}, []string{"kept"}},
		{"writes a JSON object of another shape as it is", messages(`{"level":"WARN","other":1}`), []string{`WARN  {"level":"WARN","other":1}`}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := lambdaLogLines(tt.events); !slices.Equal(got, tt.want) {
				t.Errorf("lambdaLogLines = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTrimToRecentLines(t *testing.T) {
	var lines []string
	for i := range 75 {
		lines = append(lines, fmt.Sprint("line ", i))
	}
	got := trimToRecentLines(lines)
	if len(got) != 51 || got[0] != "... (25 earlier lines omitted)" || got[1] != "line 25" || got[50] != "line 74" {
		t.Errorf("trimToRecentLines of 75 lines = %q, want the omission line and the last 50", got)
	}
	if got := trimToRecentLines([]string{"only line"}); !slices.Equal(got, []string{"only line"}) {
		t.Errorf("trimToRecentLines of one line = %q, want it alone", got)
	}
}
