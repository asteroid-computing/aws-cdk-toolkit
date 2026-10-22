// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
)

// model is a template diff normalized for comparison with toolkit-lib's, as the driver writes upstream's TemplateDiff (L.4-D3).
//
// The template's string sections and each other section's changed entries are written as "addition", "removal" or "update".
// Each changed resource has its types, its impact and every property and other key, changed or not, with its impact, if it has one, and whether it differs.
// The IAM statement, managed-policy and security-group tables are their summary rows, header first.
type model struct {
	DifferenceCount       int                 `json:"differenceCount"`
	Template              map[string]string   `json:"template"`
	Conditions            map[string]string   `json:"conditions"`
	Mappings              map[string]string   `json:"mappings"`
	Metadata              map[string]string   `json:"metadata"`
	Outputs               map[string]string   `json:"outputs"`
	Parameters            map[string]string   `json:"parameters"`
	Unknown               map[string]string   `json:"unknown"`
	Resources             map[string]resource `json:"resources"`
	IAMStatements         [][]string          `json:"iamStatements"`
	ManagedPolicies       [][]string          `json:"managedPolicies"`
	SecurityGroupRules    [][]string          `json:"securityGroupRules"`
	PermissionsBroadened  bool                `json:"permissionsBroadened"`
	PermissionsAnyChanges bool                `json:"permissionsAnyChanges"`
}

type resource struct {
	Change     string                `json:"change"`
	OldType    string                `json:"oldType,omitzero"`
	NewType    string                `json:"newType,omitzero"`
	Impact     string                `json:"impact"`
	Properties map[string]difference `json:"properties"`
	Other      map[string]difference `json:"other"`
}

type difference struct {
	Impact    string `json:"impact,omitzero"`
	Different bool   `json:"different"`
}

// changer is a difference of any kind.
type changer interface {
	IsAddition() bool
	IsRemoval() bool
}

func changeKind(d changer) string {
	switch {
	case d.IsAddition():
		return "addition"
	case d.IsRemoval():
		return "removal"
	}
	return "update"
}

func normalize(d *cfndiff.TemplateDiff) *model {
	m := &model{
		DifferenceCount:       d.DifferenceCount(),
		Template:              map[string]string{},
		Conditions:            changes(d.Conditions),
		Mappings:              changes(d.Mappings),
		Metadata:              changes(d.Metadata),
		Outputs:               changes(d.Outputs),
		Parameters:            changes(d.Parameters),
		Unknown:               changes(d.Unknown),
		Resources:             map[string]resource{},
		IAMStatements:         d.IAM.SummarizeStatements(),
		ManagedPolicies:       d.IAM.SummarizeManagedPolicies(),
		SecurityGroupRules:    d.SecurityGroups.Summarize(),
		PermissionsBroadened:  d.PermissionsBroadened(),
		PermissionsAnyChanges: d.PermissionsAnyChanges(),
	}
	for name, s := range map[string]*cfndiff.Difference{"AWSTemplateFormatVersion": d.AWSTemplateFormatVersion, "Description": d.Description, "Transform": d.Transform} {
		if s != nil {
			m.Template[name] = changeKind(s)
		}
	}
	if d.Resources != nil {
		for id, r := range d.Resources.Changes() {
			m.Resources[id] = resource{
				Change:     changeKind(r),
				OldType:    r.OldType,
				NewType:    r.NewType,
				Impact:     string(r.ChangeImpact()),
				Properties: differences(r.Properties),
				Other:      differences(r.Other),
			}
		}
	}
	return m
}

func changes(c *cfndiff.Collection[*cfndiff.Difference]) map[string]string {
	out := map[string]string{}
	if c == nil {
		return out
	}
	for name, d := range c.Changes() {
		out[name] = changeKind(d)
	}
	return out
}

// differences returns every difference in c, changed or not.
func differences(c *cfndiff.Collection[*cfndiff.Difference]) map[string]difference {
	out := map[string]difference{}
	if c == nil {
		return out
	}
	for name, d := range c.All() {
		out[name] = difference{Impact: string(d.Impact), Different: d.Different}
	}
	return out
}
