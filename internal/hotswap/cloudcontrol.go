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
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
	"github.com/aws/smithy-go"
	smithywaiter "github.com/aws/smithy-go/waiter"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// cloudControlTypes are the resource types hotswapped through Cloud Control: upstream's, at the pinned commit.
var cloudControlTypes = []string{
	"AWS::ApiGateway::RestApi",
	"AWS::ApiGateway::Deployment",
	"AWS::ApiGateway::Method",
	"AWS::ApiGatewayV2::Api",
	"AWS::ApiGatewayV2::Integration",
	"AWS::Bedrock::Agent",
	"AWS::Events::Rule",
	"AWS::DynamoDB::Table",
	"AWS::DynamoDB::GlobalTable",
	"AWS::SQS::Queue",
	"AWS::CloudWatch::Alarm",
	"AWS::CloudWatch::CompositeAlarm",
	"AWS::CloudWatch::Dashboard",
	"AWS::StepFunctions::StateMachine",
	"AWS::BedrockAgentCore::Runtime",
	"AWS::QuickSight::Dashboard",
	"AWS::QuickSight::Analysis",
	"AWS::QuickSight::Template",
	"AWS::QuickSight::DataSet",
	"AWS::QuickSight::DataSource",
}

// The schedule of the waits for Cloud Control's requests: the SDK's ResourceRequestSuccess waiter's, 5 s growing to at most 120 s, with jitter (M.1-D6).
const (
	requestMinDelay = 5 * time.Second
	requestMaxDelay = 120 * time.Second
)

// cloudControlDetector hotswaps a change through Cloud Control's UpdateResource: upstream's isHotswappableCloudControlChange.
//
// Changes to the type's create-only properties, from its registry schema, can't be hotswapped; the rest are, when the resource's identifier is known and their new values evaluate, by one JSON patch, Tags patched tag by tag around the reserved aws: tags.
// The update is waited for, which fixes an upstream defect (M.1-D6): upstream returns once the request is accepted, so it reports success before the update finishes, and never reports one that fails.
func cloudControlDetector(ctx context.Context, logicalID string, c *resourceChange, ev *evaluator) ([]operation, []rejection, error) {
	changed := c.updateNames()
	if len(changed) == 0 {
		return nil, nil, nil
	}
	resourceType := c.resourceType()

	// Create-only properties need a replacement, which a patch can't apply, so they are rejected before anything is sent: hotswap-only mode skips them, and fall-back mode deploys through CloudFormation.
	createOnly, err := ev.createOnlyProperties(ctx, resourceType)
	if err != nil {
		return nil, nil, err
	}
	cc := classifyChanges(c, slices.DeleteFunc(slices.Clone(changed), func(name string) bool { return slices.Contains(createOnly, name) }))
	rejected := cc.reportUnhotswappable()
	if len(cc.hotswappable) == 0 {
		return nil, rejected, nil
	}

	physicalID, err := ev.findPhysicalNameFor(ctx, logicalID)
	if err != nil {
		return nil, nil, err
	}
	if physicalID == "" {
		return nil, append(rejected, nonHotswappableChange(c, iohost.ReasonResourceUnsupported, "Could not determine the physical name or primary identifier of the resource, so Cloud Control API cannot hotswap it.", nil)), nil
	}
	identifier, err := ev.cloudControlIdentifier(ctx, logicalID, resourceType, physicalID)
	if err != nil {
		return nil, nil, err
	}

	// The new values are evaluated now, so that one that can't be, such as a reference to a resource being replaced, rejects the change rather than failing it.
	evaluated := map[string]any{}
	for _, name := range cc.hotswappable {
		d, _ := c.updates.Get(name)
		v, err := ev.evaluate(ctx, d.New)
		if err != nil {
			if e, ok := errors.AsType[*EvaluationError](err); ok {
				return nil, append(rejected, nonHotswappableChange(c, iohost.ReasonResourceUnsupported, fmt.Sprintf("Property '%s' of resource '%s' has been replaced and could not be resolved: %s", name, logicalID, e.Msg), nil)), nil
			}
			return nil, nil, err
		}
		evaluated[name] = v
	}

	op := operation{
		service: "cloudcontrol",
		change: iohost.HotswappableChange{
			Cause:     c.payload(),
			Resources: []iohost.AffectedResource{{LogicalID: logicalID, ResourceType: resourceType, PhysicalName: identifier, Metadata: ev.metadataFor(logicalID)}},
		},
		apply: func(ctx context.Context, cfg aws.Config) error {
			client := cloudcontrol.NewFromConfig(cfg)
			var patch []any
			for _, name := range cc.hotswappable {
				d, _ := c.updates.Get(name)
				v := evaluated[name]
				switch {
				case d.IsRemoval():
					patch = append(patch, patchOp("remove", "/"+name, nil, false))
				case d.IsAddition():
					patch = append(patch, patchOp("add", "/"+name, v, true))
				case name == "Tags" && isObjectOrList(v):
					ops, err := tagPatch(ctx, client, resourceType, identifier, v)
					if err != nil {
						return err
					}
					patch = append(patch, ops...)
				default:
					patch = append(patch, patchOp("replace", "/"+name, v, true))
				}
			}
			if len(patch) == 0 {
				return nil
			}
			return updateResource(ctx, client, resourceType, identifier, patch)
		},
	}
	return []operation{op}, rejected, nil
}

