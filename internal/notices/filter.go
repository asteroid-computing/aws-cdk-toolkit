// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package notices

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/notices/semver"
)

// Environment is a bootstrapped environment recorded for the filter: upstream's BootstrappedEnvironment.
type Environment struct {
	// Version is the bootstrap version as JavaScript writes the number, such as "21", or "NaN" when it isn't one, as upstream records it.
	// The toolkit records only numbers (M.7-D10), but the filter still warns about one that isn't, as upstream's does.
	Version string

	Environment cloudassembly.Environment
}

// FilterOptions are what [Filter] matches notices against.
type FilterOptions struct {
	Notices []Notice

	// CLIVersion is the version of the cli component; empty matches no range, as node-semver's satisfies matches nothing for an empty version.
	CLIVersion string

	// NodeVersion is the version of the node component, with or without a leading "v"; empty adds no node component (M.7-D4).
	NodeVersion string

	// Language, such as "go", adds the component language:<Language>; empty adds none.
	Language string

	// AssemblyDirectory is the cloud assembly whose tree.json gives the constructs as components; empty reads no tree.
	AssemblyDirectory string

	// Environments each add a bootstrap component.
	Environments []Environment
}

// Filtered is a notice that matched, with the values its placeholders resolve to: upstream's FilteredNotice.
type Filtered struct {
	Notice Notice

	// DynamicValues are the values found for each placeholder name, such as "ENVIRONMENTS", joined by the notice's separator.
	DynamicValues map[string]string
}

// actual is a component the caller uses: upstream's ActualComponent.
type actual struct {
	name, version string

	// dynamicName, when set, is the placeholder the component's dynamicValue resolves when it matches.
	dynamicName, dynamicValue string
}

// Filter returns the notices that match the components opts describes, in order: upstream's NoticesFilter.filter.
// It fails only with the host's error, from the trace message about a missing tree or the warning about a bootstrap version that isn't one.
func Filter(ctx context.Context, io *iohelper.Helper, opts FilterOptions) ([]Filtered, error) {
	components, err := treeComponents(ctx, io, opts.AssemblyDirectory)
	if err != nil {
		return nil, err
	}
	others, err := otherComponents(ctx, io, opts)
	if err != nil {
		return nil, err
	}
	components = append(components, others...)
	var out []Filtered
	for _, n := range opts.Notices {
		if f, ok := match(n, components); ok {
			out = append(out, f)
		}
	}
	return out, nil
}

// treeComponents returns every construct in dir's tree.json with a class and a version, as upstream's constructTreeComponents does.
// A tree that can't be read is a trace message and no components.
func treeComponents(ctx context.Context, io *iohelper.Helper, dir string) ([]actual, error) {
	if dir == "" {
		return nil, nil
	}
	tree, err := cloudassembly.ReadTreeFile(filepath.Join(dir, "tree.json"))
	if err != nil {
		return nil, io.Tracef(ctx, "Failed to get tree.json file: %v. Proceeding with empty tree.", err)
	}
	var out []actual
	for node := range tree.Walk() {
		if i := node.ConstructInfo; i != nil && i.FQN != "" && i.Version != "" {
			out = append(out, actual{name: i.FQN, version: i.Version})
		}
	}
	return out, nil
}

// otherComponents returns the components that don't come from the tree: cli, node when its version is given, one bootstrap per environment, and the language.
func otherComponents(ctx context.Context, io *iohelper.Helper, opts FilterOptions) ([]actual, error) {
	out := []actual{{name: "cli", version: opts.CLIVersion}}
	// M.7-D4: an empty NodeVersion adds no node component, a divergence the owner approved (#99): upstream always adds one, at process.version, the Node it runs in, which a Go toolkit doesn't have, so the caller's version stands in for it.
	if opts.NodeVersion != "" {
		out = append(out, nodeComponent(opts.NodeVersion))
	}
	for _, env := range opts.Environments {
		v, ok := semver.Coerce(env.Version)
		if !ok {
			// Notices should never fail the caller, so this is only a warning, as upstream's is.
			if err := io.Warnf(ctx, "While filtering notices, could not coerce bootstrap version '%s' into semver", env.Version); err != nil {
				return nil, err
			}
			continue
		}
		out = append(out, actual{name: "bootstrap", version: v, dynamicName: "ENVIRONMENTS", dynamicValue: env.Environment.Name})
	}
	if opts.Language != "" {
		out = append(out, actual{name: "language:" + opts.Language, version: "0.0.0", dynamicName: "LANGUAGE", dynamicValue: languageDisplayName(opts.Language)})
	}
	return out, nil
}

// nodeComponent returns the node component at version, with its leading "v" removed, as upstream removes it from process.version, and resolving {resolve:node} to it.
func nodeComponent(version string) actual {
	version = strings.TrimPrefix(version, "v")
	return actual{name: "node", version: version, dynamicName: "node", dynamicValue: version}
}

// match returns n with its dynamic values if one of its conjunctions matches, as upstream's findForNamedComponents does: the first conjunction whose every component matches at least one actual component wins, and the dynamic values of all the actual components it matched are kept.
func match(n Notice, components []actual) (Filtered, bool) {
	for _, ands := range resolveAliases(n.DNF()) {
		var matched []actual
		all := true
		for _, affected := range ands {
			found := false
			for _, c := range components {
				if nameMatches(affected.Name, c.name) && affected.Version != nil && semver.Satisfies(c.version, *affected.Version, true) {
					matched = append(matched, c)
					found = true
				}
			}
			all = all && found
		}
		if all {
			return Filtered{Notice: n, DynamicValues: dynamicValues(matched, n.DynamicValues)}, true
		}
	}
	return Filtered{}, false
}

