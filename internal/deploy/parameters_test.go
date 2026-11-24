// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package deploy

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// template parses a JSON template.
func template(t *testing.T, j string) *cfntemplate.Object {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(j))
	if err != nil {
		t.Fatal(err)
	}
	return v.(*cfntemplate.Object)
}

func override(name, value string) types.Parameter {
	return types.Parameter{ParameterKey: aws.String(name), ParameterValue: aws.String(value)}
}

func usePrevious(name string) types.Parameter {
	return types.Parameter{ParameterKey: aws.String(name), UsePreviousValue: aws.Bool(true)}
}

// The rules of upstream's makeParams tests: TheParameter, with or without a default, a deployed value and a value given.
func TestUpdateExisting(t *testing.T) {
	tests := []struct {
		hasDefault, hasPrevious, hasOverride bool
		wantAPI                              []types.Parameter
		wantChanges                          ParameterChanges
		wantErr                              string
	}{
		{false, false, true, []types.Parameter{override("TheParameter", "TheOverride")}, ParametersChanged, ""},
		{false, true, true, []types.Parameter{override("TheParameter", "TheOverride")}, ParametersChanged, ""},
		{true, false, true, []types.Parameter{override("TheParameter", "TheOverride")}, ParametersChanged, ""},
		{true, true, true, []types.Parameter{override("TheParameter", "TheOverride")}, ParametersChanged, ""},
		{false, false, false, nil, 0, "The following CloudFormation Parameters are missing a value: TheParameter"},
		{false, true, false, []types.Parameter{usePrevious("TheParameter")}, ParametersUnchanged, ""},
		{true, false, false, []types.Parameter{}, ParametersChanged, ""},
		{true, true, false, []types.Parameter{usePrevious("TheParameter")}, ParametersUnchanged, ""},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprintf("default %v, previous %v, override %v", tt.hasDefault, tt.hasPrevious, tt.hasOverride), func(t *testing.T) {
			def := ""
			if tt.hasDefault {
				def = `, "Default": "TheDefault"`
			}
			params := NewTemplateParameters(template(t, `{"Parameters": {"TheParameter": {"Type": "String"`+def+`}}}`))
			deployed := map[string]string{}
			if tt.hasPrevious {
				deployed["TheParameter"] = "Foo"
			}
			values := map[string]string{}
			if tt.hasOverride {
				values["TheParameter"] = "TheOverride"
			}

			pv, err := params.UpdateExisting(values, deployed)
			if tt.wantErr != "" {
				if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "MissingParameters" || e.Msg != tt.wantErr {
					t.Fatalf("UpdateExisting() error = %v, want MissingParameters: %s", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(pv.API, tt.wantAPI) {
				t.Errorf("API = %v, want %v", pv.API, tt.wantAPI)
			}
			if got := pv.Changes(deployed); got != tt.wantChanges {
				t.Errorf("Changes() = %v, want %v", got, tt.wantChanges)
			}
		})
	}
}

func TestChangesSSM(t *testing.T) {
	deployed := map[string]string{"Foo": "/Some/Key"}
	tests := []struct {
		name        string
		description string
		values      map[string]string
		want        ParameterChanges
	}{
		{name: "an SSM parameter, no value given", want: ParametersFromSSM},
		{name: "an SSM parameter, the same value given", values: map[string]string{"Foo": "/Some/Key"}, want: ParametersFromSSM},
		{name: "marked, no value given", description: "blabla [cdk:skip]", want: ParametersUnchanged},
		{name: "marked, the same value given", description: "blabla [cdk:skip]", values: map[string]string{"Foo": "/Some/Key"}, want: ParametersUnchanged},
		{name: "marked, another value given", description: "blabla [cdk:skip]", values: map[string]string{"Foo": "/OTHER/Key"}, want: ParametersChanged},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			params := NewTemplateParameters(template(t, `{"Parameters": {"Foo": {"Type": "AWS::SSM::Parameter::Name", "Default": "/Some/Key", "Description": "`+tt.description+`"}}}`))
			pv, err := params.UpdateExisting(tt.values, deployed)
			if err != nil {
				t.Fatal(err)
			}
			if got := pv.Changes(deployed); got != tt.want {
				t.Errorf("Changes() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUpdateExistingEmptyValue(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"Foo": {"Type": "String", "Default": "Foo"}}}`))
	pv, err := params.UpdateExisting(map[string]string{"Foo": ""}, map[string]string{"Foo": "ThisIsOld"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []types.Parameter{override("Foo", "")}; !reflect.DeepEqual(pv.API, want) {
		t.Errorf("API = %v, want %v", pv.API, want)
	}
}

func TestUpdateExistingUndeclared(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"Foo": {"Type": "String", "Default": "Foo"}}}`))
	pv, err := params.UpdateExisting(map[string]string{"Bar": "Bar", "Empty": "", "10": "ten", "9": "nine", "Aardvark": "a"}, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	// An empty value for an undeclared parameter is dropped; the rest go in JavaScript's key order.
	want := []types.Parameter{override("9", "nine"), override("10", "ten"), override("Aardvark", "a"), override("Bar", "Bar")}
	if !reflect.DeepEqual(pv.API, want) {
		t.Errorf("API = %v, want %v", pv.API, want)
	}
}

func TestSupplyAllDefaultCanBeDirty(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"Foo": {"Type": "String", "Default": "Foo"}}}`))
	pv, err := params.SupplyAll(map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if got := pv.Changes(map[string]string{"Foo": "NonStandard"}); got != ParametersChanged {
		t.Errorf("Changes(NonStandard) = %v, want ParametersChanged", got)
	}
	if got := pv.Changes(map[string]string{"Foo": "Foo"}); got != ParametersUnchanged {
		t.Errorf("Changes(Foo) = %v, want ParametersUnchanged", got)
	}
}

func TestChangesRemovedParameter(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"Foo": {"Type": "String", "Default": "Foo"}}}`))
	pv, err := params.SupplyAll(nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := pv.Changes(map[string]string{"Foo": "Foo", "Gone": "x"}); got != ParametersChanged {
		t.Errorf("Changes() = %v, want ParametersChanged for a removed parameter", got)
	}
}

// A default that isn't a string compares as JavaScript writes it (G.5-D7).
func TestNonStringDefault(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"N": {"Type": "Number", "Default": 5}, "F": {"Type": "Number", "Default": 0.5}, "B": {"Type": "String", "Default": true}, "L": {"Type": "CommaDelimitedList", "Default": ["a", null, 1]}}}`))
	pv, err := params.SupplyAll(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"N": "5", "F": "0.5", "B": "true", "L": "a,,1"}
	if !reflect.DeepEqual(pv.Values, want) {
		t.Errorf("Values = %v, want %v", pv.Values, want)
	}
	if got := pv.Changes(want); got != ParametersUnchanged {
		t.Errorf("Changes() = %v, want ParametersUnchanged", got)
	}
}

