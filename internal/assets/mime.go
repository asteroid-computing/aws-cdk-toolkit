// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"strings"
)

// contentType returns the content type of the file at path, which a file asset is uploaded with: the type mime 2.6.0's getType gives, as upstream's file handler asks it, or application/octet-stream when it gives none.
func contentType(path string) string {
	if t := mimeType(path); t != "" {
		return t
	}
	return "application/octet-stream"
}

// mimeType is mime 2.6.0's getType: the type of the extension after the last dot of path's last element, case-insensitively, from the types of mime's standard and other lists in mimeTypes, or "" when there is none.
// A name with no dot, or whose only dot starts it, such as ".png", has no type, unless path is the name alone.
func mimeType(path string) string {
	last := strings.ToLower(path[strings.LastIndexAny(path, `/\`)+1:])
	ext := last[strings.LastIndex(last, ".")+1:]
	hasPath := len(last) < len(path)
	hasDot := len(ext) < len(last)-1
	if !hasDot && hasPath {
		return ""
	}
	return mimeTypes[ext]
}
