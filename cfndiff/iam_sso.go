// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// SSOPermissionSet is an AWS::SSO::PermissionSet's properties, rendered: upstream's SsoPermissionSet.
// Each property is a template value, nil when it is absent.
type SSOPermissionSet struct {
	// LogicalID is the resource's logical ID, as "${Id}", as the table shows it.
	LogicalID string

	Name, InstanceARN, PermissionsBoundary, CustomerManagedPolicyRefs any

	// props holds the properties that are present, which upstream's deepEqual tells from absent ones.
	props *Object
}

// SSOAssignment is an AWS::SSO::Assignment's properties, rendered: upstream's SsoAssignment.
// Each property is a template value, nil when it is absent.
type SSOAssignment struct {
	// LogicalID is the resource's logical ID, as "${Id}", as the table shows it.
	LogicalID string

	InstanceARN, PermissionSetARN, PrincipalID, PrincipalType, TargetID, TargetType any

	props *Object
}

// SSOInstanceACAConfig is an AWS::SSO::InstanceAccessControlAttributeConfiguration's properties, rendered: upstream's SsoInstanceACAConfig.
// Each property is a template value, nil when it is absent.
type SSOInstanceACAConfig struct {
	// LogicalID is the resource's logical ID, as "${Id}", as the table shows it.
	LogicalID string

	InstanceARN, AccessControlAttributes any

	props *Object
}

// Equal reports whether two permission sets are equal, as upstream's deepEqual of the two compares them.
func (s *SSOPermissionSet) Equal(o *SSOPermissionSet) bool {
	return s.LogicalID == o.LogicalID && fastDeepEqual(s.props, o.props)
}

// Equal reports whether two assignments are equal, as upstream's deepEqual of the two compares them.
func (s *SSOAssignment) Equal(o *SSOAssignment) bool {
	return s.LogicalID == o.LogicalID && fastDeepEqual(s.props, o.props)
}

// Equal reports whether two configurations are equal, as upstream's deepEqual of the two compares them.
func (s *SSOInstanceACAConfig) Equal(o *SSOInstanceACAConfig) bool {
	return s.LogicalID == o.LogicalID && fastDeepEqual(s.props, o.props)
}

// ssoProperties renders an IAM Identity Center resource's properties and returns those of the named ones that are present, with a getter for them.
// Properties that are missing, or render to nothing or null, yield no record, where upstream throws for the last two (J.4-D10).
func ssoProperties(properties any, has bool, first string, names ...string) (*Object, func(string) any) {
	if !has {
		return nil, nil
	}
	p, has := renderIntrinsics(properties)
	if !has || p == nil {
		return nil, nil
	}
	props := &Object{}
	for _, n := range append([]string{first}, names...) {
		if v, ok := jsGet(p, n); ok {
			props.Set(n, v)
		}
	}
	get := func(n string) any {
		v, _ := props.Get(n)
		return v
	}
	return props, get
}

// readSSOPermissionSet reads an AWS::SSO::PermissionSet's properties, as upstream's readSsoPermissionSet does.
func readSSOPermissionSet(properties any, has bool, logicalID string) []*SSOPermissionSet {
	props, get := ssoProperties(properties, has, "Name", "InstanceArn", "CustomerManagedPolicyReferences", "PermissionsBoundary")
	if props == nil {
		return nil
	}
	return []*SSOPermissionSet{{
		LogicalID:                 "${" + logicalID + "}",
		Name:                      get("Name"),
		InstanceARN:               get("InstanceArn"),
		PermissionsBoundary:       get("PermissionsBoundary"),
		CustomerManagedPolicyRefs: get("CustomerManagedPolicyReferences"),
		props:                     props,
	}}
}

// readSSOAssignment reads an AWS::SSO::Assignment's properties, as upstream's readSsoAssignments does.
func readSSOAssignment(properties any, has bool, logicalID string) []*SSOAssignment {
	props, get := ssoProperties(properties, has, "InstanceArn", "PermissionSetArn", "PrincipalId", "PrincipalType", "TargetId", "TargetType")
	if props == nil {
		return nil
	}
	return []*SSOAssignment{{
		LogicalID:        "${" + logicalID + "}",
		InstanceARN:      get("InstanceArn"),
		PermissionSetARN: get("PermissionSetArn"),
		PrincipalID:      get("PrincipalId"),
		PrincipalType:    get("PrincipalType"),
		TargetID:         get("TargetId"),
		TargetType:       get("TargetType"),
		props:            props,
	}}
}

// readSSOInstanceACAConfig reads an AWS::SSO::InstanceAccessControlAttributeConfiguration's properties, as upstream's readSsoInstanceACAConfigs does.
func readSSOInstanceACAConfig(properties any, has bool, logicalID string) []*SSOInstanceACAConfig {
	props, get := ssoProperties(properties, has, "InstanceArn", "AccessControlAttributes")
	if props == nil {
		return nil
	}
	return []*SSOInstanceACAConfig{{
		LogicalID:               "${" + logicalID + "}",
		InstanceARN:             get("InstanceArn"),
		AccessControlAttributes: get("AccessControlAttributes"),
		props:                   props,
	}}
}

