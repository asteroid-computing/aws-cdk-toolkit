package contextprovider

import (
	"encoding/xml"
	"net/http"
	"regexp"
	"testing"
)

// The tests in this file port upstream's load-balancers tests.

type loadBalancersXML struct {
	XMLName       xml.Name          `xml:"DescribeLoadBalancersResponse"`
	LoadBalancers []loadBalancerXML `xml:"DescribeLoadBalancersResult>LoadBalancers>member"`
}

type loadBalancerXML struct {
	Arn            string   `xml:"LoadBalancerArn"`
	Type           string   `xml:"Type"`
	SecurityGroups []string `xml:"SecurityGroups>member"`
	IPAddressType  string   `xml:"IpAddressType,omitempty"`
	DNSName        string   `xml:"DNSName,omitempty"`
	ZoneID         string   `xml:"CanonicalHostedZoneId,omitempty"`
	VpcID          string   `xml:"VpcId,omitempty"`
}

type tagDescriptionsXML struct {
	XMLName      xml.Name            `xml:"DescribeTagsResponse"`
	Descriptions []tagDescriptionXML `xml:"DescribeTagsResult>TagDescriptions>member"`
}

type tagDescriptionXML struct {
	Arn  string   `xml:"ResourceArn"`
	Tags []elbTag `xml:"Tags>member"`
}

type elbTag struct {
	Key   string `xml:"Key"`
	Value string `xml:"Value"`
}

type listenersXML struct {
	XMLName   xml.Name      `xml:"DescribeListenersResponse"`
	Listeners []listenerXML `xml:"DescribeListenersResult>Listeners>member"`
}

type listenerXML struct {
	Arn             string `xml:"ListenerArn"`
	LoadBalancerArn string `xml:"LoadBalancerArn"`
	Port            int    `xml:"Port"`
	Protocol        string `xml:"Protocol,omitempty"`
}

func lbs(l ...loadBalancerXML) string      { return xmlBody(loadBalancersXML{LoadBalancers: l}) }
func lbTags(d ...tagDescriptionXML) string { return xmlBody(tagDescriptionsXML{Descriptions: d}) }
func listeners(l ...listenerXML) string    { return xmlBody(listenersXML{Listeners: l}) }
func tagged(arn string) tagDescriptionXML  { return tagDescriptionXML{arn, []elbTag{{"some", "tag"}}} }
func alb(arn string, sgs ...string) loadBalancerXML {
	return loadBalancerXML{Arn: arn, Type: "application", SecurityGroups: sgs, IPAddressType: "ipv4", DNSName: "dns.example.com", ZoneID: "Z1234", VpcID: "vpc-1234"}
}

func wantMessage(t *testing.T, err error, code, msg string) {
	t.Helper()
	wantError(t, err, code, "^"+regexp.QuoteMeta(msg)+"$")
}

