// Package orphan is the template work of orphaning resources from a stack, upstream's api/orphan helpers and the template half of its ResourceOrphaner (M.5): which stack and resources construct paths name, the attributes to resolve, the templates of the three deployments, and the mapping an import of the resources needs.
//
// Its functions read templates as upstream's read the objects JSON.parse returns, and the templates they return are copies, so the deployed template they start from is never changed, as upstream copies it with JSON.parse(JSON.stringify(...)); members keep their order.
// The deployments themselves are toolkit's, through deploy's steps (M.5-D2).
//
// Two of upstream's behaviours are mirrored while their decisions wait for review:
//
//   - a construct path names the resources below it, not one at the path itself, and paths that overlap list a resource once for each (M.5-D6); see [Match];
//   - a resolved value written into an Fn::Sub string is read as a JavaScript replacement pattern, so "$&", "$$", "$`" and "$'" in it are substituted, as String.prototype.replace substitutes them (M.5-D5); see [DecoupleTemplate].
//
// An attribute named by anything but a string, such as Fn::GetAtt's dynamic form, isn't resolved, where upstream would write it into an output's key as JavaScript converts it to a string.
package orphan

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// ResolvePaths splits construct paths into the hierarchical ID of the stack they are in, from stackIDs, and their paths within it: upstream's resolveStackAndConstructPaths.
//
// A path's leading slash is dropped, and its stack is the longest of stackIDs that is the path or prefixes it, followed by a slash, so that "Stage/Stack/Bucket" is in the stack Stage/Stack.
// It fails with a [cdkerr.KindToolkit] error with Code "MissingConstructPath" for no paths, "StackNotFound" for a path in no stack, "InvalidConstructPath" for a path that is only a stack's ID, and "MultipleStacks" for paths in two stacks.
func ResolvePaths(paths, stackIDs []string) (stackID string, constructPaths []string, err error) {
	if len(paths) == 0 {
		return "", nil, toolkitError("MissingConstructPath", "At least one construct path is required (e.g. cdk orphan MyStack/MyTable)")
	}
	for _, raw := range paths {
		p := strings.TrimPrefix(raw, "/")
		matched := ""
		for _, id := range stackIDs {
			if (p == id || strings.HasPrefix(p, id+"/")) && len(id) > len(matched) {
				matched = id
			}
		}
		if matched == "" {
			return "", nil, toolkitError("StackNotFound", fmt.Sprintf("No stack found for construct path '%s'. Available stacks: %s", raw, strings.Join(stackIDs, ", ")))
		}
		constructPath := ""
		if len(p) > len(matched) {
			constructPath = p[len(matched)+1:]
		}
		if constructPath == "" {
			return "", nil, toolkitError("InvalidConstructPath", fmt.Sprintf("Construct path '%s' must include a construct path within the stack (e.g. %s/MyTable)", raw, matched))
		}
		if stackID != "" && matched != stackID {
			return "", nil, toolkitError("MultipleStacks", fmt.Sprintf("All construct paths must reference the same stack, but got '%s' and '%s'", stackID, matched))
		}
		stackID = matched
		constructPaths = append(constructPaths, constructPath)
	}
	return stackID, constructPaths, nil
}

// Resource is a resource to orphan: upstream's OrphanedResource.
type Resource struct {
	// LogicalID is the resource's logical ID.
	LogicalID string

	// Type is the resource's type in the deployed template, or "Unknown" when it has none.
	Type string

	// ConstructPath is the path of the resource's construct, from its aws:cdk:logicalId metadata, such as "/Stack/Table/Resource".
	ConstructPath string
}

