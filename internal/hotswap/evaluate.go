// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// EvaluationError is a template expression the evaluator can't evaluate: upstream's CfnEvaluationException.
// A detector that meets one rejects its change; one that escapes a hotswap deployment makes the caller report that the template couldn't be resolved, and treat the deployment as one that can't be hotswapped.
type EvaluationError struct {
	Msg string

	// Err is the failure behind the error, if any: a failed Cloud Control lookup's, which upstream keeps as the exception's cause.
	Err error
}

func (e *EvaluationError) Error() string { return e.Msg }

// Unwrap returns the failure behind the error, or nil.
func (e *EvaluationError) Unwrap() error { return e.Err }

func evaluationError(format string, args ...any) error {
	return &EvaluationError{Msg: fmt.Sprintf(format, args...)}
}

// cloudFormationAPI is the part of the CloudFormation API the evaluator reads.
type cloudFormationAPI interface {
	cloudformation.ListStackResourcesAPIClient
	cloudformation.ListExportsAPIClient
	DescribeType(ctx context.Context, in *cloudformation.DescribeTypeInput, opts ...func(*cloudformation.Options)) (*cloudformation.DescribeTypeOutput, error)
}

// cloudControlAPI is the part of the Cloud Control API the evaluator reads.
type cloudControlAPI interface {
	GetResource(ctx context.Context, in *cloudcontrol.GetResourceInput, opts ...func(*cloudcontrol.Options)) (*cloudcontrol.GetResourceOutput, error)
}

// evaluator evaluates a stack template's expressions against the deployed stack: upstream's EvaluateCloudFormationTemplate.
// It is safe for concurrent use, since the detectors of one stack share it.
type evaluator struct {
	artifact   *cloudassembly.Stack // the root stack's, whose metadata every evaluator reads, as upstream's does
	stackName  string               // the deployed stack's name
	template   *cfntemplate.Object
	parameters map[string]any // the pseudo parameters, then the parameters' values
	account    string
	region     string
	partition  string
	cfn        cloudFormationAPI
	cc         cloudControlAPI
	nested     map[string]cfnstack.NestedStack // the root stack's nested stacks, which every evaluator searches
	ecs        ECSProperties                   // how the detector of ECS task definitions redeploys their services
	root       *cfntemplate.Object             // the root stack's synthesized template, whose order nested is searched in
	resources  *lazyResources
	listings   *stackListings // shared with the evaluators of nested stacks
	exports    *lazyExports

	mu         sync.Mutex
	urlSuffix  string
	createOnly map[string][]string
}

// evaluatorOptions are what a root evaluator is made from.
type evaluatorOptions struct {
	artifact   *cloudassembly.Stack
	stackName  string
	template   *cfntemplate.Object
	parameters map[string]any
	account    string
	region     string
	partition  string
	cfn        cloudFormationAPI
	cc         cloudControlAPI
	nested     map[string]cfnstack.NestedStack
	ecs        ECSProperties
	root       *cfntemplate.Object // the root stack's synthesized template; nil means template
	listings   *stackListings      // the stacks' listings already made; nil means none
}

func newEvaluator(o evaluatorOptions) *evaluator {
	params := map[string]any{"AWS::AccountId": o.account, "AWS::Region": o.region, "AWS::Partition": o.partition}
	for k, v := range o.parameters {
		// A parameter without a value, such as a nested stack's that evaluates to null, is passed over, as upstream's constructor passes it over, so that it hides neither a pseudo parameter nor the parameter's default.
		if v != nil {
			params[k] = v
		}
	}
	if o.template == nil {
		o.template = &cfntemplate.Object{}
	}
	if o.root == nil {
		o.root = o.template
	}
	if o.listings == nil {
		o.listings = &stackListings{}
	}
	return &evaluator{
		root:       o.root,
		artifact:   o.artifact,
		stackName:  o.stackName,
		template:   o.template,
		parameters: params,
		account:    o.account,
		region:     o.region,
		partition:  o.partition,
		cfn:        o.cfn,
		cc:         o.cc,
		nested:     o.nested,
		ecs:        o.ecs,
		resources:  o.listings.of(o.cfn, o.stackName),
		listings:   o.listings,
		exports:    &lazyExports{cfn: o.cfn},
		createOnly: map[string][]string{},
	}
}

// nestedEvaluator returns an evaluator of the nested stack deployed as stackName, whose template is template, with the parameters the parent passes it evaluated here: upstream's createNestedEvaluateCloudFormationTemplate.
func (e *evaluator) nestedEvaluator(ctx context.Context, stackName string, template *cfntemplate.Object, parameters any) (*evaluator, error) {
	evaluated, err := e.evaluate(ctx, parameters)
	if err != nil {
		return nil, err
	}
	params := map[string]any{}
	if o, ok := evaluated.(*cfntemplate.Object); ok {
		for _, k := range o.Keys() {
			params[k], _ = o.Get(k)
		}
	}
	return newEvaluator(evaluatorOptions{
		artifact:   e.artifact,
		stackName:  stackName,
		template:   template,
		parameters: params,
		account:    e.account,
		region:     e.region,
		partition:  e.partition,
		cfn:        e.cfn,
		cc:         e.cc,
		nested:     e.nested,
		ecs:        e.ecs,
		root:       e.root,
		listings:   e.listings,
	}), nil
}