// updateResource sends the patch, and waits for the request to succeed (M.1-D6).
// The request is sent under [context.WithoutCancel] once ctx is checked, so that the caller knows whether the update started (G.10-D4).
func updateResource(ctx context.Context, client *cloudcontrol.Client, resourceType, identifier string, patch []any) error {
	doc, err := cfntemplate.FormatJSON(patch, "")
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	failed := func(cause error) error {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "HotswapFailed", Msg: fmt.Sprintf("Failed to update %s (%s)", identifier, resourceType), Err: cause}
	}
	out, err := client.UpdateResource(context.WithoutCancel(ctx), &cloudcontrol.UpdateResourceInput{TypeName: aws.String(resourceType), Identifier: aws.String(identifier), PatchDocument: aws.String(string(doc))})
	if err != nil {
		return failed(err)
	}
	ev := out.ProgressEvent
	for attempt := int64(1); ; attempt++ {
		if ev == nil {
			// Without a progress event there is nothing to wait for.
			return nil
		}
		switch ev.OperationStatus {
		case types.OperationStatusSuccess:
			return nil
		case types.OperationStatusFailed, types.OperationStatusCancelComplete:
			return failed(&smithy.GenericAPIError{Code: string(ev.ErrorCode), Message: aws.ToString(ev.StatusMessage)})
		}
		if aws.ToString(ev.RequestToken) == "" {
			// A request without a token can't be followed.
			return nil
		}
		if attempt > 1 {
			// The first read follows the request at once, as the SDK's waiter's does, and the later ones its delays, bounded only by ctx (G.10).
			delay, err := smithywaiter.ComputeDelay(attempt-1, requestMinDelay, requestMaxDelay, math.MaxInt64)
			if err != nil {
				return err
			}
			if err := sleep(ctx, delay); err != nil {
				return fmt.Errorf("waiting for the update of %s (%s) to finish: %w", identifier, resourceType, err)
			}
		}
		status, err := client.GetResourceRequestStatus(ctx, &cloudcontrol.GetResourceRequestStatusInput{RequestToken: ev.RequestToken})
		if err != nil {
			return fmt.Errorf("waiting for the update of %s (%s) to finish: %w", identifier, resourceType, err)
		}
		ev = status.ProgressEvent
	}
}

// sleep waits for d, or until ctx is done.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// patchOp returns a JSON patch operation, with its members in upstream's order, and a value only when hasValue is set.
func patchOp(op, path string, value any, hasValue bool) *cfntemplate.Object {
	o := &cfntemplate.Object{}
	o.Set("op", op)
	o.Set("path", path)
	if hasValue {
		o.Set("value", value)
	}
	return o
}

// isObjectOrList reports whether v is an object or a list, which JavaScript's typeof calls object, null aside.
func isObjectOrList(v any) bool {
	switch v.(type) {
	case *cfntemplate.Object, []any:
		return true
	}
	return false
}

// isReservedTagKey reports whether a tag's key begins with aws:, which AWS reserves for the tags it manages: no one else may create, change or delete them.
func isReservedTagKey(key any) bool {
	s, ok := key.(string)
	return ok && strings.HasPrefix(strings.ToLower(s), "aws:")
}

// escapePointerToken escapes a JSON pointer's reference token, as RFC 6901 has it: ~ as ~0 and / as ~1, since a tag's key may contain /.
func escapePointerToken(key string) string {
	return strings.ReplaceAll(strings.ReplaceAll(key, "~", "~0"), "/", "~1")
}

// tagPatch returns the patch operations of a changed Tags property, which address each tag, so that the reserved tags are never named and the service sees no change to them: upstream's buildTagPatchOps.
// It reads the resource's current tags with Cloud Control's GetResource.
// Tags are a list of {Key, Value}, addressed by index, or a map of key to value, addressed by key.
func tagPatch(ctx context.Context, client *cloudcontrol.Client, resourceType, identifier string, desired any) ([]any, error) {
	read, err := currentTags(ctx, client, resourceType, identifier)
	if err != nil {
		return nil, err
	}
	desiredList, desiredIsList := desired.([]any)
	current := read
	if current == nil {
		if desiredIsList {
			current = []any{}
		} else {
			current = &cfntemplate.Object{}
		}
	}
	currentList, currentIsList := current.([]any)
	switch {
	case desiredIsList && currentIsList:
		return listTagPatch(currentList, desiredList), nil
	case !desiredIsList && !currentIsList:
		if currentMap, ok := current.(*cfntemplate.Object); ok {
			return mapTagPatch(currentMap, desired.(*cfntemplate.Object)), nil
		}
	}
	// The resource reports its tags in another shape than the template declares, which a type is not expected to do.
	return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "HotswapTagReadFailed", Msg: fmt.Sprintf("could not interpret the current tags of %s (%s): the resource reports Tags as %s but the template declares %s", identifier, resourceType, tagsShape(current), tagsShape(desired))}
}