// Match returns the resources of s under the construct paths, those whose aws:cdk:logicalId metadata the deployed template has, in the order of the paths and then of the metadata: upstream's makePlan.
// It fails with a [cdkerr.KindToolkit] error with Code "OrphanNoResources" when there are none.
//
// M.5-D6: mirrors upstream pending review: a metadata path matches only when it starts with "/<hierarchical ID>/<construct path>/", with the trailing slash, so a resource at the path given, such as an L1 construct's or an L2's ".../Resource" named in full, matches nothing; and each path's matches are listed in turn, so that overlapping paths, such as "Stack/Table" and "Stack/Table/Resource", list a resource twice; the fix matches the path itself too and lists each logical ID once.
func Match(s *cloudassembly.Stack, deployed *cfntemplate.Object, constructPaths []string) ([]Resource, error) {
	resources, _ := member(deployed, "Resources").(*cfntemplate.Object)
	var paths []string
	logicalIDs := map[string]string{}
	for path, entries := range s.Metadata.All() {
		for _, e := range entries {
			if e.Type != cloudassembly.MetadataTypeLogicalID {
				continue
			}
			id, err := e.LogicalID()
			if err != nil {
				continue
			}
			if _, ok := logicalIDs[path]; !ok {
				paths = append(paths, path)
			}
			logicalIDs[path] = id
		}
	}
	var matched []Resource
	for _, constructPath := range constructPaths {
		prefix := "/" + s.HierarchicalID() + "/" + constructPath + "/"
		for _, path := range paths {
			id := logicalIDs[path]
			if !strings.HasPrefix(path, prefix) || !truthy(member(resources, id)) {
				continue
			}
			r, _ := member(resources, id).(*cfntemplate.Object)
			t, ok := member(r, "Type").(string)
			if !ok {
				t = "Unknown"
			}
			matched = append(matched, Resource{LogicalID: id, Type: t, ConstructPath: path})
		}
	}
	if len(matched) == 0 {
		return nil, toolkitError("OrphanNoResources", fmt.Sprintf("No resources found under construct path '%s' in stack '%s'", strings.Join(constructPaths, ", "), s.StackName))
	}
	return matched, nil
}

// AttributeRef is an attribute of a resource to orphan, which step 1 resolves through a temporary output.
type AttributeRef struct {
	// OutputKey is the key of the temporary output: "CdkOrphan<logical ID><attribute>" without its characters that aren't ASCII letters or digits.
	OutputKey string

	LogicalID string
	Attr      string
}

// subAttribute matches an attribute reference in an Fn::Sub string, "${LogicalId.Attr}": upstream's pattern.
var subAttribute = regexp.MustCompile(`\$\{([^}.]+)\.([^}]+)\}`)

var nonAlphanumeric = regexp.MustCompile(`[^a-zA-Z0-9]`)

// AttributeRefs returns the attributes of the resources logicalIDs names that template references anywhere, as Fn::GetAtt in its array form or as "${LogicalId.Attr}" in an Fn::Sub string, in the order they are found: upstream's findGetAttReferences.
// Of two whose output keys are the same, the first is kept.
func AttributeRefs(template *cfntemplate.Object, logicalIDs []string) []AttributeRef {
	var refs []AttributeRef
	add := func(id, attr string) {
		key := nonAlphanumeric.ReplaceAllString("CdkOrphan"+id+attr, "")
		if !slices.ContainsFunc(refs, func(r AttributeRef) bool { return r.OutputKey == key }) {
			refs = append(refs, AttributeRef{OutputKey: key, LogicalID: id, Attr: attr})
		}
	}
	scan := func(s string) {
		for _, m := range subAttribute.FindAllStringSubmatch(s, -1) {
			if slices.Contains(logicalIDs, m[1]) {
				add(m[1], m[2])
			}
		}
	}
	walk(template, func(v any) {
		o, ok := v.(*cfntemplate.Object)
		if !ok {
			return
		}
		if att, ok := member(o, "Fn::GetAtt").([]any); ok && len(att) > 0 {
			id, _ := att[0].(string)
			attr, isString := element(att, 1).(string)
			if slices.Contains(logicalIDs, id) && isString {
				add(id, attr)
			}
		}
		switch sub := member(o, "Fn::Sub").(type) {
		case string:
			scan(sub)
		case []any:
			if s, ok := element(sub, 0).(string); ok {
				scan(s)
			}
		}
	})
	return refs
}