// metadataFor returns the metadata of the root stack's resource with the logical ID, or nil: upstream's metadataFor, which reads the root stack's artifact for a nested stack's resources too.
func (e *evaluator) metadataFor(logicalID string) *cloudassembly.ResourceMetadata {
	if e.artifact == nil {
		return nil
	}
	if m, ok := e.artifact.ResourceMetadata(logicalID); ok {
		return &m
	}
	return nil
}

// findPhysicalNameFor returns the physical ID of the deployed stack's resource with the logical ID, or "" when it has none.
func (e *evaluator) findPhysicalNameFor(ctx context.Context, logicalID string) (string, error) {
	resources, err := e.resources.list(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range resources {
		if aws.ToString(r.LogicalResourceId) == logicalID {
			return aws.ToString(r.PhysicalResourceId), nil
		}
	}
	return "", nil
}

// establishResourcePhysicalName returns the physical name of the resource with the logical ID: nameInTemplate evaluated, when it is set and evaluates, and otherwise the deployed resource's physical ID, or nil when it has none: upstream's establishResourcePhysicalName.
// An expression that can't be evaluated falls back to the deployed resource; any other error is returned.
func (e *evaluator) establishResourcePhysicalName(ctx context.Context, logicalID string, nameInTemplate any) (any, error) {
	if nameInTemplate != nil {
		v, err := e.evaluate(ctx, nameInTemplate)
		if err == nil {
			return v, nil
		}
		if _, ok := errors.AsType[*EvaluationError](err); !ok {
			return nil, err
		}
	}
	name, err := e.findPhysicalNameFor(ctx, logicalID)
	if name == "" {
		return nil, err
	}
	return name, err
}

// findLogicalIDForPhysicalName returns the logical ID of the deployed stack's first resource whose physical ID is physicalName, or "" when there is none: upstream's findLogicalIdForPhysicalName.
func (e *evaluator) findLogicalIDForPhysicalName(ctx context.Context, physicalName any) (string, error) {
	resources, err := e.resources.list(ctx)
	if err != nil {
		return "", err
	}
	for _, r := range resources {
		// A resource without a physical ID matches nothing, as upstream's undefined matches only undefined, which a physical name evaluated from the template never is.
		if r.PhysicalResourceId != nil && physicalName == any(*r.PhysicalResourceId) {
			return aws.ToString(r.LogicalResourceId), nil
		}
	}
	return "", nil
}

// reference is a resource of the template that refers to another, with its logical ID: upstream's ResourceDefinition.
type reference struct {
	logicalID string
	resource  *cfntemplate.Object
}

// resourceType returns the resource's type, or "" when it has none that is a string.
func (r reference) resourceType() string {
	t, _ := member(r.resource, "Type").(string)
	return t
}

// findReferencesTo returns the template's other resources that refer to the resource with the logical ID, in the template's order: upstream's findReferencesTo.
// A resource refers to it when any string anywhere in its definition is the logical ID, as in a Ref, a Fn::GetAtt or a DependsOn.
func (e *evaluator) findReferencesTo(logicalID string) []reference {
	resources, _ := member(e.template, "Resources").(*cfntemplate.Object)
	if resources == nil {
		return nil
	}
	var out []reference
	for _, id := range jsonjs.Order(resources.Keys()) {
		r, _ := resources.Get(id)
		if id != logicalID && refersTo(logicalID, r) {
			o, _ := r.(*cfntemplate.Object)
			out = append(out, reference{logicalID: id, resource: o})
		}
	}
	return out
}

// refersTo reports whether v is the string logicalID or holds it at any depth: upstream's references.
func refersTo(logicalID string, v any) bool {
	switch v := v.(type) {
	case string:
		return v == logicalID
	case []any:
		return slices.ContainsFunc(v, func(x any) bool { return refersTo(logicalID, x) })
	case *cfntemplate.Object:
		for _, k := range v.Keys() {
			x, _ := v.Get(k)
			if refersTo(logicalID, x) {
				return true
			}
		}
	}
	return false
}

// resourceProperty returns the template's value for the property of the resource with the logical ID, or nil.
func (e *evaluator) resourceProperty(logicalID, property string) any {
	return member(member(member(e.template, "Resources"), logicalID), "Properties", property)
}

// member returns the value at the path of keys in v, or nil where there is none.
func member(v any, keys ...string) any {
	for _, k := range keys {
		o, ok := v.(*cfntemplate.Object)
		if !ok || o == nil {
			return nil
		}
		v, _ = o.Get(k)
	}
	return v
}

// evaluate evaluates expr: upstream's evaluateCfnExpression.
// An intrinsic function is a one-member object whose key is Ref or starts with Fn::; the evaluator knows Fn::Join, Fn::Split, Fn::Select, Ref, Fn::GetAtt, Fn::Sub and Fn::ImportValue, and fails on any other with an [*EvaluationError].
// Other objects and lists are evaluated member by member, and anything else is itself.
func (e *evaluator) evaluate(ctx context.Context, expr any) (any, error) {
	switch v := expr.(type) {
	case nil:
		return nil, nil
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			var err error
			if out[i], err = e.evaluate(ctx, x); err != nil {
				return nil, err
			}
		}
		return out, nil
	case *cfntemplate.Object:
		if keys := v.Keys(); len(keys) == 1 && (strings.HasPrefix(keys[0], "Fn::") || keys[0] == "Ref") {
			args, _ := v.Get(keys[0])
			return e.intrinsic(ctx, keys[0], args)
		}
		out := &cfntemplate.Object{}
		for _, k := range v.Keys() {
			x, _ := v.Get(k)
			ev, err := e.evaluate(ctx, x)
			if err != nil {
				return nil, err
			}
			out.Set(k, ev)
		}
		return out, nil
	}
	return expr, nil
}

