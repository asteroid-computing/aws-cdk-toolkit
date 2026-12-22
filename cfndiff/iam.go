// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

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
	return c.summarizeStatements(nil)
}

// summarizeStatements is SummarizeStatements, with a last column, "Defined in", that shows the resource that defines each statement as describe gives it from the logical ID, unless describe is nil.
func (c *IAMChanges) summarizeStatements(describe func(logicalID string) string) [][]string {
	return summarize([]string{"", "Resource", "Effect", "Action", "Principal", "Condition"}, c.Statements, describe, func(s *Statement) []string {
		r := s.Render()
		return []string{r.Resource, r.Effect, r.Action, r.Principal, r.Condition}
	})
}

// SummarizeManagedPolicies returns the table of managed-policy attachment changes, as upstream's summarizeManagedPolicies does, without colour.
func (c *IAMChanges) SummarizeManagedPolicies() [][]string {
	return c.summarizeManagedPolicies(nil)
}

// summarizeManagedPolicies is SummarizeManagedPolicies, with the column summarizeStatements describes unless describe is nil.
func (c *IAMChanges) summarizeManagedPolicies(describe func(logicalID string) string) [][]string {
	return summarize([]string{"", "Resource", "Managed Policy ARN"}, c.ManagedPolicies, describe, func(a *ManagedPolicyAttachment) []string {
		return []string{a.IdentityARN, a.ManagedPolicyARN}
	})
}

// summarize builds a summary table: the header, then a row for each addition and each removal, marked "+" or "-", sorted by their second cell, each with what definedIn adds.
func summarize[T any](header []string, c Changes[T], describe func(logicalID string) string, cells func(T) []string) [][]string {
	var rows [][]string
	for _, a := range c.Additions {
		rows = append(rows, definedIn(append([]string{"+"}, cells(a)...), c, a, describe))
	}
	for _, r := range c.Removals {
		rows = append(rows, definedIn(append([]string{"-"}, cells(r)...), c, r, describe))
	}
	sortRows(rows, nil)
	return append([][]string{definedInHeader(header, describe)}, rows...)
}

// definedIn returns row with a last cell that shows, as describe gives it, the resource that defines x, empty when that isn't known, or row as it is when describe is nil.
func definedIn[T any](row []string, c Changes[T], x T, describe func(logicalID string) string) []string {
	if describe == nil {
		return row
	}
	id := c.sources[x]
	if id == "" {
		return append(row, "")
	}
	return append(row, describe(id))
}

