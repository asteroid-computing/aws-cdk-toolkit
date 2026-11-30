// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfnstack

import (
	"context"
	"errors"
	"path/filepath"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// NestedStack is a CDK-managed nested stack: its deployed template beside its synthesized one, and its own nested stacks, by logical ID.
type NestedStack struct {
	// PhysicalName is the deployed nested stack's name, or empty when it isn't deployed.
	PhysicalName string

	// Deployed is the deployed template, empty when the nested stack isn't deployed.
	Deployed *cfntemplate.Object

	// Generated is the synthesized template, from the cloud assembly.
	Generated *cfntemplate.Object

	// Nested are the nested stacks in this one, by logical ID.
	Nested map[string]NestedStack
}

// LoadWithNestedStacks returns the deployed template of stack and of every CDK-managed nested stack in it, at every depth, beside their synthesized templates: upstream's loadCurrentTemplateWithNestedStacks.
//
// A CDK-managed nested stack is a resource of type AWS::CloudFormation::Stack in a synthesized template whose metadata names its template in the assembly, as "aws:asset:path".
// The deployed nested stack is found among its parent's deployed resources by its logical ID, and its name is taken from the middle of its ARN, because CloudFormation adds a suffix to it that the toolkit can't compute.
// A nested stack that isn't deployed, or whose parent isn't, has an empty deployed template.
//
// When processed is set, the root stack's template is the one after CloudFormation processed its transforms; nested stacks' templates are always the original ones, as upstream reads them.
func LoadWithNestedStacks(ctx context.Context, cfn CloudFormation, stack *cloudassembly.Stack, processed bool) (*cfntemplate.Object, map[string]NestedStack, error) {
	root, err := Lookup(ctx, cfn, stack.StackName, processed)
	if err != nil {
		return nil, nil, err
	}
	deployed, err := root.Template(ctx)
	if err != nil {
		return nil, nil, err
	}
	generated, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		return nil, nil, err
	}
	nested, err := LoadNested(ctx, cfn, stack, generated)
	if err != nil {
		return nil, nil, err
	}
	return deployed, nested, nil
}

// LoadNested returns the deployed and synthesized templates of every CDK-managed nested stack in generated, the template stack deploys, at every depth, as [LoadWithNestedStacks] finds them, for a caller that has read the root's deployed template already.
func LoadNested(ctx context.Context, cfn CloudFormation, stack *cloudassembly.Stack, generated *cfntemplate.Object) (map[string]NestedStack, error) {
	l := nestedLoader{cfn: cfn, dir: stack.Assembly.Dir}
	return l.load(ctx, generated, stack.StackName)
}

type nestedLoader struct {
	cfn CloudFormation
	dir string // the assembly's directory, which nested templates' paths are relative to
}

// load returns the nested stacks in the synthesized template generated, whose deployed stack is named parent, or empty when it isn't deployed.
func (l nestedLoader) load(ctx context.Context, generated *cfntemplate.Object, parent string) (map[string]NestedStack, error) {
	resources := &parentResources{cfn: l.cfn, stack: parent}
	nested := map[string]NestedStack{}
	r, _ := generated.Get("Resources")
	all, _ := r.(*cfntemplate.Object)
	if all == nil {
		return nested, nil
	}
	for _, id := range all.Keys() {
		res, _ := all.Get(id)
		path, ok := nestedTemplatePath(res)
		if !ok {
			continue
		}
		var n NestedStack
		var err error
		if n.Generated, err = cfntemplate.ReadTemplateFile(filepath.Join(l.dir, path)); err != nil {
			return nil, err
		}
		arn, err := resources.physicalID(ctx, id)
		if err != nil {
			return nil, err
		}
		n.PhysicalName = nameFromARN(arn)
		n.Deployed = &cfntemplate.Object{}
		if n.PhysicalName != "" {
			s, err := Lookup(ctx, l.cfn, n.PhysicalName, false)
			if err != nil {
				return nil, err
			}
			if n.Deployed, err = s.Template(ctx); err != nil {
				return nil, err
			}
		}
		if n.Nested, err = l.load(ctx, n.Generated, n.PhysicalName); err != nil {
			return nil, err
		}
		nested[id] = n
	}
	return nested, nil
}

// nestedTemplatePath returns the path of a CDK-managed nested stack's template, from the metadata of res, a resource of a synthesized template, and whether res is one.
func nestedTemplatePath(res any) (string, bool) {
	r, ok := res.(*cfntemplate.Object)
	if !ok {
		return "", false
	}
	if t, _ := r.Get("Type"); t != "AWS::CloudFormation::Stack" {
		return "", false
	}
	m, _ := r.Get("Metadata")
	metadata, ok := m.(*cfntemplate.Object)
	if !ok {
		return "", false
	}
	p, _ := metadata.Get("aws:asset:path")
	path, ok := p.(string)
	return path, ok && path != ""
}

// nameFromARN returns the stack name in a stack's ARN, arn:aws:cloudformation:<region>:<account>:stack/<name>/<id>: what lies between its first and last slash, as upstream slices it.
func nameFromARN(arn string) string {
	start := strings.Index(arn, "/") + 1
	end := strings.LastIndex(arn, "/")
	if end < 0 {
		end = len(arn) - 1 // JavaScript's slice counts a negative end from the end
	}
	if end < start {
		return ""
	}
	return arn[start:end]
}

// parentResources lists a parent stack's resources once, when first asked: upstream's LazyListStackResources.
type parentResources struct {
	cfn       CloudFormation
	stack     string // empty when the parent isn't deployed
	listed    bool
	resources []types.StackResourceSummary
	err       error
}

// physicalID returns the physical ID of the parent's resource with logical ID id, or empty when the parent has none, or doesn't exist.
func (p *parentResources) physicalID(ctx context.Context, id string) (string, error) {
	if p.stack == "" {
		return "", nil
	}
	if !p.listed {
		p.listed = true
		pages := cloudformation.NewListStackResourcesPaginator(p.cfn, &cloudformation.ListStackResourcesInput{StackName: aws.String(p.stack)})
		for pages.HasMorePages() {
			page, err := pages.NextPage(ctx)
			if err != nil {
				p.err = err
				break
			}
			p.resources = append(p.resources, page.StackResourceSummaries...)
		}
	}
	if p.err != nil {
		if e, ok := errors.AsType[smithy.APIError](p.err); ok && strings.HasPrefix(e.ErrorMessage(), "Stack with id ") && strings.HasSuffix(e.ErrorMessage(), " does not exist") {
			return "", nil
		}
		return "", p.err
	}
	for _, r := range p.resources {
		if aws.ToString(r.LogicalResourceId) == id {
			return aws.ToString(r.PhysicalResourceId), nil
		}
	}
	return "", nil
}
