// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// The tests in this file port upstream's cc-api-provider tests.

// ccDescription is a resource description in a Cloud Control response.
type ccDescription struct {
	Identifier string `json:",omitzero"`
	Properties string `json:",omitzero"`
}

func ccList(next string, d ...ccDescription) string {
	b, _ := json.Marshal(struct {
		ResourceDescriptions []ccDescription
		NextToken            string `json:",omitzero"`
	}{d, next})
	return string(b)
}

func ccGet(d ccDescription) string {
	b, _ := json.Marshal(struct{ ResourceDescription ccDescription }{d})
	return string(b)
}

var rdsInstances = []ccDescription{
	{"my-db-instance-1", `{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-1","StorageEncrypted":"true","Endpoint":{"Address":"address1.amazonaws.com","Port":"5432"}}`},
	{"my-db-instance-2", `{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-2","StorageEncrypted":"false","Endpoint":{"Address":"address2.amazonaws.com","Port":"5432"}}`},
	{"my-db-instance-3", `{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-3","StorageEncrypted":"true","Endpoint":{"Address":"address3.amazonaws.com","Port":"6000"}}`},
}

var prefixLists = []ccDescription{
	{"pl-xxxx", `{"PrefixListName":"name1","PrefixListId":"pl-xxxx","OwnerId":"123456789012"}`},
	{"pl-yyyy", `{"PrefixListName":"name1","PrefixListId":"pl-yyyy","OwnerId":"234567890123"}`},
	{"pl-zzzz", `{"PrefixListName":"name2","PrefixListId":"pl-zzzz","OwnerId":"123456789012"}`},
}

const (
	notFound   = `{"__type":"ResourceNotFoundException","Message":"Resource not found"}`
	otherError = `{"__type":"InvalidRequestException","Message":"Other error"}`
)

func TestCCAPIGetResource(t *testing.T) {
	f := newAWSFake(t)
	f.On("GetResource", ccGet(ccDescription{"my-db-instance-1", `{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-1","StorageEncrypted":"true"}`}))
	f.wantValue(ccAPIProvider{}, `{"account":"123456789012","region":"us-east-1","typeName":"AWS::RDS::DBInstance","exactIdentifier":"my-db-instance-1","propertiesToReturn":["DBInstanceArn","StorageEncrypted"]}`,
		`[{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-1","StorageEncrypted":"true","Identifier":"my-db-instance-1"}]`)
	var req struct{ TypeName, Identifier string }
	if err := json.Unmarshal([]byte(f.CallsTo("GetResource")[0].Body), &req); err != nil || req.TypeName != "AWS::RDS::DBInstance" || req.Identifier != "my-db-instance-1" {
		t.Errorf("request = %s", f.CallsTo("GetResource")[0].Body)
	}

	const props = `{"typeName":"AWS::RDS::DBInstance","exactIdentifier":"bad-identifier","propertiesToReturn":["DBInstanceArn"]}`
	f.On("GetResource", `{}`)
	_, err := f.value(ccAPIProvider{}, props)
	wantMessage(t, err, "EmptyResponse", "Unexpected CloudControl API behavior: returned empty response")

	f.OnError("GetResource", http.StatusBadRequest, otherError)
	_, err = f.value(ccAPIProvider{}, props)
	wantMessage(t, err, "CloudControlGetFailed", "Encountered CC API error while getting AWS::RDS::DBInstance resource bad-identifier")
	if err == nil || !regexp.MustCompile("Other error").MatchString(err.Error()) {
		t.Errorf("error = %v, want the cause kept", err)
	}

	f.OnError("GetResource", http.StatusBadRequest, notFound)
	_, err = f.value(ccAPIProvider{}, props)
	wantMessage(t, err, cdkerr.CodeNoResultsFound, "No resource of type AWS::RDS::DBInstance with identifier: bad-identifier")
}

