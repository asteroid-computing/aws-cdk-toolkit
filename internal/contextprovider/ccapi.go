// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol"
	"github.com/aws/aws-sdk-go-v2/service/cloudcontrol/types"
)

// ccAPIProvider finds resources of any type through the Cloud Control API, by identifier or by matching their properties: upstream's CcApiContextProviderPlugin.
// A resource that lacks a property the query matches on does not match, where upstream fails the whole lookup.
type ccAPIProvider struct{}

type ccAPIQuery struct {
	TypeName           string         `json:"typeName"`
	ExactIdentifier    string         `json:"exactIdentifier"`
	PropertyMatch      jsontext.Value `json:"propertyMatch"`
	PropertiesToReturn []string       `json:"propertiesToReturn"`
	ExpectedMatchCount string         `json:"expectedMatchCount"`
	ResourceModel      jsontext.Value `json:"resourceModel"`

	IgnoreErrorOnMissingContext jsontext.Value `json:"ignoreErrorOnMissingContext"`
	DummyValue                  jsontext.Value `json:"dummyValue"`
}

// ccResource is one resource Cloud Control returned.
type ccResource struct {
	identifier string
	properties jsontext.Value
}

func (ccAPIProvider) Value(ctx context.Context, q Query) (any, error) {
	var props ccAPIQuery
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	ignoreMissing := props.IgnoreErrorOnMissingContext != nil && jsonjs.Truthy(props.IgnoreErrorOnMissingContext)
	if props.ExactIdentifier != "" && props.PropertyMatch != nil {
		return nil, providerError("ConflictingQueryParams", "Provider protocol error: specify either exactIdentifier or propertyMatch, but not both (got %s)", q.Props)
	}
	if ignoreMissing && props.DummyValue == nil {
		return nil, providerError("MissingDummyValue", "Provider protocol error: if ignoreErrorOnMissingContext is set, a dummyValue must be supplied (got %s)", q.Props)
	}
	if props.DummyValue != nil && !isObjectArray(props.DummyValue) {
		return nil, providerError("InvalidDummyValue", "Provider protocol error: dummyValue must be an array of objects (got %s)", stringify(props.DummyValue))
	}

	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	client := cloudcontrol.NewFromConfig(cfg)
	var found []ccResource
	switch {
	case props.ExactIdentifier != "":
		found, err = getResource(ctx, client, props.TypeName, props.ExactIdentifier)
	case props.PropertyMatch != nil:
		found, err = listResources(ctx, client, props)
	default:
		err = providerError("MissingQueryParams", "Provider protocol error: neither exactIdentifier nor propertyMatch is specified in %s.", q.Props)
	}
	var results []jsontext.Value
	if err == nil {
		results, err = resultObjects(found, props.PropertiesToReturn)
	}
	if errors.Is(err, cdkerr.ErrNoResultsFound) && ignoreMissing {
		return props.DummyValue, nil
	}
	if err != nil {
		return nil, err
	}
	if results == nil {
		results = []jsontext.Value{}
	}
	return results, nil
}

func getResource(ctx context.Context, client *cloudcontrol.Client, typeName, identifier string) ([]ccResource, error) {
	out, err := client.GetResource(ctx, &cloudcontrol.GetResourceInput{TypeName: &typeName, Identifier: &identifier})
	if _, ok := errors.AsType[*types.ResourceNotFoundException](err); ok {
		return nil, noResultsFound(fmt.Sprintf("No resource of type %s with identifier: %s", typeName, identifier))
	}
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "CloudControlGetFailed", Msg: fmt.Sprintf("Encountered CC API error while getting %s resource %s", typeName, identifier), Err: err}
	}
	if out.ResourceDescription == nil {
		return nil, providerError("EmptyResponse", "Unexpected CloudControl API behavior: returned empty response")
	}
	r, err := newCCResource(*out.ResourceDescription)
	if err != nil {
		return nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "CloudControlGetFailed", Msg: fmt.Sprintf("Encountered CC API error while getting %s resource %s", typeName, identifier), Err: err}
	}
	return []ccResource{r}, nil
}

func listResources(ctx context.Context, client *cloudcontrol.Client, props ccAPIQuery) ([]ccResource, error) {
	match, err := jsonjs.ParseObject(props.PropertyMatch)
	if err != nil {
		return nil, fmt.Errorf("decoding propertyMatch: %w", err)
	}
	matchText := stringify(props.PropertyMatch)
	failed := func(err error) error {
		return &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "CloudControlListFailed", Msg: fmt.Sprintf("Encountered CC API error while listing %s resources matching %s", props.TypeName, matchText), Err: err}
	}
	in := &cloudcontrol.ListResourcesInput{TypeName: &props.TypeName, MaxResults: aws.Int32(100)}
	if props.ResourceModel != nil {
		in.ResourceModel = aws.String(stringify(props.ResourceModel))
	}
	var found []ccResource
	for {
		out, err := client.ListResources(ctx, in)
		if err != nil {
			return nil, failed(err)
		}
		for _, d := range out.ResourceDescriptions {
			r, err := newCCResource(d)
			if err != nil {
				return nil, failed(err)
			}
			if matches(r.properties, match) {
				found = append(found, r)
			}
		}
		more := aws.ToString(out.NextToken) != ""
		if (props.ExpectedMatchCount == "at-most-one" || props.ExpectedMatchCount == "exactly-one") && len(found) > 1 {
			atLeast := ""
			if more {
				atLeast = "at least "
			}
			return nil, providerError("TooManyMatches", "Found %s%d resources matching %s; expected %s. Please narrow the search criteria", atLeast, len(found), matchText, expectedMatchCountText(props.ExpectedMatchCount))
		}
		if !more {
			break
		}
		in.NextToken = out.NextToken
	}
	if (props.ExpectedMatchCount == "at-least-one" || props.ExpectedMatchCount == "exactly-one") && len(found) == 0 {
		return nil, noResultsFound(fmt.Sprintf("Could not find any resources matching %s; expected %s.", matchText, expectedMatchCountText(props.ExpectedMatchCount)))
	}
	return found, nil
}