// intrinsic evaluates the intrinsic function name with args, which, when it isn't a list, is its only argument, as upstream's apply has it.
func (e *evaluator) intrinsic(ctx context.Context, name string, args any) (any, error) {
	list, ok := args.([]any)
	if !ok {
		list = []any{args}
	}
	arg := func(i int) any {
		if i < len(list) {
			return list[i]
		}
		return nil
	}
	// shown is argument i, evaluated to v, as upstream's error messages show it: as JSON.stringify writes it, which is undefined for a missing argument.
	shown := func(i int, v any) string {
		if i >= len(list) {
			return "undefined"
		}
		return jsonOf(v)
	}
	switch name {
	case "Fn::Join":
		evaluated, err := e.evaluate(ctx, arg(1))
		if err != nil {
			return nil, err
		}
		items, ok := evaluated.([]any)
		if !ok {
			return nil, evaluationError("Fn::Join: expected an array, got %s", shown(1, evaluated))
		}
		return jsJoin(items, separator(arg(0), len(list) > 0)), nil
	case "Fn::Split":
		evaluated, err := e.evaluate(ctx, arg(1))
		if err != nil {
			return nil, err
		}
		s, ok := evaluated.(string)
		if !ok {
			return nil, evaluationError("Fn::Split: expected a string, got %s", shown(1, evaluated))
		}
		var out []any
		for _, part := range strings.Split(s, separator(arg(0), len(list) > 0)) {
			out = append(out, part)
		}
		return out, nil
	case "Fn::Select":
		// The index is evaluated first, since it can be an expression, such as a Ref of a parameter.
		index, err := e.evaluate(ctx, arg(0))
		if err != nil {
			return nil, err
		}
		i, ok := integerOf(index)
		if !ok {
			return nil, evaluationError("Fn::Select: expected an integer index, got %s", shown(0, index))
		}
		evaluated, err := e.evaluate(ctx, arg(1))
		if err != nil {
			return nil, err
		}
		items, ok := evaluated.([]any)
		if !ok {
			return nil, evaluationError("Fn::Select: expected an array, got %s", shown(1, evaluated))
		}
		if i < 0 || i >= float64(len(items)) {
			return nil, evaluationError("Fn::Select: index %s is out of range for a list of %d", cfntemplate.ToString(i), len(items))
		}
		return items[int(i)], nil
	case "Ref":
		id, _ := arg(0).(string)
		v, err := e.findRefTarget(ctx, id)
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, evaluationError("Parameter or resource '%s' could not be found for evaluation", id)
		}
		return v, nil
	case "Fn::GetAtt":
		id, _ := arg(0).(string)
		attribute, hasAttribute := arg(1).(string)
		return e.getAtt(ctx, id, attribute, hasAttribute)
	case "Fn::Sub":
		return e.sub(ctx, arg(0), arg(1), len(list) > 1)
	case "Fn::ImportValue":
		name, _ := arg(0).(string)
		export, err := e.exports.lookup(ctx, name)
		if err != nil {
			return nil, err
		}
		if export == nil {
			return nil, evaluationError("Export '%s' could not be found for evaluation", name)
		}
		if aws.ToString(export.Value) == "" {
			return nil, evaluationError("Export '%s' exists without a value", name)
		}
		return aws.ToString(export.Value), nil
	}
	return nil, evaluationError("CloudFormation function %s is not supported", name)
}

// getAtt evaluates Fn::GetAtt of the resource with the logical ID, upstream's 'Fn::GetAtt', which doesn't know the string form "Resource.Attribute".
func (e *evaluator) getAtt(ctx context.Context, logicalID, attribute string, hasAttribute bool) (any, error) {
	v, err := e.findGetAttTarget(ctx, logicalID, attribute, hasAttribute)
	if err != nil {
		return nil, err
	}
	if v == nil {
		name := attribute
		if !hasAttribute {
			name = "undefined"
		}
		return nil, evaluationError("Attribute '%s' of resource '%s' could not be found for evaluation", name, logicalID)
	}
	return v, nil
}

// placeholder matches a placeholder of Fn::Sub, ${...}.
var placeholder = regexp.MustCompile(`\$\{([^}]*)\}`)

