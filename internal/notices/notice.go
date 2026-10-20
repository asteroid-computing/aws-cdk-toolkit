// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package notices is the engine behind [github.com/asteroid-computing/aws-cdk-toolkit/toolkit.Notices]: a port of upstream's lib/api/notices and lib/api/network-detector.
//
// [Website] fetches the notices from the CDK notices website, after checking that the website can be reached, as upstream's WebsiteNoticeDataSource and NetworkDetector do.
// [Cache] keeps what a source returns in a file, for an hour after a success and a minute after a failure, as upstream's CachedDataSource does.
// [Filter] picks the notices that affect the caller, by the components it uses and their versions, as upstream's NoticesFilter does, and [Filtered.Format] formats one for display.
//
// Both cache files keep the formats the CDK CLI writes, so a caller that names the CLI's cache directory shares them with it.
// The texts, the time-to-live rules and the matching mirror upstream; package toolkit's documentation says what the caller supplies in place of upstream's process globals.
package notices

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
)

// Notice is a notice as the website publishes it: upstream's Notice.
type Notice struct {
	Title       string `json:"title"`
	IssueNumber int    `json:"issueNumber"`
	Overview    string `json:"overview"`

	// Components are the components the notice affects, in disjunctive normal form: it matches when every component of one conjunction does.
	Components []Conjunction `json:"components"`

	// ComponentsV2 replaces Components when SchemaVersion is "2" and the notice has it, even when it is empty.
	ComponentsV2  []Conjunction `json:"componentsV2"`
	SchemaVersion string        `json:"schemaVersion"`
	Severity      string        `json:"severity"`

	// DynamicValues says how to render each {resolve:NAME} placeholder, by name.
	DynamicValues map[string]DynamicValueSpec `json:"dynamicValues"`

	// Raw is the notice as it was received, which the cache writes back so that no field is lost.
	Raw jsontext.Value `json:"-"`
}

// Component is a component a notice affects: a name, and the range of its versions that are affected.
type Component struct {
	Name string `json:"name"`

	// Version is a node-semver range, or nil when the notice gives none, which matches no version, as upstream's semver.satisfies matches none for an undefined range.
	Version *string `json:"version"`
}

// Conjunction is components that must all match: an element of a notice's components, which is a single component or a list of them.
type Conjunction []Component

// UnmarshalJSON reads a conjunction from a list of components, or from a single component, as upstream's normalizeComponents does.
func (c *Conjunction) UnmarshalJSON(b []byte) error {
	if jsontext.Value(b).Kind() == '[' {
		return json.Unmarshal(b, (*[]Component)(c))
	}
	var one Component
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*c = Conjunction{one}
	return nil
}

// DynamicValueSpec says how to render one placeholder: upstream's DynamicValueSpec.
type DynamicValueSpec struct {
	// Separator joins the values found for the placeholder; nil means ",".
	Separator *string `json:"separator"`
}

// ParseNotice parses one notice, and keeps raw as its Raw.
func ParseNotice(raw jsontext.Value) (Notice, error) {
	var n Notice
	if err := json.Unmarshal(raw, &n); err != nil {
		return Notice{}, err
	}
	n.Raw = slices.Clone(raw)
	return n, nil
}

// DNF returns the conjunctions the notice matches by: upstream's dnfComponents, which reads ComponentsV2 for schema version 2 when the notice has it, and Components otherwise.
func (n Notice) DNF() []Conjunction {
	if n.SchemaVersion == "2" && n.ComponentsV2 != nil {
		return n.ComponentsV2
	}
	return n.Components
}
