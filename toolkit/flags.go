// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/jsontext"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// FeatureFlag is one feature flag of a library an app uses, as the library's feature flag report describes it: upstream's FeatureFlag.
// Its values are raw JSON, because a flag can take any JSON value.
type FeatureFlag struct {
	// Module is the library whose flag it is, such as "aws-cdk-lib".
	Module string

	// Name is the flag's name, such as "@aws-cdk/core:newStyleStackSynthesis".
	Name string

	// RecommendedValue is the value the library recommends, or nil when the report gives none.
	RecommendedValue jsontext.Value

	// UserValue is the value the app configures, or nil when it doesn't configure the flag; a JSON null is nil too.
	UserValue jsontext.Value

	// Explanation describes the flag; it is empty when the report gives none.
	Explanation string

	// UnconfiguredBehavesLike is the value that behaves as the flag does when the app doesn't configure it: upstream's unconfiguredBehavesLike.v2.
	// It is nil when no flag of the library's report says, and otherwise never nil: false when this flag doesn't say.
	UnconfiguredBehavesLike jsontext.Value
}

// Flags produces the cloud assembly from src and returns the feature flags its feature flag reports describe: upstream's flags.
//
// The flags are those of the assembly's own reports, not those of nested assemblies, as upstream reads them: every report's flags in turn, in the order [cloudassembly.Assembly.FeatureFlagReports] gives.
// It neither synthesizes inside a span nor selects or validates stacks, and sends no messages of its own, as upstream's doesn't; the source may send its own.
// It closes the assembly before returning.
//
// It fails with the errors of src, and with those of [cloudassembly.Assembly.FeatureFlagReports] when a report is malformed.
func (t *Toolkit) Flags(ctx context.Context, src Source) ([]FeatureFlag, error) {
	sv := t.services(iohost.ActionFlags)
	a, err := src.produce(ctx, sv)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	reports, err := a.FeatureFlagReports()
	if err != nil {
		return nil, err
	}
	flags := []FeatureFlag{}
	for _, r := range reports {
		// Upstream gives every flag of a report the field when any of them has it, and none when none has.
		described := false
		for _, f := range r.Flags.All() {
			if f.UnconfiguredBehavesLike != nil {
				described = true
				break
			}
		}
		for name, f := range r.Flags.All() {
			flag := FeatureFlag{
				Module:           r.Module,
				Name:             name,
				RecommendedValue: f.RecommendedValue,
				UserValue:        nonNull(f.UserValue),
				Explanation:      f.Explanation,
			}
			if described {
				flag.UnconfiguredBehavesLike = jsontext.Value("false")
				if f.UnconfiguredBehavesLike != nil {
					if v := nonNull(f.UnconfiguredBehavesLike.V2); v != nil {
						flag.UnconfiguredBehavesLike = v
					}
				}
			}
			flags = append(flags, flag)
		}
	}
	return flags, nil
}

// nonNull returns v, or nil when v is a JSON null, as upstream's ?? treats null like a missing value.
func nonNull(v jsontext.Value) jsontext.Value {
	if v.Kind() == 'n' {
		return nil
	}
	return v
}
