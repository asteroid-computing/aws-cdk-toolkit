// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"encoding/json/v2"
	"encoding/xml"
	"errors"
	"net/http"
	"regexp"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests in this file and vpcs_test.go port upstream's ssm-parameters, availability-zones, amis, hosted-zones, vpcs and asymmetric-vpcs tests, against the AWS fake, and add tests of where this port differs.

// wantError checks that err is a provider error with code, whose message matches pattern.
func wantError(t *testing.T, err error, code, pattern string) {
	t.Helper()
	e, ok := errors.AsType[*cdkerr.Error](err)
	if !ok || e.Kind != cdkerr.KindContextProvider || e.Code != code || !regexp.MustCompile(pattern).MatchString(e.Msg) {
		t.Errorf("error = %#v, want a %s provider error matching %q", err, code, pattern)
	}
}

func TestBuiltin(t *testing.T) {
	b := Builtin()
	for _, name := range []cloudassembly.ContextProvider{
		cloudassembly.ContextProviderAMI, cloudassembly.ContextProviderAvailabilityZones, cloudassembly.ContextProviderHostedZone, cloudassembly.ContextProviderSSMParameter, cloudassembly.ContextProviderVPC,
		cloudassembly.ContextProviderEndpointServiceAvailabilityZones, cloudassembly.ContextProviderLoadBalancer, cloudassembly.ContextProviderLoadBalancerListener, cloudassembly.ContextProviderSecurityGroup, cloudassembly.ContextProviderKey, cloudassembly.ContextProviderCloudControlAPI,
	} {
		if b[name] == nil {
			t.Errorf("no provider for %s", name)
		}
	}
	if len(b) != 11 {
		t.Errorf("%d providers, want 11", len(b))
	}
}

// A provider sees the query in the app's member order, as JSON.stringify writes it, so that messages quoting it read as upstream's.
func TestQueryKeepsMemberOrder(t *testing.T) {
	var got string
	p := providerFunc(func(_ context.Context, q Query) (any, error) { got = string(q.Props); return "", nil })
	m := cloudassembly.MissingContext{Key: "k", Provider: testProvider, Props: []byte(`{"region": "us-east-1", "account": "1234", "n": 1.50, "lookupRoleArn": "arn:${AWS::Partition}:iam::1234:role/x"}`)}
	provide(t, Options{Providers: Registry{testProvider: p}, AWS: fakeAWS{}}, m)
	if want := `{"region":"us-east-1","account":"1234","n":1.5,"lookupRoleArn":"arn:aws:iam::1234:role/x"}`; got != want {
		t.Errorf("query = %s, want %s", got, want)
	}
}

// The dispatch hands a provider the query's lookup role, its ARN resolved, and without AWS access a provider's lookup fails.
func TestLookupRole(t *testing.T) {
	f := newAWSFake(t)
	f.On("GetParameter", `{"Parameter": {"Value": "bar"}}`)
	m := cloudassembly.MissingContext{Key: "k", Provider: cloudassembly.ContextProviderSSMParameter, Props: []byte(`{"account": "1234", "region": "us-east-1", "parameterName": "foo", "lookupRoleArn": "arn:${AWS::Partition}:iam::1234:role/lookup", "lookupRoleExternalId": "ext", "assumeRoleAdditionalOptions": {"Tags": []}}`)}
	io := iohelper.New(&toolkittest.Recorder{}, iohost.ActionSynth)
	updates, err := ProvideValues(t.Context(), io, []cloudassembly.MissingContext{m}, Options{Providers: Builtin(), AWS: f})
	if err != nil {
		t.Fatal(err)
	}
	if string(updates[0].Value) != `"bar"` {
		t.Errorf("value = %s", updates[0].Value)
	}
	if f.role.Arn != "arn:aws:iam::1234:role/lookup" || f.role.ExternalID != "ext" || string(f.role.AdditionalOptions) != `{"Tags": []}` {
		t.Errorf("role = %+v", f.role)
	}

	updates, err = ProvideValues(t.Context(), io, []cloudassembly.MissingContext{m}, Options{Providers: Builtin()})
	if err != nil {
		t.Fatal(err)
	}
	if msg, transient := errorFields(t, updates[0].Value); !transient || msg != "context lookups need AWS access, and none is configured" {
		t.Errorf("without AWS: value = %s", updates[0].Value)
	}
}

