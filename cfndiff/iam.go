package cfndiff

import (
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/spec"
)

// IAMChanges are a diff's changes to IAM statements, managed-policy attachments and IAM Identity Center resources: upstream's IamChanges.
// Each addition and removal is a row of one of the summary tables.
type IAMChanges struct {
	Statements            Changes[*Statement]
	ManagedPolicies       Changes[*ManagedPolicyAttachment]
	SSOPermissionSets     Changes[*SSOPermissionSet]
	SSOAssignments        Changes[*SSOAssignment]
	SSOInstanceACAConfigs Changes[*SSOInstanceACAConfig]
}

// The scrutinies IAM changes are read from, as upstream's IamPropertyScrutinies and IamResourceScrutinies list them.
var (
	iamPropertyScrutinies = []spec.PropertyScrutiny{
		spec.PropertyInlineIdentityPolicies,
		spec.PropertyInlineResourcePolicy,
		spec.PropertyManagedPolicies,
	}
	iamResourceScrutinies = []spec.ResourceScrutiny{
		spec.ResourceResourcePolicyResource,
		spec.ResourceIdentityPolicyResource,
		spec.ResourceLambdaPermission,
		spec.ResourceSsoAssignmentResource,
		spec.ResourceSsoInstanceACAConfigResource,
		spec.ResourceSsoPermissionSet,
	}
)

// HasChanges reports whether anything was added or removed.
func (c *IAMChanges) HasChanges() bool {
	return c.Statements.HasChanges() || c.ManagedPolicies.HasChanges() || c.SSOPermissionSets.HasChanges() || c.SSOAssignments.HasChanges() || c.SSOInstanceACAConfigs.HasChanges()
}

// PermissionsBroadened reports whether the changes broaden permissions, as upstream's permissionsBroadened does: a statement that broadens them was added or removed (see broadens), or a managed policy or IAM Identity Center resource was added.
func (c *IAMChanges) PermissionsBroadened() bool {
	for _, s := range c.Statements.Additions {
		if broadens(s, true) {
			return true
		}
	}
	for _, s := range c.Statements.Removals {
		if broadens(s, false) {
			return true
		}
	}
	return c.ManagedPolicies.HasAdditions() || c.SSOPermissionSets.HasAdditions() || c.SSOAssignments.HasAdditions() || c.SSOInstanceACAConfigs.HasAdditions()
}

// broadens reports whether adding a statement, or removing it, broadens permissions: an addition when the statement isn't negative, a removal when it is (see [Statement.IsNegative]), and either when its effect is unknown.
//
// J.4-D7 fixes an upstream defect (#74): upstream reads a statement whose effect is unknown, such as one inside an Fn::If or one whose Effect is a Ref, as negative unless it has a Not… target, so adding one doesn't broaden permissions and removing one does.
// Under the CLI's default approval level, which stops only for a broadening change, a deploy that adds such a statement isn't stopped, though the statement shows in the security table.
// Counting it as broadening either way never asks for approval less often than upstream does, and asks more often only for statements no one can classify.
func broadens(s *Statement, added bool) bool {
	if s.Effect == EffectUnknown {
		return true
	}
	return s.IsNegative() != added
}

// SummarizeStatements returns the table of statement changes, as upstream's summarizeStatements does, without colour: a header, then a row for each addition, marked "+", and each removal, marked "-", sorted by resource (see sortRows, J.4-D6).
func (c *IAMChanges) SummarizeStatements() [][]string {
	return summarize([]string{"", "Resource", "Effect", "Action", "Principal", "Condition"}, c.Statements, func(s *Statement) []string {
		r := s.Render()
		return []string{r.Resource, r.Effect, r.Action, r.Principal, r.Condition}
	})
}

// SummarizeManagedPolicies returns the table of managed-policy attachment changes, as upstream's summarizeManagedPolicies does, without colour.
func (c *IAMChanges) SummarizeManagedPolicies() [][]string {
	return summarize([]string{"", "Resource", "Managed Policy ARN"}, c.ManagedPolicies, func(a *ManagedPolicyAttachment) []string {
		return []string{a.IdentityARN, a.ManagedPolicyARN}
	})
}

