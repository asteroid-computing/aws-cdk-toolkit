// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package validation

import (
	"errors"
	"fmt"
	"strings"
)

// annotationNamespace is the namespace of the rules of construct annotations, whatever their plugin report is called: upstream's ANNOTATION_PLUGIN_NAMESPACE.
const annotationNamespace = "Annotation"

// ruleID is a validation rule's ID, split into its namespace and the rule's own ID: upstream's ValidationId.
type ruleID struct {
	// namespace is the part before "::", with spaces turned into dashes; it is meaningful only when hasNamespace is set.
	namespace    string
	hasNamespace bool

	rule string
}

// parseRuleID splits a rule ID at its "::", which may appear inside brackets in the rule's own ID, and checks that its brackets balance: upstream's parseValidationId.
func parseRuleID(id string) (ruleID, error) {
	separator := -1
	var open []byte
	for i := 0; i < len(id); i++ {
		switch c := id[i]; c {
		case ':':
			if i+1 < len(id) && id[i+1] == ':' && len(open) == 0 {
				if separator != -1 {
					return ruleID{}, fmt.Errorf("invalid validation rule ID '%s'. The '::' delimiter is reserved for separating the prefix from the rule name (e.g. 'prefix::RuleName')", id)
				}
				separator = i
				i++
			}
		case ']', ')', '}':
			if len(open) == 0 {
				return ruleID{}, fmt.Errorf("invalid validation rule ID '%s'. Unmatched closing brace '%c' at position %d", id, c, i)
			}
			last := open[len(open)-1]
			open = open[:len(open)-1]
			if want := closing(last); c != want {
				return ruleID{}, fmt.Errorf("invalid validation rule ID '%s'. Mismatched closing brace '%c' at position %d. Expected '%c'", id, c, i, want)
			}
		case '[', '(', '{':
			open = append(open, c)
		}
	}
	if separator == -1 {
		return ruleID{rule: id}, nil
	}
	if separator == 0 {
		return ruleID{}, errors.New("invalid validation rule ID '" + id + "'. Missing plugin name before '::'")
	}
	return ruleID{namespace: dashes(id[:separator]), hasNamespace: true, rule: id[separator+2:]}, nil
}

func closing(open byte) byte {
	switch open {
	case '(':
		return ')'
	case '[':
		return ']'
	}
	return '}'
}

// parseRuleIDLeniently is [parseRuleID], except that an ID it rejects is split at its first "::", as upstream did before it parsed IDs.
// Upstream fails the action instead; the port doesn't, so that a quirk in a third-party plugin's rule names can't block a deployment.
func parseRuleIDLeniently(id string) ruleID {
	if r, err := parseRuleID(id); err == nil {
		return r
	}
	namespace, rule, ok := strings.Cut(id, "::")
	if !ok {
		return ruleID{rule: id}
	}
	return ruleID{namespace: dashes(namespace), hasNamespace: true, rule: rule}
}

// normalize returns the rule's fully qualified ID, in defaultNamespace when it has none of its own, with spaces turned into dashes and the aliases of the annotation namespace folded into it: upstream's normalizeValidationId.
func (r ruleID) normalize(defaultNamespace string) string {
	rule := dashes(r.rule)
	if !r.hasNamespace {
		return defaultNamespace + "::" + rule
	}
	if r.namespace == "annotation" || r.namespace == "Construct-Annotations" {
		return annotationNamespace + "::" + rule
	}
	return r.namespace + "::" + rule
}

// namespaceFromPluginName returns the namespace of a plugin's rules: the plugin's name with spaces turned into dashes, or [annotationNamespace] for the construct annotations' report.
func namespaceFromPluginName(pluginName string) string {
	if pluginName == constructAnnotations {
		return annotationNamespace
	}
	return dashes(pluginName)
}

// pluginNameFromNamespace returns the name to show for a namespace: its dashes turned back into spaces.
func pluginNameFromNamespace(namespace string) string {
	return strings.ReplaceAll(namespace, "-", " ")
}

func dashes(s string) string {
	return strings.ReplaceAll(s, " ", "-")
}