func TestCCAPIListResources(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListResources", ccList("", rdsInstances...))
	f.wantValue(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertyMatch":{"StorageEncrypted":"true"},"propertiesToReturn":["DBInstanceArn","StorageEncrypted","Endpoint.Port"]}`,
		`[{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-1","StorageEncrypted":"true","Endpoint.Port":"5432","Identifier":"my-db-instance-1"},
		{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-3","StorageEncrypted":"true","Endpoint.Port":"6000","Identifier":"my-db-instance-3"}]`)
	var req struct {
		TypeName      string
		MaxResults    int
		ResourceModel *string
	}
	if err := json.Unmarshal([]byte(f.CallsTo("ListResources")[0].Body), &req); err != nil || req.TypeName != "AWS::RDS::DBInstance" || req.MaxResults != 100 || req.ResourceModel != nil {
		t.Errorf("request = %s", f.CallsTo("ListResources")[0].Body)
	}

	// A nested property.
	f.wantValue(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertyMatch":{"StorageEncrypted":"true","Endpoint.Port":"5432"},"propertiesToReturn":["DBInstanceArn"]}`,
		`[{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-1","Identifier":"my-db-instance-1"}]`)

	// The resource model is sent as JSON.stringify writes it.
	f.wantValue(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertyMatch":{"StorageEncrypted":"false"},"propertiesToReturn":["DBInstanceArn"],"resourceModel":{"b": 1.0, "a": "x"}}`,
		`[{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:test-instance-2","Identifier":"my-db-instance-2"}]`)
	calls := f.CallsTo("ListResources")
	if err := json.Unmarshal([]byte(calls[len(calls)-1].Body), &req); err != nil || req.ResourceModel == nil || *req.ResourceModel != `{"b":1,"a":"x"}` {
		t.Errorf("request = %s", calls[len(calls)-1].Body)
	}

	// A resource that lacks a property, or an object on the way to it, does not match.
	f.On("ListResources", ccList("",
		ccDescription{"standalone-db", `{"DBInstanceArn":"standalone"}`},
		ccDescription{"null-endpoint-db", `{"DBInstanceArn":"null-endpoint","DBClusterIdentifier":"my-cluster","Endpoint":null}`},
		ccDescription{"no-endpoint-db", `{"DBInstanceArn":"no-endpoint","DBClusterIdentifier":"my-cluster"}`},
		ccDescription{"cluster-db", `{"DBInstanceArn":"cluster","DBClusterIdentifier":"my-cluster","Endpoint":{"Port":"5432"}}`}))
	f.wantValue(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertyMatch":{"DBClusterIdentifier":"my-cluster","Endpoint.Port":"5432"},"propertiesToReturn":["DBInstanceArn"]}`,
		`[{"DBInstanceArn":"cluster","Identifier":"cluster-db"}]`)

	f.OnError("ListResources", http.StatusBadRequest, otherError)
	_, err := f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertyMatch":{"StorageEncrypted":"true"},"propertiesToReturn":["DBInstanceArn"]}`)
	wantMessage(t, err, "CloudControlListFailed", `Encountered CC API error while listing AWS::RDS::DBInstance resources matching {"StorageEncrypted":"true"}`)
	if err == nil || !regexp.MustCompile("Other error").MatchString(err.Error()) {
		t.Errorf("error = %v, want the cause kept", err)
	}
}

func TestCCAPIPaging(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListResources", ccList("next-token", prefixLists[:2]...), ccList("", prefixLists[2]))
	f.wantValue(ccAPIProvider{}, `{"typeName":"AWS::EC2::PrefixList","propertiesToReturn":["PrefixListId"],"propertyMatch":{}}`,
		`[{"PrefixListId":"pl-xxxx","Identifier":"pl-xxxx"},{"PrefixListId":"pl-yyyy","Identifier":"pl-yyyy"},{"PrefixListId":"pl-zzzz","Identifier":"pl-zzzz"}]`)
	calls := f.CallsTo("ListResources")
	var req struct{ NextToken string }
	if len(calls) != 2 || json.Unmarshal([]byte(calls[1].Body), &req) != nil || req.NextToken != "next-token" {
		t.Errorf("ListResources calls = %+v", calls)
	}
}

