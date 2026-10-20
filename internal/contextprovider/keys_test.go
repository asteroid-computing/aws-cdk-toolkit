// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"encoding/xml"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// The tests in this file port upstream's keys and endpoint-service-availability-zones tests.

func aliases(next string, pairs ...string) string {
	body := `{"Aliases":[`
	for i := 0; i < len(pairs); i += 2 {
		if i > 0 {
			body += ","
		}
		body += `{"AliasName":"` + pairs[i] + `","TargetKeyId":"` + pairs[i+1] + `"}`
	}
	body += `]`
	if next != "" {
		body += `,"NextMarker":"` + next + `","Truncated":true`
	}
	return body + `}`
}

func TestKey(t *testing.T) {
	const props = `{"account":"123456789012","region":"us-east-1","aliasName":"alias/foo"}`
	f := newAWSFake(t)
	f.On("ListAliases", aliases("", "alias/foo", "1234abcd-12ab-34cd-56ef-123456789000"))
	f.wantValue(keyProvider{}, props, `{"keyId":"1234abcd-12ab-34cd-56ef-123456789000"}`)

	f.On("ListAliases", aliases("", "alias/bar", "key-0", "alias/foo", "key-1", "alias/fooBar", "key-2"))
	f.wantValue(keyProvider{}, props, `{"keyId":"key-1"}`)

	f.On("ListAliases", aliases("nextMarker", "alias/key1", "key-0", "alias/key2", "key-1", "alias/key3", "key-2"), aliases("", "alias/key4", "key-3", "alias/foo", "key-4", "alias/key5", "key-5"))
	f.wantValue(keyProvider{}, props, `{"keyId":"key-4"}`)
	if calls := f.CallsTo("ListAliases"); len(calls) != 4 || calls[3].Body != `{"Marker":"nextMarker"}` {
		t.Errorf("ListAliases calls = %+v", calls)
	}

	f.On("ListAliases", aliases(""))
	_, err := f.value(keyProvider{}, props)
	wantError(t, err, "KeyNotFound", "^Could not find any key with alias named alias/foo$")

	// A missing key gives the dummy value when the query ignores missing context.
	f.On("ListAliases", `{}`)
	f.wantValue(keyProvider{}, `{"account":"123456789012","region":"us-east-1","aliasName":"alias/foo","dummyValue":{"keyId":"1234abcd-12ab-34cd-56ef-1234567890ab"},"ignoreErrorOnMissingContext":true}`, `{"keyId":"1234abcd-12ab-34cd-56ef-1234567890ab"}`)
	if body := f.CallsTo("ListAliases")[len(f.CallsTo("ListAliases"))-1].Body; body != `{}` {
		t.Errorf("ListAliases request = %s, want no KeyId", body)
	}
	_, err = f.value(keyProvider{}, `{"aliasName":"alias/foo","dummyValue":{"keyId":"x"},"ignoreErrorOnMissingContext":false}`)
	wantError(t, err, "KeyNotFound", "")
	_, err = f.value(keyProvider{}, `{"aliasName":"alias/foo","dummyValue":{"other":"x"},"ignoreErrorOnMissingContext":true}`)
	wantError(t, err, "KeyNotFound", "")

	f.On("ListAliases", `{"Aliases":[{"AliasName":"alias/foo"}]}`)
	_, err = f.value(keyProvider{}, props)
	wantError(t, err, "KeyMissingTargetId", "^Could not find any key with alias named alias/foo$")
}

type endpointServicesXML struct {
	XMLName  xml.Name             `xml:"DescribeVpcEndpointServicesResponse"`
	Services []endpointServiceXML `xml:"serviceDetailSet>item"`
}

type endpointServiceXML struct {
	AZs []string `xml:"availabilityZoneSet>item"`
}

func TestEndpointServiceAZs(t *testing.T) {
	const props = `{"serviceName":"svc","account":"foo","region":"rgn"}`
	f := newAWSFake(t)
	f.On("DescribeVpcEndpointServices", awsfake.XMLBody(endpointServicesXML{}))
	f.wantValue(endpointServiceAZProvider{}, props, `[]`)

	f.On("DescribeVpcEndpointServices", awsfake.XMLBody(endpointServicesXML{Services: []endpointServiceXML{{AZs: []string{"us-east-1a"}}}}))
	f.wantValue(endpointServiceAZProvider{}, props, `["us-east-1a"]`)
	awsfake.WantParams(t, f.CallsTo("DescribeVpcEndpointServices")[1], map[string]string{"ServiceName.1": "svc"})

	// Unlike upstream, which gives no value, a service whose details hold no zones gives an empty list.
	f.On("DescribeVpcEndpointServices", awsfake.XMLBody(endpointServicesXML{Services: []endpointServiceXML{{}}}))
	f.wantValue(endpointServiceAZProvider{}, props, `[]`)
}
