// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package refactor detects resources moved or renamed between the deployed stacks and the synthesized ones, and moves them with CloudFormation's stack refactors, as upstream's api/refactoring does.
// The diff uses the detection for its moves, and the refactor action all of it.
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
//
// # Execution
//
// An [Executor] turns an environment's detected moves into a stack refactor.
// [Executor.StackDefinitions] gives the templates the stacks will have, uploading those too large to send, and [Executor.Execute] creates the refactor, executes it, and waits for it and for its stacks, through the role that deploys the environment's stacks.
// It departs from upstream in these places:
//
//   - the deploy role is found for environment-agnostic stacks too, since the stacks of a [Context] are those whose resolved environment is its own, where upstream compares the environments of the manifest, finds no role, and uses the base credentials;
//   - a template's size is measured in bytes, as CloudFormation measures it, where upstream measures UTF-16 code units, so that a template with enough text outside ASCII is sent as a body and rejected;
//   - the waits poll every 6 seconds, as upstream's do, for as long as the context allows, where upstream's stop after 600 seconds while CloudFormation carries on;
//   - every status that CloudFormation doesn't move on from ends the wait, ROLLBACK_FAILED and OBSOLETE included, where upstream's go on waiting for those until their limit;
//   - a call that fails while waiting ends the wait, where upstream's goes on polling for most errors until its limit;
//   - a failed execution's message names its execution status, where upstream's names the creation's.
package refactor

import (
	"cmp"
	"maps"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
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

	// AssumeRoleARN is a local stack's deploy role, as the manifest gives it, its placeholders not replaced; it is empty for a stack without one, and for a deployed stack.
	AssumeRoleARN string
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

// Type returns the resource's type, or "Unknown" when its template gives none: upstream's getType.
func (l Location) Type() string {
	res, _ := member(section(l.Stack.Template, "Resources"), l.LogicalID)
	t, _ := member(res, "Type")
	s, _ := t.(string)
	return cmp.Or(s, "Unknown")
}

func (l Location) cloudFormation() *types.ResourceLocation {
	return &types.ResourceLocation{StackName: aws.String(l.Stack.Name), LogicalResourceId: aws.String(l.LogicalID)}
}

// Mapping is a resource's move, from its deployed location to its local one: upstream's ResourceMapping.
type Mapping struct {
	Source, Destination Location
}

// Typed returns the mapping as the resource's type and its construct paths: upstream's toTypedMapping.
func (m Mapping) Typed() cfndiff.TypedMapping {
	return cfndiff.TypedMapping{Type: m.Source.Type(), SourcePath: m.Source.Path(), DestinationPath: m.Destination.Path()}
}

// Overrides returns the mappings that resources, from each source to its destination, names, a source among the deployed stacks and a destination among the local ones, in the order of the sources' names.
// A location is "<stack name>.<logical ID>" or a construct path.
//
// It fails with a [cdkerr.KindToolkit] error with Code "ResourceLocationNotFound" for a location that names no resource, as upstream's getResourceLocation does.
func Overrides(resources map[string]string, deployed, local []*Stack) ([]Mapping, error) {
	var out []Mapping
	for _, source := range slices.Sorted(maps.Keys(resources)) {
		src, err := findLocation(source, deployed)
		if err != nil {
			return nil, err
		}
		dst, err := findLocation(resources[source], local)
		if err != nil {
			return nil, err
		}
		out = append(out, Mapping{Source: src, Destination: dst})
	}
	return out, nil
}

// findLocation returns the first resource of stacks that location names, by its stack's name and its logical ID, or by its construct path.
func findLocation(location string, stacks []*Stack) (Location, error) {
	// Upstream splits the location at every dot and keeps the first two parts.
	parts := strings.Split(location, ".")
	for _, s := range stacks {
		resources := section(s.Template, "Resources")
		if len(parts) > 1 && s.Name == parts[0] {
			if r, ok := resources.Get(parts[1]); ok && r != nil {
				return Location{Stack: s, LogicalID: parts[1]}, nil
			}
		}
		for _, id := range resources.Keys() {
			r, _ := resources.Get(id)
			md, _ := member(r, "Metadata")
			if p, ok := member(md, "aws:cdk:path"); ok && p == location {
				return Location{Stack: s, LogicalID: id}, nil
			}
		}
	}
	return Location{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ResourceLocationNotFound", Msg: "Cannot find resource in location " + location}
}