// sub evaluates Fn::Sub: each ${!name} is the literal text ${name}, and each ${name} the explicit placeholder's value, or else a Ref of name, or a Fn::GetAtt when name has a dot, split at the first.
func (e *evaluator) sub(ctx context.Context, template, explicit any, hasExplicit bool) (any, error) {
	placeholders := &cfntemplate.Object{}
	if hasExplicit {
		evaluated, err := e.evaluate(ctx, explicit)
		if err != nil {
			return nil, err
		}
		if o, ok := evaluated.(*cfntemplate.Object); ok {
			placeholders = o
		}
	}
	s, ok := template.(string)
	if !ok {
		s = cfntemplate.ToString(template)
	}
	var b strings.Builder
	start := 0
	for _, m := range placeholder.FindAllStringSubmatchIndex(s, -1) {
		b.WriteString(s[start:m[0]])
		key := s[m[2]:m[3]]
		if literal, ok := strings.CutPrefix(key, "!"); ok {
			b.WriteString("${" + literal + "}")
			start = m[1]
			continue
		}
		var v any
		if pv, ok := placeholders.Get(key); ok {
			v = pv
		} else {
			var err error
			if id, attribute, isGetAtt := strings.Cut(key, "."); isGetAtt {
				v, err = e.getAtt(ctx, id, attribute, true)
			} else {
				v, err = e.intrinsic(ctx, "Ref", key)
			}
			if err != nil {
				return nil, err
			}
		}
		// Array.join writes null and undefined as nothing.
		if v != nil {
			b.WriteString(cfntemplate.ToString(v))
		}
		start = m[1]
	}
	b.WriteString(s[start:])
	return b.String(), nil
}

// findRefTarget returns what a Ref of logicalID refers to, or nil: AWS::URLSuffix, then a parameter's value, then a parameter's default, then the deployed resource's physical ID.
// Any value but null is taken, so an empty parameter value, or default, is a value, as upstream's isDefined has it.
func (e *evaluator) findRefTarget(ctx context.Context, logicalID string) (any, error) {
	if logicalID == "AWS::URLSuffix" {
		return e.urlSuffixOf(ctx)
	}
	if v := e.parameters[logicalID]; v != nil {
		return v, nil
	}
	if d := member(member(e.template, "Parameters"), logicalID, "Default"); d != nil {
		return d, nil
	}
	return e.findGetAttTarget(ctx, logicalID, "", false)
}

// urlSuffixOf returns the domain of the region's endpoints, from the host of the CloudFormation endpoint the SDK resolves for the region, as upstream's getUrlSuffix reads it.
func (e *evaluator) urlSuffixOf(ctx context.Context) (string, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.urlSuffix != "" {
		return e.urlSuffix, nil
	}
	ep, err := cloudformation.NewDefaultEndpointResolverV2().ResolveEndpoint(ctx, cloudformation.EndpointParameters{Region: aws.String(e.region)})
	if err != nil {
		return "", err
	}
	parts := strings.Split(ep.URI.Hostname(), e.region+".")
	e.urlSuffix = parts[len(parts)-1]
	return e.urlSuffix, nil
}

