// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

// Action is the toolkit action a message comes from.
// The values are upstream's action names.
type Action string

const (
	ActionAssembly      Action = "assembly"
	ActionBootstrap     Action = "bootstrap"
	ActionSynth         Action = "synth"
	ActionList          Action = "list"
	ActionDiff          Action = "diff"
	ActionDeploy        Action = "deploy"
	ActionDrift         Action = "drift"
	ActionRollback      Action = "rollback"
	ActionPublishAssets Action = "publish-assets"
	ActionWatch         Action = "watch"
	ActionDestroy       Action = "destroy"
	ActionDoctor        Action = "doctor"
	ActionGC            Action = "gc"
	ActionImport        Action = "import"
	ActionMetadata      Action = "metadata"
	ActionInit          Action = "init"
	ActionMigrate       Action = "migrate"
	ActionRefactor      Action = "refactor"
	ActionDiagnose      Action = "diagnose"
	ActionOrphan        Action = "orphan"
	ActionFlags         Action = "flags"
	ActionValidate      Action = "validate"

	// ActionNotices is the action of the messages toolkit.Notices sends; upstream forces it onto its notices' messages, though it isn't one of upstream's toolkit actions.
	ActionNotices Action = "notices"
)