func TestCCAPIExpectedMatchCount(t *testing.T) {
	query := func(name, count string) string {
		extra := ""
		if count != "" {
			extra = `,"expectedMatchCount":"` + count + `"`
		}
		return fmt.Sprintf(`{"typeName":"AWS::EC2::PrefixList","propertyMatch":{"PrefixListName":%q},"propertiesToReturn":["PrefixListId"]%s}`, name, extra)
	}
	for _, count := range []string{"", "any", "at-most-one"} {
		f := newAWSFake(t)
		f.On("ListResources", ccList("", prefixLists...))
		f.wantValue(ccAPIProvider{}, query("name3", count), `[]`)
	}
	for _, count := range []string{"at-least-one", "exactly-one"} {
		f := newAWSFake(t)
		f.On("ListResources", ccList("", prefixLists...))
		_, err := f.value(ccAPIProvider{}, query("name3", count))
		wantError(t, err, cdkerr.CodeNoResultsFound, `^Could not find any resources matching \{"PrefixListName":"name3"\}; expected `)
	}
	for _, count := range []string{"at-most-one", "exactly-one"} {
		f := newAWSFake(t)
		f.On("ListResources", ccList("", prefixLists...))
		_, err := f.value(ccAPIProvider{}, query("name1", count))
		wantError(t, err, "TooManyMatches", `^Found 2 resources matching \{"PrefixListName":"name1"\}; expected (at most|exactly) one\. Please narrow the search criteria$`)

		// More pages to come make it "at least".
		f.On("ListResources", ccList("more", prefixLists...))
		_, err = f.value(ccAPIProvider{}, query("name1", count))
		wantError(t, err, "TooManyMatches", `^Found at least 2 resources`)
	}
	f := newAWSFake(t)
	f.On("ListResources", ccList("", prefixLists...))
	f.wantValue(ccAPIProvider{}, query("name1", "at-least-one"), `[{"PrefixListId":"pl-xxxx","Identifier":"pl-xxxx"},{"PrefixListId":"pl-yyyy","Identifier":"pl-yyyy"}]`)
}

func TestCCAPIQueryErrors(t *testing.T) {
	f := newAWSFake(t)
	_, err := f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","exactIdentifier":"bad-identifier","propertyMatch":{"StorageEncrypted":"true"},"propertiesToReturn":["DBInstanceArn"]}`)
	wantError(t, err, "ConflictingQueryParams", "^Provider protocol error: specify either exactIdentifier or propertyMatch, but not both")
	_, err = f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertiesToReturn":["DBInstanceArn"]}`)
	wantError(t, err, "MissingQueryParams", "neither exactIdentifier nor propertyMatch is specified")
	_, err = f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","exactIdentifier":"x","propertiesToReturn":["DBInstanceArn"],"ignoreErrorOnMissingContext":true}`)
	wantError(t, err, "MissingDummyValue", "if ignoreErrorOnMissingContext is set, a dummyValue must be supplied")
	_, err = f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","exactIdentifier":"x","propertiesToReturn":["DBInstanceArn"],"ignoreErrorOnMissingContext":true,"dummyValue":{"DBInstanceArn":"arn"}}`)
	wantError(t, err, "InvalidDummyValue", `^Provider protocol error: dummyValue must be an array of objects \(got \{"DBInstanceArn":"arn"\}\)$`)
	_, err = f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","exactIdentifier":"x","propertiesToReturn":["DBInstanceArn"],"ignoreErrorOnMissingContext":true,"dummyValue":["not an object"]}`)
	wantError(t, err, "InvalidDummyValue", "dummyValue must be an array of objects")
	if calls := append(f.CallsTo("GetResource"), f.CallsTo("ListResources")...); len(calls) != 0 {
		t.Errorf("a malformed query called AWS: %+v", calls)
	}
}