// findGetAttTarget returns the attribute of the resource with the logical ID, or, without an attribute, its physical ID, or nil when there is none.
func (e *evaluator) findGetAttTarget(ctx context.Context, logicalID, attribute string, hasAttribute bool) (any, error) {
	// A nested stack's template refers to its own outputs as Outputs.<name>, which its parent's evaluator reads through here.
	if logicalID == "Outputs" && hasAttribute && attribute != "" {
		return e.evaluate(ctx, member(member(e.template, "Outputs"), attribute, "Value"))
	}
	resources, err := e.resources.list(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(resources, func(r types.StackResourceSummary) bool { return aws.ToString(r.LogicalResourceId) == logicalID })
	if i < 0 {
		return nil, nil
	}
	found := resources[i]
	if aws.ToString(found.ResourceType) == "AWS::CloudFormation::Stack" && strings.HasPrefix(attribute, "Outputs.") {
		nested, ok := findNestedStack(logicalID, e.nested, e.root)
		if !ok || nested.PhysicalName == "" {
			// A nested stack created by this deployment can't be hotswapped.
			return nil, nil
		}
		ev, err := e.nestedEvaluator(ctx, nested.PhysicalName, nested.Generated, e.resourceProperty(logicalID, "Parameters"))
		if err != nil {
			return nil, err
		}
		// Outputs.<name> is split at its first dot, as upstream splits it.
		return ev.intrinsic(ctx, "Fn::GetAtt", []any{"Outputs", strings.TrimPrefix(attribute, "Outputs.")})
	}
	return e.formatResourceAttribute(ctx, found, attribute, hasAttribute)
}

// findNestedStack returns the nested stack with the logical ID in nested, the nested stacks of the stack whose synthesized template is template, at any depth, searching depth first in the order of their resources in each template, as upstream's findNestedStack searches its nested stacks, which it holds in that order: upstream's findNestedStack.
func findNestedStack(logicalID string, nested map[string]cfnstack.NestedStack, template *cfntemplate.Object) (cfnstack.NestedStack, bool) {
	var ids []string
	if resources, ok := member(template, "Resources").(*cfntemplate.Object); ok {
		for _, id := range resources.Keys() {
			if _, ok := nested[id]; ok {
				ids = append(ids, id)
			}
		}
	}
	ids = jsonjs.Order(ids)
	for _, id := range ids {
		if id == logicalID {
			return nested[id], true
		}
		if n, ok := findNestedStack(logicalID, nested[id].Nested, nested[id].Generated); ok {
			return n, true
		}
	}
	return cfnstack.NestedStack{}, false
}

// formatResourceAttribute returns the attribute of a deployed resource: its physical ID for a Ref, an ARN built from it for the attributes upstream knows the format of, and otherwise the attribute as Cloud Control's GetResource reads it: upstream's formatResourceAttribute.
func (e *evaluator) formatResourceAttribute(ctx context.Context, r types.StackResourceSummary, attribute string, hasAttribute bool) (any, error) {
	physicalID := aws.ToString(r.PhysicalResourceId)
	if !hasAttribute || attribute == "" {
		// Only a resource without a physical ID has none: an empty one is a value, as upstream's isDefined has it.
		if r.PhysicalResourceId == nil {
			return nil, nil
		}
		return physicalID, nil
	}
	resourceType := aws.ToString(r.ResourceType)
	if format, ok := attributeFormats[resourceType][attribute]; ok {
		parts := strings.Split(resourceType, "::")
		service, typePart := "", ""
		if len(parts) > 1 {
			service = strings.ToLower(parts[1])
		}
		if len(parts) > 2 {
			typePart = strings.ToLower(parts[2])
		}
		if special, ok := specialTypeNames[resourceType]; ok {
			typePart = special
		}
		return format(arnParts{partition: e.partition, service: service, region: e.region, account: e.account, resourceType: typePart, resourceName: physicalID, hasResourceName: r.PhysicalResourceId != nil}), nil
	}

	identifier, err := e.cloudControlIdentifier(ctx, aws.ToString(r.LogicalResourceId), resourceType, physicalID)
	var props any
	if err == nil {
		var out *cloudcontrol.GetResourceOutput
		if out, err = e.cc.GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: aws.String(resourceType), Identifier: aws.String(identifier)}); err == nil {
			text := "{}"
			if out.ResourceDescription != nil && out.ResourceDescription.Properties != nil {
				text = *out.ResourceDescription.Properties
			}
			props, err = cfntemplate.ParseJSON([]byte(text))
			if err != nil {
				err = &jsError{name: "SyntaxError", err: err}
			}
		}
	}
	if err != nil {
		// A cancellation isn't the attribute's failure, so it escapes the evaluation rather than reject the change.
		if cerr := cancellation(ctx, err); cerr != nil {
			return nil, cerr
		}
		// An identifier that can't be evaluated is reported as it is, rather than as a failed lookup.
		if _, ok := errors.AsType[*EvaluationError](err); ok {
			return nil, err
		}
		name, msg := errorNameAndMessage(err)
		return nil, &EvaluationError{Msg: fmt.Sprintf("Could not find '%s' attribute of the '%s' resource because an error occurred while attempting to retrieve the information: '%s:%s'", attribute, resourceType, name, msg), Err: err}
	}
	if o, ok := props.(*cfntemplate.Object); ok {
		if v, ok := o.Get(attribute); ok {
			return v, nil
		}
	}
	return nil, evaluationError("We don't support the '%s' attribute of the '%s' resource. This is a CDK limitation. Please report it at https://github.com/aws/aws-cdk/issues/new/choose", attribute, resourceType)
}

// cancellation returns the error of a call that failed, err, when ctx is done, as a cancellation that errors.Is finds, so that the caller doesn't take it for the call's own failure; it returns nil while ctx isn't done.
func cancellation(ctx context.Context, err error) error {
	cerr := ctx.Err()
	if cerr == nil {
		return nil
	}
	if errors.Is(err, cerr) {
		return err
	}
	return cerr
}

// jsError is an error with the name JavaScript would give it.
type jsError struct {
	name string
	err  error
}

func (e *jsError) Error() string { return e.err.Error() }
func (e *jsError) Unwrap() error { return e.err }

// errorNameAndMessage returns an error's name and message as JavaScript gives them: an AWS error's code and message, and otherwise Error and the error's message.
func errorNameAndMessage(err error) (string, string) {
	if e, ok := errors.AsType[*jsError](err); ok {
		return e.name, e.Error()
	}
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode(), e.ErrorMessage()
	}
	return "Error", err.Error()
}

// cloudControlIdentifier returns the Cloud Control primary identifier of the resource with the logical ID, of type resourceType, whose physical ID is physicalID: upstream's evaluateCloudControlIdentifier.
// For a type whose identifier is compound, or isn't its physical ID, it joins the identifier's properties with "|", each from the template, evaluated, or, when the template doesn't set it, the physical ID; for any other type it is the physical ID.
func (e *evaluator) cloudControlIdentifier(ctx context.Context, logicalID, resourceType, physicalID string) (string, error) {
	props, ok := primaryIdentifiers[resourceType]
	if !ok {
		return physicalID, nil
	}
	parts := make([]string, 0, len(props))
	for _, p := range props {
		v := e.resourceProperty(logicalID, p)
		if v == nil {
			// Not in the template: assumed to be what Ref returns, which is right when it is the one property missing.
			parts = append(parts, physicalID)
			continue
		}
		evaluated, err := e.evaluate(ctx, v)
		if err != nil {
			return "", err
		}
		if evaluated == nil {
			parts = append(parts, "")
		} else {
			parts = append(parts, cfntemplate.ToString(evaluated))
		}
	}
	return strings.Join(parts, "|"), nil
}