// nameMatches reports whether a notice's component name applies to an actual component's name: exactly, or as a prefix when the notice's name ends in ".".
func nameMatches(pattern, name string) bool {
	if strings.HasSuffix(pattern, ".") {
		return strings.HasPrefix(name, pattern)
	}
	return pattern == name
}

// resolveAliases expands the name "framework" into either "@aws-cdk/core." or "aws-cdk-lib.", by replacing each conjunction that uses it with one conjunction for each.
func resolveAliases(ors []Conjunction) []Conjunction {
	var out []Conjunction
	for _, ands := range ors {
		if !slices.ContainsFunc(ands, func(c Component) bool { return c.Name == "framework" }) {
			out = append(out, ands)
			continue
		}
		for _, name := range []string{"@aws-cdk/core.", "aws-cdk-lib."} {
			renamed := slices.Clone(ands)
			for i := range renamed {
				if renamed[i].Name == "framework" {
					renamed[i].Name = name
				}
			}
			out = append(out, renamed)
		}
	}
	return out
}

// dynamicValues collects the dynamic values of the matched components by name, each name's values joined by the notice's separator for it, or ",".
func dynamicValues(matched []actual, specs map[string]DynamicValueSpec) map[string]string {
	values := map[string][]string{}
	for _, c := range matched {
		if c.dynamicName != "" {
			values[c.dynamicName] = append(values[c.dynamicName], c.dynamicValue)
		}
	}
	out := map[string]string{}
	for name, vs := range values {
		sep := ","
		if s := specs[name].Separator; s != nil {
			sep = *s
		}
		out[name] = strings.Join(vs, sep)
	}
	return out
}

// languageDisplayName returns the name of a language for people to read, such as "TypeScript" for "typescript": upstream's languageDisplayName.
func languageDisplayName(language string) string {
	if name, ok := languageNames[language]; ok {
		return name
	}
	return language
}

var languageNames = map[string]string{
	"typescript": "TypeScript",
	"javascript": "JavaScript",
	"python":     "Python",
	"java":       "Java",
	"dotnet":     ".NET",
	"go":         "Go",
}

// Format returns the notice formatted for display, as upstream's FilteredNotice.format does: its number and title, its overview wrapped at 60 characters, the versions it affects and its issue's link, separated by blank lines, with every {resolve:NAME} placeholder replaced.
func (f Filtered) Format() string {
	var conjunctions []string
	for _, ands := range f.Notice.DNF() {
		var parts []string
		for _, c := range ands {
			parts = append(parts, renderComponent(c))
		}
		conjunctions = append(conjunctions, strings.Join(parts, " AND "))
	}
	issue := strconv.Itoa(f.Notice.IssueNumber)
	s := strings.Join([]string{
		issue + "\t" + f.Notice.Title,
		formatOverview(f.Notice.Overview),
		"\tAffected versions: " + strings.Join(conjunctions, ", "),
		"\tMore information at: https://github.com/aws/aws-cdk/issues/" + issue,
	}, "\n\n") + "\n"
	var pairs []string
	for name, value := range f.DynamicValues {
		pairs = append(pairs, "{resolve:"+name+"}", value)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

func renderComponent(c Component) string {
	if language, ok := strings.CutPrefix(c.Name, "language:"); ok {
		return languageDisplayName(language) + " apps"
	}
	version := "undefined" // as JavaScript writes a missing version
	if c.Version != nil {
		version = *c.Version
	}
	return c.Name + ": " + version
}

// formatOverview returns the overview wrapped and indented under its heading, as upstream's formatOverview does.
func formatOverview(overview string) string {
	const heading = "Overview: "
	return "\t" + heading + strings.ReplaceAll(wrap(overview), "\n", "\n\t"+strings.Repeat(" ", len(heading)))
}

// wrap breaks s into lines of at most 60 characters, as upstream's s.replace(/(?![^\n]{1,60}$)([^\n]{1,60})\s/g, '$1\n') does, which Go's regexp can't express because of the negative lookahead.
// From each position, unless the rest of s is a single line of 60 characters or fewer, it finds the longest run of up to 60 characters that isn't a newline and is followed by white space, and replaces that white space with a newline.
// Characters are counted in UTF-16 code units, and white space is JavaScript's, as the regular expression counts and matches them.
func wrap(s string) string {
	u := utf16.Encode([]rune(s))
	var out []uint16
	last := 0
	for i := 0; i < len(u); {
		k := wrapAt(u, i)
		if k == 0 {
			i++
			continue
		}
		out = append(out, u[last:i+k]...)
		out = append(out, '\n')
		i += k + 1
		last = i
	}
	out = append(out, u[last:]...)
	return string(utf16.Decode(out))
}

// wrapAt returns the length of the run the expression matches at position i of u, before the white space it replaces, or 0 when it doesn't match there.
func wrapAt(u []uint16, i int) int {
	n := 0 // the characters before the next newline, at most 60
	for n < 60 && i+n < len(u) && u[i+n] != '\n' {
		n++
	}
	if i+n == len(u) {
		return 0 // the lookahead: the rest is one line of 60 characters or fewer
	}
	for k := n; k >= 1; k-- {
		if isJSSpace(u[i+k]) {
			return k
		}
	}
	return 0
}

// isJSSpace reports whether JavaScript's \s matches the code unit c.
func isJSSpace(c uint16) bool {
	switch c {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0x00a0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return c >= 0x2000 && c <= 0x200a
}
