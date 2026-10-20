// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// Stack is a CloudFormation stack artifact: upstream's CloudFormationStackArtifact.
// Its fields are the stack's properties from the manifest, with upstream's defaults applied.
type Stack struct {
	ArtifactInfo

	// StackName is the name of the stack in CloudFormation: the manifest's, or the artifact ID when the manifest has none.
	StackName string

	// DisplayName names the stack in messages: its hierarchical ID, followed by the stack name in parentheses when the two differ, as in "Prod/Service (prod-service)".
	DisplayName string

	// Environment is the account and region the stack deploys to.
	Environment Environment

	// TemplateFile is the stack's template, a file in the assembly directory.
	TemplateFile string

	// Parameters are the values of the template's parameters.
	Parameters map[string]string

	// Tags are the tags to apply to the stack.
	// Upstream reads them only from the stack's properties, never from stack-tags metadata.
	Tags map[string]string

	// NotificationARNs are the SNS topics to notify of stack events.
	// Nil and empty differ, as in [StackProperties].
	NotificationARNs []string

	// AssumeRoleARN is the role to assume to deploy the stack, and AssumeRoleExternalID and AssumeRoleAdditionalOptions how to assume it.
	// The ARN may hold placeholders for the environment; see [ResolvePlaceholders].
	AssumeRoleARN               string
	AssumeRoleExternalID        string
	AssumeRoleAdditionalOptions map[string]any

	// CloudFormationExecutionRoleARN is the role CloudFormation assumes to deploy the stack.
	CloudFormationExecutionRoleARN string

	// LookupRole is the role to assume for context lookups in the stack's environment, or nil for none.
	LookupRole *BootstrapRole

	// StackTemplateAssetObjectURL is where the template is published as an asset, as an S3 URL.
	StackTemplateAssetObjectURL string

	// RequiresBootstrapStackVersion is the lowest bootstrap stack version the stack can deploy with, or 0 for any, and BootstrapStackVersionSSMParameter the SSM parameter that holds the version.
	RequiresBootstrapStackVersion     int
	BootstrapStackVersionSSMParameter string

	// TerminationProtection reports whether to turn on termination protection.
	TerminationProtection bool

	// ValidateOnSynth reports whether to validate the template when the app is synthesized.
	ValidateOnSynth bool

	// Assets are the stack's asset metadata entries, in metadata order: how assemblies described assets before asset manifests.
	Assets []AssetMetadata
}

func newStack(info ArtifactInfo) (*Stack, error) {
	p, err := info.Manifest.StackProperties()
	if err != nil {
		return nil, malformed("invalid CloudFormation stack artifact %s: %v", info.ID, err)
	}
	if p.TemplateFile == "" {
		return nil, malformed("invalid CloudFormation stack artifact %s: missing \"templateFile\" property in cloud assembly manifest", info.ID)
	}
	if info.Manifest.Environment == "" {
		return nil, malformed("invalid CloudFormation stack artifact %s: missing environment", info.ID)
	}
	env, err := ParseEnvironment(info.Manifest.Environment)
	if err != nil {
		return nil, err
	}
	s := &Stack{
		ArtifactInfo:                      info,
		StackName:                         p.StackName,
		Environment:                       env,
		TemplateFile:                      p.TemplateFile,
		Parameters:                        p.Parameters,
		Tags:                              p.Tags,
		NotificationARNs:                  p.NotificationARNs,
		AssumeRoleARN:                     p.AssumeRoleARN,
		AssumeRoleExternalID:              p.AssumeRoleExternalID,
		AssumeRoleAdditionalOptions:       p.AssumeRoleAdditionalOptions,
		CloudFormationExecutionRoleARN:    p.CloudFormationExecutionRoleARN,
		LookupRole:                        p.LookupRole,
		StackTemplateAssetObjectURL:       p.StackTemplateAssetObjectURL,
		RequiresBootstrapStackVersion:     p.RequiresBootstrapStackVersion,
		BootstrapStackVersionSSMParameter: p.BootstrapStackVersionSSMParameter,
		TerminationProtection:             p.TerminationProtection,
		ValidateOnSynth:                   p.ValidateOnSynth,
	}
	if s.StackName == "" {
		s.StackName = info.ID
	}
	s.DisplayName = s.HierarchicalID()
	if s.StackName != info.ID {
		s.DisplayName = fmt.Sprintf("%s (%s)", s.HierarchicalID(), s.StackName)
	}
	for _, entries := range info.Metadata.All() {
		for _, e := range entries {
			if e.Type != MetadataTypeAsset {
				continue
			}
			asset, err := e.Asset()
			if err != nil {
				return nil, malformed("invalid CloudFormation stack artifact %s: %v", info.ID, err)
			}
			s.Assets = append(s.Assets, asset)
		}
	}
	return s, nil
}

// TemplatePath returns the path of the stack's template.
func (s *Stack) TemplatePath() string {
	return filepath.Join(s.Assembly.Dir, s.TemplateFile)
}

// ReadTemplate reads and decodes the stack's template.
// It reads the file on every call; a caller that needs the template more than once keeps it.
func (s *Stack) ReadTemplate() (map[string]any, error) {
	b, err := os.ReadFile(s.TemplatePath())
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("reading the template of stack %s", s.DisplayName), Err: err}
	}
	var t map[string]any
	if err := json.Unmarshal(b, &t); err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding " + s.TemplatePath(), Err: err}
	}
	return t, nil
}
