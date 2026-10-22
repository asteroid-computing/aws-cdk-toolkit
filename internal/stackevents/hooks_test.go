// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

func failedAnnotation(name, msg, remediation string) types.Annotation {
	a := types.Annotation{AnnotationName: aws.String(name), Status: types.AnnotationStatusFailed, StatusMessage: aws.String(msg)}
	if remediation != "" {
		a.RemediationMessage = aws.String(remediation)
	}
	return a
}

func TestFormatHookResult(t *testing.T) {
	tests := []struct {
		name        string
		status      types.HookStatus
		reason      string
		annotations []types.Annotation
		want        string
		wantOK      bool
	}{
		{
			name:   "several failed annotations",
			status: "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{
				failedAnnotation("AWS_S3_Bucket_PublicAccessBlock", "PublicAccessBlock configuration is missing.", ""),
				failedAnnotation("AWS_S3_Bucket_Encryption", "Bucket encryption is not configured.", "Enable AES256 encryption."),
				{AnnotationName: aws.String("AWS_S3_Bucket_Versioning"), Status: types.AnnotationStatusPassed, StatusMessage: aws.String("Versioning is enabled.")},
			},
			want:   "NonCompliant Rules:\n\n[AWS_S3_Bucket_PublicAccessBlock]\n• PublicAccessBlock configuration is missing.\n\n[AWS_S3_Bucket_Encryption]\n• Bucket encryption is not configured.\nRemediation: Enable AES256 encryption.",
			wantOK: true,
		},
		{
			name:        "white space collapsed in the status message",
			status:      "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{failedAnnotation("AWS_S3_Bucket_Rule", "  Line 1\n  Line 2\n\n  Line 3   ", "")},
			want:        "NonCompliant Rules:\n\n[AWS_S3_Bucket_Rule]\n• Line 1 Line 2 Line 3",
			wantOK:      true,
		},
		{
			name:        "white space collapsed in the remediation",
			status:      "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{failedAnnotation("AWS_S3_Bucket_Rule", "Non-compliant.", "\n    Do this.\n    Then do that.\n  ")},
			want:        "NonCompliant Rules:\n\n[AWS_S3_Bucket_Rule]\n• Non-compliant.\nRemediation: Do this. Then do that.",
			wantOK:      true,
		},
		{
			name:        "a long status message cut at 400",
			status:      "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{failedAnnotation("AWS_S3_Bucket_Rule", strings.Repeat("A", 500), "")},
			want:        "NonCompliant Rules:\n\n[AWS_S3_Bucket_Rule]\n• " + strings.Repeat("A", 400) + "[...truncated]",
			wantOK:      true,
		},
		{
			name:        "a long remediation cut at 400",
			status:      "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{failedAnnotation("AWS_S3_Bucket_Rule", "Non-compliant.", strings.Repeat("B", 500))},
			want:        "NonCompliant Rules:\n\n[AWS_S3_Bucket_Rule]\n• Non-compliant.\nRemediation: " + strings.Repeat("B", 400) + "[...truncated]",
			wantOK:      true,
		},
		{
			name:        "exactly 400 not cut",
			status:      "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{failedAnnotation("AWS_S3_Bucket_Rule", strings.Repeat("C", 400), "")},
			want:        "NonCompliant Rules:\n\n[AWS_S3_Bucket_Rule]\n• " + strings.Repeat("C", 400),
			wantOK:      true,
		},
		{
			name:        "characters counted as JavaScript counts them",
			status:      "HOOK_COMPLETE_FAILED",
			annotations: []types.Annotation{failedAnnotation("R", strings.Repeat("é", 399)+"😀", "")},
			want:        "NonCompliant Rules:\n\n[R]\n• " + strings.Repeat("é", 399) + "[...truncated]",
			wantOK:      true,
		},
		{name: "a failed hook's own reason", status: "HOOK_FAILED", reason: " Lambda\nsaid no ", want: "Lambda said no", wantOK: true},
		{name: "no details", status: "HOOK_COMPLETE_FAILED"},
		{name: "a reason, but the hook didn't fail", status: "HOOK_COMPLETE_SUCCEEDED", reason: "fine"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := FormatHookResult(tt.status, tt.reason, tt.annotations)
			if got != tt.want || ok != tt.wantOK {
				t.Errorf("FormatHookResult() = %q, %v; want %q, %v", got, ok, tt.want, tt.wantOK)
			}
		})
	}
}