func TestLoadBalancer(t *testing.T) {
	f := newAWSFake(t)
	f.on("DescribeLoadBalancers", lbs())
	_, err := f.value(loadBalancerProvider{}, `{"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerArn":"arn:load-balancer1"}`)
	wantMessage(t, err, "LoadBalancerNotFound", `No load balancers found matching {"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerArn":"arn:load-balancer1"}`)

	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer1", "sg-1234"), alb("arn:load-balancer2", "sg-1234")))
	f.on("DescribeTags", lbTags(tagged("arn:load-balancer1"), tagged("arn:load-balancer2")))
	_, err = f.value(loadBalancerProvider{}, `{"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}]}`)
	wantMessage(t, err, "MultipleLoadBalancersFound", `Multiple load balancers found matching {"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}]} - please provide more specific criteria`)
	wantParams(t, f.callsTo("DescribeTags")[0], map[string]string{"ResourceArns.member.1": "arn:load-balancer1", "ResourceArns.member.2": "arn:load-balancer2"})

	// By ARN.
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer1", "sg-1234")))
	f.wantValue(loadBalancerProvider{}, `{"loadBalancerType":"application","loadBalancerArn":"arn:load-balancer1"}`, `{"loadBalancerArn":"arn:load-balancer1","loadBalancerCanonicalHostedZoneId":"Z1234","loadBalancerDnsName":"dns.example.com","vpcId":"vpc-1234","securityGroupIds":["sg-1234"],"ipAddressType":"ipv4"}`)
	calls := f.callsTo("DescribeLoadBalancers")
	wantParams(t, calls[len(calls)-1], map[string]string{"LoadBalancerArns.member.1": "arn:load-balancer1"})

	// By all the tags asked for, which may be a subset of a load balancer's.
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer1"), alb("arn:load-balancer2")))
	f.on("DescribeTags", lbTags(tagged("arn:load-balancer1"), tagDescriptionXML{"arn:load-balancer2", []elbTag{{"some", "tag"}, {"second", "tag2"}}}))
	f.wantValue(loadBalancerProvider{}, `{"loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"},{"key":"second","value":"tag2"}]}`, `{"loadBalancerArn":"arn:load-balancer2","loadBalancerCanonicalHostedZoneId":"Z1234","loadBalancerDnsName":"dns.example.com","vpcId":"vpc-1234","securityGroupIds":[],"ipAddressType":"ipv4"}`)
	f.wantValue(loadBalancerProvider{}, `{"loadBalancerType":"application","loadBalancerTags":[{"key":"second","value":"tag2"}]}`, `{"loadBalancerArn":"arn:load-balancer2","loadBalancerCanonicalHostedZoneId":"Z1234","loadBalancerDnsName":"dns.example.com","vpcId":"vpc-1234","securityGroupIds":[],"ipAddressType":"ipv4"}`)

	// By type.
	nlb := alb("arn:load-balancer1")
	nlb.Type = "network"
	f.on("DescribeLoadBalancers", lbs(nlb, alb("arn:load-balancer2")))
	f.on("DescribeTags", lbTags(tagged("arn:load-balancer2")))
	f.wantValue(loadBalancerProvider{}, `{"loadBalancerTags":[{"key":"some","value":"tag"}],"loadBalancerType":"application"}`, `{"loadBalancerArn":"arn:load-balancer2","loadBalancerCanonicalHostedZoneId":"Z1234","loadBalancerDnsName":"dns.example.com","vpcId":"vpc-1234","securityGroupIds":[],"ipAddressType":"ipv4"}`)

	_, err = f.value(loadBalancerProvider{}, `{"loadBalancerType":"application"}`)
	wantMessage(t, err, "MissingLoadBalancerFilter", "The load balancer lookup query must specify either `loadBalancerArn` or `loadBalancerTags`")
}

// Unlike upstream, which turns every type but ipv4 into dualstack, dualstack-without-public-ipv4 is passed on.
func TestLoadBalancerIPAddressType(t *testing.T) {
	for _, tt := range []struct{ got, want string }{{"ipv4", "ipv4"}, {"dualstack", "dualstack"}, {"dualstack-without-public-ipv4", "dualstack-without-public-ipv4"}, {"", "dualstack"}} {
		f := newAWSFake(t)
		lb := alb("arn:lb")
		lb.IPAddressType = tt.got
		f.on("DescribeLoadBalancers", lbs(lb))
		f.wantValue(loadBalancerProvider{}, `{"loadBalancerType":"application","loadBalancerArn":"arn:lb"}`, `{"loadBalancerArn":"arn:lb","loadBalancerCanonicalHostedZoneId":"Z1234","loadBalancerDnsName":"dns.example.com","vpcId":"vpc-1234","securityGroupIds":[],"ipAddressType":"`+tt.want+`"}`)
	}
}

func TestListener(t *testing.T) {
	f := newAWSFake(t)
	f.on("DescribeLoadBalancers", lbs())
	_, err := f.value(listenerProvider{}, `{"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}]}`)
	wantMessage(t, err, "NoLoadBalancersForListener", `No associated load balancers found for load balancer listener query {"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}]}`)

	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer")))
	f.on("DescribeListeners", listeners(listenerXML{"arn:listener", "arn:load-balancer", 80, "HTTP"}))
	_, err = f.value(listenerProvider{}, `{"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerArn":"arn:load-balancer","listenerPort":443,"listenerProtocol":"HTTPS"}`)
	wantMessage(t, err, "ListenerNotFound", `No load balancer listeners found matching {"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerArn":"arn:load-balancer","listenerPort":443,"listenerProtocol":"HTTPS"}`)

	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer"), alb("arn:load-balancer2")))
	f.on("DescribeTags", lbTags(tagged("arn:load-balancer"), tagged("arn:load-balancer2")))
	f.on("DescribeListeners", listeners(listenerXML{"arn:listener", "arn:load-balancer", 80, "HTTP"}), listeners(listenerXML{"arn:listener2", "arn:load-balancer2", 80, "HTTP"}))
	_, err = f.value(listenerProvider{}, `{"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}],"listenerPort":80,"listenerProtocol":"HTTP"}`)
	wantMessage(t, err, "MultipleListenersFound", `Multiple load balancer listeners found matching {"account":"1234","region":"us-east-1","loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}],"listenerPort":80,"listenerProtocol":"HTTP"} - please provide more specific criteria`)

	_, err = f.value(listenerProvider{}, `{"loadBalancerType":"application"}`)
	wantMessage(t, err, "MissingListenerFilter", "The load balancer listener query must specify at least one of: `listenerArn`, `loadBalancerArn` or `loadBalancerTags`")
}