// SummarizeSSOPermissionSets returns the table of permission-set changes, as upstream's summarizeSsoPermissionSets does, without colour.
// A CustomerManagedPolicyReferences that isn't a list, as an Fn::If around the list makes it, is written as its text (see summaryList, J.4-D10).
func (c *IAMChanges) SummarizeSSOPermissionSets() [][]string {
	return summarize([]string{"", "Resource", "InstanceArn", "PermissionSet name", "PermissionsBoundary", "CustomerManagedPolicyReferences"}, c.SSOPermissionSets, nil, func(s *SSOPermissionSet) []string {
		return []string{s.LogicalID, orEmpty(s.InstanceARN), orEmpty(s.Name), formatPermissionsBoundary(s.PermissionsBoundary), summaryList(s.CustomerManagedPolicyRefs, formatManagedPolicyRef)}
	})
}

// SummarizeSSOAssignments returns the table of assignment changes, as upstream's summarizeSsoAssignments does, without colour.
func (c *IAMChanges) SummarizeSSOAssignments() [][]string {
	return summarize([]string{"", "Resource", "InstanceArn", "PermissionSetArn", "PrincipalId", "PrincipalType", "TargetId", "TargetType"}, c.SSOAssignments, nil, func(s *SSOAssignment) []string {
		return []string{s.LogicalID, orEmpty(s.InstanceARN), orEmpty(s.PermissionSetARN), orEmpty(s.PrincipalID), orEmpty(s.PrincipalType), orEmpty(s.TargetID), orEmpty(s.TargetType)}
	})
}

// SummarizeSSOInstanceACAConfigs returns the table of access-control-attribute configuration changes, as upstream's summarizeSsoInstanceACAConfigs does, without colour.
// An AccessControlAttributes that isn't a list, as an Fn::If around the list makes it, is written as its text, and so is an attribute's Value.Source that isn't a list (see summaryList and formatAccessControlAttribute, J.4-D10).
func (c *IAMChanges) SummarizeSSOInstanceACAConfigs() [][]string {
	return summarize([]string{"", "Resource", "InstanceArn", "AccessControlAttributes"}, c.SSOInstanceACAConfigs, nil, func(s *SSOInstanceACAConfig) []string {
		return []string{s.LogicalID, orEmpty(s.InstanceARN), summaryList(s.AccessControlAttributes, formatAccessControlAttribute)}
	})
}

// orEmpty writes a cell as upstream's value || ” does: the value as String writes it, or nothing when JavaScript judges it false.
func orEmpty(v any) string {
	if !truthy(v) {
		return ""
	}
	return cfntemplate.ToString(v)
}

// summaryList writes a list cell as upstream's att.field?.map(format).join('\n') || ” does: each element formatted, one to a line, and nothing for a missing or null value.
// Any other value is written as its text, as orEmpty writes the other cells.
//
// J.4-D10 fixes an upstream defect (#74): upstream calls map on any other value, even a false one, which throws a TypeError when the table is printed, so the diff's IAM Identity Center table can't be printed when an Fn::If wraps the list.
func summaryList(v any, format func(any) string) string {
	if v == nil {
		return ""
	}
	l, ok := v.([]any)
	if !ok {
		return orEmpty(v)
	}
	s := make([]string, len(l))
	for i, e := range l {
		s[i] = format(e)
	}
	return strings.Join(s, "\n")
}

// formatManagedPolicyRef writes a customer-managed policy reference, as upstream's formatManagedPolicyRef does.
func formatManagedPolicyRef(ref any) string {
	name, _ := jsGetNonNull(ref, "Name")
	path, _ := jsGetNonNull(ref, "Path")
	return "Name: " + orEmpty(name) + ", Path: " + orEmpty(path)
}

// formatPermissionsBoundary writes a permission set's PermissionsBoundary, as upstream's formatSsoPermissionsBoundary does: its ManagedPolicyArn if it has one, else its CustomerManagedPolicyReference, else nothing.
func formatPermissionsBoundary(pb any) string {
	if arn, ok := jsGetNonNull(pb, "ManagedPolicyArn"); ok {
		return "ManagedPolicyArn: " + orEmpty(arn)
	}
	if ref, ok := jsGetNonNull(pb, "CustomerManagedPolicyReference"); ok {
		return "CustomerManagedPolicyReference: {\n  " + formatManagedPolicyRef(ref) + "\n}"
	}
	return ""
}

// formatAccessControlAttribute writes an access-control attribute, as upstream's formatAccessControlAttribute does: "Key: k, Values: [a, b]", with whatever is missing written as "undefined".
// A Value.Source that isn't a list is written as its text, as Key is, "undefined" when it is missing.
//
// J.4-D10 fixes an upstream defect (#74): upstream calls join on the attribute's Value.Source whenever Value is present and not null, which throws a TypeError when the table is printed if Source isn't a list.
func formatAccessControlAttribute(aca any) string {
	key, hasKey := jsGetNonNull(aca, "Key")
	values := "undefined"
	if value, ok := jsGetNonNull(aca, "Value"); ok && value != nil {
		source, hasSource := jsGetNonNull(value, "Source")
		if l, ok := source.([]any); ok {
			s := make([]string, len(l))
			for i, e := range l {
				if e != nil {
					s[i] = cfntemplate.ToString(e)
				}
			}
			values = strings.Join(s, ", ")
		} else {
			values = concatString(source, hasSource)
		}
	}
	return "Key: " + concatString(key, hasKey) + ", Values: [" + values + "]"
}

// jsGetNonNull returns v?.[key] as JavaScript reads it: missing when v is null.
func jsGetNonNull(v any, key string) (any, bool) {
	if v == nil {
		return nil, false
	}
	return jsGet(v, key)
}
