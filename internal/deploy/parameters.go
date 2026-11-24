// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"encoding/json/jsontext"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// noInvalidateMarker in an SSM parameter's description says its value may be taken as unchanged: upstream's SSMPARAM_NO_INVALIDATE.
const noInvalidateMarker = "[cdk:skip]"

// StackParameters are the parameter values a deployment sets, and what happens to the parameters it doesn't set: upstream's StackParameters, which K.3 makes public (G.5-D3).
//
// The zero value keeps every parameter's deployed value, upstream's StackParameters.onlyExisting(), which upstream documents as the default and the CDK CLI uses, though upstream's library replaces them when no parameters are given (G.5-D2).
// Values alone is upstream's withExisting, and Values with ReplaceExisting is its exactly.
type StackParameters struct {
	// Values are the values to set, keyed by "Param" for every stack, or "Stack:Param" for the stack named Stack, whose values override those for every stack.
	Values map[string]string

	// ReplaceExisting drops the deployed values of the parameters Values doesn't set, so that they take the template's defaults.
	ReplaceExisting bool
}

// Resolve returns the parameters to deploy the named stack with, from its template's parameters t: the values p sets for it, overridden by extra, such as its legacy assets' parameters; then, unless p.ReplaceExisting, the deployed values; then the template's defaults.
// It fails as [TemplateParameters.SupplyAll] does.
func (p StackParameters) Resolve(t TemplateParameters, stackName string, extra, deployed map[string]string) (ParameterValues, error) {
	values := stackValues(p.Values, stackName)
	maps.Copy(values, extra)
	if p.ReplaceExisting {
		return t.SupplyAll(values)
	}
	return t.UpdateExisting(values, deployed)
}

// stackValues returns the values for the named stack, among values keyed "Param" for every stack and "Stack:Param" for one: upstream's buildParameterMap, then the stack's merged over every stack's.
// A key is split at its first colon, where upstream's split(':', 2) drops all after a second (G.5-D5); a key with nothing after its colon is, as upstream has it, a parameter for every stack named by what comes before.
func stackValues(values map[string]string, stackName string) map[string]string {
	all, own := map[string]string{}, map[string]string{}
	for _, k := range slices.Sorted(maps.Keys(values)) {
		stack, param, _ := strings.Cut(k, ":")
		switch {
		case param == "":
			all[stack] = values[k]
		case stack == stackName:
			own[param] = values[k]
		}
	}
	maps.Copy(all, own)
	return all
}

// TemplateParameters are the parameters a template declares: upstream's TemplateParameters.
type TemplateParameters struct {
	names  []string // in template order
	params map[string]templateParameter
}

type templateParameter struct {
	typ         string
	description string
	def         *string // nil without a default
}

// NewTemplateParameters returns the parameters template declares.
func NewTemplateParameters(template *cfntemplate.Object) TemplateParameters {
	t := TemplateParameters{params: map[string]templateParameter{}}
	declared, ok := field(template, "Parameters").(*cfntemplate.Object)
	if !ok {
		return t
	}
	for _, name := range declared.Keys() {
		var p templateParameter
		if o, ok := field(declared, name).(*cfntemplate.Object); ok {
			p.typ, _ = field(o, "Type").(string)
			p.description, _ = field(o, "Description").(string)
			if d, ok := o.Get("Default"); ok {
				p.def = new(jsString(d))
			}
		}
		t.names = append(t.names, name)
		t.params[name] = p
	}
	return t
}

// Declares reports whether the template declares the named parameter.
func (t TemplateParameters) Declares(name string) bool {
	_, ok := t.params[name]
	return ok
}

// field returns o's value for key, or nil when it has none.
func field(o *cfntemplate.Object, key string) any {
	v, _ := o.Get(key)
	return v
}

// ParameterValues are the parameters to deploy a stack with: upstream's ParameterValues.
type ParameterValues struct {
	// Values are every parameter's value, from those given, the deployed values and the template's defaults.
	Values map[string]string

	// API is what to send CloudFormation: the template's parameters in its order, a deployed value as UsePreviousValue, a default not at all, then the values given for parameters the template doesn't declare, so that CloudFormation names them.
	API []types.Parameter

	// ssm reports whether a parameter's value is read from SSM, and may have changed.
	ssm bool
}

