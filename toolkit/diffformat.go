// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"fmt"
	"maps"
	"strings"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// diffNode is one stack of a diff's tree, the root stack or a nested stack, with what its diff is computed from: upstream's TemplateInfo for the root, and its NestedStackTemplates for a nested stack.
type diffNode struct {
	// name is the stack's name in its header: the root's display name, or a nested stack's physical name or, when it isn't deployed, its logical ID.
	name string

	// stackName is the name its resources' locations start with, which moves are found by: the root's CloudFormation name, or a nested stack's name, as its header shows it.
	stackName string

	// logicalID and physicalName are a nested stack's; both are empty for the root, and physicalName is empty for a nested stack that isn't deployed.
	logicalID, physicalName string

	// old and new are the deployed template, empty when the stack isn't deployed, and the new one.
	old, new *cfntemplate.Object

	// changeSet is the stack's change set, or nil to diff the templates alone.
	changeSet *cloudformation.DescribeChangeSetOutput

	// paths are the construct paths of the root's logical IDs, from the cloud assembly, as [logicalIDPaths] builds them; nil for a nested stack, as upstream's are.
	paths map[string]string

	// nested are the stack's nested stacks, in the order its new template lists them.
	nested []*diffNode

	// diff is the stack's diff, computed once, by [diffFormatter.diff].
	diff *cfndiff.TemplateDiff
}

// newNestedNodes returns the nodes of the nested stacks cfnstack found in a template, generated, in the order its Resources list them, as upstream's object of them is ordered.
func newNestedNodes(generated *cfntemplate.Object, nested map[string]cfnstack.NestedStack) []*diffNode {
	var out []*diffNode
	r, _ := generated.Get("Resources")
	resources, _ := r.(*cfntemplate.Object)
	if resources == nil {
		return nil
	}
	for _, id := range resources.Keys() {
		n, ok := nested[id]
		if !ok {
			continue
		}
		name := n.PhysicalName
		if name == "" {
			name = id
		}
		out = append(out, &diffNode{name: name, stackName: name, logicalID: id, physicalName: n.PhysicalName, old: n.Deployed, new: n.Generated, nested: newNestedNodes(n.Generated, n.Nested)})
	}
	return out
}

// diffFormatter computes and writes the diff of one stack and its nested stacks: upstream's DiffFormatter, which the diff action and deploy's approval (J.7) both use (J.6-D3).
//
// Each node of the tree computes its diff once, which the stack diff and the security diff share, as upstream's cache by stack name intends; upstream names an undeployed nested stack by its logical ID, so two such nested stacks with one logical ID under different parents share the first one's diff, which this fixes (J.6-D3, #76).
type diffFormatter struct {
	root *diffNode

	// environment is the stack's environment, resolved, shown in the root's header, or empty to show none.
	environment string

	// isImport marks every changed resource of every node as an import, and adds the note to each header, as upstream's does.
	isImport bool

	// mappings are the moves to mark in every node's diff, from each moved resource's deployed location to its local one, both "<stack name>.<logical ID>"; nil marks none.
	mappings map[string]string
}

// diffFormatOptions are the options for [diffFormatter.formatStackDiff]: upstream's FormatStackDiffOptions.
type diffFormatOptions struct {
	// strict shows the AWS::CDK::Metadata resource, the CheckBootstrapVersion rule and changes that are likely mangled characters.
	strict bool

	// contextLines is the number of unchanged lines shown around a change inside a JSON value; zero means 3.
	contextLines int

	// quiet leaves out the header of a stack without differences, the import note and "There were no differences".
	quiet bool
}

// stackDiffOutput is what [diffFormatter.formatStackDiff] wrote: upstream's FormatStackDiffOutput, with the diffs shown and their destructive changes.
type stackDiffOutput struct {
	numStacksWithChanges int
	text                 string
	diffs                iohost.StackDiffs

	// destructiveChanges are those of the diffs shown, the stack's own then its nested stacks', in the order upstream's displayedDiffs lists them.
	destructiveChanges []iohost.DestructiveChange
}

// securityDiffOutput is what [diffFormatter.formatSecurityDiff] wrote: upstream's FormatSecurityDiffOutput.
type securityDiffOutput struct {
	text                 string
	permissionChange     cfndiff.PermissionChange
	numStacksWithChanges int
}

// diff returns n's diff, with its moves marked, computing it the first time: upstream's computeDiff, by node rather than by name.
func (f *diffFormatter) diff(n *diffNode) *cfndiff.TemplateDiff {
	if n.diff == nil {
		n.diff = cfndiff.FullDiff(n.old, n.new, cfndiff.Options{ChangeSet: n.changeSet, Import: f.isImport})
		annotateMoves(n.diff, n.stackName, f.mappings)
	}
	return n.diff
}

