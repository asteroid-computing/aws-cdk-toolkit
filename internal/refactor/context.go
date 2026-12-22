// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// Context is the detection of moves and renames between the deployed stacks and the local ones of one environment: upstream's RefactoringContext, whose execution is [Executor]'s.
type Context struct {
	env       cloudassembly.Environment
	deployed  []*Stack
	local     []*Stack
	mappings  []Mapping
	ambiguous []move
}

// move is a set of possible moves of one resource, its locations before and after, which are one each in the ideal case: upstream's ResourceMove.
type move struct {
	before, after []Location
}

// NewContext detects the moves and renames in env, a resolved environment, from the deployed stacks to the local ones, which are all env's.
//
// Each of overrides settles a move that would be ambiguous, when its source and destination are both among the move's; any other has no effect.
// Unless ignoreModifications is set, a resource may only move or be renamed: when a resource is added, removed or changed, NewContext fails with a [cdkerr.KindToolkit] error with Code "RefactorResourceMismatch", whose message lists the resources only deployed, only local, and different in the two.
func NewContext(env cloudassembly.Environment, deployed, local []*Stack, overrides []Mapping, ignoreModifications bool) (*Context, error) {
	hashes := propertyHashes{}
	moves, err := resourceMoves(deployed, local, false, ignoreModifications, hashes)
	if err != nil {
		return nil, err
	}
	nonAmbiguous, ambiguous := partitionByAmbiguity(slices.Concat(overrides, structuralOverrides(deployed, local, hashes)), moves)
	return &Context{env: env, deployed: deployed, local: local, mappings: resourceMappings(nonAmbiguous), ambiguous: ambiguous}, nil
}

// Env returns the environment the context is for.
func (c *Context) Env() cloudassembly.Environment {
	return c.env
}

// Mappings returns the resources that moved or were renamed unambiguously, each from its deployed location to its local one.
func (c *Context) Mappings() []Mapping {
	return c.mappings
}

// Ambiguous returns the moves the context couldn't settle, each as the paths of the resource's deployed locations and of its local ones: upstream's ambiguousPaths.
func (c *Context) Ambiguous() [][2][]string {
	var out [][2][]string
	for _, m := range c.ambiguous {
		out = append(out, [2][]string{paths(m.before), paths(m.after)})
	}
	return out
}

func paths(locs []Location) []string {
	out := make([]string, len(locs))
	for i, l := range locs {
		out[i] = l.Path()
	}
	return out
}

// structuralOverrides returns the mappings the opposite graph settles, which settle moves the direct graph leaves ambiguous: two identical resources have the same digest, but those depending on them may not, and in the opposite graph a resource's digest covers them.
func structuralOverrides(deployed, local []*Stack, hashes propertyHashes) []Mapping {
	moves, _ := resourceMoves(deployed, local, true, true, hashes)
	nonAmbiguous, _ := partitionByAmbiguity(nil, moves)
	return resourceMappings(nonAmbiguous)
}

// locationGroups is the locations of resources by their digest, in the order the digests first appear.
type locationGroups = ordered[[]Location]

// resourceMoves returns the possible moves from before to after, a move for each digest whose locations differ: upstream's resourceMoves.
// Unless ignoreModifications is set, the two must have the same digests, each at as many locations; otherwise it fails with the RefactorResourceMismatch error.
func resourceMoves(before, after []*Stack, opposite, ignoreModifications bool, hashes propertyHashes) ([]move, error) {
	digestsBefore := resourceDigests(before, opposite, hashes)
	digestsAfter := resourceDigests(after, opposite, hashes)
	if !ignoreModifications && !isomorphic(digestsBefore, digestsAfter) {
		return nil, mismatchError(before, after, digestsBefore, digestsAfter)
	}
	var moves []move
	for _, m := range zip(digestsBefore, digestsAfter) {
		moves = append(moves, removeUnmoved(m))
	}
	return moves, nil
}

// mismatchError is the error of a refactor that adds, removes or changes resources, as upstream writes it.
func mismatchError(before, after []*Stack, digestsBefore, digestsAfter *locationGroups) error {
	message := []string{"A refactor operation cannot add, remove or update resources. Only resource moves and renames are allowed."}
	onlyBefore := locationsOnlyIn(digestsBefore, digestsAfter)
	onlyAfter := locationsOnlyIn(digestsAfter, digestsBefore)
	afterPaths := map[string]bool{}
	for _, l := range onlyAfter {
		afterPaths[l.Path()] = true
	}
	different := map[string]bool{}
	for _, l := range onlyBefore {
		if afterPaths[l.Path()] {
			different[l.Path()] = true
		}
	}
	formatList := func(locs []Location, icon string, keep bool) string {
		var lines []string
		for _, l := range locs {
			if different[l.Path()] == keep {
				lines = append(lines, "  ["+icon+"] "+l.Path())
			}
		}
		slices.SortFunc(lines, cfntemplate.CompareStrings)
		return strings.Join(lines, "\n")
	}
	if s := formatList(onlyBefore, "-", false); s != "" {
		message = append(message, "The following resources are present only in the AWS environment:\n"+s)
	}
	if s := formatList(onlyAfter, "+", false); s != "" {
		message = append(message, "\nThe following resources are present only in your CDK application:\n"+s)
	}
	// Each changed resource is listed twice, once from each side, as upstream lists it.
	if s := formatList(slices.Concat(onlyBefore, onlyAfter), "~", true); s != "" {
		message = append(message, "\nThe following resources are different in your CDK application and the AWS environment:\n"+s)
	}
	message = append(message,
		"",
		"The following stacks were used in the comparison:",
		"  - Deployed: "+stackNames(before),
		"  - Local: "+stackNames(after),
		"",
		"Hint: by default, only deployed stacks that have the same name as a local stack are included.",
		"If you want to include additional deployed stacks for comparison, re-run the command with the option '--additional-stack-name=<STACK>' for each stack.",
	)
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "RefactorResourceMismatch", Msg: strings.Join(message, "\n")}
}