// SupplyAll returns the template's parameters with the given values, or else their defaults: upstream's supplyAll.
// A missing key in values means no value is given; the empty string is a value.
//
// It fails with a [cdkerr.Error] of Code "MissingParameters" when a parameter has neither.
func (t TemplateParameters) SupplyAll(values map[string]string) (ParameterValues, error) {
	return t.UpdateExisting(values, nil)
}

// UpdateExisting returns the template's parameters with the given values, or else their deployed values, sent as UsePreviousValue, or else their defaults: upstream's updateExisting.
//
// It fails as [TemplateParameters.SupplyAll] does.
func (t TemplateParameters) UpdateExisting(values, deployed map[string]string) (ParameterValues, error) {
	pv := ParameterValues{Values: map[string]string{}, API: []types.Parameter{}}
	var missing []string
	for _, name := range t.names {
		p := t.params[name]
		if strings.HasPrefix(p.typ, "AWS::SSM::Parameter::") && !strings.Contains(p.description, noInvalidateMarker) {
			pv.ssm = true
		}
		if v, ok := values[name]; ok {
			pv.Values[name] = v
			pv.API = append(pv.API, types.Parameter{ParameterKey: aws.String(name), ParameterValue: aws.String(v)})
		} else if v, ok := deployed[name]; ok {
			pv.Values[name] = v
			pv.API = append(pv.API, types.Parameter{ParameterKey: aws.String(name), UsePreviousValue: aws.Bool(true)})
		} else if p.def != nil {
			pv.Values[name] = *p.def
		} else {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return ParameterValues{}, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "MissingParameters", Msg: "The following CloudFormation Parameters are missing a value: " + strings.Join(missing, ", ")}
	}

	// Values for parameters the template doesn't declare are sent anyway, unless empty, so that CloudFormation reports a typo; a Go map has no order, so they go in the order JavaScript gives sorted keys.
	for _, name := range jsonjs.Order(slices.Sorted(maps.Keys(values))) {
		if _, declared := t.params[name]; declared || values[name] == "" {
			continue
		}
		pv.Values[name] = values[name]
		pv.API = append(pv.API, types.Parameter{ParameterKey: aws.String(name), ParameterValue: aws.String(values[name])})
	}
	return pv, nil
}

// ParameterChanges says whether a deployment's parameters change a stack's: upstream's ParameterChanges.
type ParameterChanges int

const (
	// ParametersUnchanged means every value is the deployed one.
	ParametersUnchanged ParameterChanges = iota

	// ParametersChanged means a value differs from the deployed one, or a parameter is added or removed.
	ParametersChanged

	// ParametersFromSSM means a parameter's value is read from SSM, so whether it changed can't be known, and the stack is deployed anyway.
	// A parameter whose description contains "[cdk:skip]" is taken as unchanged.
	ParametersFromSSM
)

// Changes reports whether p changes the deployed parameter values: upstream's hasChanges.
func (p ParameterValues) Changes(deployed map[string]string) ParameterChanges {
	if p.ssm {
		return ParametersFromSSM
	}
	for name, v := range deployed {
		if w, ok := p.Values[name]; !ok || w != v {
			return ParametersChanged
		}
	}
	for name := range p.Values {
		if _, ok := deployed[name]; !ok {
			return ParametersChanged
		}
	}
	return ParametersUnchanged
}

// jsString returns v, a template value, as JavaScript's String() writes it, so that a default such as the number 5 compares equal to the deployed "5" (G.5-D7).
func jsString(v any) string {
	switch v := v.(type) {
	case string:
		return v
	case float64:
		switch {
		case math.IsNaN(v):
			return "NaN"
		case math.IsInf(v, 1):
			return "Infinity"
		case math.IsInf(v, -1):
			return "-Infinity"
		}
		out, err := jsonjs.Stringify(jsontext.Value(strconv.AppendFloat(nil, v, 'g', -1, 64)), "")
		if err != nil {
			panic(err) // a finite float64 is always a valid JSON number
		}
		return string(out)
	case bool:
		return strconv.FormatBool(v)
	case nil:
		return "null"
	case []any:
		// An array joins its items with commas, writing null as nothing.
		items := make([]string, len(v))
		for i, item := range v {
			if item != nil {
				items[i] = jsString(item)
			}
		}
		return strings.Join(items, ",")
	case *cfntemplate.Object:
		return "[object Object]"
	}
	panic(fmt.Sprintf("jsString: %T is not a template value", v))
}
