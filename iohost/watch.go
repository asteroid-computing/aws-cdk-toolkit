// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

// WatchSettings is the payload of the message that gives the settings a watch action observes files with (CDK_TOOLKIT_I5310).
type WatchSettings struct {
	// WatchDir is the directory observed for file changes, as the options give it, or the process's working directory.
	WatchDir string

	// Includes are the glob patterns of the files observed, relative to WatchDir.
	Includes []string

	// Excludes are the glob patterns of the files and directories ignored, relative to WatchDir: the options' or the defaults, then those always ignored.
	Excludes []string
}

// FileWatchEvent is the payload of the messages that report a file or directory a watch action observes (CDK_TOOLKIT_I5311), or a change to one (CDK_TOOLKIT_I5312 and CDK_TOOLKIT_I5313).
type FileWatchEvent struct {
	// Event is what happened to the path, by chokidar's names: "add" or "addDir" for a file or directory found or added, "change" for a file changed, and "unlink" or "unlinkDir" for a file or directory removed.
	Event string

	// Path is the path relative to the watch directory, with the platform's separators; the watch directory itself is "".
	Path string
}