// annotateMoves sets the Move of each added resource of d whose location, "<stackName>.<logical ID>", is a mapping's destination, from its source, and of each removed resource whose location is a mapping's source, to its destination: upstream's annotateMoves.
func annotateMoves(d *cfndiff.TemplateDiff, stackName string, mappings map[string]string) {
	if len(mappings) == 0 {
		return
	}
	// A location has one digest, so it is an end of one mapping at most, and the mappings invert.
	sources := make(map[string]string, len(mappings))
	for source, destination := range mappings {
		sources[destination] = source
	}
	for id, r := range d.Resources.Changes() {
		location := stackName + "." + id
		switch {
		case r.IsAddition():
			if source, ok := sources[location]; ok {
				r.Move = newMove("from", source)
			}
		case r.IsRemoval():
			if destination, ok := mappings[location]; ok {
				r.Move = newMove("to", destination)
			}
		}
	}
}

// newMove returns the move in direction to or from location, "<stack name>.<logical ID>".
func newMove(direction, location string) *cfndiff.Move {
	stack, id, _ := strings.Cut(location, ".")
	return &cfndiff.Move{Direction: direction, StackName: stack, LogicalID: id}
}

// formatStackDiff writes the diff of the stack and its nested stacks: upstream's formatStackDiff.
//
// It returns the diffs as they were shown, filtered unless opts.strict: the re-diff against the new template with its characters beyond ASCII mangled when that has fewer changes, without the AWS::CDK::Metadata resource, and with only the CheckBootstrapVersion member removed from the template's Rules.
// Two upstream defects are fixed (#76): the mangled re-diff keeps the import marking, and the diffs returned are those shown, where upstream returns the unfiltered, unmangled diff (J.6-D5); and a rule beside CheckBootstrapVersion is shown, where upstream hides every change to Rules (J.6-D4).
func (f *diffFormatter) formatStackDiff(opts diffFormatOptions) (stackDiffOutput, error) {
	return f.stackDiff(f.root, f.environment, opts)
}

func (f *diffFormatter) stackDiff(n *diffNode, environment string, opts diffFormatOptions) (stackDiffOutput, error) {
	diff := f.diff(n)
	var b strings.Builder
	out := stackDiffOutput{}
	if !opts.quiet || !diff.IsEmpty() {
		b.WriteString("Stack " + n.name + formatEnvironment(environment) + "\n")
	}
	if !opts.quiet && f.isImport {
		b.WriteString("Parameters and rules created during migration do not affect resource configuration.\n")
	}
	active, omitted := diff, 0
	if diff.DifferenceCount() > 0 && !opts.strict {
		mangled, err := mangleLikeCloudFormation(n.new)
		if err != nil {
			return stackDiffOutput{}, err
		}
		// J.6-D5: the re-diff is built with the import flag, which upstream's leaves out.
		re := cfndiff.FullDiff(n.old, mangled, cfndiff.Options{ChangeSet: n.changeSet, Import: f.isImport})
		omitted = max(0, diff.DifferenceCount()-re.DifferenceCount())
		if omitted > 0 {
			annotateMoves(re, n.stackName, f.mappings)
			active = re
		}
	}
	wasNonEmpty := !active.IsEmpty()
	if !opts.strict {
		active = obscureDiff(active)
	}
	metadataWasFiltered := wasNonEmpty && active.IsEmpty()
	out.diffs.Diff = active
	paths := n.shownPaths()
	out.destructiveChanges = findDestructiveChanges(n.name, active, paths)
	if !active.IsEmpty() {
		out.numStacksWithChanges++
		if err := cfndiff.Format(&b, active, cfndiff.FormatOptions{Paths: paths, ContextLines: opts.contextLines}); err != nil {
			return stackDiffOutput{}, err
		}
	} else if !opts.quiet {
		hint := ""
		if metadataWasFiltered {
			hint = " (CDK metadata changes were hidden, run cdk diff --strict to show)"
		}
		b.WriteString("There were no differences" + hint + "\n")
	}
	if omitted > 0 {
		fmt.Fprintf(&b, "Omitted %d changes because they are likely mangled non-ASCII characters. Use --strict to print them.\n", omitted)
	}
	out.text = b.String()
	for _, c := range n.nested {
		next, err := f.stackDiff(c, "", opts)
		if err != nil {
			return stackDiffOutput{}, err
		}
		out.numStacksWithChanges += next.numStacksWithChanges
		out.text += next.text
		out.diffs.Nested = append(out.diffs.Nested, iohost.NestedStackDiff{LogicalID: c.logicalID, PhysicalName: c.physicalName, StackDiffs: next.diffs})
		out.destructiveChanges = append(out.destructiveChanges, next.destructiveChanges...)
	}
	return out, nil
}