func TestListenerByArn(t *testing.T) {
	f := newAWSFake(t)
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer-arn", "sg-1234", "sg-2345")))
	f.on("DescribeListeners", listeners(listenerXML{Arn: "arn:listener-arn", LoadBalancerArn: "arn:load-balancer-arn", Port: 999}))
	f.wantValue(listenerProvider{}, `{"loadBalancerType":"application","listenerArn":"arn:listener-arn"}`, `{"listenerArn":"arn:listener-arn","listenerPort":999,"securityGroupIds":["sg-1234","sg-2345"]}`)
	wantParams(t, f.callsTo("DescribeLoadBalancers")[0], map[string]string{"LoadBalancerArns.member.1": "arn:load-balancer-arn"})
	wantParams(t, f.callsTo("DescribeListeners")[0], map[string]string{"ListenerArns.member.1": "arn:listener-arn"})

	// A load balancer of another type is not found.
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer-arn")))
	_, err := f.value(listenerProvider{}, `{"loadBalancerType":"network","listenerArn":"arn:listener-arn"}`)
	wantMessage(t, err, "LoadBalancerForListenerNotFound", "No associated load balancer found for listener arn arn:listener-arn")
}

// Unlike upstream, only a listener or load balancer that does not exist is reported as not found, with the error as its cause; other errors are passed on.
func TestListenerArnErrors(t *testing.T) {
	f := newAWSFake(t)
	f.onError("DescribeListeners", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>ListenerNotFound</Code><Message>One or more listeners not found</Message></Error></ErrorResponse>`)
	_, err := f.value(listenerProvider{}, `{"loadBalancerType":"application","listenerArn":"arn:nope"}`)
	wantMessage(t, err, "ListenerNotFound", "No load balancer listeners found matching arn arn:nope")
	if err == nil || !regexp.MustCompile("One or more listeners not found").MatchString(err.Error()) {
		t.Errorf("error = %v, want the cause kept", err)
	}

	throttled := `<ErrorResponse><Error><Type>Sender</Type><Code>Throttling</Code><Message>Rate exceeded</Message></Error></ErrorResponse>`
	f.onError("DescribeListeners", http.StatusBadRequest, throttled)
	_, err = f.value(listenerProvider{}, `{"loadBalancerType":"application","listenerArn":"arn:x"}`)
	if err == nil || regexp.MustCompile("ListenerNotFound|No load balancer listeners").MatchString(err.Error()) || !regexp.MustCompile("Rate exceeded").MatchString(err.Error()) {
		t.Errorf("throttled listener lookup: error = %v, want the SDK error", err)
	}

	// The same for the listener's load balancer.
	f.on("DescribeListeners", listeners(listenerXML{Arn: "arn:listener", LoadBalancerArn: "arn:gone", Port: 80}))
	f.onError("DescribeLoadBalancers", http.StatusBadRequest, `<ErrorResponse><Error><Type>Sender</Type><Code>LoadBalancerNotFound</Code><Message>One or more load balancers not found</Message></Error></ErrorResponse>`)
	_, err = f.value(listenerProvider{}, `{"loadBalancerType":"application","listenerArn":"arn:listener"}`)
	wantMessage(t, err, "LoadBalancerForListenerNotFound", "No associated load balancer found for listener arn arn:listener")
	if err == nil || !regexp.MustCompile("One or more load balancers not found").MatchString(err.Error()) {
		t.Errorf("error = %v, want the cause kept", err)
	}
	f.onError("DescribeLoadBalancers", http.StatusBadRequest, throttled)
	_, err = f.value(listenerProvider{}, `{"loadBalancerType":"application","listenerArn":"arn:listener"}`)
	if err == nil || regexp.MustCompile("No associated load balancer").MatchString(err.Error()) || !regexp.MustCompile("Rate exceeded").MatchString(err.Error()) {
		t.Errorf("throttled load balancer lookup: error = %v, want the SDK error", err)
	}
}

func TestListenerByLoadBalancer(t *testing.T) {
	f := newAWSFake(t)
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer-arn1", "sg-1234")))
	f.on("DescribeListeners", listeners(listenerXML{Arn: "arn:listener-arn1", LoadBalancerArn: "arn:load-balancer-arn1", Port: 80}))
	f.wantValue(listenerProvider{}, `{"loadBalancerType":"application","loadBalancerArn":"arn:load-balancer-arn1"}`, `{"listenerArn":"arn:listener-arn1","listenerPort":80,"securityGroupIds":["sg-1234"]}`)
	wantParams(t, f.callsTo("DescribeLoadBalancers")[0], map[string]string{"LoadBalancerArns.member.1": "arn:load-balancer-arn1"})
	wantParams(t, f.callsTo("DescribeListeners")[0], map[string]string{"LoadBalancerArn": "arn:load-balancer-arn1"})

	// By tags and port.
	f = newAWSFake(t)
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer-arn1", "sg-1234", "sg-2345"), alb("arn:load-balancer-arn2", "sg-3456", "sg-4567")))
	f.on("DescribeTags", lbTags(tagDescriptionXML{Arn: "arn:load-balancer-arn1"}, tagged("arn:load-balancer-arn2")))
	f.on("DescribeListeners", listeners(listenerXML{Arn: "arn:listener-arn1", LoadBalancerArn: "arn:load-balancer-arn2", Port: 80}, listenerXML{Arn: "arn:listener-arn2", LoadBalancerArn: "arn:load-balancer-arn2", Port: 999}))
	f.wantValue(listenerProvider{}, `{"loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}],"listenerPort":999}`, `{"listenerArn":"arn:listener-arn2","listenerPort":999,"securityGroupIds":["sg-3456","sg-4567"]}`)
	wantParams(t, f.callsTo("DescribeLoadBalancers")[0], map[string]string{"LoadBalancerArns.member.1": ""})
	wantParams(t, f.callsTo("DescribeListeners")[0], map[string]string{"LoadBalancerArn": "arn:load-balancer-arn2"})

	// By port and protocol, across load balancers.
	f = newAWSFake(t)
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer1", "sg-1234"), alb("arn:load-balancer2", "sg-2345")))
	f.on("DescribeTags", lbTags(tagged("arn:load-balancer1"), tagged("arn:load-balancer2")))
	f.on("DescribeListeners",
		listeners(listenerXML{"arn:listener-arn1", "arn:load-balancer1", 80, "HTTP"}, listenerXML{"arn:listener-arn3", "arn:load-balancer1", 443, "HTTPS"}, listenerXML{"arn:listener-arn4", "arn:load-balancer1", 999, "TCP"}),
		listeners(listenerXML{"arn:listener-arn5", "arn:load-balancer2", 80, "HTTP"}, listenerXML{"arn:listener-arn6", "arn:load-balancer2", 443, "TCP"}),
	)
	f.wantValue(listenerProvider{}, `{"loadBalancerType":"application","loadBalancerTags":[{"key":"some","value":"tag"}],"listenerProtocol":"TCP","listenerPort":443}`, `{"listenerArn":"arn:listener-arn6","listenerPort":443,"securityGroupIds":["sg-2345"]}`)

	// By the load balancer's type.
	f = newAWSFake(t)
	nlb := alb("arn:load-balancer-arn2")
	nlb.Type = "network"
	f.on("DescribeLoadBalancers", lbs(alb("arn:load-balancer-arn1"), nlb))
	f.on("DescribeTags", lbTags(tagged("arn:load-balancer-arn2")))
	f.on("DescribeListeners", listeners(listenerXML{Arn: "arn:listener-arn2", LoadBalancerArn: "arn:load-balancer-arn2", Port: 443}))
	f.wantValue(listenerProvider{}, `{"loadBalancerType":"network","loadBalancerTags":[{"key":"some","value":"tag"}],"listenerPort":443}`, `{"listenerArn":"arn:listener-arn2","listenerPort":443,"securityGroupIds":[]}`)
	wantParams(t, f.callsTo("DescribeListeners")[0], map[string]string{"LoadBalancerArn": "arn:load-balancer-arn2"})
}