// summarize builds a summary table: the header, then a row for each addition and each removal, marked "+" or "-", sorted by their second cell.
func summarize[T any](header []string, c Changes[T], cells func(T) []string) [][]string {
	var rows [][]string
	for _, a := range c.Additions {
		rows = append(rows, append([]string{"+"}, cells(a)...))
	}
	for _, r := range c.Removals {
		rows = append(rows, append([]string{"-"}, cells(r)...))
	}
	sortRows(rows, nil)
	return append([][]string{header}, rows...)
}

// ManagedPolicyAttachment is a managed policy attached to an identity: upstream's ManagedPolicyAttachment.
type ManagedPolicyAttachment struct {
	// IdentityARN is the identity, as "${Id}".
	IdentityARN string

	// ManagedPolicyARN is the policy's ARN as text, such as an Fn::If rendered as JSON.
	ManagedPolicyARN string

	// arn is the ARN as upstream holds it, for managedPolicyARNsEqual.
	arn any
}

func newManagedPolicyAttachment(identity string, arn any) *ManagedPolicyAttachment {
	return &ManagedPolicyAttachment{IdentityARN: identity, ManagedPolicyARN: cfntemplate.ToString(arn), arn: arn}
}

// Equal reports whether two attachments are equal: the same identity and the same policy.
func (a *ManagedPolicyAttachment) Equal(o *ManagedPolicyAttachment) bool {
	return a.IdentityARN == o.IdentityARN && managedPolicyARNsEqual(a, o)
}

// managedPolicyARNsEqual compares two attachments' policy ARNs, as upstream compares them, with JavaScript's ===.
//
// J.4-D10: this mirrors upstream pending review, so an ARN that is a list or an object other than an intrinsic is never equal to anything, and is both added and removed, broadening permissions, on every diff that scrutinizes its resource; a number differs from the same number written as a string.
// The proposed fix compares the ARNs' text, ManagedPolicyARN; it changes only this function.
func managedPolicyARNsEqual(a, b *ManagedPolicyAttachment) bool {
	return jsStrictEqual(a.arn, true, b.arn, true)
}