// createOnlyProperties returns the top-level properties the resource type's registry schema declares create-only, read with DescribeType once per type, or none when the schema can't be read: upstream's getCreateOnlyProperties.
// A cancellation is returned rather than taken for a schema that can't be read, so that it doesn't make every property hotswappable.
func (e *evaluator) createOnlyProperties(ctx context.Context, resourceType string) ([]string, error) {
	e.mu.Lock()
	cached, ok := e.createOnly[resourceType]
	e.mu.Unlock()
	if ok {
		return cached, nil
	}
	props, err := e.fetchCreateOnlyProperties(ctx, resourceType)
	if err != nil {
		return nil, err
	}
	e.mu.Lock()
	e.createOnly[resourceType] = props
	e.mu.Unlock()
	return props, nil
}

func (e *evaluator) fetchCreateOnlyProperties(ctx context.Context, resourceType string) ([]string, error) {
	out, err := e.cfn.DescribeType(ctx, &cloudformation.DescribeTypeInput{Type: types.RegistryTypeResource, TypeName: aws.String(resourceType)})
	if cerr := cancellation(ctx, err); err != nil && cerr != nil {
		return nil, cerr
	}
	if err != nil || out.Schema == nil {
		return []string{}, nil
	}
	schema, err := cfntemplate.ParseJSON([]byte(*out.Schema))
	if err != nil {
		return []string{}, nil
	}
	list, ok := member(schema, "createOnlyProperties").([]any)
	if !ok {
		return []string{}, nil
	}
	names := []string{}
	for _, p := range list {
		if name, ok := topLevelPropertyName(p); ok && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// topLevelPropertyName returns the top-level property a createOnlyProperties JSON pointer names, such as QueueName for /properties/QueueName, or false for one that doesn't start with /properties/.
func topLevelPropertyName(p any) (string, bool) {
	s, ok := p.(string)
	if !ok || !strings.HasPrefix(s, "/properties/") {
		return "", false
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(s, "/properties/"), "/")
	first = strings.ReplaceAll(strings.ReplaceAll(first, "~1", "/"), "~0", "~")
	return first, first != ""
}

// lazyResources lists a stack's resources, every page, once, when first asked: upstream's LazyListStackResources.
// A failure is remembered, as upstream's promise remembers it.
type lazyResources struct {
	cfn   cloudformation.ListStackResourcesAPIClient
	stack string

	mu        sync.Mutex
	listed    bool
	resources []types.StackResourceSummary
	err       error
}

func (l *lazyResources) list(ctx context.Context) ([]types.StackResourceSummary, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.listed {
		l.listed = true
		pages := cloudformation.NewListStackResourcesPaginator(l.cfn, &cloudformation.ListStackResourcesInput{StackName: aws.String(l.stack)})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				l.err = err
				break
			}
			l.resources = append(l.resources, page.StackResourceSummaries...)
		}
	}
	return l.resources, l.err
}

// stackListings are the listings of stacks' resources by stack name, which an evaluator shares with the evaluators of its nested stacks, so that a stack is listed once however many references point at it: upstream's stackResourcesByStackName.
type stackListings struct {
	mu     sync.Mutex
	byName map[string]*lazyResources
}

// of returns the listing of the stack's resources, made the first time it is asked for.
func (s *stackListings) of(cfn cloudformation.ListStackResourcesAPIClient, stack string) *lazyResources {
	s.mu.Lock()
	defer s.mu.Unlock()
	if l, ok := s.byName[stack]; ok {
		return l
	}
	if s.byName == nil {
		s.byName = map[string]*lazyResources{}
	}
	l := &lazyResources{cfn: cfn, stack: stack}
	s.byName[stack] = l
	return l
}

// lazyExports finds exports by name, reading the region's exports a page at a time until it finds the one asked for, and remembering every one it reads: upstream's LazyLookupExport.
type lazyExports struct {
	cfn cloudformation.ListExportsAPIClient

	mu     sync.Mutex
	cached map[string]types.Export
}

// lookup returns the export named name, or nil when there is none.
func (l *lazyExports) lookup(ctx context.Context, name string) (*types.Export, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.cached[name]; ok {
		return &e, nil
	}
	if l.cached == nil {
		l.cached = map[string]types.Export{}
	}
	pages := cloudformation.NewListExportsPaginator(l.cfn, &cloudformation.ListExportsInput{})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, e := range page.Exports {
			// An export without a name is passed over.
			if aws.ToString(e.Name) == "" {
				continue
			}
			l.cached[*e.Name] = e
			if *e.Name == name {
				return &e, nil
			}
		}
	}
	return nil, nil
}

// separator returns a join or split separator as JavaScript reads it: the text of the value, or "," when there is none.
func separator(v any, given bool) string {
	if !given {
		return ","
	}
	if s, ok := v.(string); ok {
		return s
	}
	return cfntemplate.ToString(v)
}