func TestSSM(t *testing.T) {
	f := newAWSFake(t)
	f.On("GetParameter", `{"Parameter": {"Value": "bar"}}`)
	f.wantValue(ssmProvider{}, `{"account": "1234", "region": "us-east-1", "parameterName": "foo"}`, `"bar"`)
	var req struct{ Name string }
	if err := json.Unmarshal([]byte(f.CallsTo("GetParameter")[0].Body), &req); err != nil || req.Name != "foo" {
		t.Errorf("request = %s", f.CallsTo("GetParameter")[0].Body)
	}

	f.OnError("GetParameter", http.StatusBadRequest, `{"__type": "ParameterNotFound", "message": "Parameter not found"}`)
	_, err := f.value(ssmProvider{}, `{"account": "1234", "region": "us-east-1", "parameterName": "foo"}`)
	wantError(t, err, "SsmParameterNotFound", "^SSM parameter not available in account 123456789012, region us-east-1: foo$")

	// A missing parameter gives the dummy value when the query ignores missing context.
	f.wantValue(ssmProvider{}, `{"account": "1234", "region": "us-east-1", "parameterName": "foo", "ignoreErrorOnMissingContext": true, "dummyValue": {"x": [1]}}`, `{"x": [1]}`)
	_, err = f.value(ssmProvider{}, `{"account": "1234", "region": "us-east-1", "parameterName": "foo", "ignoreErrorOnMissingContext": 0, "dummyValue": "d"}`)
	wantError(t, err, "SsmParameterNotFound", "")

	// Other errors are passed on.
	f.OnError("GetParameter", http.StatusBadRequest, `{"__type": "AccessDeniedException", "message": "denied"}`)
	if _, err := f.value(ssmProvider{}, `{"account": "1234", "region": "us-east-1", "parameterName": "foo"}`); err == nil || !regexp.MustCompile("denied").MatchString(err.Error()) {
		t.Errorf("access denied: error = %v", err)
	}

	_, err = f.value(ssmProvider{}, `{"account": "1234", "region": "us-east-1"}`)
	wantError(t, err, "MissingParameterName", "^parameterName must be provided")
}

type azsXML struct {
	XMLName xml.Name `xml:"DescribeAvailabilityZonesResponse"`
	Zones   []azXML  `xml:"availabilityZoneInfo>item"`
}

type azXML struct {
	ZoneName string `xml:"zoneName,omitempty"`
	State    string `xml:"zoneState"`
}

func TestAvailabilityZones(t *testing.T) {
	f := newAWSFake(t)
	f.On("DescribeAvailabilityZones", awsfake.XMLBody(azsXML{}))
	f.wantValue(azProvider{}, `{"account": "1234", "region": "asdf"}`, `[]`)

	f.On("DescribeAvailabilityZones", awsfake.XMLBody(azsXML{Zones: []azXML{{"us-east-1a", "available"}, {"us-east-1b", "impaired"}, {"", "available"}, {"us-east-1c", "available"}}}))
	f.wantValue(azProvider{}, `{"account": "1234", "region": "asdf"}`, `["us-east-1a", "us-east-1c"]`)
}

type imagesXML struct {
	XMLName   xml.Name   `xml:"DescribeImagesResponse"`
	Images    []imageXML `xml:"imagesSet>item"`
	NextToken string     `xml:"nextToken,omitempty"`
}

