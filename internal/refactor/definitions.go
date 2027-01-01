// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package refactor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// stackTemplate is a stack a refactor changes, and the template it will have.
type stackTemplate struct {
	name     string
	template *cfntemplate.Object
}

// StackDefinitions returns the definitions of the stacks that moving the resources of mappings changes in env, a resolved environment, from deployed to local: upstream's generateStackDefinitions.
//
// They are the local stacks whose template differs from the deployed one, with their local template, in which the CDKMetadata resource is the deployed one, or none when there is none deployed, since it is never part of a refactor; and the deployed stacks with no local one that resources move from, with their deployed template less those resources and its Outputs.
// A stack that isn't deployed has its Rules and Parameters left out, which CloudFormation doesn't allow in a stack a refactor creates.
//
// A template of up to [cfnstack.LargeTemplateSize] bytes, written as JSON.stringify writes it, is sent as it is.
// A larger one is uploaded with the environment's base credentials to the bootstrap stack's staging bucket, as cdk-refactor/<stack name>/<SHA-256>.json, and sent as its URL; when the environment isn't bootstrapped, StackDefinitions sends an error message saying to bootstrap it and fails with a [cdkerr.KindToolkit] error with Code "TemplateTooLargeToRefactor", before anything is uploaded.
//
// The stacks' templates are left as they are.
func (x *Executor) StackDefinitions(ctx context.Context, env cloudassembly.Environment, mappings []Mapping, deployed, local []*Stack) ([]types.StackDefinition, error) {
	var out []types.StackDefinition
	var bucket *stagingBucket
	for _, st := range changedTemplates(mappings, deployed, local) {
		body, err := cfntemplate.FormatJSON(st.template, "")
		if err != nil {
			return nil, fmt.Errorf("writing the template of stack %s: %w", st.name, err)
		}
		if len(body) <= cfnstack.LargeTemplateSize {
			out = append(out, types.StackDefinition{StackName: aws.String(st.name), TemplateBody: aws.String(string(body))})
			continue
		}
		if bucket == nil {
			if bucket, err = x.stagingBucket(ctx, env, st.name, len(body)); err != nil {
				return nil, err
			}
		}
		u, err := bucket.upload(ctx, st.name, body)
		if err != nil {
			return nil, err
		}
		if err := x.IO.Debugf(ctx, "Storing template for stack %s in S3 at: %s", st.name, u); err != nil {
			return nil, err
		}
		out = append(out, types.StackDefinition{StackName: aws.String(st.name), TemplateURL: aws.String(u)})
	}
	return out, nil
}

// changedTemplates returns the stacks that moving the resources of mappings changes, as [Executor.StackDefinitions] describes them: the local ones in their order, then the deployed ones with no local one, in the order the mappings first name them.
func changedTemplates(mappings []Mapping, deployed, local []*Stack) []stackTemplate {
	find := func(stacks []*Stack, name string) *Stack {
		// The last of two stacks with one name wins, as in upstream's map of them.
		for _, s := range slices.Backward(stacks) {
			if s.Name == name {
				return s
			}
		}
		return nil
	}
	var out []stackTemplate
	for _, s := range local {
		d := find(deployed, s.Name)
		t := cfntemplate.Clone(s.Template).(*cfntemplate.Object)
		var metadata any
		if d != nil {
			metadata, _ = section(d.Template, "Resources").Get("CDKMetadata")
		}
		if resources := section(t, "Resources"); metadata != nil {
			resources.Set("CDKMetadata", metadata)
			t.Set("Resources", resources)
		} else {
			resources.Delete("CDKMetadata")
		}
		if d == nil {
			t.Delete("Rules")
			t.Delete("Parameters")
		} else if equalValues(t, d.Template) {
			continue
		}
		out = append(out, stackTemplate{s.Name, t})
	}
	remaining := map[string]*cfntemplate.Object{}
	for _, m := range mappings {
		name := m.Source.Stack.Name
		d := find(deployed, name)
		if d == nil || find(local, name) != nil {
			continue
		}
		t, ok := remaining[name]
		if !ok {
			t = cfntemplate.Clone(d.Template).(*cfntemplate.Object)
			t.Delete("Outputs")
			remaining[name] = t
			out = append(out, stackTemplate{name, t})
		}
		section(t, "Resources").Delete(m.Source.LogicalID)
	}
	return out
}

// equalValues reports whether two template values are the same, the members of an object in any order, as upstream's fast-deep-equal compares them.
func equalValues(a, b any) bool {
	switch a := a.(type) {
	case []any:
		b, ok := b.([]any)
		return ok && slices.EqualFunc(a, b, equalValues)
	case *cfntemplate.Object:
		b, ok := b.(*cfntemplate.Object)
		if !ok || a.Len() != b.Len() {
			return false
		}
		for _, k := range a.Keys() {
			av, _ := a.Get(k)
			if bv, ok := b.Get(k); !ok || !equalValues(av, bv) {
				return false
			}
		}
		return true
	}
	if _, ok := b.([]any); ok {
		return false
	}
	return a == b
}

// stagingBucket is the bootstrap stack's staging bucket, with a client that writes to it.
type stagingBucket struct {
	s3        *s3.Client
	name, url string
}

// stagingBucket returns env's staging bucket, reached with its base credentials, for the template of the stack named stackName, size bytes long, the first too large to send.
func (x *Executor) stagingBucket(ctx context.Context, env cloudassembly.Environment, stackName string, size int) (*stagingBucket, error) {
	cfg, _, err := x.Provider.ForEnvironment(ctx, env, awsauth.ForWriting, nil)
	if err != nil {
		return nil, err
	}
	info, err := x.Registry.For(env, cfg).Toolkit(ctx)
	if err != nil {
		return nil, err
	}
	if !info.Found() {
		if err := x.IO.Errorf(ctx, "The template for stack %q is %dKiB. Templates larger than %dKiB must be uploaded to S3.\nRun the following command in order to setup an S3 bucket in this environment, and then re-refactor:\n\n \t$ cdk bootstrap %s\n", stackName, int(math.Round(float64(size)/1024)), cfnstack.LargeTemplateSize/1024, env.Name); err != nil {
			return nil, err
		}
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "TemplateTooLargeToRefactor", Msg: `Template too large to refactor ("cdk bootstrap" is required)`}
	}
	b := &stagingBucket{s3: s3.NewFromConfig(cfg, awsauth.S3Options)}
	if b.name, err = info.BucketName(); err != nil {
		return nil, err
	}
	if b.url, err = info.BucketURL(); err != nil {
		return nil, err
	}
	return b, nil
}

// upload uploads the template body of the stack named stackName and returns its URL.
func (b *stagingBucket) upload(ctx context.Context, stackName string, body []byte) (string, error) {
	sum := sha256.Sum256(body)
	key := "cdk-refactor/" + stackName + "/" + hex.EncodeToString(sum[:]) + ".json"
	_, err := b.s3.PutObject(ctx, &s3.PutObjectInput{
		Bucket:            aws.String(b.name),
		Key:               aws.String(key),
		Body:              strings.NewReader(string(body)),
		ContentType:       aws.String("application/json"),
		ChecksumAlgorithm: s3types.ChecksumAlgorithmSha256,
	})
	if err != nil {
		return "", fmt.Errorf("uploading the template of stack %s: %w", stackName, err)
	}
	return b.url + "/" + key, nil
}