// jsJoin joins items as Array.join does: null as nothing, and anything else as String writes it.
func jsJoin(items []any, sep string) string {
	parts := make([]string, len(items))
	for i, v := range items {
		if v != nil {
			parts[i] = cfntemplate.ToString(v)
		}
	}
	return strings.Join(parts, sep)
}

// integerOf returns the integer an evaluated Fn::Select index is, as upstream's evaluatesToInteger reads it: a number whose value is an integer, or a string of ASCII digits, since a parameter's value is a string, read as JavaScript's Number reads it.
// The integer is a float64, as a JavaScript number is, so that one too large for an int is out of range rather than overflowing.
func integerOf(v any) (float64, bool) {
	switch v := v.(type) {
	case float64:
		return v, v == math.Trunc(v) && !math.IsInf(v, 0)
	case string:
		if v == "" || strings.Trim(v, "0123456789") != "" {
			return 0, false
		}
		// A string of digits too long for a float64 is Infinity, which isn't an integer.
		f, err := strconv.ParseFloat(v, 64)
		return f, err == nil
	}
	return 0, false
}

// jsonOf returns v as JSON.stringify writes it, as upstream's error messages show values.
func jsonOf(v any) string {
	b, err := cfntemplate.FormatJSON(v, "")
	if err != nil {
		return "undefined"
	}
	return string(b)
}

// arnParts are what an ARN is built from.
type arnParts struct {
	partition, service, region, account, resourceType, resourceName string
	hasResourceName                                                 bool // whether the resource has a physical ID, which resourceName is
}

// specialTypeNames are the ARN resource types of the CloudFormation types whose ARN's resource type isn't the lower-cased last part of their name: upstream's RESOURCE_TYPE_SPECIAL_NAMES.
var specialTypeNames = map[string]string{
	"AWS::Events::EventBus": "event-bus",
}

// attributeFormats build the attributes of deployed resources from their physical IDs: upstream's RESOURCE_TYPE_ATTRIBUTES_FORMATS.
// A format returns nil where upstream's returns undefined, so that Fn::GetAtt fails there, while an empty string is a value.
var attributeFormats = map[string]map[string]func(arnParts) any{
	"AWS::IAM::Role":                      {"Arn": iamARN},
	"AWS::IAM::User":                      {"Arn": iamARN},
	"AWS::IAM::Group":                     {"Arn": iamARN},
	"AWS::S3::Bucket":                     {"Arn": s3ARN},
	"AWS::Lambda::Function":               {"Arn": colonARN},
	"AWS::Events::EventBus":               {"Arn": slashARN, "Name": eventBusName},
	"AWS::DynamoDB::Table":                {"Arn": slashARN},
	"AWS::AppSync::GraphQLApi":            {"ApiId": func(p arnParts) any { return slashPart(p.resourceName, 1) }},
	"AWS::AppSync::FunctionConfiguration": {"FunctionId": func(p arnParts) any { return slashPart(p.resourceName, 3) }},
	"AWS::AppSync::DataSource":            {"Name": func(p arnParts) any { return slashPart(p.resourceName, 3) }},
	"AWS::KMS::Key":                       {"Arn": slashARN},
}

// iamARN skips the region, as IAM's ARNs do.
func iamARN(p arnParts) any {
	return fmt.Sprintf("arn:%s:%s::%s:%s/%s", p.partition, p.service, p.account, p.resourceType, p.resourceName)
}

// s3ARN skips the account, region and resource type, as S3's ARNs do.
func s3ARN(p arnParts) any {
	return fmt.Sprintf("arn:%s:%s:::%s", p.partition, p.service, p.resourceName)
}

func colonARN(p arnParts) any {
	return fmt.Sprintf("arn:%s:%s:%s:%s:%s:%s", p.partition, p.service, p.region, p.account, p.resourceType, p.resourceName)
}

func slashARN(p arnParts) any {
	return fmt.Sprintf("arn:%s:%s:%s:%s:%s/%s", p.partition, p.service, p.region, p.account, p.resourceType, p.resourceName)
}

// eventBusName is an event bus's Name, which is its physical ID, or nil when it has none.
func eventBusName(p arnParts) any {
	if !p.hasResourceName {
		return nil
	}
	return p.resourceName
}

// slashPart returns the i'th part of s split at "/", or nil when there is none, as JavaScript's split(...)[i] gives undefined.
// For a resource without a physical ID, s is "", so the part is nil and the attribute can't be found, an evaluation error that rejects the change, where upstream's undefined.split throws a TypeError that fails the hotswap.
func slashPart(s string, i int) any {
	if parts := strings.Split(s, "/"); i < len(parts) {
		return parts[i]
	}
	return nil
}

