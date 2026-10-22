// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// maxHookMessage is how many characters of a hook's message are kept, in UTF-16 code units, as JavaScript counts them.
const maxHookMessage = 400

// IsFailedHookStatus reports whether a hook in status s failed.
func IsFailedHookStatus(s types.HookStatus) bool {
	return s == types.HookStatusHookCompleteFailed || s == types.HookStatusHookFailed
}

// FormatHookResult returns a hook result's failure details for people to read, or false when it has none: upstream's formatHookResultDetails.
//
// Guard hooks report their details as annotations, which are written as a list of the rules that failed, with their messages and remediations.
// Other hooks, such as Lambda hooks, report them in the result's own status reason, which is used when no annotation failed and the hook did.
// Messages have their white space collapsed and are cut at 400 characters.
func FormatHookResult(status types.HookStatus, reason string, annotations []types.Annotation) (string, bool) {
	var lines []string
	for _, a := range annotations {
		if a.Status != types.AnnotationStatusFailed {
			continue
		}
		if lines == nil {
			lines = []string{"NonCompliant Rules:", ""}
		}
		if name := aws.ToString(a.AnnotationName); name != "" {
			lines = append(lines, "["+name+"]")
		}
		if msg := aws.ToString(a.StatusMessage); msg != "" {
			lines = append(lines, "• "+NormalizeHookMessage(msg))
		}
		if msg := aws.ToString(a.RemediationMessage); msg != "" {
			lines = append(lines, "Remediation: "+NormalizeHookMessage(msg))
		}
		lines = append(lines, "")
	}
	if lines != nil {
		return strings.TrimRightFunc(strings.Join(lines, "\n"), isJSSpace), true
	}
	if IsFailedHookStatus(status) && reason != "" {
		return NormalizeHookMessage(reason), true
	}
	return "", false
}

// NormalizeHookMessage trims msg, collapses its runs of white space to one space, and cuts it at 400 characters, marking the cut: upstream's normalizeHookMessage.
func NormalizeHookMessage(msg string) string {
	msg = strings.Join(strings.FieldsFunc(msg, isJSSpace), " ")
	n := 0
	for i, r := range msg {
		n += utf16.RuneLen(r)
		if n > maxHookMessage {
			return msg[:i] + "[...truncated]"
		}
	}
	return msg
}

// isJSSpace reports whether r is white space or a line terminator to JavaScript, which its trim and \s match.
func isJSSpace(r rune) bool {
	return r == '\ufeff' || unicode.Is(unicode.Zs, r) || strings.ContainsRune("\t\n\v\f\r\u2028\u2029", r)
}

// HookResultDetails fetches the failure details of a hook's invocation with GetHookResult, and formats them: upstream's fetchHookResultDetails.
// When the fetch fails it warns, so that people know more detail exists, and returns false, as it does when the result has no details.
func HookResultDetails(ctx context.Context, cfn CloudFormation, io *iohelper.Helper, invocationID string) (string, bool, error) {
	out, err := cfn.GetHookResult(ctx, &cloudformation.GetHookResultInput{HookResultId: aws.String(invocationID)})
	if err != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return "", false, io.Warnf(ctx, "Could not fetch extra detail for Hook invocation %s (%s). Run again with -v to see the full error.", invocationID, errorMessage(err))
	}
	d, ok := FormatHookResult(out.Status, aws.ToString(out.HookStatusReason), out.Annotations)
	return d, ok, nil
}
