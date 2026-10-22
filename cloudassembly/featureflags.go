// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// FeatureFlagReports returns the properties of this assembly's feature flag reports, not those of nested assemblies, in the order toolkit-lib sees its artifacts, as upstream's flags action reads them.
// Each report's flags are in the order upstream's Object.entries gives them: the manifest's, except that names that are JavaScript array indexes come first, as for the artifacts.
//
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] when a report's properties cannot be decoded, have no flags object, or hold a flag that is null, where upstream's flags action throws a TypeError.
func (a *Assembly) FeatureFlagReports() ([]FeatureFlagReportProperties, error) {
	var reports []FeatureFlagReportProperties
	for _, id := range objectKeyOrder(a.Manifest.Artifacts) {
		m, _ := a.Manifest.Artifacts.Get(id)
		if m.Type != ArtifactTypeFeatureFlagReport {
			continue
		}
		p, err := m.FeatureFlagReportProperties()
		if err != nil {
			return nil, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: "decoding the properties of feature flag report " + id, Err: err}
		}
		if err := checkFlags(id, m.Properties); err != nil {
			return nil, err
		}
		p.Flags = inObjectKeyOrder(p.Flags)
		reports = append(reports, p)
	}
	return reports, nil
}

// checkFlags fails when a feature flag report's properties have no flags object, or hold a flag that is null, as upstream's flags action does.
// Decoding alone can't tell: an [OrderedMap] reads a missing or null object as an empty one, and a null flag decodes as an empty [FeatureFlag].
// props has already decoded as [FeatureFlagReportProperties], so decoding it again fails only when there are no properties, which leaves raw without flags, as it should.
func checkFlags(id string, props jsontext.Value) error {
	var raw struct {
		Flags jsontext.Value `json:"flags"`
	}
	_ = json.Unmarshal(props, &raw)
	if raw.Flags.Kind() != '{' {
		return &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("feature flag report %s has no flags object", id)}
	}
	var flags OrderedMap[jsontext.Value]
	_ = json.Unmarshal(raw.Flags, &flags)
	for name, v := range flags.All() {
		if v.Kind() == 'n' {
			return &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("feature flag %s of feature flag report %s is null", name, id)}
		}
	}
	return nil
}

// inObjectKeyOrder returns a copy of m with its members in the order [objectKeyOrder] gives, which is how JavaScript iterates an object.
func inObjectKeyOrder[V any](m OrderedMap[V]) OrderedMap[V] {
	var out OrderedMap[V]
	for _, k := range objectKeyOrder(m) {
		v, _ := m.Get(k)
		out.Set(k, v)
	}
	return out
}
