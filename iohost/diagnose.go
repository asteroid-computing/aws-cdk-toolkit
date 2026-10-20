// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import "github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"

// DiagnosedStack is the diagnosis of one stack: upstream's DiagnosedStack, the payload of the messages that report it (CDK_TOOLKIT_I9500, CDK_TOOLKIT_E9500 and CDK_TOOLKIT_W9501), and an entry of the diagnose action's result.
type DiagnosedStack struct {
	// StackName is the name of the stack in CloudFormation.
	StackName string

	// HierarchicalID is the stack's hierarchical ID, such as "Prod/Service".
	HierarchicalID string

	// Result is what the diagnosis found.
	Result StackDiagnosis
}

// DiagnosisKind is the outcome of a stack's diagnosis; its values are upstream's.
type DiagnosisKind string

// The outcomes of a diagnosis.
const (
	// DiagnosisNoProblem is a diagnosis that found nothing wrong.
	DiagnosisNoProblem DiagnosisKind = "no-problem"

	// DiagnosisProblem is a diagnosis that found a problem, which [StackDiagnosis.Problem] describes.
	DiagnosisProblem DiagnosisKind = "problem"

	// DiagnosisError is a diagnosis that couldn't be made, which [StackDiagnosis.Message] explains.
	DiagnosisError DiagnosisKind = "error-diagnosing"
)

// StackDiagnosis is what a stack's diagnosis found: upstream's StackDiagnosis union, as a struct with a kind (M.9-D1).
type StackDiagnosis struct {
	Kind DiagnosisKind

	// Problem is the problem found, for a diagnosis of kind [DiagnosisProblem]: the same type a failed deployment's error carries as [cdkerr.Error.Diagnosis].
	Problem *cdkerr.Diagnosis

	// Message says why the diagnosis couldn't be made, for a diagnosis of kind [DiagnosisError].
	Message string

	// Err is the error that stopped a diagnosis of kind [DiagnosisError], if one did, such as AWS denying access; upstream keeps only its message.
	Err error
}