// ResolveTemplate returns step 1's template: deployed with an output for each of refs, whose value is the attribute's Fn::GetAtt, so that CloudFormation resolves it.
func ResolveTemplate(deployed *cfntemplate.Object, refs []AttributeRef) *cfntemplate.Object {
	t := clone(deployed).(*cfntemplate.Object)
	outputs, ok := member(t, "Outputs").(*cfntemplate.Object)
	if !ok {
		outputs = &cfntemplate.Object{}
		t.Set("Outputs", outputs)
	}
	for _, r := range refs {
		value := &cfntemplate.Object{}
		value.Set("Fn::GetAtt", []any{r.LogicalID, r.Attr})
		output := &cfntemplate.Object{}
		output.Set("Value", value)
		outputs.Set(r.OutputKey, output)
	}
	return t
}

// Values are a resource's resolved values: upstream's ResolvedValues.
type Values struct {
	// Ref is the value of a Ref to the resource, its physical ID.
	Ref string

	// Attrs are the values of its attributes that step 1 resolved, in the order they were read.
	Attrs []Attr
}

// Attr is an attribute's resolved value.
type Attr struct {
	Name, Value string
}

// attr returns the value of the named attribute, and whether there is one.
func (v Values) attr(name string) (string, bool) {
	i := slices.IndexFunc(v.Attrs, func(a Attr) bool { return a.Name == name })
	if i < 0 {
		return "", false
	}
	return v.Attrs[i].Value, true
}

// DecoupleTemplate returns step 2's template: deployed with, for each resource logicalIDs names, every reference to it replaced by its value from values, every DependsOn entry naming it removed, and its DeletionPolicy and UpdateReplacePolicy set to Retain: upstream's step 2.
//
// The references replaced are those in Resources, but for the resource's own entry, Outputs and Conditions: a Ref, as an object with no other member, by Values.Ref; an Fn::GetAtt in its array form, likewise alone, by the attribute's value, when step 1 resolved it to one that isn't empty; and "${LogicalId}" and "${LogicalId.Attr}" in an Fn::Sub string, whose object then keeps only its Fn::Sub, with an Fn::Sub list's variables replaced in turn: upstream's replaceReferences.
// It fails when an attribute's name doesn't make a regular expression, as upstream's RegExp throws.
func DecoupleTemplate(deployed *cfntemplate.Object, logicalIDs []string, values map[string]Values) (*cfntemplate.Object, error) {
	t := clone(deployed).(*cfntemplate.Object)
	for _, id := range logicalIDs {
		if err := replaceReferences(t, id, values[id]); err != nil {
			return nil, err
		}
		removeDependsOn(t, id)
		resources, _ := member(t, "Resources").(*cfntemplate.Object)
		if r, ok := member(resources, id).(*cfntemplate.Object); ok {
			r.Set("DeletionPolicy", "Retain")
			r.Set("UpdateReplacePolicy", "Retain")
		}
	}
	return t, nil
}

// replaceReferences replaces the references to logicalID in t's Resources, but for its own entry, Outputs and Conditions: upstream's replaceReferences.
func replaceReferences(t *cfntemplate.Object, logicalID string, v Values) error {
	for _, section := range []string{"Resources", "Outputs", "Conditions"} {
		s, ok := member(t, section).(*cfntemplate.Object)
		if !ok {
			continue
		}
		for _, key := range s.Keys() {
			if section == "Resources" && key == logicalID {
				continue
			}
			r, err := replaceInObject(member(s, key), logicalID, v)
			if err != nil {
				return err
			}
			s.Set(key, r)
		}
	}
	return nil
}