// locationsOnlyIn returns the locations of the digests of a that b doesn't have.
func locationsOnlyIn(a, b *locationGroups) []Location {
	var out []Location
	for _, d := range a.keys {
		if _, ok := b.get(d); !ok {
			out = append(out, a.values[d]...)
		}
	}
	return out
}

func stackNames(stacks []*Stack) string {
	if len(stacks) == 0 {
		return "NONE"
	}
	names := make([]string, len(stacks))
	for i, s := range stacks {
		names[i] = s.Name
	}
	slices.SortFunc(names, cfntemplate.CompareStrings)
	return strings.Join(names, ", ")
}

// isomorphic reports whether a and b have the same digests, each at the same number of locations, wherever they are.
func isomorphic(a, b *locationGroups) bool {
	if len(a.keys) != len(b.keys) {
		return false
	}
	for _, d := range a.keys {
		locs, ok := b.get(d)
		if !ok || len(locs) != len(a.values[d]) {
			return false
		}
	}
	return true
}

// removeUnmoved drops the locations a move has on both sides.
func removeUnmoved(m move) move {
	var common []Location
	for _, b := range m.before {
		if slices.ContainsFunc(m.after, b.equal) {
			common = append(common, b)
		}
	}
	notCommon := func(l Location) bool { return !slices.ContainsFunc(common, l.equal) }
	return move{before: filter(m.before, notCommon), after: filter(m.after, notCommon)}
}

func filter(locs []Location, keep func(Location) bool) []Location {
	out := []Location{}
	for _, l := range locs {
		if keep(l) {
			out = append(out, l)
		}
	}
	return out
}

// zip pairs the locations of each digest before and after: the digests of before in their order, then those only after.
func zip(before, after *locationGroups) []move {
	var out []move
	for _, d := range before.keys {
		a, _ := after.get(d)
		out = append(out, move{before: before.values[d], after: a})
	}
	for _, d := range after.keys {
		if _, ok := before.get(d); !ok {
			out = append(out, move{after: after.values[d]})
		}
	}
	return out
}

// resourceDigests groups the locations of stacks' resources by digest.
// A location's stack is the last of stacks with its name, as upstream indexes them.
func resourceDigests(stacks []*Stack, opposite bool, hashes propertyHashes) *locationGroups {
	byName := map[string]*Stack{}
	for _, s := range stacks {
		byName[s.Name] = s
	}
	groups := &locationGroups{}
	for _, d := range digests(stacks, opposite, hashes) {
		// Upstream splits the node at every dot and keeps the first two parts.
		parts := strings.Split(d.id, ".")
		loc := Location{Stack: byName[parts[0]], LogicalID: parts[1]}
		locs, _ := groups.get(d.digest)
		groups.set(d.digest, append(locs, loc))
	}
	return groups
}

// equal reports whether l and o are the same logical ID in stacks of the same name: upstream's equalTo.
func (l Location) equal(o Location) bool {
	return l.LogicalID == o.LogicalID && l.Stack.Name == o.Stack.Name
}

// isAmbiguous reports whether a move has locations on both sides, and more than one on either.
func (m move) isAmbiguous() bool {
	return len(m.before) > 0 && len(m.after) > 0 && (len(m.before) > 1 || len(m.after) > 1)
}

// resourceMappings returns the moves with one location on each side, and different ones, as mappings.
func resourceMappings(moves []move) []Mapping {
	var out []Mapping
	for _, m := range moves {
		if len(m.before) == 1 && len(m.after) == 1 && !m.before[0].equal(m.after[0]) {
			out = append(out, Mapping{Source: m.before[0], Destination: m.after[0]})
		}
	}
	return out
}

// partitionByAmbiguity splits moves into those that aren't ambiguous and those that are, after the overrides have settled what they can: each override whose source and destination are both in an ambiguous move makes a move of its own, taken out of the ambiguous one.
func partitionByAmbiguity(overrides []Mapping, moves []move) (nonAmbiguous, ambiguous []move) {
	for _, m := range moves {
		if !m.isAmbiguous() {
			nonAmbiguous = append(nonAmbiguous, m)
			continue
		}
		for _, o := range overrides {
			i := slices.IndexFunc(m.before, o.Source.equal)
			j := slices.IndexFunc(m.after, o.Destination.equal)
			if i < 0 || j < 0 {
				continue
			}
			nonAmbiguous = append(nonAmbiguous, move{before: []Location{m.before[i]}, after: []Location{m.after[j]}})
			m = move{
				before: filter(m.before, func(l Location) bool { return !l.equal(o.Source) }),
				after:  filter(m.after, func(l Location) bool { return !l.equal(o.Destination) }),
			}
		}
		if !m.isAmbiguous() {
			nonAmbiguous = append(nonAmbiguous, m)
		} else {
			ambiguous = append(ambiguous, m)
		}
	}
	return nonAmbiguous, ambiguous
}