func TestNewTemplateParameters(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"B": {"Type": "String"}, "A": {"Type": "String"}, "1": {"Type": "String"}}}`))
	if want := []string{"1", "B", "A"}; !reflect.DeepEqual(params.names, want) {
		t.Errorf("names = %v, want %v, the template's order as JavaScript reads it", params.names, want)
	}
	if got := NewTemplateParameters(template(t, `{"Resources": {}}`)); len(got.names) != 0 {
		t.Errorf("a template without parameters has %v", got.names)
	}
}

func TestDeclares(t *testing.T) {
	params := NewTemplateParameters(template(t, `{"Parameters": {"A": {"Type": "String"}, "B": "not an object"}}`))
	for _, tt := range []struct {
		name string
		want bool
	}{
		{"A", true},
		{"B", true},
		{"C", false},
	} {
		if got := params.Declares(tt.name); got != tt.want {
			t.Errorf("Declares(%q) = %t, want %t", tt.name, got, tt.want)
		}
	}
	if NewTemplateParameters(template(t, `{"Resources": {}}`)).Declares("A") {
		t.Error("a template without parameters declares A")
	}
}

func TestStackParametersResolve(t *testing.T) {
	tmpl := NewTemplateParameters(template(t, `{"Parameters": {"A": {"Type": "String", "Default": "defaultA"}, "B": {"Type": "String", "Default": "defaultB"}}}`))
	deployed := map[string]string{"A": "deployedA", "B": "deployedB"}
	tests := []struct {
		name  string
		p     StackParameters
		extra map[string]string
		want  []types.Parameter
	}{
		{
			// G.5-D2: no parameters keep the deployed values.
			name: "the zero value keeps the deployed values",
			want: []types.Parameter{usePrevious("A"), usePrevious("B")},
		},
		{
			name: "values keep the deployed values of the rest",
			p:    StackParameters{Values: map[string]string{"A": "a"}},
			want: []types.Parameter{override("A", "a"), usePrevious("B")},
		},
		{
			name: "replacing drops the deployed values",
			p:    StackParameters{Values: map[string]string{"A": "a"}, ReplaceExisting: true},
			want: []types.Parameter{override("A", "a")},
		},
		{
			name: "a stack's values override every stack's",
			p:    StackParameters{Values: map[string]string{"A": "all", "MyStack:A": "mine", "Other:B": "theirs"}},
			want: []types.Parameter{override("A", "mine"), usePrevious("B")},
		},
		{
			name:  "extra values override the stack's",
			p:     StackParameters{Values: map[string]string{"MyStack:A": "mine"}},
			extra: map[string]string{"A": "asset"},
			want:  []types.Parameter{override("A", "asset"), usePrevious("B")},
		},
		{
			// G.5-D5: split at the first colon only.
			name: "a second colon stays in the parameter's name",
			p:    StackParameters{Values: map[string]string{"MyStack:A:x": "1"}},
			want: []types.Parameter{usePrevious("A"), usePrevious("B"), override("A:x", "1")},
		},
		{
			name: "nothing after the colon is a parameter for every stack",
			p:    StackParameters{Values: map[string]string{"B:": "b"}},
			want: []types.Parameter{usePrevious("A"), override("B", "b")},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pv, err := tt.p.Resolve(tmpl, "MyStack", tt.extra, deployed)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(pv.API, tt.want) {
				t.Errorf("API = %v, want %v", pv.API, tt.want)
			}
		})
	}
}
