// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

const (
	// maxLogLines is the most log lines a context shows: the most recent, after a line counting the rest.
	maxLogLines = 50

	// maxLogPages is the most pages of FilterLogEvents a log read follows, past which the lines shown are the last of those read.
	maxLogPages = 10

	// logPageLimit is the most events a page of FilterLogEvents holds.
	logPageLimit = 1000
)

// filterLogEvents reads the events in, following the next token for up to [maxLogPages] pages, since a page may hold fewer events than there are, or none, while more remain.
// When a page fails after events were read, it keeps them, with a debug message that the investigation, named by investigation, shows only the pages before it; it fails only when no events were read.
func (x investigator) filterLogEvents(ctx context.Context, investigation string, in *cloudwatchlogs.FilterLogEventsInput) ([]types.FilteredLogEvent, error) {
	in.Limit = aws.Int32(logPageLimit)
	var events []types.FilteredLogEvent
	for page := range maxLogPages {
		out, err := x.c.logs.FilterLogEvents(ctx, in)
		if err != nil {
			if len(events) == 0 {
				return nil, err
			}
			if err := x.debugf(ctx, "%s: failed to fetch page %d of the logs from %s, so only the pages before it are shown: %s", investigation, page+1, aws.ToString(in.LogGroupName), errorMessage(err)); err != nil {
				return nil, err
			}
			return events, nil
		}
		events = append(events, out.Events...)
		if aws.ToString(out.NextToken) == "" {
			break
		}
		in.NextToken = out.NextToken
	}
	return events, nil
}

// trimToRecentLines returns the last [maxLogLines] lines, after a line saying how many came before them, when there were more: upstream's trimToRecentLines.
func trimToRecentLines(lines []string) []string {
	if len(lines) <= maxLogLines {
		return lines
	}
	omitted := len(lines) - maxLogLines
	return append([]string{fmt.Sprintf("... (%d earlier lines omitted)", omitted)}, lines[omitted:]...)
}

// lambdaPlatformLine matches the lines of Lambda's text log format that carry nothing of the function's own.
var lambdaPlatformLine = regexp.MustCompile(`^(INIT_START|START RequestId:|END RequestId:|REPORT RequestId:)`)

// isoTimestamp matches the start of an ISO 8601 time, which begins each line of Lambda's text log format.
var isoTimestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T`)

// lambdaLogLines returns the lines of Lambda log events, as "LEVEL message", without the time and request ID of the text format, and without Lambda's own platform lines: upstream's parseLambdaLogEvents.
// A line in neither of Lambda's formats is kept as it is.
func lambdaLogLines(events []types.FilteredLogEvent) []string {
	var out []string
	for _, e := range events {
		if e.Message == nil {
			continue
		}
		if line, ok := lambdaLogLine(*e.Message); ok {
			out = append(out, line)
		}
	}
	return out
}

// lambdaLogLine returns a Lambda log line as lambdaLogLines shows it, and false for a line to drop.
func lambdaLogLine(raw string) (string, bool) {
	trimmed := strings.TrimRightFunc(raw, unicode.IsSpace)
	if line, ok := lambdaJSONLine(trimmed); ok {
		return line, line != ""
	}
	if lambdaPlatformLine.MatchString(trimmed) {
		return "", false
	}
	if parts := strings.Split(trimmed, "\t"); len(parts) >= 4 && isoTimestamp.MatchString(parts[0]) {
		return leveled(parts[2], strings.Join(parts[3:], "\t")), true
	}
	return trimmed, true
}

// lambdaJSONLine returns a line of Lambda's JSON log format as "LEVEL message", or "" for a platform event, and false when the line isn't a JSON object.
func lambdaJSONLine(line string) (string, bool) {
	if !strings.HasPrefix(line, "{") {
		return "", false
	}
	v, err := cfntemplate.ParseJSON([]byte(line))
	if err != nil {
		return "", false
	}
	o, ok := v.(*cfntemplate.Object)
	if !ok {
		return "", false
	}
	str := func(key string) (string, bool) {
		v, _ := o.Get(key)
		s, ok := v.(string)
		return s, ok
	}
	if t, ok := str("type"); ok && strings.HasPrefix(t, "platform.") {
		return "", true
	}
	level, _ := str("level")
	message, ok := str("message")
	if !ok {
		if em, isString := str("errorMessage"); isString {
			message = em
			if trace, _ := o.Get("stackTrace"); trace != nil {
				if frames, isArray := trace.([]any); isArray {
					parts := []string{em}
					for _, f := range frames {
						// Array.prototype.join writes null as nothing.
						if f == nil {
							parts = append(parts, "")
							continue
						}
						parts = append(parts, cfntemplate.ToString(f))
					}
					message = strings.Join(parts, "\n")
				}
			}
		} else {
			message = line
		}
	}
	if level == "" {
		return message, true
	}
	return leveled(level, message), true
}

// leveled returns "LEVEL message", the level padded to five characters so that lines align.
func leveled(level, message string) string {
	if n := len([]rune(level)); n < 5 {
		level += strings.Repeat(" ", 5-n)
	}
	return level + " " + message
}