// newIAMChanges reads the IAM changes from the scrutinized property and resource changes, as upstream's IamChanges constructor does: property changes first, then resource changes, each change's old value before its new.
func newIAMChanges(props []scrutinizedPropertyChange, resources []scrutinizedResourceChange) (IAMChanges, error) {
	var (
		statements elements[*Statement]
		managed    elements[*ManagedPolicyAttachment]
		sets       elements[*SSOPermissionSet]
		assigns    elements[*SSOAssignment]
		acas       elements[*SSOInstanceACAConfig]
	)
	for _, p := range props {
		id := p.logicalID
		var err error
		switch p.scrutiny {
		case spec.PropertyInlineIdentityPolicies:
			err = statements.add(func(v any, has bool) ([]*Statement, error) { return readIdentityPolicies(v, has, id) }, p.old, p.hasOld, p.new, p.hasNew)
		case spec.PropertyInlineResourcePolicy:
			read := func(v any, has bool) ([]*Statement, error) { return readResourceStatements(v, has, id) }
			if p.resourceType == "AWS::SSO::PermissionSet" {
				read = func(v any, has bool) ([]*Statement, error) { return readPermissionSetInlinePolicy(v, has, id) }
			}
			err = statements.add(read, p.old, p.hasOld, p.new, p.hasNew)
		case spec.PropertyManagedPolicies:
			err = managed.add(func(v any, has bool) ([]*ManagedPolicyAttachment, error) { return readManagedPolicies(v, has, id) }, p.old, p.hasOld, p.new, p.hasNew)
		}
		if err != nil {
			return IAMChanges{}, p.failed(err)
		}
	}
	for _, r := range resources {
		id := r.logicalID
		var err error
		switch r.scrutiny {
		case spec.ResourceIdentityPolicyResource:
			err = statements.add(readIdentityPolicyResource, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceResourcePolicyResource:
			err = statements.add(readResourcePolicyResource, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceLambdaPermission:
			err = statements.add(readLambdaStatements, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceSsoPermissionSet:
			err = sets.add(func(v any, has bool) ([]*SSOPermissionSet, error) { return readSSOPermissionSet(v, has, id) }, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceSsoAssignmentResource:
			err = assigns.add(func(v any, has bool) ([]*SSOAssignment, error) { return readSSOAssignment(v, has, id) }, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceSsoInstanceACAConfigResource:
			err = acas.add(func(v any, has bool) ([]*SSOInstanceACAConfig, error) { return readSSOInstanceACAConfig(v, has, id) }, r.old, r.hasOld, r.new, r.hasNew)
		}
		if err != nil {
			return IAMChanges{}, r.failed(err)
		}
	}
	return IAMChanges{
		Statements:            statements.changes(),
		ManagedPolicies:       managed.changes(),
		SSOPermissionSets:     sets.changes(),
		SSOAssignments:        assigns.changes(),
		SSOInstanceACAConfigs: acas.changes(),
	}, nil
}

// readIdentityPolicies reads the inline policies of a role, user or group, its Policies, as upstream's readIdentityPolicies does: each policy's PolicyDocument.Statement, or, when that is missing or false-like, the policy itself, as an Fn::If around the policy is, with the principal defaulted to the identity.
// A null policy returns an error, as upstream throws reading its PolicyDocument (J.4-D10).
func readIdentityPolicies(policies any, _ bool, logicalID string) ([]*Statement, error) {
	// Anything but a list, a missing value included, has no policies.
	l, _ := policies.([]any)
	principal := "AWS:${" + logicalID + "}"
	var r []*Statement
	for _, policy := range l {
		if policy == nil {
			return nil, typeError("Cannot read properties of null (reading 'PolicyDocument')")
		}
		unparsed := policy
		if doc, _ := jsMember(policy, "PolicyDocument").(*Object); doc != nil {
			if st, _ := doc.Get("Statement"); truthy(st) {
				unparsed = st
			}
		}
		rendered, has, err := renderIntrinsics(unparsed)
		if err != nil {
			return nil, err
		}
		s, err := parseStatements(rendered, has)
		if err != nil {
			return nil, err
		}
		r = append(r, defaultPrincipal(principal, s)...)
	}
	return r, nil
}

// readIdentityPolicyResource reads an identity-policy resource's properties, as upstream's readIdentityPolicyResource does: a copy of its PolicyDocument's statements for each principal it names (see identityPolicyPrincipals, J.4-D8), as "AWS:" and the principal.
func readIdentityPolicyResource(properties any, has bool) ([]*Statement, error) {
	if !has {
		return nil, nil
	}
	p, has, err := renderIntrinsics(properties)
	if err != nil {
		return nil, err
	}
	if !has || p == nil {
		return nil, typeError("Cannot read properties of %s (reading 'Groups')", undefinedOrNull(has))
	}
	principals, err := identityPolicyPrincipals(p)
	if err != nil {
		return nil, err
	}
	var r []*Statement
	for _, principal := range principals {
		s, err := identityPolicyDocumentStatements(p)
		if err != nil {
			return nil, err
		}
		r = append(r, defaultPrincipal("AWS:"+cfntemplate.ToString(principal), s)...)
	}
	return r, nil
}

// undefinedOrNull names the value a TypeError reads a member of.
func undefinedOrNull(has bool) string {
	if has {
		return "null"
	}
	return "undefined"
}

// identityPolicyPrincipals returns the principals an identity-policy resource names, as upstream reads them: (Groups || []).concat(Users || []).concat(Roles || []), then iterated.
// JavaScript's concat makes that a string when Groups is one, such as a Ref to a list parameter, which iterates as its characters, each then a principal; a Groups that is a number, a boolean or an object returns an error, as upstream throws (J.4-D10).
//
// J.4-D8: this mirrors upstream pending review, reading only Groups, Users and Roles, the properties of AWS::IAM::Policy, so AWS::IAM::RolePolicy, UserPolicy and GroupPolicy, which the specification also marks as identity-policy resources, name no principal and yield no statements.
// The proposed fix also reads GroupName, UserName and RoleName, after the others; it changes only this function.
func identityPolicyPrincipals(p any) ([]any, error) {
	acc := orEmptyList(jsMember(p, "Groups"))
	for _, k := range []string{"Users", "Roles"} {
		switch a := acc.(type) {
		case []any:
			next := orEmptyList(jsMember(p, k))
			if l, ok := next.([]any); ok {
				acc = append(a[:len(a):len(a)], l...)
			} else {
				acc = append(a[:len(a):len(a)], next)
			}
		case string:
			acc = a + cfntemplate.ToString(orEmptyList(jsMember(p, k)))
		default:
			return nil, typeError("(properties.Groups || []).concat is not a function")
		}
	}
	if s, ok := acc.(string); ok {
		var r []any
		for _, c := range s {
			r = append(r, string(c))
		}
		return r, nil
	}
	return acc.([]any), nil
}

// orEmptyList returns v, or an empty list when JavaScript judges v false, as v || [] does.
func orEmptyList(v any) any {
	if truthy(v) {
		return v
	}
	return []any{}
}

// identityPolicyDocumentStatements reads an identity-policy resource's PolicyDocument.Statement, as upstream does for each principal.
// A PolicyDocument that is missing or null returns an error, as upstream throws (J.4-D10).
func identityPolicyDocumentStatements(p any) ([]*Statement, error) {
	o, _ := p.(*Object)
	if o == nil {
		o = &Object{}
	}
	doc, has := o.Get("PolicyDocument")
	if !has || doc == nil {
		return nil, typeError("Cannot read properties of %s (reading 'Statement')", undefinedOrNull(has))
	}
	d, _ := doc.(*Object)
	if d == nil {
		return nil, nil
	}
	return parseStatements(d.Get("Statement"))
}

// readPermissionSetInlinePolicy reads an AWS::SSO::PermissionSet's InlinePolicy, as upstream's readPermissionSetInlinePolicy does: its statements, with the resource defaulted to the permission set's ARN and the principal to the permission set.
func readPermissionSetInlinePolicy(policy any, has bool, logicalID string) ([]*Statement, error) {
	s, err := policyStatements(policy, has)
	if err != nil {
		return nil, err
	}
	defaultResource("${"+logicalID+".Arn}", s)
	return defaultPrincipal("AWS:${"+logicalID+"}", s), nil
}

// readResourceStatements reads an inline resource policy, such as a role's AssumeRolePolicyDocument, as upstream's readResourceStatements does: its statements, with the resource defaulted to the resource's ARN.
// A policy inside an Fn::If has no Statement, so it yields none.
func readResourceStatements(policy any, has bool, logicalID string) ([]*Statement, error) {
	s, err := policyStatements(policy, has)
	if err != nil {
		return nil, err
	}
	return defaultResource("${"+logicalID+".Arn}", s), nil
}

// policyStatements reads a policy's Statement, rendered; a null policy returns an error, as upstream throws (J.4-D10).
func policyStatements(policy any, has bool) ([]*Statement, error) {
	if !has {
		return nil, nil
	}
	if policy == nil {
		return nil, typeError("Cannot read properties of null (reading 'Statement')")
	}
	st, ok := jsGet(policy, "Statement")
	if !ok {
		return nil, nil
	}
	rendered, has, err := renderIntrinsics(st)
	if err != nil {
		return nil, err
	}
	return parseStatements(rendered, has)
}

// readResourcePolicyResource reads a resource-policy resource's properties, such as an AWS::SQS::QueuePolicy's, as upstream's readResourcePolicyResource does: the statements of the first property whose name contains "Policy", once for each resource it applies to, with the resource defaulted to that one.
// The resources are the value of the one property that neither contains "Policy" nor ends in "Name", or "???" when there isn't exactly one; a resource that isn't a string is written as String writes it.
// Properties that are missing or null, and a policy that is, return an error, as upstream throws (J.4-D10).
func readResourcePolicyResource(properties any, has bool) ([]*Statement, error) {
	if !has {
		return nil, nil
	}
	p, has, err := renderIntrinsics(properties)
	if err != nil {
		return nil, err
	}
	if !has || p == nil {
		return nil, typeError("Cannot convert undefined or null to object")
	}
	var policyKeys, resourceKeys []string
	for _, k := range jsKeys(p) {
		if strings.Contains(k, "Policy") {
			policyKeys = append(policyKeys, k)
		}
	}
	for _, k := range jsKeys(p) {
		if !strings.Contains(k, "Policy") && !strings.HasSuffix(k, "Name") {
			resourceKeys = append(resourceKeys, k)
		}
	}
	var resources any = []any{"???"}
	if len(resourceKeys) == 1 {
		resources, _ = jsGet(p, resourceKeys[0])
	}
	l, ok := resources.([]any)
	if !ok {
		l = []any{resources}
	}
	// properties[policyKeys[0]] reads the member named "undefined" when there is no policy key.
	policyKey := "undefined"
	if len(policyKeys) > 0 {
		policyKey = policyKeys[0]
	}
	var r []*Statement
	for _, resource := range l {
		policy, has := jsGet(p, policyKey)
		if !has || policy == nil {
			return nil, typeError("Cannot read properties of %s (reading 'Statement')", undefinedOrNull(has))
		}
		st, hasSt := jsGet(policy, "Statement")
		s, err := parseStatements(st, hasSt)
		if err != nil {
			return nil, err
		}
		r = append(r, defaultResource(cfntemplate.ToString(resource), s)...)
	}
	return r, nil
}

// readManagedPolicies reads a ManagedPolicyArns or ManagedPolicies value, as upstream's readManagedPolicies does: nothing when it is missing or false-like, one attachment when it renders to a string, as an Fn::If does, and one for each element of a list.
// Anything else returns an error, as upstream throws (J.4-D10).
func readManagedPolicies(arns any, has bool, logicalID string) ([]*ManagedPolicyAttachment, error) {
	if !has || !truthy(arns) {
		return nil, nil
	}
	identity := "${" + logicalID + "}"
	rendered, has, err := renderIntrinsics(arns)
	if err != nil {
		return nil, err
	}
	switch r := rendered.(type) {
	case string:
		return []*ManagedPolicyAttachment{newManagedPolicyAttachment(identity, r)}, nil
	case []any:
		a := make([]*ManagedPolicyAttachment, len(r))
		for i, arn := range r {
			a[i] = newManagedPolicyAttachment(identity, arn)
		}
		return a, nil
	}
	if !has {
		return nil, typeError("Cannot read properties of undefined (reading 'map')")
	}
	return nil, typeError("arns.map is not a function")
}

// readLambdaStatements reads an AWS::Lambda::Permission's properties as the statement they grant, as upstream's readLambdaStatements does: nothing when they are missing or false-like.
func readLambdaStatements(properties any, has bool) ([]*Statement, error) {
	if !has || !truthy(properties) {
		return nil, nil
	}
	rendered, has, err := renderIntrinsics(properties)
	if err != nil {
		return nil, err
	}
	if !has {
		return nil, typeError("Cannot read properties of undefined (reading 'Action')")
	}
	s, err := parseLambdaPermission(rendered)
	if err != nil {
		return nil, err
	}
	return []*Statement{s}, nil
}

// defaultPrincipal puts principal in each statement's principals when they are empty, and in place of each "*".
func defaultPrincipal(principal string, statements []*Statement) []*Statement {
	for _, s := range statements {
		s.Principals.replaceEmpty(principal)
		s.Principals.replaceStar(principal)
	}
	return statements
}

// defaultResource puts resource in each statement's resources when they are empty, and in place of each "*".
func defaultResource(resource string, statements []*Statement) []*Statement {
	for _, s := range statements {
		s.Resources.replaceEmpty(resource)
		s.Resources.replaceStar(resource)
	}
	return statements
}

// jsKeys returns v's keys as JavaScript's Object.keys does for a rendered value that isn't null: an object's member names and a list's indices.
// A string's are its indices too, but a resource policy whose properties are a string fails whatever its keys, so none are returned.
func jsKeys(v any) []string {
	n := 0
	switch v := v.(type) {
	case *Object:
		return v.Keys()
	case []any:
		n = len(v)
	}
	keys := make([]string, n)
	for i := range keys {
		keys[i] = strconv.Itoa(i)
	}
	return keys
}

// jsGet returns v[key] as JavaScript reads it from a rendered value that isn't null, and whether it is defined: an object's member, or a list's element or a string's code unit at an index.
func jsGet(v any, key string) (any, bool) {
	if o, ok := v.(*Object); ok {
		return o.Get(key)
	}
	i, err := strconv.Atoi(key)
	if err != nil || i < 0 || strconv.Itoa(i) != key {
		return nil, false
	}
	e, has, _ := jsIndex(v, i)
	return e, has
}
