package cfndiff

import (
	"cmp"
	"errors"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// FormatOptions are the options for [Format] and [FormatSecurity].
// The zero value is upstream's default: no construct paths, three lines of context, and no colour.
type FormatOptions struct {
	// Paths maps logical IDs to construct paths, shown beside the logical ID and in place of it in the security tables.
	// A path's first component, the stack, is dropped, and so is a final Resource or Default.
	Paths map[string]string

	// ContextLines is the number of unchanged lines shown around a change inside a JSON value; zero means 3.
	ContextLines int

	// Color writes ANSI colour and emphasis, as upstream's chalk does; the default is plain text (J.5-D3).
	Color bool
}

// Format writes d to w as text, section by section, as upstream's formatDifferences does: the template's version, transform and description when any of them changed, the IAM and security-group changes (see [FormatSecurity]), then Parameters, Metadata, Mappings, Conditions, Resources, Outputs and the sections the diff doesn't know, as "Other Changes".
// Each section with changes is a title, its changes, removals first, then additions, then updates, and a blank line.
// A changed resource shows its type, logical ID and impact, and, for an update, a tree of its changed properties and other keys, with the changes inside each value; two values of which either is a list or an object are compared as JSON, line by line.
//
// It returns the first error from w, or where upstream's renderer throws (see objectDiff, J.5-D6); the output written before it stays written, as upstream's does.
func Format(w io.Writer, d *TemplateDiff, opts FormatOptions) error {
	f := newFormatter(w, d, opts)
	if d.AWSTemplateFormatVersion != nil || d.Transform != nil || d.Description != nil {
		f.sectionHeader("Template")
		f.difference("AWSTemplateFormatVersion", "AWSTemplateFormatVersion", d.AWSTemplateFormatVersion)
		f.difference("Transform", "Transform", d.Transform)
		f.difference("Description", "Description", d.Description)
		f.print("")
	}
	f.securityChanges(d)
	formatSection(f, "Parameters", "Parameter", d.Parameters, f.difference)
	formatSection(f, "Metadata", "Metadata", d.Metadata, f.difference)
	formatSection(f, "Mappings", "Mapping", d.Mappings, f.difference)
	formatSection(f, "Conditions", "Condition", d.Conditions, f.difference)
	formatSection(f, "Resources", "Resource", d.Resources, f.resource)
	formatSection(f, "Outputs", "Output", d.Outputs, f.difference)
	formatSection(f, "Other Changes", "Unknown", d.Unknown, f.difference)
	return f.err
}

// FormatSecurity writes only d's IAM and security-group changes to w, as upstream's formatSecurityChanges does: a table for each kind that changed, IAM statements, IAM policies, IAM Identity Center resources and security-group rules, each under its title, then the note that there may be security-related changes not in the list, and a blank line; nothing when there are none.
// Each table has a row for each addition, marked "+", and each removal, marked "-", in the order [IAMChanges.SummarizeStatements] and its siblings give, with ${LogicalId} and ${LogicalId.Attribute} written with the construct path in Paths in place of the logical ID.
//
// It returns the first error from w, or where upstream's printing of an IAM Identity Center table throws (see [IAMChanges.SummarizeSSOPermissionSets]).
func FormatSecurity(w io.Writer, d *TemplateDiff, opts FormatOptions) error {
	f := newFormatter(w, d, opts)
	f.securityChanges(d)
	return f.err
}

// formatter writes a diff as text: upstream's Formatter.
// It keeps the first error, from the writer or from where upstream throws, and writes nothing after it.
type formatter struct {
	w       io.Writer
	paths   map[string]string
	context int
	color   bool
	err     error
}

func newFormatter(w io.Writer, d *TemplateDiff, opts FormatOptions) *formatter {
	return &formatter{w: w, paths: constructPaths(opts.Paths, d), context: cmp.Or(opts.ContextLines, 3), color: opts.Color}
}

// constructPaths returns the construct paths the formatter shows beside logical IDs: the caller's Paths alone.
//
// J.5-D7: mirrors upstream pending review: upstream's Formatter documents that it adds each resource's aws:cdk:path metadata to the paths it is given, but its readConstructPathsFrom iterates the resource collection object's own fields rather than its resources, so it adds nothing, and a resource whose metadata has a path is shown by its logical ID alone unless the caller passes the path.
// toolkit-lib doesn't notice, because it passes paths it reads from both templates itself.
// The proposed fix also reads each resource's aws:cdk:path, from its old value, then its new one, where Paths has none; it changes only this function.
func constructPaths(paths map[string]string, _ *TemplateDiff) map[string]string {
	return paths
}

// print writes a line, unless an error has been kept.
// Upstream wraps each line in chalk's reset; that only undoes styles the line already closes, so it isn't written (J.5-D3).
func (f *formatter) print(line string) {
	if f.err != nil {
		return
	}
	_, f.err = io.WriteString(f.w, line+"\n")
}

// fail keeps err, unless an error has been kept already.
func (f *formatter) fail(err error) {
	if f.err == nil {
		f.err = err
	}
}

// json returns v as JSON.stringify(v, null, indent) writes it, keeping the error if v isn't a template value.
func (f *formatter) json(v any, indent string) string {
	b, err := cfntemplate.FormatJSON(v, indent)
	if err != nil {
		f.fail(err)
	}
	return string(b)
}

func (f *formatter) sectionHeader(title string) {
	f.print(paint(f.color, title, underline, bold))
}

// A glyph marks a change's kind.
type glyph int

const (
	additionGlyph glyph = iota
	removalGlyph
	updateGlyph
	importGlyph
	contextGlyph
)

// glyph returns a glyph's text, in its colour.
func (f *formatter) glyph(g glyph) string {
	switch g {
	case additionGlyph:
		return paint(f.color, "[+]", green)
	case removalGlyph:
		return paint(f.color, "[-]", red)
	case updateGlyph:
		return paint(f.color, "[~]", yellow)
	case importGlyph:
		return paint(f.color, "[←]", blue)
	}
	return paint(f.color, "[ ]", grey)
}

// prefix returns the glyph for an addition, a removal or an update, as upstream's formatPrefix does.
// Upstream's "[?]", for a change that is none of the three, can't arise: a change in this package's model always is one of them.
func (f *formatter) prefix(d change) string {
	switch {
	case d.IsAddition():
		return f.glyph(additionGlyph)
	case d.IsRemoval():
		return f.glyph(removalGlyph)
	}
	return f.glyph(updateGlyph)
}

// changeTag returns the glyph for a value present on one side or both, as upstream's changeTag does.
func (f *formatter) changeTag(hasOld, hasNew bool) string {
	switch {
	case hasOld && hasNew:
		return f.glyph(updateGlyph)
	case hasOld:
		return f.glyph(removalGlyph)
	}
	return f.glyph(additionGlyph)
}

// formatSection writes a section's changes under its title, and a blank line, or nothing when it has none: upstream's formatSection.
func formatSection[D change](f *formatter, title, entryType string, c *Collection[D], each func(entryType, id string, d D)) {
	if c.DifferenceCount() == 0 {
		return
	}
	f.sectionHeader(title)
	for id, d := range c.Ordered() {
		each(entryType, id, d)
	}
	f.print("")
}

// difference writes a simple entry, upstream's formatDifference: its glyph, type and logical ID, then its new value for an addition, its old one for a removal, and "<old> to <new>" for an update.
func (f *formatter) difference(entryType, id string, d *Difference) {
	if d == nil || !d.IsDifferent() {
		return
	}
	old := f.formatValue(d.Old, red)
	new := f.formatValue(d.New, green)
	value := old + " to " + new
	switch {
	case d.IsAddition():
		value = new
	case d.IsRemoval():
		value = old
	}
	f.print(f.prefix(d) + " " + paint(f.color, entryType, cyan) + " " + f.logicalID(id) + ": " + value)
}

// formatValue writes a value as upstream's formatValue does: a string as it is, and anything else as JSON, in the colour.
// A missing value, which the model holds as nil, is JavaScript's undefined.
//
// J.5-D6: mirrors upstream pending review: upstream writes null, as it writes a missing value, as undefined, so a value changing from null shows as "undefined to x".
// The proposed fix writes null as null, as JSON writes it, which needs the value's presence passed in; with walksKeys, it is all the fix changes.
func (f *formatter) formatValue(v any, st style) string {
	if v == nil {
		return "undefined"
	}
	if s, ok := v.(string); ok {
		return paint(f.color, s, st)
	}
	return paint(f.color, f.json(v, ""), st)
}

// resource writes a changed resource, upstream's formatResourceDifference: its glyph, type, logical ID, impact and move, and, for an update, a tree of its changes.
// formatSection passes only changed resources, so upstream's check that the resource changed isn't repeated.
// A removed resource shows its old type, any other its new one; a Fn::ForEach entry is written by forEach.
func (f *formatter) resource(_, id string, r *ResourceDifference) {
	if isForEachKey(id) {
		for _, line := range f.forEach(id, r) {
			f.print(line)
		}
		return
	}
	glyph := f.prefix(r)
	if r.Import {
		glyph = f.glyph(importGlyph)
	}
	typ := r.NewType
	if r.IsRemoval() {
		typ = r.OldType
	}
	parts := []string{glyph, paint(f.color, typ, cyan), f.logicalID(id), f.impact(r.ChangeImpact()), f.move(r.Move)}
	f.print(strings.Join(slices.DeleteFunc(parts, func(s string) bool { return s == "" }), " "))
	if !r.IsUpdate() {
		return
	}
	var names []string
	var diffs []*Difference
	for name, d := range r.Differences() {
		names = append(names, name)
		diffs = append(diffs, d)
	}
	for i, name := range names {
		f.treeDiff(name, diffs[i], i == len(names)-1)
	}
}

// impact returns the words for a resource's impact, as upstream's formatImpact does, and nothing for an update, a creation or no change.
func (f *formatter) impact(i ResourceImpact) string {
	switch i {
	case MayReplace:
		return paint(f.color, "may be replaced", italic, yellow)
	case WillReplace:
		return paint(f.color, "replace", italic, bold, red)
	case WillDestroy:
		return paint(f.color, "destroy", italic, bold, red)
	case WillOrphan:
		return paint(f.color, "orphan", italic, yellow)
	case WillImport:
		return paint(f.color, "import", italic, blue)
	}
	return ""
}

// move returns the note that a resource may instead move between stacks, as upstream's formatMove does, and nothing when it doesn't (J.8).
func (f *formatter) move(m *Move) string {
	if m == nil {
		return ""
	}
	return paint(f.color, "(OR "+paint(f.color, "move", italic, bold)+" "+m.Direction+" "+m.StackName+"."+m.LogicalID+" via refactoring)", yellow)
}

// treeDiff writes a changed property or other key of a resource as a branch of its tree, the last with a closing corner, as upstream's formatTreeDiff does, and what changed inside it.
func (f *formatter) treeDiff(name string, d *Difference, last bool) {
	info := ""
	switch d.Impact {
	case MayReplace:
		info = " (may cause replacement)"
	case WillReplace:
		info = " (requires replacement)"
	}
	corner, indent := "├", " │"
	if last {
		corner, indent = "└", "  "
	}
	f.print(" " + corner + "─ " + f.changeTag(d.HasOld, d.HasNew) + " " + name + info)
	f.objectDiff(d.Old, d.HasOld, d.New, d.HasNew, indent)
}

// errNullToObject is the error upstream's renderer throws when it walks the keys of null.
var errNullToObject = errors.New("TypeError: Cannot convert undefined or null to object")

// objectDiff writes what changed between two values, each prefixed by linePrefix, as upstream's formatObjectDiff does.
// Where walksKeys says so, it walks the keys that differ, sorted as JavaScript sorts strings, each a branch, descending into those on both sides; otherwise two values of which either is a list, an object or null are compared as JSON, line by line, two other values are a removal and an addition, and a value on one side only is written as it is.
func (f *formatter) objectDiff(old any, hasOld bool, new any, hasNew bool, linePrefix string) {
	if !walksKeys(old, hasOld, new, hasNew) {
		switch {
		case hasOld && hasNew && (jsTypeof(old, true) == "object" || jsTypeof(new, true) == "object"):
			for i, line := range f.diffStrings(f.json(old, "  "), f.json(new, "  ")) {
				corner := "  "
				if i == 0 {
					corner = "└─"
				}
				f.print(linePrefix + "   " + corner + " " + line)
			}
		case hasOld && hasNew:
			f.print(linePrefix + "   ├─ " + f.glyph(removalGlyph) + " " + f.formatValue(old, red))
			f.print(linePrefix + "   └─ " + f.glyph(additionGlyph) + " " + f.formatValue(new, green))
		case hasOld:
			f.print(linePrefix + "   └─ " + f.formatValue(old, red))
		default:
			f.print(linePrefix + "   └─ " + f.formatValue(new, green))
		}
		return
	}
	if old == nil || new == nil {
		f.fail(errNullToObject)
		return
	}
	var keys []string
	for _, k := range union(jsKeys(old), jsKeys(new)) {
		ov, ho := jsGet(old, k)
		nv, hn := jsGet(new, k)
		if !equalPresent(ov, ho, nv, hn) {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, cfntemplate.CompareStrings)
	for i, k := range keys {
		ov, ho := jsGet(old, k)
		nv, hn := jsGet(new, k)
		corner, indent := "├", "│"
		if i == len(keys)-1 {
			corner, indent = "└", " "
		}
		key := paint(f.color, "."+k, blue)
		switch {
		case ho && hn:
			f.print(linePrefix + "   " + corner + "─ " + f.changeTag(true, true) + " " + key + ":")
			f.objectDiff(ov, true, nv, true, linePrefix+"   "+indent)
		case ho:
			f.print(linePrefix + "   " + corner + "─ " + f.glyph(removalGlyph) + " Removed: " + key)
		default:
			f.print(linePrefix + "   " + corner + "─ " + f.glyph(additionGlyph) + " Added: " + key)
		}
	}
}

// walksKeys reports whether objectDiff walks two values' keys rather than writing them as they are, as upstream's formatObjectDiff decides by the values' JavaScript types: unless the two types differ, or the old value is a list, a string or a number.
//
// J.5-D6: mirrors upstream pending review: so two booleans are walked, and having no keys print nothing, at the top of a property or nested in one, so a property changing from true to false shows its name and no values; null against an object is walked, and walking the keys of null fails the whole render, after part of it is written, as upstream's throws a TypeError; and an object against a list is walked by the list's indexes.
// The proposed fix walks only two objects that are neither lists nor null, so that any other pair is written as values, or compared as JSON when either is a list, an object or null; with formatValue, it is all the fix changes.
func walksKeys(old any, hasOld bool, new any, hasNew bool) bool {
	t := jsTypeof(old, hasOld)
	_, isList := old.([]any)
	return t == jsTypeof(new, hasNew) && !isList && t != "string" && t != "number"
}

// jsTypeof returns JavaScript's typeof of a template value, "undefined" when it is missing; null and lists are "object".
func jsTypeof(v any, has bool) string {
	if !has {
		return "undefined"
	}
	switch v.(type) {
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	}
	return "object"
}

// diffStrings returns the lines of a line diff of two texts, as upstream's _diffStrings writes them: each hunk's header, then its lines, kept, removed or added, with the indentation every line of the hunk shares removed.
func (f *formatter) diffStrings(old, new string) []string {
	var lines []string
	for _, h := range structuredPatch(strings.Split(old, "\n"), strings.Split(new, "\n"), f.context) {
		lines = append(lines, paint(f.color, "@@ -"+strconv.Itoa(h.oldStart)+","+strconv.Itoa(h.oldLines)+" +"+strconv.Itoa(h.newStart)+","+strconv.Itoa(h.newLines)+" @@", magenta))
		indent := commonIndent(h.lines)
		for _, l := range h.lines {
			text := l[1+indent:]
			switch l[0] {
			case ' ':
				lines = append(lines, f.glyph(contextGlyph)+" "+text)
			case '+':
				lines = append(lines, paint(f.color, f.glyph(additionGlyph)+" "+paint(f.color, text, green), bold))
			default:
				lines = append(lines, paint(f.color, f.glyph(removalGlyph)+" "+paint(f.color, text, red), bold))
			}
		}
	}
	return lines
}

// commonIndent returns the number of spaces every marked line starts with after its mark, as upstream's _findIndent counts them.
func commonIndent(lines []string) int {
	indent := -1
	for _, l := range lines {
		n := len(l) - 1 - len(strings.TrimLeft(l[1:], " "))
		if indent < 0 || n < indent {
			indent = n
		}
	}
	return indent
}

// logicalID writes a logical ID with its construct path before it, when there is one, as upstream's formatLogicalId does.
func (f *formatter) logicalID(id string) string {
	if p := f.path(id); p != "" {
		return p + " " + paint(f.color, id, grey)
	}
	return id
}

// path returns a logical ID's construct path without its first component, the stack, and without a final Resource or Default, as upstream's normalizedLogicalIdPath does, or nothing when it has none.
func (f *formatter) path(id string) string {
	p := strings.TrimPrefix(f.paths[id], "/")
	parts := strings.Split(p, "/")
	if len(parts) == 1 {
		return p
	}
	parts = parts[1:]
	if last := parts[len(parts)-1]; len(parts) > 1 && (last == "Resource" || last == "Default") {
		parts = parts[:len(parts)-1]
	}
	return strings.Join(parts, "/")
}

// bracedLogicalID matches ${LogicalId} and ${LogicalId.Attribute}: upstream's pattern, whose unescaped dot matches any character.
var bracedLogicalID = regexp.MustCompile(`\$\{([^.}]+)(.[^}]+)?\}`)

// substituteLogicalIDs writes each ${LogicalId…} in s with the logical ID's construct path in its place, when it has one, as upstream's substituteBracedLogicalIds does.
func (f *formatter) substituteLogicalIDs(s string) string {
	return bracedLogicalID.ReplaceAllStringFunc(s, func(m string) string {
		g := bracedLogicalID.FindStringSubmatch(m)
		return "${" + cmp.Or(f.path(g[1]), g[1]) + g[2] + "}"
	})
}

// securityChanges writes the IAM and security-group tables and the note, or nothing when there are none: upstream's formatSecurityChangesWithBanner.
func (f *formatter) securityChanges(d *TemplateDiff) {
	if !d.IAM.HasChanges() && !d.SecurityGroups.HasChanges() {
		return
	}
	c := &d.IAM
	if c.Statements.HasChanges() {
		f.sectionHeader("IAM Statement Changes")
		f.table(c.SummarizeStatements())
	}
	if c.ManagedPolicies.HasChanges() {
		f.sectionHeader("IAM Policy Changes")
		f.table(c.SummarizeManagedPolicies())
	}
	if c.SSOPermissionSets.HasChanges() || c.SSOInstanceACAConfigs.HasChanges() || c.SSOAssignments.HasChanges() {
		f.sectionHeader("IAM Identity Center Changes")
		if c.SSOPermissionSets.HasChanges() {
			f.fallibleTable(c.SummarizeSSOPermissionSets())
		}
		if c.SSOInstanceACAConfigs.HasChanges() {
			f.fallibleTable(c.SummarizeSSOInstanceACAConfigs())
		}
		if c.SSOAssignments.HasChanges() {
			f.table(c.SummarizeSSOAssignments())
		}
	}
	if d.SecurityGroups.HasChanges() {
		f.sectionHeader("Security Group Changes")
		f.table(d.SecurityGroups.Summarize())
	}
	f.print(paint(f.color, "(NOTE: There may be security-related changes not in this list. See https://github.com/aws/aws-cdk/issues/1299)", yellow))
	f.print("")
}

// fallibleTable writes a summary table, or keeps the error that summarizing it returned.
func (f *formatter) fallibleTable(rows [][]string, err error) {
	if err != nil {
		f.fail(err)
		return
	}
	f.table(rows)
}

// table writes a summary table: with colour, each row coloured and sorted again as upstream's are (see colorRows), then each cell with logical IDs written as construct paths, laid out by formatTable.
func (f *formatter) table(rows [][]string) {
	if f.color {
		rows = colorRows(rows)
	}
	cells := make([][]string, len(rows))
	for i, row := range rows {
		cells[i] = make([]string, len(row))
		for j, cell := range row {
			cells[i][j] = f.substituteLogicalIDs(cell)
		}
	}
	f.print(formatTable(cells, f.color))
}

// colorRows returns a summary table with each cell of each row after the header coloured green for a row marked "+" and red for one marked "-", and the rows sorted again, stably, by their coloured second cell.
// Upstream's security-group sort then puts ingress before egress; rows that tie on the coloured cell have the same mark and group, and are already in that order, so the stable sort keeps it.
//
// J.5-D9: mirrors upstream pending review: upstream colours each cell before it sorts the rows (see sortRows, J.4-D6), so the sort compares red's escape code with green's first, and with colour on every row marked "-" comes before every row marked "+", each group in the order without colour.
// The proposed fix colours the rows without sorting them again, so their order is the same with colour on or off.
func colorRows(rows [][]string) [][]string {
	body := make([][]string, 0, len(rows)-1)
	for _, row := range rows[1:] {
		st := red
		if row[0] == "+" {
			st = green
		}
		colored := make([]string, len(row))
		for i, cell := range row {
			colored[i] = paint(true, cell, st)
		}
		body = append(body, colored)
	}
	slices.SortStableFunc(body, func(a, b []string) int { return cfntemplate.CompareStrings(a[1], b[1]) })
	return append([][]string{rows[0]}, body...)
}