func newCCResource(d types.ResourceDescription) (ccResource, error) {
	r := ccResource{identifier: "*MISSING*", properties: jsontext.Value(`{}`)}
	if d.Identifier != nil {
		r.identifier = *d.Identifier
	}
	if d.Properties != nil {
		r.properties = jsontext.Value(*d.Properties)
		if !r.properties.IsValid() {
			return ccResource{}, fmt.Errorf("the properties of %s are not valid JSON", r.identifier)
		}
	}
	return r, nil
}

// matches reports whether properties has every value in match, at the dotted paths that are its keys; a missing path does not match.
func matches(properties jsontext.Value, match *jsonjs.Object) bool {
	for _, path := range match.Keys() {
		want, _ := match.Get(path)
		got, ok := findJSONValue(properties, path)
		if !ok || !strictEqual(got, want) {
			return false
		}
	}
	return true
}

// resultObjects returns, for each resource, an object of the properties asked for, by their dotted paths, and its identifier: upstream's getResultObj.
// A property the resource lacks fails, as upstream's findJsonValue does.
func resultObjects(found []ccResource, propertiesToReturn []string) ([]jsontext.Value, error) {
	var out []jsontext.Value
	for _, r := range found {
		var o jsonjs.Object
		for _, path := range propertiesToReturn {
			v, ok := findJSONValue(r.properties, path)
			if !ok {
				return nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Msg: fmt.Sprintf("Cannot read field %s. %s is not found.", path, missingSegment(r.properties, path))}
			}
			o.Set(path, v)
		}
		id, _ := json.Marshal(r.identifier)
		o.Set("Identifier", id)
		b, err := o.Format(false)
		if err != nil {
			return nil, err
		}
		v := jsontext.Value(b)
		if err := v.Compact(); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// findJSONValue returns the value at the dotted path in v, stepping into objects by member name and arrays by index, and whether there is one.
func findJSONValue(v jsontext.Value, path string) (jsontext.Value, bool) {
	for _, p := range strings.Split(path, ".") {
		var ok bool
		if v, ok = member(v, p); !ok {
			return nil, false
		}
	}
	return v, true
}

// missingSegment returns the first segment of path that v lacks.
func missingSegment(v jsontext.Value, path string) string {
	for _, p := range strings.Split(path, ".") {
		var ok bool
		if v, ok = member(v, p); !ok {
			return p
		}
	}
	return ""
}

func member(v jsontext.Value, name string) (jsontext.Value, bool) {
	switch v.Kind() {
	case '{':
		var m map[string]jsontext.Value
		if json.Unmarshal(v, &m, jsontext.AllowDuplicateNames(true)) != nil {
			return nil, false
		}
		got, ok := m[name]
		return got, ok
	case '[':
		var a []jsontext.Value
		i, err := strconv.Atoi(name)
		if err != nil || strconv.Itoa(i) != name || json.Unmarshal(v, &a) != nil || i < 0 || i >= len(a) {
			return nil, false
		}
		return a[i], true
	}
	return nil, false
}

// strictEqual reports whether a and b are equal as JavaScript's === judges values parsed from them: objects and arrays are never equal.
func strictEqual(a, b jsontext.Value) bool {
	if k := a.Kind(); k == '{' || k == '[' {
		return false
	}
	if k := b.Kind(); k == '{' || k == '[' {
		return false
	}
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return x == y
}

func isObjectArray(v jsontext.Value) bool {
	var a []jsontext.Value
	if v.Kind() != '[' || json.Unmarshal(v, &a) != nil {
		return false
	}
	for _, e := range a {
		if e.Kind() != '{' {
			return false
		}
	}
	return true
}

func expectedMatchCountText(expectation string) string {
	switch expectation {
	case "at-least-one":
		return "at least one"
	case "at-most-one":
		return "at most one"
	case "exactly-one":
		return "exactly one"
	case "any":
		return "any number"
	}
	return expectation
}

func noResultsFound(msg string) error {
	return &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: cdkerr.CodeNoResultsFound, Msg: msg}
}

// stringify returns v as JSON.stringify(JSON.parse(v)) writes it.
func stringify(v jsontext.Value) string {
	b, err := jsonjs.Format(v)
	if err != nil {
		return string(v)
	}
	compact := jsontext.Value(b)
	compact.Compact()
	return string(compact)
}