func TestCCAPIDummyValue(t *testing.T) {
	const dummy = `[{"DBInstanceArn":"arn:aws:rds:us-east-1:123456789012:db:dummy-instance","StorageEncrypted":"true"}]`
	get := func(ignore string) string {
		return `{"typeName":"AWS::RDS::DBInstance","exactIdentifier":"bad-identifier","propertiesToReturn":["DBInstanceArn","StorageEncrypted"]` + ignore + `,"dummyValue":` + dummy + `}`
	}
	f := newAWSFake(t)
	f.OnError("GetResource", http.StatusBadRequest, notFound)
	f.wantValue(ccAPIProvider{}, get(`,"ignoreErrorOnMissingContext":true`), dummy)
	for _, ignore := range []string{"", `,"ignoreErrorOnMissingContext":false`} {
		_, err := f.value(ccAPIProvider{}, get(ignore))
		wantMessage(t, err, cdkerr.CodeNoResultsFound, "No resource of type AWS::RDS::DBInstance with identifier: bad-identifier")
	}

	// Other errors are not suppressed.
	f.OnError("GetResource", http.StatusBadRequest, otherError)
	_, err := f.value(ccAPIProvider{}, get(`,"ignoreErrorOnMissingContext":true`))
	wantError(t, err, "CloudControlGetFailed", "")
	f.OnError("ListResources", http.StatusBadRequest, otherError)
	_, err = f.value(ccAPIProvider{}, `{"typeName":"AWS::RDS::DBInstance","propertyMatch":{"StorageEncrypted":"true"},"propertiesToReturn":["DBInstanceArn"],"ignoreErrorOnMissingContext":true,"dummyValue":`+dummy+`}`)
	wantMessage(t, err, "CloudControlListFailed", `Encountered CC API error while listing AWS::RDS::DBInstance resources matching {"StorageEncrypted":"true"}`)

	// No matches give the dummy value only when the expected count needs one, and too many matches are never suppressed.
	const indifferent = `{"account":"123456789012","region":"us-east-1","typeName":"AWS::RDS::DBInstance","propertyMatch":{},"propertiesToReturn":["Index"],"ignoreErrorOnMissingContext":true,"dummyValue":[{"Dummy":true}]`
	for _, count := range []string{"at-least-one", "exactly-one"} {
		f.On("ListResources", ccList(""))
		f.wantValue(ccAPIProvider{}, indifferent+`,"expectedMatchCount":"`+count+`"}`, `[{"Dummy":true}]`)
	}
	f.On("ListResources", ccList("", ccDescription{Properties: `{"Index":1}`}, ccDescription{Properties: `{"Index":2}`}))
	_, err = f.value(ccAPIProvider{}, indifferent+`,"expectedMatchCount":"at-most-one"}`)
	wantError(t, err, "TooManyMatches", "^Found 2 resources matching")
}

// Unlike upstream, which fails the lookup, a resource without a property the query matches on does not match.
func TestCCAPIMissingMatchProperty(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListResources", ccList("", ccDescription{"a", `{"Name":"x"}`}, ccDescription{"b", `{"Name":"x","Tag":{"Env":"prod"}}`}, ccDescription{"c", `{"Name":"x","Tag":null}`}))
	f.wantValue(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{"Tag.Env":"prod"},"propertiesToReturn":["Name"]}`, `[{"Name":"x","Identifier":"b"}]`)
}

// Matching is JavaScript's ===: numbers by value, no conversion between types, and objects never equal.
func TestCCAPIStrictEquality(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListResources", ccList("", ccDescription{"num", `{"V":1}`}, ccDescription{"str", `{"V":"1"}`}, ccDescription{"obj", `{"V":{}}`}, ccDescription{"null", `{"V":null}`}))
	f.wantValue(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{"V":1.0},"propertiesToReturn":[]}`, `[{"Identifier":"num"}]`)
	f.wantValue(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{"V":"1"},"propertiesToReturn":[]}`, `[{"Identifier":"str"}]`)
	f.wantValue(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{"V":{}},"propertiesToReturn":[]}`, `[]`)
	f.wantValue(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{"V":null},"propertiesToReturn":[]}`, `[{"Identifier":"null"}]`)
}

// A property to return that a resource lacks fails the lookup, as upstream's does; a resource without an identifier gets upstream's placeholder.
func TestCCAPIResultObjects(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListResources", ccList("", ccDescription{Properties: `{"A":{"B":[10,20]}}`}))
	f.wantValue(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{},"propertiesToReturn":["A.B.1","A"]}`, `[{"A.B.1":20,"A":{"B":[10,20]},"Identifier":"*MISSING*"}]`)
	_, err := f.value(ccAPIProvider{}, `{"typeName":"T","propertyMatch":{},"propertiesToReturn":["A.C"]}`)
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Msg != "Cannot read field A.C. C is not found." {
		t.Errorf("error = %v", err)
	}
}