// findDestructiveChanges returns the changes in d, the diff shown of the stack named stackName, that replace, delete or orphan an existing resource, in the order upstream's forEachDifference visits them: upstream's findDestructiveChanges, for one stack.
//
// The AWS::CDK::Metadata resource is skipped, since it isn't a physical resource; a diff that isn't strict has already left it out.
// A resource's type is its deployed type, or its new one when it has none, and its construct path is the one in paths, or else the aws:cdk:path in its new metadata, then its deployed one.
func findDestructiveChanges(stackName string, d *cfndiff.TemplateDiff, paths map[string]string) []iohost.DestructiveChange {
	var out []iohost.DestructiveChange
	for id, r := range d.Resources.Ordered() {
		typ := cmp.Or(r.OldType, r.NewType)
		if typ == "AWS::CDK::Metadata" {
			continue
		}
		switch impact := r.ChangeImpact(); impact {
		case cfndiff.WillReplace, cfndiff.MayReplace, cfndiff.WillDestroy, cfndiff.WillOrphan:
			path := paths[id]
			if path == "" {
				path, _ = member(member(r.New, "Metadata"), "aws:cdk:path").(string)
			}
			if path == "" {
				path, _ = member(member(r.Old, "Metadata"), "aws:cdk:path").(string)
			}
			out = append(out, iohost.DestructiveChange{StackName: stackName, LogicalID: id, ResourceType: typ, ConstructPath: path, Impact: impact, Move: r.Move})
		}
	}
	return out
}

// formatSecurityDiff writes the IAM and security-group changes of the stack and its nested stacks, and returns the most severe permission change among them: upstream's formatSecurityDiff.
// They come from each stack's diff before it was filtered for display, as upstream's do (J.6-D5).
func (f *diffFormatter) formatSecurityDiff(quiet bool) (securityDiffOutput, error) {
	return f.securityDiff(f.root, f.environment, quiet)
}

func (f *diffFormatter) securityDiff(n *diffNode, environment string, quiet bool) (securityDiffOutput, error) {
	diff := f.diff(n)
	change := diff.PermissionChange()
	var b strings.Builder
	if !quiet || change != cfndiff.PermissionChangeNone {
		b.WriteString("Stack " + n.name + formatEnvironment(environment) + "\n")
	}
	paths := n.shownPaths()
	if err := cfndiff.FormatSecurity(&b, diff, cfndiff.FormatOptions{Paths: paths}); err != nil {
		return securityDiffOutput{}, err
	}
	if !quiet && change == cfndiff.PermissionChangeNone {
		b.WriteString("There were no security-related changes (limitations: https://github.com/aws/aws-cdk/issues/1299)\n")
	}
	out := securityDiffOutput{text: b.String(), permissionChange: change}
	if change != cfndiff.PermissionChangeNone {
		out.numStacksWithChanges = 1
	}
	for _, c := range n.nested {
		next, err := f.securityDiff(c, "", quiet)
		if err != nil {
			return securityDiffOutput{}, err
		}
		if next.text != "" {
			out.text += "\n" + next.text
		}
		out.numStacksWithChanges += next.numStacksWithChanges
		// A nested stack that broadens permissions makes the whole broaden.
		switch {
		case next.permissionChange == cfndiff.PermissionChangeBroadening:
			out.permissionChange = cfndiff.PermissionChangeBroadening
		case next.permissionChange == cfndiff.PermissionChangeNonBroadening && out.permissionChange == cfndiff.PermissionChangeNone:
			out.permissionChange = cfndiff.PermissionChangeNonBroadening
		}
	}
	return out, nil
}

// formatEnvironment returns the environment as the header shows it, " (aws://<account>/<region>)", or nothing when there is none; upstream's is grey, and the toolkit's text has no colour (J.6-D11).
func formatEnvironment(environment string) string {
	if environment == "" {
		return ""
	}
	return " (" + environment + ")"
}

// shownPaths returns the construct paths the stack's diff shows, from its deployed template, so that a removed resource has its path, then its new one, then the cloud assembly: upstream's recordPaths, kept by node rather than by name.
func (n *diffNode) shownPaths() map[string]string {
	paths := templatePaths(n.old)
	maps.Copy(paths, templatePaths(n.new))
	maps.Copy(paths, n.paths)
	return paths
}

// templatePaths returns the construct path in the metadata of each of template's resources that has one: upstream's logicalIdMapFromTemplate.
func templatePaths(template *cfntemplate.Object) map[string]string {
	paths := map[string]string{}
	resources, _ := member(template, "Resources").(*cfntemplate.Object)
	if resources == nil {
		return paths
	}
	for _, id := range resources.Keys() {
		res, _ := resources.Get(id)
		if p, _ := member(member(res, "Metadata"), "aws:cdk:path").(string); p != "" {
			paths[id] = p
		}
	}
	return paths
}