type imageXML struct {
	ImageID      string `xml:"imageId"`
	CreationDate string `xml:"creationDate,omitempty"`
}

func TestAMI(t *testing.T) {
	f := newAWSFake(t)
	f.On("DescribeImages", awsfake.XMLBody(imagesXML{Images: []imageXML{{ImageID: "ami-1234"}}}))
	f.wantValue(amiProvider{}, `{"account": "1234", "region": "asdf", "owners": ["some-owner"], "filters": {"some-filter": ["filtered"]}}`, `"ami-1234"`)
	awsfake.WantParams(t, f.CallsTo("DescribeImages")[0], map[string]string{"Owner.1": "some-owner", "Filter.1.Name": "some-filter", "Filter.1.Value.1": "filtered"})

	// The newest image wins, across pages.
	f.On("DescribeImages",
		awsfake.XMLBody(imagesXML{Images: []imageXML{{"ami-1234", "2016-06-22T08:39:59.000Z"}, {"ami-0000", ""}}, NextToken: "page2"}),
		awsfake.XMLBody(imagesXML{Images: []imageXML{{"ami-5678", "2019-06-22T08:39:59.000Z"}, {"ami-9999", "2017-01-01T00:00:00.000Z"}}}),
	)
	f.wantValue(amiProvider{}, `{"account": "1234", "region": "asdf", "filters": {}}`, `"ami-5678"`)

	f.On("DescribeImages", awsfake.XMLBody(imagesXML{}))
	_, err := f.value(amiProvider{}, `{"account": "1234", "region": "asdf", "filters": {}}`)
	wantError(t, err, "AmiNotFound", "^No AMI found that matched the search criteria$")
}

type zonesByNameXML struct {
	XMLName          xml.Name  `xml:"ListHostedZonesByNameResponse"`
	Zones            []zoneXML `xml:"HostedZones>HostedZone"`
	IsTruncated      bool      `xml:"IsTruncated"`
	NextDNSName      string    `xml:"NextDNSName,omitempty"`
	NextHostedZoneID string    `xml:"NextHostedZoneId,omitempty"`
	MaxItems         int       `xml:"MaxItems"`
}

type zoneXML struct {
	ID              string `xml:"Id"`
	Name            string `xml:"Name"`
	CallerReference string `xml:"CallerReference"`
	Private         *bool  `xml:"Config>PrivateZone,omitempty"`
}

type getZoneXML struct {
	XMLName xml.Name `xml:"GetHostedZoneResponse"`
	Zone    zoneXML  `xml:"HostedZone"`
	VPCs    []string `xml:"VPCs>VPC>VPCId"`
}

func zones(z ...zoneXML) string {
	return awsfake.XMLBody(zonesByNameXML{Zones: z, MaxItems: 100})
}

var yes = true

