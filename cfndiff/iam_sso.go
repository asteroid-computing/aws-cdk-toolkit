package cfndiff

import (
	"fmt"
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
// Properties that are missing yield no record; properties that render to undefined or null return an error, as upstream throws (J.4-D10).
func ssoProperties(properties any, has bool, first string, names ...string) (*Object, func(string) any, error) {
	if !has {
		return nil, nil, nil
	}
	p, has, err := renderIntrinsics(properties)
	if err != nil {
		return nil, nil, err
	}
	if !has || p == nil {
		return nil, nil, typeError("Cannot read properties of %s (reading '%s')", undefinedOrNull(has), first)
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
	return props, get, nil
}

// readSSOPermissionSet reads an AWS::SSO::PermissionSet's properties, as upstream's readSsoPermissionSet does.
func readSSOPermissionSet(properties any, has bool, logicalID string) ([]*SSOPermissionSet, error) {
	props, get, err := ssoProperties(properties, has, "Name", "InstanceArn", "CustomerManagedPolicyReferences", "PermissionsBoundary")
	if props == nil {
		return nil, err
	}
	return []*SSOPermissionSet{{
		LogicalID:                 "${" + logicalID + "}",
		Name:                      get("Name"),
		InstanceARN:               get("InstanceArn"),
		PermissionsBoundary:       get("PermissionsBoundary"),
		CustomerManagedPolicyRefs: get("CustomerManagedPolicyReferences"),
		props:                     props,
	}}, nil
}

// readSSOAssignment reads an AWS::SSO::Assignment's properties, as upstream's readSsoAssignments does.
func readSSOAssignment(properties any, has bool, logicalID string) ([]*SSOAssignment, error) {
	props, get, err := ssoProperties(properties, has, "InstanceArn", "PermissionSetArn", "PrincipalId", "PrincipalType", "TargetId", "TargetType")
	if props == nil {
		return nil, err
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
	}}, nil
}

// readSSOInstanceACAConfig reads an AWS::SSO::InstanceAccessControlAttributeConfiguration's properties, as upstream's readSsoInstanceACAConfigs does.
func readSSOInstanceACAConfig(properties any, has bool, logicalID string) ([]*SSOInstanceACAConfig, error) {
	props, get, err := ssoProperties(properties, has, "InstanceArn", "AccessControlAttributes")
	if props == nil {
		return nil, err
	}
	return []*SSOInstanceACAConfig{{
		LogicalID:               "${" + logicalID + "}",
		InstanceARN:             get("InstanceArn"),
		AccessControlAttributes: get("AccessControlAttributes"),
		props:                   props,
	}}, nil
}

// SummarizeSSOPermissionSets returns the table of permission-set changes, as upstream's summarizeSsoPermissionSets does, without colour.
// It fails where upstream's throws, when a permission set's CustomerManagedPolicyReferences is neither a list nor missing or null, as an Fn::If around the list makes it (see summaryList, J.4-D10).
func (c *IAMChanges) SummarizeSSOPermissionSets() ([][]string, error) {
	var err error
	rows := summarize([]string{"", "Resource", "InstanceArn", "PermissionSet name", "PermissionsBoundary", "CustomerManagedPolicyReferences"}, c.SSOPermissionSets, func(s *SSOPermissionSet) []string {
		refs, e := summaryList(s.CustomerManagedPolicyRefs, "ssoCustomerManagedPolicyReferences", func(ref any) (string, error) { return formatManagedPolicyRef(ref), nil })
		if e != nil && err == nil {
			err = fmt.Errorf("permission set %s: %w", s.LogicalID, e)
		}
		return []string{s.LogicalID, orEmpty(s.InstanceARN), orEmpty(s.Name), formatPermissionsBoundary(s.PermissionsBoundary), refs}
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// SummarizeSSOAssignments returns the table of assignment changes, as upstream's summarizeSsoAssignments does, without colour.
func (c *IAMChanges) SummarizeSSOAssignments() [][]string {
	return summarize([]string{"", "Resource", "InstanceArn", "PermissionSetArn", "PrincipalId", "PrincipalType", "TargetId", "TargetType"}, c.SSOAssignments, func(s *SSOAssignment) []string {
		return []string{s.LogicalID, orEmpty(s.InstanceARN), orEmpty(s.PermissionSetARN), orEmpty(s.PrincipalID), orEmpty(s.PrincipalType), orEmpty(s.TargetID), orEmpty(s.TargetType)}
	})
}

// SummarizeSSOInstanceACAConfigs returns the table of access-control-attribute configuration changes, as upstream's summarizeSsoInstanceACAConfigs does, without colour.
// It fails where upstream's throws, when a configuration's AccessControlAttributes is neither a list nor missing or null, as an Fn::If around the list makes it, or an attribute has a Value whose Source isn't a list (see summaryList and formatAccessControlAttribute, J.4-D10).
func (c *IAMChanges) SummarizeSSOInstanceACAConfigs() ([][]string, error) {
	var err error
	rows := summarize([]string{"", "Resource", "InstanceArn", "AccessControlAttributes"}, c.SSOInstanceACAConfigs, func(s *SSOInstanceACAConfig) []string {
		attributes, e := summaryList(s.AccessControlAttributes, "accessControlAttributes", formatAccessControlAttribute)
		if e != nil && err == nil {
			err = fmt.Errorf("access-control attribute configuration %s: %w", s.LogicalID, e)
		}
		return []string{s.LogicalID, orEmpty(s.InstanceARN), attributes}
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// orEmpty writes a cell as upstream's value || ” does: the value as String writes it, or nothing when JavaScript judges it false.
func orEmpty(v any) string {
	if !truthy(v) {
		return ""
	}
	return cfntemplate.ToString(v)
}

// summaryList writes a list cell as upstream's att.field?.map(format).join('\n') || ” does: each element formatted, one to a line, and nothing for a missing or null value; field is upstream's name for it, which its message gives.
// Upstream calls map on any other value, even a false one, which throws a TypeError when the table is printed; this returns that error (J.4-D10, through typeError).
func summaryList(v any, field string, format func(any) (string, error)) (string, error) {
	if v == nil {
		return "", nil
	}
	l, ok := v.([]any)
	if !ok {
		return "", typeError("att.%s?.map is not a function", field)
	}
	s := make([]string, len(l))
	for i, e := range l {
		f, err := format(e)
		if err != nil {
			return "", err
		}
		s[i] = f
	}
	return strings.Join(s, "\n"), nil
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
// Upstream calls join on the attribute's Value.Source whenever Value is present and not null, which throws a TypeError when the table is printed if Source isn't a list; this returns that error (J.4-D10, through typeError).
func formatAccessControlAttribute(aca any) (string, error) {
	key, hasKey := jsGetNonNull(aca, "Key")
	values := "undefined"
	if value, ok := jsGetNonNull(aca, "Value"); ok && value != nil {
		source, hasSource := jsGetNonNull(value, "Source")
		l, ok := source.([]any)
		switch {
		case ok:
		case !hasSource || source == nil:
			return "", typeError("Cannot read properties of %s (reading 'join')", undefinedOrNull(hasSource))
		default:
			return "", typeError("aca?.Value?.Source.join is not a function")
		}
		s := make([]string, len(l))
		for i, e := range l {
			if e != nil {
				s[i] = cfntemplate.ToString(e)
			}
		}
		values = strings.Join(s, ", ")
	}
	return "Key: " + concatString(key, hasKey) + ", Values: [" + values + "]", nil
}

// jsGetNonNull returns v?.[key] as JavaScript reads it: missing when v is null.
func jsGetNonNull(v any, key string) (any, bool) {
	if v == nil {
		return nil, false
	}
	return jsGet(v, key)
}