// definedInHeader returns header with the title of definedIn's column, unless describe is nil.
func definedInHeader(header []string, describe func(logicalID string) string) []string {
	if describe == nil {
		return header
	}
	return append(header, "Defined in")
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

// managedPolicyARNsEqual compares two attachments' policy ARNs as JSON text, so a string equals the same string, and a list or an object equals one with the same JSON; a number still differs from the same number written as a string.
// It compares the JSON rather than ManagedPolicyARN, the text the table shows, since that writes every object as "[object Object]".
//
// J.4-D10 fixes an upstream defect (#74): upstream compares the ARNs with JavaScript's ===, so an ARN that is a list or an object other than an intrinsic is never equal to anything, and is both added and removed, broadening permissions, on every diff that scrutinizes its resource.
func managedPolicyARNsEqual(a, b *ManagedPolicyAttachment) bool {
	// A rendered template value always formats.
	ja, _ := cfntemplate.FormatJSON(a.arn, "")
	jb, _ := cfntemplate.FormatJSON(b.arn, "")
	return string(ja) == string(jb)
}

// newIAMChanges reads the IAM changes from the scrutinized property and resource changes, as upstream's IamChanges constructor does: property changes first, then resource changes, each change's old value before its new.
func newIAMChanges(props []scrutinizedPropertyChange, resources []scrutinizedResourceChange) IAMChanges {
	var (
		statements elements[*Statement]
		managed    elements[*ManagedPolicyAttachment]
		sets       elements[*SSOPermissionSet]
		assigns    elements[*SSOAssignment]
		acas       elements[*SSOInstanceACAConfig]
	)
	for _, p := range props {
		id := p.logicalID
		switch p.scrutiny {
		case spec.PropertyInlineIdentityPolicies:
			statements.add(id, func(v any, has bool) []*Statement { return readIdentityPolicies(v, has, id) }, p.old, p.hasOld, p.new, p.hasNew)
		case spec.PropertyInlineResourcePolicy:
			read := func(v any, has bool) []*Statement { return readResourceStatements(v, has, id) }
			if p.resourceType == "AWS::SSO::PermissionSet" {
				read = func(v any, has bool) []*Statement { return readPermissionSetInlinePolicy(v, has, id) }
			}
			statements.add(id, read, p.old, p.hasOld, p.new, p.hasNew)
		case spec.PropertyManagedPolicies:
			managed.add(id, func(v any, has bool) []*ManagedPolicyAttachment { return readManagedPolicies(v, has, id) }, p.old, p.hasOld, p.new, p.hasNew)
		}
	}
	for _, r := range resources {
		id := r.logicalID
		switch r.scrutiny {
		case spec.ResourceIdentityPolicyResource:
			statements.add(id, readIdentityPolicyResource, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceResourcePolicyResource:
			statements.add(id, readResourcePolicyResource, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceLambdaPermission:
			statements.add(id, readLambdaStatements, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceSsoPermissionSet:
			sets.add(id, func(v any, has bool) []*SSOPermissionSet { return readSSOPermissionSet(v, has, id) }, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceSsoAssignmentResource:
			assigns.add(id, func(v any, has bool) []*SSOAssignment { return readSSOAssignment(v, has, id) }, r.old, r.hasOld, r.new, r.hasNew)
		case spec.ResourceSsoInstanceACAConfigResource:
			acas.add(id, func(v any, has bool) []*SSOInstanceACAConfig { return readSSOInstanceACAConfig(v, has, id) }, r.old, r.hasOld, r.new, r.hasNew)
		}
	}
	return IAMChanges{
		Statements:            statements.changes(),
		ManagedPolicies:       managed.changes(),
		SSOPermissionSets:     sets.changes(),
		SSOAssignments:        assigns.changes(),
		SSOInstanceACAConfigs: acas.changes(),
	}
}

// readIdentityPolicies reads the inline policies of a role, user or group, its Policies, as upstream's readIdentityPolicies does: each policy's PolicyDocument.Statement, or, when that is missing or false-like, the policy itself, as an Fn::If around the policy is, with the principal defaulted to the identity.
// A null policy yields no statements, where upstream throws reading its PolicyDocument (J.4-D10).
func readIdentityPolicies(policies any, _ bool, logicalID string) []*Statement {
	// Anything but a list, a missing value included, has no policies.
	l, _ := policies.([]any)
	principal := "AWS:${" + logicalID + "}"
	var r []*Statement
	for _, policy := range l {
		if policy == nil {
			continue
		}
		unparsed := policy
		if doc, _ := jsMember(policy, "PolicyDocument").(*Object); doc != nil {
			if st, _ := doc.Get("Statement"); truthy(st) {
				unparsed = st
			}
		}
		r = append(r, defaultPrincipal(principal, parseStatements(renderIntrinsics(unparsed)))...)
	}
	return r
}

// readIdentityPolicyResource reads an identity-policy resource's properties, as upstream's readIdentityPolicyResource does: a copy of its PolicyDocument's statements for each principal it names (see identityPolicyPrincipals, J.4-D8), as "AWS:" and the principal.
// Properties that are missing, or render to null or nothing, name no principal, and a PolicyDocument that is missing or null has no statements, so neither yields any, where upstream throws (J.4-D10).
func readIdentityPolicyResource(properties any, _ bool) []*Statement {
	p, _ := renderIntrinsics(properties)
	var r []*Statement
	for _, principal := range identityPolicyPrincipals(p) {
		r = append(r, defaultPrincipal("AWS:"+cfntemplate.ToString(principal), identityPolicyDocumentStatements(p))...)
	}
	return r
}

// identityPolicyPrincipals returns the principals an identity-policy resource names: those upstream reads, (Groups || []).concat(Users || []).concat(Roles || []), then GroupName, UserName and RoleName, each when JavaScript judges it true.
// JavaScript's concat makes the first three a string when Groups is one, such as a Ref to a list parameter, which iterates as its characters, each then a principal; that is mirrored.
// A Groups that is a number, a boolean or an object names no principal, where upstream throws calling its concat (J.4-D10); Users and Roles that aren't lists are each one principal, as JavaScript's concat makes them.
//
// J.4-D8 fixes an upstream defect (#74): upstream reads only Groups, Users and Roles, the properties of AWS::IAM::Policy, so AWS::IAM::RolePolicy, UserPolicy and GroupPolicy, which the specification also marks as identity-policy resources, name no principal and yield no statements, and adding one that grants everything doesn't broaden permissions.
// Their GroupName, UserName and RoleName are read after the others, so a Ref to a role reads as AWS:${Role}.
func identityPolicyPrincipals(p any) []any {
	var acc any = []any{}
	for _, k := range []string{"Groups", "Users", "Roles"} {
		switch a := acc.(type) {
		case []any:
			next := orEmptyList(jsMember(p, k))
			switch n := next.(type) {
			case []any:
				acc = append(a[:len(a):len(a)], n...)
			case string:
				if k == "Groups" {
					acc = n
				} else {
					acc = append(a[:len(a):len(a)], n)
				}
			default:
				// A Groups that is neither a list nor a string names no principal.
				if k != "Groups" {
					acc = append(a[:len(a):len(a)], n)
				}
			}
		case string:
			acc = a + cfntemplate.ToString(orEmptyList(jsMember(p, k)))
		}
	}
	var r []any
	if s, ok := acc.(string); ok {
		for _, c := range s {
			r = append(r, string(c))
		}
	} else {
		r = acc.([]any)
	}
	for _, k := range []string{"GroupName", "UserName", "RoleName"} {
		if v := jsMember(p, k); truthy(v) {
			r = append(r[:len(r):len(r)], v)
		}
	}
	return r
}

// orEmptyList returns v, or an empty list when JavaScript judges v false, as v || [] does.
func orEmptyList(v any) any {
	if truthy(v) {
		return v
	}
	return []any{}
}

// identityPolicyDocumentStatements reads an identity-policy resource's PolicyDocument.Statement, as upstream does for each principal.
// A PolicyDocument that is missing, null or not an object yields no statements, where upstream throws for missing and null (J.4-D10).
func identityPolicyDocumentStatements(p any) []*Statement {
	d, _ := jsMember(p, "PolicyDocument").(*Object)
	if d == nil {
		return nil
	}
	return parseStatements(d.Get("Statement"))
}

// readPermissionSetInlinePolicy reads an AWS::SSO::PermissionSet's InlinePolicy, as upstream's readPermissionSetInlinePolicy does: its statements, with the resource defaulted to the permission set's ARN and the principal to the permission set.
func readPermissionSetInlinePolicy(policy any, has bool, logicalID string) []*Statement {
	s := policyStatements(policy, has)
	defaultResource("${"+logicalID+".Arn}", s)
	return defaultPrincipal("AWS:${"+logicalID+"}", s)
}

// readResourceStatements reads an inline resource policy, such as a role's AssumeRolePolicyDocument, as upstream's readResourceStatements does: its statements, with the resource defaulted to the resource's ARN.
// A policy inside an Fn::If has no Statement, so it yields none.
func readResourceStatements(policy any, has bool, logicalID string) []*Statement {
	return defaultResource("${"+logicalID+".Arn}", policyStatements(policy, has))
}

// policyStatements reads a policy's Statement, rendered; a null policy yields none, where upstream throws (J.4-D10).
func policyStatements(policy any, has bool) []*Statement {
	if !has || policy == nil {
		return nil
	}
	st, ok := jsGet(policy, "Statement")
	if !ok {
		return nil
	}
	return parseStatements(renderIntrinsics(st))
}

// readResourcePolicyResource reads a resource-policy resource's properties, such as an AWS::SQS::QueuePolicy's, as upstream's readResourcePolicyResource does: the statements of the first property whose name contains "Policy", once for each resource it applies to, with the resource defaulted to that one.
// The resources are the value of the one property that neither contains "Policy" nor ends in "Name", or "???" when there isn't exactly one; a resource that isn't a string is written as String writes it.
// Properties that are missing, or render to null or nothing, have no policy, and a policy that is missing or null has no Statement, so neither yields any statements, where upstream throws (J.4-D10).
func readResourcePolicyResource(properties any, _ bool) []*Statement {
	p, _ := renderIntrinsics(properties)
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
	policy, _ := jsGet(p, policyKey)
	var r []*Statement
	for _, resource := range l {
		r = append(r, defaultResource(cfntemplate.ToString(resource), parseStatements(jsGet(policy, "Statement")))...)
	}
	return r
}

// readManagedPolicies reads a ManagedPolicyArns or ManagedPolicies value, as upstream's readManagedPolicies does: nothing when it is missing or false-like, one attachment when it renders to a string, as an Fn::If does, and one for each element of a list.
// Anything else yields none, where upstream throws (J.4-D10).
func readManagedPolicies(arns any, has bool, logicalID string) []*ManagedPolicyAttachment {
	if !has || !truthy(arns) {
		return nil
	}
	identity := "${" + logicalID + "}"
	rendered, _ := renderIntrinsics(arns)
	switch r := rendered.(type) {
	case string:
		return []*ManagedPolicyAttachment{newManagedPolicyAttachment(identity, r)}
	case []any:
		a := make([]*ManagedPolicyAttachment, len(r))
		for i, arn := range r {
			a[i] = newManagedPolicyAttachment(identity, arn)
		}
		return a
	}
	return nil
}

// readLambdaStatements reads an AWS::Lambda::Permission's properties as the statement they grant, as upstream's readLambdaStatements does: nothing when they are missing or false-like, or render to nothing, where upstream throws for the last (J.4-D10).
func readLambdaStatements(properties any, has bool) []*Statement {
	if !has || !truthy(properties) {
		return nil
	}
	rendered, has := renderIntrinsics(properties)
	if !has {
		return nil
	}
	return []*Statement{parseLambdaPermission(rendered)}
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
// A string's are its indices too, but a resource policy whose properties are a string has no policy whatever its keys, so none are returned.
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
	return jsIndex(v, i)
}
