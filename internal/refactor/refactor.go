// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package refactor detects resources moved or renamed between the deployed stacks and the synthesized ones, as upstream's api/refactoring does: the read-only half of its refactor engine, which diff's moves use (J.8-D1, #78).
//
// The refactor action (M.4, #96) builds its execution on top: the stack definitions, the StackRefactor calls and their waits, and the overrides.
//
// # Detection
//
// [Digests] gives each resource a digest: a SHA-256 of its type, its properties with references replaced by markers, and the digests of the resources it depends on, so that a resource keeps its digest when it, or anything it depends on, is renamed or moved to another stack.
// A [Context] groups an environment's deployed and local resources by digest: a digest at different locations before and after is a move, a mapping when it has one location on each side, and ambiguous when it has several on a side, unless the digests of the opposite graph, which cover the resources depending on each, settle it.
// [Group] reads, for each environment the local stacks resolve to, the deployed stacks of the same names.
//
// # Digests
//
// Which resources count as moved depends only on which digests are equal, so the digests are upstream's, JavaScript's semantics included, and feed the hasher upstream's bytes (J.8-D4):
//
//   - an object's keys in the default sort's order, by UTF-16 code units ([cfntemplate.CompareStrings]), each followed by its value;
//   - an array's elements and nothing else, so that [] and {} hash alike;
//   - null as the string "null", so that null and "null" hash alike;
//   - any other value as its JavaScript type name followed by String(value) ([cfntemplate.ToString]), so that 5 and "5" differ, and numbers are written as JavaScript writes them;
//   - the dependencies' digests in the graph's topological order, by Kahn's algorithm over the reverse edges, whose order is that of the templates' members, which [cfntemplate.Object] keeps.
//
// Ref, Fn::GetAtt and an Fn::ImportValue of a known export are references, and an Fn::ImportValue of an export whose value isn't an object is that value; DependsOn members, the Metadata's aws:cdk:path, and resources of type AWS::CDK::Metadata are left out.
// So are __proto__ members, at any depth, because upstream copies each object by assigning its members to a new {}, where assigning __proto__ sets the copy's prototype, or does nothing, rather than adding a member; the dependencies still count those members' references, as upstream's graph reads the parsed template itself.
// testdata/digest/digest.mjs runs upstream's own digest and graph code over the fixture corpus and a table of edge cases, and the tests compare every digest, in order, with the table it writes.
//
// Where upstream fails with a TypeError on a template CloudFormation would reject, detection carries on, as J.4-D10 does for the diff: a member of null, such as a null resource's Type, reads as missing, and a Fn::GetAtt that is neither a list nor a string names no resource.
// A Resources or Outputs section that isn't an object is read as empty, where upstream reads an array's or a string's elements as resources or outputs; so is a deployed template that isn't an object.
// An Fn::ImportValue of a name only Object.prototype has, such as "toString", is not an export, where upstream's lookup finds the prototype's member and hashes the import as null.
//
// # Reading the deployed stacks
//
// [Group] reads the deployed stacks with the base credentials of each environment, through [awsauth.Provider.ForEnvironment] with no role, as upstream does, so detection in an account the base credentials aren't for fails with IncorrectDefaultCredentials, unless a credential plugin gives that account's (J.8-D5).
// Any failure fails the whole detection.
package refactor

import (
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// Stack is a stack as detection sees it: upstream's CloudFormationStack.
type Stack struct {
	// Env is the stack's environment: as the manifest gives it for a local stack, and resolved for a deployed one.
	Env cloudassembly.Environment

	// Name is the stack's name in CloudFormation.
	Name string

	Template *cfntemplate.Object

	// ID is a deployed stack's ARN, and empty for a local one.
	ID string
}

// Location is a resource in a stack: upstream's ResourceLocation.
type Location struct {
	Stack     *Stack
	LogicalID string
}

// String returns the location as "<stack name>.<logical ID>": upstream's toLocationString.
func (l Location) String() string {
	return l.Stack.Name + "." + l.LogicalID
}

// Path returns the resource's construct path, from its Metadata's aws:cdk:path, or else its location: upstream's toPath.
func (l Location) Path() string {
	res, _ := member(section(l.Stack.Template, "Resources"), l.LogicalID)
	md, _ := member(res, "Metadata")
	if p, ok := member(md, "aws:cdk:path"); ok && p != nil {
		return cfntemplate.ToString(p)
	}
	return l.String()
}

// Mapping is a resource's move, from its deployed location to its local one: upstream's ResourceMapping.
type Mapping struct {
	Source, Destination Location
}