// logicalIDPaths returns the construct paths of the logical IDs of stack s, whose template is template: each resource's aws:cdk:path, then, for the template's other entries, the cloud assembly's logical-ID metadata, limited to the logical IDs of the stack's own template, so that a nested stack's entries with the same logical IDs aren't taken: upstream's buildLogicalToPathMap.
func logicalIDPaths(s *cloudassembly.Stack, template *cfntemplate.Object) map[string]string {
	paths := templatePaths(template)
	own := map[string]bool{}
	for _, section := range []string{"Resources", "Parameters", "Conditions", "Outputs", "Rules", "Mappings"} {
		if o, ok := member(template, section).(*cfntemplate.Object); ok {
			for _, id := range o.Keys() {
				own[id] = true
			}
		}
	}
	for path, entries := range s.Metadata.All() {
		for _, e := range entries {
			if e.Type != cloudassembly.MetadataTypeLogicalID {
				continue
			}
			id, err := e.LogicalID()
			if err != nil {
				continue
			}
			if _, ok := paths[id]; ok || !own[id] {
				continue
			}
			paths[id] = path
		}
	}
	return paths
}

// member returns v's member named key, or nil when v isn't an object or has none.
func member(v any, key string) any {
	o, ok := v.(*cfntemplate.Object)
	if !ok || o == nil {
		return nil
	}
	m, _ := o.Get(key)
	return m
}

// obscureDiff returns d without what isn't shown unless the diff is strict: the AWS::CDK::Metadata resource, and the CheckBootstrapVersion rule: upstream's obscureDiff, on a copy, so that d stays as it was.
//
// Only the CheckBootstrapVersion member is removed from both sides of the difference that holds it, and the rest is kept when it differs, which fixes an upstream defect (J.6-D4, #76): upstream drops the whole difference, which is the template's Rules, so that a rule added, changed or removed beside CheckBootstrapVersion isn't shown, and a stack where nothing else changed reads as unchanged.
// As upstream's filter does, the copy's collections hold only the differences that differ.
func obscureDiff(d *cfndiff.TemplateDiff) *cfndiff.TemplateDiff {
	shown := *d
	shown.Unknown = &cfndiff.Collection[*cfndiff.Difference]{}
	for name, u := range d.Unknown.Changes() {
		if r, keep := withoutBootstrapRule(u); keep {
			shown.Unknown.Set(name, r)
		}
	}
	shown.Resources = d.Resources.Filter(func(r *cfndiff.ResourceDifference) bool {
		return r.OldType != "AWS::CDK::Metadata" && r.NewType != "AWS::CDK::Metadata"
	})
	return &shown
}

// withoutBootstrapRule returns u without the CheckBootstrapVersion member on either side, when either side has one, as upstream's filter tests it, and whether anything else differs (J.6-D4).
// A side that is missing, or holds nothing else, counts as empty.
func withoutBootstrapRule(u *cfndiff.Difference) (*cfndiff.Difference, bool) {
	if !truthy(member(u.Old, "CheckBootstrapVersion")) && !truthy(member(u.New, "CheckBootstrapVersion")) {
		return u, true
	}
	r := *u
	r.Old, r.New = withoutMember(u.Old, "CheckBootstrapVersion"), withoutMember(u.New, "CheckBootstrapVersion")
	empty := func(v any, has bool) bool {
		o, ok := v.(*cfntemplate.Object)
		return !has || ok && o.Len() == 0
	}
	if empty(r.Old, r.HasOld) && empty(r.New, r.HasNew) || r.HasOld == r.HasNew && cfndiff.Equal(r.Old, r.New) {
		return nil, false
	}
	r.Different = true
	return &r, true
}

// withoutMember returns a copy of v without its member named key, or v when it isn't an object.
func withoutMember(v any, key string) any {
	o, ok := v.(*cfntemplate.Object)
	if !ok || o == nil {
		return v
	}
	c := cfntemplate.Clone(o).(*cfntemplate.Object)
	c.Delete(key)
	return c
}

// truthy reports whether v is truthy as JavaScript has it.
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && v == v
	case string:
		return v != ""
	}
	return true
}

// mangleLikeCloudFormation returns template as CloudFormation stores a template it was given, every character beyond ASCII, keys included, replaced by "?": upstream's JSON.parse(mangleLikeCloudFormation(JSON.stringify(template))).
func mangleLikeCloudFormation(template *cfntemplate.Object) (*cfntemplate.Object, error) {
	b, err := cfntemplate.FormatJSON(template, "")
	if err != nil {
		return nil, err
	}
	v, err := cfntemplate.ParseJSON([]byte(mangleString(string(b))))
	if err != nil {
		return nil, err
	}
	o, _ := v.(*cfntemplate.Object)
	return o, nil
}

// mangleString replaces every code point from U+0080 up with "?": upstream's mangleLikeCloudFormation.
func mangleString(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0x80 {
			return '?'
		}
		return r
	}, s)
}