// primaryIdentifiers are the properties of the Cloud Control primary identifiers of the types whose identifier isn't their physical ID: upstream's RESOURCE_TYPE_PRIMARY_IDENTIFIERS.
var primaryIdentifiers = map[string][]string{
	"AWS::ApiGateway::Authorizer":                 {"RestApiId", "AuthorizerId"},
	"AWS::ApiGateway::Deployment":                 {"DeploymentId", "RestApiId"},
	"AWS::ApiGateway::Model":                      {"RestApiId", "Name"},
	"AWS::ApiGateway::RequestValidator":           {"RestApiId", "RequestValidatorId"},
	"AWS::ApiGateway::DocumentationPart":          {"DocumentationPartId", "RestApiId"},
	"AWS::ApiGateway::Resource":                   {"RestApiId", "ResourceId"},
	"AWS::ApiGateway::Stage":                      {"RestApiId", "StageName"},
	"AWS::ApiGatewayV2::ApiMapping":               {"ApiMappingId", "DomainName"},
	"AWS::ApiGatewayV2::Authorizer":               {"AuthorizerId", "ApiId"},
	"AWS::ApiGatewayV2::Deployment":               {"ApiId", "DeploymentId"},
	"AWS::ApiGatewayV2::Integration":              {"ApiId", "IntegrationId"},
	"AWS::ApiGatewayV2::IntegrationResponse":      {"ApiId", "IntegrationId", "IntegrationResponseId"},
	"AWS::ApiGatewayV2::Model":                    {"ApiId", "ModelId"},
	"AWS::ApiGatewayV2::Route":                    {"ApiId", "RouteId"},
	"AWS::ApiGatewayV2::RouteResponse":            {"ApiId", "RouteId", "RouteResponseId"},
	"AWS::ApiGatewayV2::Stage":                    {"Id"},
	"AWS::AppConfig::ConfigurationProfile":        {"ApplicationId", "ConfigurationProfileId"},
	"AWS::AppConfig::Environment":                 {"ApplicationId", "EnvironmentId"},
	"AWS::AppConfig::HostedConfigurationVersion":  {"ApplicationId", "ConfigurationProfileId", "VersionNumber"},
	"AWS::AppMesh::GatewayRoute":                  {"Id"},
	"AWS::AppMesh::Mesh":                          {"Id"},
	"AWS::AppMesh::Route":                         {"Id"},
	"AWS::AppMesh::VirtualGateway":                {"Id"},
	"AWS::AppMesh::VirtualNode":                   {"Id"},
	"AWS::AppMesh::VirtualRouter":                 {"Id"},
	"AWS::AppMesh::VirtualService":                {"Id"},
	"AWS::AppSync::ApiKey":                        {"ApiKeyId"},
	"AWS::AppSync::GraphQLApi":                    {"ApiId"},
	"AWS::Batch::JobDefinition":                   {"JobDefinitionName"},
	"AWS::CloudWatch::InsightRule":                {"Id"},
	"AWS::CodeBuild::Project":                     {"Id"},
	"AWS::CodeBuild::ReportGroup":                 {"Id"},
	"AWS::CodeDeploy::DeploymentGroup":            {"ApplicationName", "DeploymentGroupName"},
	"AWS::CodePipeline::Webhook":                  {"Id"},
	"AWS::Cognito::UserPoolClient":                {"UserPoolId", "ClientId"},
	"AWS::Cognito::UserPoolDomain":                {"UserPoolId", "Domain"},
	"AWS::Cognito::UserPoolGroup":                 {"UserPoolId", "GroupName"},
	"AWS::Cognito::UserPoolIdentityProvider":      {"UserPoolId", "ProviderName"},
	"AWS::Cognito::UserPoolResourceServer":        {"UserPoolId", "Identifier"},
	"AWS::Cognito::UserPoolUser":                  {"UserPoolId", "Username"},
	"AWS::DAX::Cluster":                           {"Id"},
	"AWS::DAX::ParameterGroup":                    {"Id"},
	"AWS::DAX::SubnetGroup":                       {"Id"},
	"AWS::DMS::EventSubscription":                 {"Id"},
	"AWS::EC2::EIP":                               {"PublicIp", "AllocationId"},
	"AWS::ECS::Service":                           {"ServiceArn", "Cluster"},
	"AWS::ElastiCache::CacheCluster":              {"Id"},
	"AWS::ElasticLoadBalancing::LoadBalancer":     {"Id"},
	"AWS::ElastiCache::User":                      {"UserId"},
	"AWS::Elasticsearch::Domain":                  {"Id"},
	"AWS::Events::Rule":                           {"Arn"},
	"AWS::EventSchemas::RegistryPolicy":           {"Id"},
	"AWS::Glue::DevEndpoint":                      {"Id"},
	"AWS::Glue::Workflow":                         {"Id"},
	"AWS::IoT::Policy":                            {"Id"},
	"AWS::Logs::LogStream":                        {"LogGroupName", "LogStreamName"},
	"AWS::Logs::SubscriptionFilter":               {"FilterName", "LogGroupName"},
	"AWS::MediaConvert::JobTemplate":              {"Id"},
	"AWS::MediaConvert::Preset":                   {"Id"},
	"AWS::MediaConvert::Queue":                    {"Id"},
	"AWS::Route53::RecordSet":                     {"Id"},
	"AWS::SageMaker::Device":                      {"Device/DeviceName"},
	"AWS::SecretsManager::ResourcePolicy":         {"Id"},
	"AWS::SecretsManager::SecretTargetAttachment": {"Id"},
	"AWS::SES::ReceiptRuleSet":                    {"Id"},
	"AWS::SSM::MaintenanceWindowTarget":           {"WindowId", "WindowTargetId"},
	"AWS::SSM::MaintenanceWindowTask":             {"WindowId", "WindowTaskId"},
}
