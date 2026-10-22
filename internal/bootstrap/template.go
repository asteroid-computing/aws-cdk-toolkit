// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package bootstrap

import (
	_ "embed"
	"fmt"
	"os"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// defaultTemplate is upstream's bootstrap template at the pinned commit, copied by `./walle upstream bootstrap` and never edited by hand (E.2-D1).
//
//go:embed bootstrap-template.yaml
var defaultTemplate []byte

// The names in a bootstrap template that say which version and variant it is.
const (
	resourceVersion = "CdkBootstrapVersion"
)

// DefaultTemplate returns the bootstrap template the CDK CLI at the pinned commit deploys, parsed afresh, so the caller may change it.
func DefaultTemplate() (*cfntemplate.Object, error) {
	return parseTemplate(defaultTemplate, "the default bootstrap template")
}

// LoadTemplate reads a bootstrap template from the named file, as YAML or JSON: upstream's loadStructuredFile.
func LoadTemplate(name string) (*cfntemplate.Object, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	return parseTemplate(b, name)
}

func parseTemplate(b []byte, name string) (*cfntemplate.Object, error) {
	v, err := cfntemplate.ParseYAML(b)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", name, err)
	}
	o, ok := v.(*cfntemplate.Object)
	if !ok {
		return nil, fmt.Errorf("reading %s: not a mapping", name)
	}
	return o, nil
}

// TemplateVersion returns the bootstrap version a template deploys, from its BootstrapVersion output's value or its CdkBootstrapVersion resource's, or 0 when it has neither: upstream's bootstrapVersionFromTemplate.
// A string value is read as parseInt reads it.
func TemplateVersion(t *cfntemplate.Object) int {
	sources := []any{
		path(t, "Outputs", outputVersion, "Value"),
		path(t, "Resources", resourceVersion, "Properties", "Value"),
	}
	for _, v := range sources {
		switch v := v.(type) {
		case float64:
			return int(v)
		case string:
			if n, ok := parseInt(v); ok {
				return n
			}
		}
	}
	return 0
}

// TemplateVariant returns the bootstrap variant a template deploys, its BootstrapVariant parameter's default, or [DefaultVariant]: upstream's bootstrapVariantFromTemplate.
func TemplateVariant(t *cfntemplate.Object) string {
	if v, ok := path(t, "Parameters", parameterVariant, "Default").(string); ok {
		return v
	}
	return DefaultVariant
}

// path returns the value at keys in o, or nil when there is none.
func path(o *cfntemplate.Object, keys ...string) any {
	var v any = o
	for _, k := range keys {
		obj, ok := v.(*cfntemplate.Object)
		if !ok {
			return nil
		}
		v, _ = obj.Get(k)
	}
	return v
}