func TestHostedZone(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListHostedZonesByName", zones(zoneXML{"foo", "example.com.", "xyz", nil}))
	f.wantValue(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn"}`, `{"Id": "foo", "Name": "example.com."}`)
	awsfake.WantParams(t, f.CallsTo("ListHostedZonesByName")[0], map[string]string{"dnsname": "example.com"})

	private := zoneXML{"foo", "example.com.", "xyz", &yes}
	f.On("ListHostedZonesByName", zones(private))
	f.wantValue(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn", "privateZone": true}`, `{"Id": "foo", "Name": "example.com."}`)

	// A private zone in another VPC, or none, does not match.
	f.On("GetHostedZone", awsfake.XMLBody(getZoneXML{Zone: private}))
	_, err := f.value(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn", "privateZone": true, "vpcId": "vpc-bla"}`)
	wantError(t, err, "HostedZoneCountMismatch", `^Found zones: \[\] for dns:example.com, privateZone:true, vpcId:vpc-bla, but wanted exactly 1 zone$`)

	f.On("GetHostedZone", awsfake.XMLBody(getZoneXML{Zone: private, VPCs: []string{"vpc-bla"}}))
	f.wantValue(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn", "privateZone": true, "vpcId": "vpc-bla"}`, `{"Id": "foo", "Name": "example.com."}`)
	awsfake.WantParams(t, f.CallsTo("GetHostedZone")[1], map[string]string{"Id": "foo"})

	// A public query does not match a private zone, and the error names what was asked.
	f.On("ListHostedZonesByName", zones(private))
	_, err = f.value(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn"}`)
	wantError(t, err, "HostedZoneCountMismatch", `^Found zones: \[\] for dns:example.com, privateZone:undefined, vpcId:undefined, but wanted exactly 1 zone$`)

	_, err = f.value(hostedZoneProvider{}, `{"account": "1234", "region": "rgn"}`)
	wantError(t, err, "MissingDomainName", `^HostedZoneProvider requires domainName property to be set in \{"account": "1234", "region": "rgn"\}$`)
}

// Unlike upstream, the provider reads on while the next page still starts with the name.
func TestHostedZoneIgnoresCase(t *testing.T) {
	f := newAWSFake(t)
	f.On("ListHostedZonesByName", zones(zoneXML{"foo", "mixed.example.com.", "xyz", nil}))
	f.wantValue(hostedZoneProvider{}, `{"domainName": "Mixed.Example.COM", "account": "1234", "region": "rgn"}`, `{"Id": "foo", "Name": "mixed.example.com."}`)
	awsfake.WantParams(t, f.CallsTo("ListHostedZonesByName")[0], map[string]string{"dnsname": "mixed.example.com"})
}

func TestHostedZonePaging(t *testing.T) {
	f := newAWSFake(t)
	other := zoneXML{"other", "example.com.", "a", &yes}
	f.On("ListHostedZonesByName",
		awsfake.XMLBody(zonesByNameXML{Zones: []zoneXML{other}, IsTruncated: true, NextDNSName: "example.com.", NextHostedZoneID: "Z2", MaxItems: 1}),
		awsfake.XMLBody(zonesByNameXML{Zones: []zoneXML{{"wanted", "example.com.", "b", &yes}}, IsTruncated: true, NextDNSName: "example.org.", NextHostedZoneID: "Z3", MaxItems: 1}),
	)
	f.On("GetHostedZone", awsfake.XMLBody(getZoneXML{Zone: other, VPCs: []string{"vpc-other"}}), awsfake.XMLBody(getZoneXML{Zone: other, VPCs: []string{"vpc-wanted"}}))
	f.wantValue(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn", "privateZone": true, "vpcId": "vpc-wanted"}`, `{"Id": "wanted", "Name": "example.com."}`)
	calls := f.CallsTo("ListHostedZonesByName")
	if len(calls) != 2 {
		t.Fatalf("listed %d pages, want 2: the third starts with another name", len(calls))
	}
	awsfake.WantParams(t, calls[1], map[string]string{"dnsname": "example.com.", "hostedzoneid": "Z2"})
}

// The zone ID is returned as Route 53 gives it, with its /hostedzone/ prefix, and sent back without it, as the JavaScript SDK does.
func TestHostedZoneID(t *testing.T) {
	f := newAWSFake(t)
	zone := zoneXML{"/hostedzone/Z123", "example.com.", "xyz", &yes}
	f.On("ListHostedZonesByName", zones(zone))
	f.On("GetHostedZone", awsfake.XMLBody(getZoneXML{Zone: zone, VPCs: []string{"vpc-1"}}))
	f.wantValue(hostedZoneProvider{}, `{"domainName": "example.com", "account": "1234", "region": "rgn", "privateZone": true, "vpcId": "vpc-1"}`, `{"Id": "/hostedzone/Z123", "Name": "example.com."}`)
	awsfake.WantParams(t, f.CallsTo("GetHostedZone")[0], map[string]string{"Id": "Z123"})
}
