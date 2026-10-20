// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"testing"
)

// TestMimeType checks mime 2.6.0's getType rules, over a table of its own, since the generated one is empty until ./walle upstream mime has run.
func TestMimeType(t *testing.T) {
	old := mimeTypes
	t.Cleanup(func() { mimeTypes = old })
	mimeTypes = map[string]string{"txt": "text/plain", "png": "image/png"}
	for path, want := range map[string]string{
		"/simple/cdk.out/plain_text.txt": "text/plain",
		"/simple/cdk.out/IMAGE.PNG":      "image/png",
		`C:\cdk.out\image.png`:           "image/png",
		"/dir.png/file":                  "",
		`C:\cdk.out\.png`:                "",
		"/simple/cdk.out/.png":           "",
		"/simple/cdk.out/png":            "",
		"/simple/cdk.out/file.":          "",
		"/simple/cdk.out/file.unknown":   "",
		"png":                            "image/png",
		"a.txt":                          "text/plain",
	} {
		if got := mimeType(path); got != want {
			t.Errorf("mimeType(%q) = %q, want %q", path, got, want)
		}
	}
	if got := contentType("/x/file.unknown"); got != "application/octet-stream" {
		t.Errorf("contentType of an unknown extension = %q, want application/octet-stream", got)
	}
	if got := contentType("/x/file.txt"); got != "text/plain" {
		t.Errorf("contentType of a text file = %q, want text/plain", got)
	}
}