// tagsShape describes a Tags value's shape for an error message, as JavaScript's typeof names it.
func tagsShape(v any) string {
	switch v.(type) {
	case []any:
		return "a list"
	case *cfntemplate.Object:
		return "a map"
	case nil:
		return "null"
	case string:
		return "string"
	case float64:
		return "number"
	case bool:
		return "boolean"
	}
	return "object"
}

// mapTagPatch patches Tags held as a map of key to value, addressing each tag by its key: upstream's buildMapTagPatchOps.
func mapTagPatch(current, desired *cfntemplate.Object) []any {
	var ops []any
	for _, key := range desired.Keys() {
		value, _ := desired.Get(key)
		path := "/Tags/" + escapePointerToken(key)
		cv, ok := current.Get(key)
		switch {
		case !ok:
			ops = append(ops, patchOp("add", path, value, true))
		case jsonOf(cv) != jsonOf(value):
			ops = append(ops, patchOp("replace", path, value, true))
		}
	}
	// Tags the template no longer defines are removed, but never the reserved ones.
	for _, key := range current.Keys() {
		if _, ok := desired.Get(key); !ok && !isReservedTagKey(key) {
			ops = append(ops, patchOp("remove", "/Tags/"+escapePointerToken(key), nil, false))
		}
	}
	return ops
}

// listTagPatch patches Tags held as a list of {Key, Value}, addressing each tag by its index in the current list: replacements first, whose indexes are the unmodified list's, then removals, from the last, then additions at the end: upstream's buildListTagPatchOps.
func listTagPatch(current, desired []any) []any {
	tagKey := func(tag any) (string, bool) {
		o, ok := tag.(*cfntemplate.Object)
		if !ok {
			return "", false
		}
		k, ok := member(o, "Key").(string)
		return k, ok
	}
	index := map[string]int{}
	for i, tag := range current {
		if k, ok := tagKey(tag); ok {
			if _, seen := index[k]; !seen {
				index[k] = i
			}
		}
	}
	var replacements, additions, removals []any
	desiredKeys := map[string]bool{}
	for _, tag := range desired {
		k, ok := tagKey(tag)
		if !ok {
			continue
		}
		desiredKeys[k] = true
		i, ok := index[k]
		switch {
		case !ok:
			additions = append(additions, patchOp("add", "/Tags/-", tag, true))
		case jsonOf(current[i]) != jsonOf(tag):
			replacements = append(replacements, patchOp("replace", fmt.Sprintf("/Tags/%d", i), tag, true))
		}
	}
	for i := len(current) - 1; i >= 0; i-- {
		if k, ok := tagKey(current[i]); ok && !desiredKeys[k] && !isReservedTagKey(k) {
			removals = append(removals, patchOp("remove", fmt.Sprintf("/Tags/%d", i), nil, false))
		}
	}
	return slices.Concat(replacements, removals, additions)
}

// currentTags returns the resource's current Tags, from Cloud Control's GetResource, or nil when it has none: upstream's currentResourceTags.
// It fails with Code "HotswapTagReadFailed" when they can't be read, since a patch that left them out would remove the reserved tags.
func currentTags(ctx context.Context, client *cloudcontrol.Client, resourceType, identifier string) (any, error) {
	unreadable := func(cause error) error {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "HotswapTagReadFailed", Msg: fmt.Sprintf("could not read the current tags of %s (%s), which are needed to update tags without removing the reserved aws: tags that AWS manages - ensure the deployment role is allowed to call cloudcontrolapi:GetResource for this resource type", identifier, resourceType), Err: cause}
	}
	out, err := client.GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: aws.String(resourceType), Identifier: aws.String(identifier)})
	if err != nil {
		return nil, unreadable(err)
	}
	if out.ResourceDescription == nil || aws.ToString(out.ResourceDescription.Properties) == "" {
		return nil, unreadable(errors.New("GetResource returned no resource properties"))
	}
	props, err := cfntemplate.ParseJSON([]byte(*out.ResourceDescription.Properties))
	if err != nil {
		return nil, unreadable(err)
	}
	o, ok := props.(*cfntemplate.Object)
	if !ok {
		if props == nil {
			return nil, unreadable(errors.New("GetResource returned null properties"))
		}
		return nil, nil
	}
	tags, _ := o.Get("Tags")
	return tags, nil
}