// replaceInObject returns a copy of value with its references to logicalID replaced by v's values: upstream's replaceInObject.
func replaceInObject(value any, logicalID string, v Values) (any, error) {
	switch value := value.(type) {
	case []any:
		out := make([]any, len(value))
		for i, item := range value {
			r, err := replaceInObject(item, logicalID, v)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	case *cfntemplate.Object:
		if value.Len() == 1 && member(value, "Ref") == logicalID {
			return v.Ref, nil
		}
		if att, ok := member(value, "Fn::GetAtt").([]any); ok && value.Len() == 1 && len(att) > 0 && att[0] == logicalID {
			if name, ok := element(att, 1).(string); ok {
				if s, ok := v.attr(name); ok && s != "" {
					return s, nil
				}
			}
		}
		if sub, ok := value.Get("Fn::Sub"); ok {
			if r, ok, err := replaceInSub(sub, logicalID, v); ok || err != nil {
				return r, err
			}
		}
		out := &cfntemplate.Object{}
		for _, key := range value.Keys() {
			r, err := replaceInObject(member(value, key), logicalID, v)
			if err != nil {
				return nil, err
			}
			out.Set(key, r)
		}
		return out, nil
	}
	return value, nil
}

// replaceInSub returns an object of an Fn::Sub alone, sub with its references to logicalID replaced, and true; or false when sub is neither a string nor a list starting with one.
func replaceInSub(sub any, logicalID string, v Values) (any, bool, error) {
	out := &cfntemplate.Object{}
	switch sub := sub.(type) {
	case string:
		s, err := replaceSubString(sub, logicalID, v)
		if err != nil {
			return nil, false, err
		}
		out.Set("Fn::Sub", s)
		return out, true, nil
	case []any:
		first, ok := element(sub, 0).(string)
		if !ok {
			return nil, false, nil
		}
		s, err := replaceSubString(first, logicalID, v)
		if err != nil {
			return nil, false, err
		}
		// Upstream replaces in the variables only when they are truthy, which changes nothing, since replacing in a falsy value gives it back.
		vars, err := replaceInObject(element(sub, 1), logicalID, v)
		if err != nil {
			return nil, false, err
		}
		out.Set("Fn::Sub", []any{s, vars})
		return out, true, nil
	}
	return nil, false, nil
}

// replaceSubString replaces "${LogicalId.Attr}", for each attribute resolved, and then "${LogicalId}" in an Fn::Sub string, with upstream's patterns, which are regular expressions with the logical ID and the attribute's name unescaped.
func replaceSubString(s, logicalID string, v Values) (string, error) {
	for _, a := range v.Attrs {
		re, err := regexp.Compile(`\$\{` + logicalID + `\.` + a.Name + `\}`)
		if err != nil {
			return "", fmt.Errorf("replacing references to attribute %s of %s: %w", a.Name, logicalID, err)
		}
		s = replaceAll(s, re, a.Value)
	}
	re, err := regexp.Compile(`\$\{` + logicalID + `\}`)
	if err != nil {
		return "", fmt.Errorf("replacing references to %s: %w", logicalID, err)
	}
	return replaceAll(s, re, v.Ref), nil
}

// replaceAll replaces each match of re in s with replacement as JavaScript's String.prototype.replace does with a global regular expression and no capture groups.
//
// M.5-D5: mirrors upstream pending review: replacement is read as a JavaScript replacement pattern, ECMAScript's GetSubstitution, so "$$" is written "$", "$&" the match, "$`" the text before it and "$'" the text after it, and a resolved value containing one is written altered; the fix writes the value as it is, with ReplaceAllLiteralString.
func replaceAll(s string, re *regexp.Regexp, replacement string) string {
	var b strings.Builder
	last := 0
	for _, m := range re.FindAllStringIndex(s, -1) {
		b.WriteString(s[last:m[0]])
		for i := 0; i < len(replacement); i++ {
			c := replacement[i]
			if c != '$' || i+1 == len(replacement) {
				b.WriteByte(c)
				continue
			}
			switch replacement[i+1] {
			case '$':
				b.WriteByte('$')
			case '&':
				b.WriteString(s[m[0]:m[1]])
			case '`':
				b.WriteString(s[:m[0]])
			case '\'':
				b.WriteString(s[m[1]:])
			default:
				b.WriteByte(c)
				continue
			}
			i++
		}
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// removeDependsOn removes the DependsOn entries naming logicalID from t's resources: upstream's removeDependsOn.
// A DependsOn list left empty is removed, as is one that was empty already, as upstream's filter leaves it.
func removeDependsOn(t *cfntemplate.Object, logicalID string) {
	resources, _ := member(t, "Resources").(*cfntemplate.Object)
	for _, key := range keys(resources) {
		r, _ := member(resources, key).(*cfntemplate.Object)
		switch deps := member(r, "DependsOn").(type) {
		case []any:
			kept := slices.DeleteFunc(slices.Clone(deps), func(d any) bool { return d == logicalID })
			if len(kept) == 0 {
				r.Delete("DependsOn")
			} else {
				r.Set("DependsOn", kept)
			}
		case string:
			if deps == logicalID {
				r.Delete("DependsOn")
			}
		}
	}
}

// RemovalTemplate returns step 3's template: decoupled without the resources logicalIDs names, and with a placeholder AWS::CloudFormation::WaitConditionHandle, CDKOrphanPlaceholder, when no resource is left, since CloudFormation needs one: upstream's step 3 and ensureNonEmptyResources.
func RemovalTemplate(decoupled *cfntemplate.Object, logicalIDs []string) *cfntemplate.Object {
	t := clone(decoupled).(*cfntemplate.Object)
	resources, _ := member(t, "Resources").(*cfntemplate.Object)
	for _, id := range logicalIDs {
		if resources != nil {
			resources.Delete(id)
		}
	}
	if resources == nil || resources.Len() == 0 {
		placeholder := &cfntemplate.Object{}
		placeholder.Set("Type", "AWS::CloudFormation::WaitConditionHandle")
		r := &cfntemplate.Object{}
		r.Set("CDKOrphanPlaceholder", placeholder)
		t.Set("Resources", r)
	}
	return t
}

// ResourceMapping returns what an import of the orphaned resources needs to find them: for each of logicalIDs, in order, whose type summaries gives import identifiers, the identifiers' values, each the string its property has in deployed, or else, for a type with one identifier, the resource's physical ID; a resource with none is left out: upstream's getResourceIdentifiers, but for the template summary's call.
// It is an object of logical IDs to objects of identifiers to values, whose members are in upstream's order, for the JSON the final message writes.
func ResourceMapping(summaries []types.ResourceIdentifierSummary, logicalIDs []string, physicalIDs map[string]string, deployed *cfntemplate.Object) *cfntemplate.Object {
	byType := map[string][]string{}
	for _, s := range summaries {
		if s.ResourceType != nil && s.ResourceIdentifiers != nil {
			byType[aws.ToString(s.ResourceType)] = s.ResourceIdentifiers
		}
	}
	resources, _ := member(deployed, "Resources").(*cfntemplate.Object)
	mapping := &cfntemplate.Object{}
	for _, id := range logicalIDs {
		r, ok := member(resources, id).(*cfntemplate.Object)
		if !ok {
			continue
		}
		t, _ := member(r, "Type").(string)
		props := byType[t]
		properties, _ := member(r, "Properties").(*cfntemplate.Object)
		identifier := &cfntemplate.Object{}
		for _, p := range props {
			if s, ok := member(properties, p).(string); ok && s != "" {
				identifier.Set(p, s)
			} else if physical, ok := physicalIDs[id]; ok && len(props) == 1 {
				identifier.Set(p, physical)
			}
		}
		if identifier.Len() > 0 {
			mapping.Set(id, identifier)
		}
	}
	return mapping
}

// walk calls visit on v and on every value inside it, depth first: upstream's walkObject.
func walk(v any, visit func(any)) {
	if v == nil {
		return
	}
	visit(v)
	switch v := v.(type) {
	case *cfntemplate.Object:
		for _, k := range v.Keys() {
			walk(member(v, k), visit)
		}
	case []any:
		for _, item := range v {
			walk(item, visit)
		}
	}
}

// clone returns a deep copy of a template value, as JSON.parse(JSON.stringify(v)) gives it.
func clone(v any) any {
	switch v := v.(type) {
	case *cfntemplate.Object:
		c := &cfntemplate.Object{}
		for _, k := range v.Keys() {
			c.Set(k, clone(member(v, k)))
		}
		return c
	case []any:
		c := make([]any, len(v))
		for i, item := range v {
			c[i] = clone(item)
		}
		return c
	}
	return v
}

// member returns o's member key, or nil when o is nil or has none.
func member(o *cfntemplate.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

// element returns the item of l at i, or nil when l is too short.
func element(l []any, i int) any {
	if i < len(l) {
		return l[i]
	}
	return nil
}

// keys returns o's member names, or none when o is nil.
func keys(o *cfntemplate.Object) []string {
	if o == nil {
		return nil
	}
	return o.Keys()
}

// truthy reports whether a template value is truthy in JavaScript: not null, false, 0, NaN or "".
func truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

func toolkitError(code, msg string) error {
	return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: code, Msg: msg}
}
