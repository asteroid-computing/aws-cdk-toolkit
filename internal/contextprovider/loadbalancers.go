// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"context"
	"errors"
	"slices"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/aws/aws-sdk-go-v2/aws"
	elbv2 "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"
	"github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2/types"
)

// loadBalancerProvider finds the one load balancer with an ARN or tags: upstream's LoadBalancerContextProviderPlugin.
// A load balancer's dualstack-without-public-ipv4 address type is passed on, where upstream turns it into dualstack.
type loadBalancerProvider struct{}

// listenerProvider finds the one listener with an ARN, or of a load balancer with an ARN or tags, a port and a protocol: upstream's LoadBalancerListenerContextProviderPlugin.
//
// It differs from upstream in how it reports failures for a listener ARN, where upstream turns every error into a not-found and drops it.
// Only a listener that does not exist is ListenerNotFound, and only a load balancer that does not exist or is of another type is LoadBalancerForListenerNotFound, each with the error behind it as the cause.
// Any other error, such as throttling or access denied, is passed on.
type listenerProvider struct{}

type loadBalancerTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type loadBalancerQuery struct {
	LoadBalancerType string            `json:"loadBalancerType"`
	LoadBalancerArn  string            `json:"loadBalancerArn"`
	LoadBalancerTags []loadBalancerTag `json:"loadBalancerTags"`
	ListenerArn      string            `json:"listenerArn"`
	ListenerPort     int32             `json:"listenerPort"`
	ListenerProtocol string            `json:"listenerProtocol"`
}

func (loadBalancerProvider) Value(ctx context.Context, q Query) (any, error) {
	var props loadBalancerQuery
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	if props.LoadBalancerArn == "" && props.LoadBalancerTags == nil {
		return nil, providerError("MissingLoadBalancerFilter", "The load balancer lookup query must specify either `loadBalancerArn` or `loadBalancerTags`")
	}
	f, err := newLoadBalancerFinder(ctx, q, props)
	if err != nil {
		return nil, err
	}
	lb, err := f.loadBalancer(ctx)
	if err != nil {
		return nil, err
	}
	ipAddressType := types.IpAddressTypeDualstack
	if lb.IpAddressType == types.IpAddressTypeIpv4 || lb.IpAddressType == types.IpAddressTypeDualstackWithoutPublicIpv4 {
		ipAddressType = lb.IpAddressType
	}
	return struct {
		LoadBalancerArn                   string              `json:"loadBalancerArn"`
		LoadBalancerCanonicalHostedZoneID string              `json:"loadBalancerCanonicalHostedZoneId"`
		LoadBalancerDNSName               string              `json:"loadBalancerDnsName"`
		VpcID                             string              `json:"vpcId"`
		SecurityGroupIDs                  []string            `json:"securityGroupIds"`
		IPAddressType                     types.IpAddressType `json:"ipAddressType"`
	}{aws.ToString(lb.LoadBalancerArn), aws.ToString(lb.CanonicalHostedZoneId), aws.ToString(lb.DNSName), aws.ToString(lb.VpcId), securityGroups(lb), ipAddressType}, nil
}

func (listenerProvider) Value(ctx context.Context, q Query) (any, error) {
	var props loadBalancerQuery
	if err := decodeProps(q, &props); err != nil {
		return nil, err
	}
	if props.ListenerArn == "" && props.LoadBalancerArn == "" && props.LoadBalancerTags == nil {
		return nil, providerError("MissingListenerFilter", "The load balancer listener query must specify at least one of: `listenerArn`, `loadBalancerArn` or `loadBalancerTags`")
	}
	f, err := newLoadBalancerFinder(ctx, q, props)
	if err != nil {
		return nil, err
	}
	return f.findListener(ctx)
}

// loadBalancerFinder is upstream's LoadBalancerProvider: the lookup both providers share.
type loadBalancerFinder struct {
	client *elbv2.Client
	props  loadBalancerQuery

	// filter is the query as upstream quotes it in messages, with the listener's load balancer ARN set.
	filter string

	// listener is the listener the query names by ARN, if it does.
	listener *types.Listener
}

func newLoadBalancerFinder(ctx context.Context, q Query, props loadBalancerQuery) (*loadBalancerFinder, error) {
	cfg, err := q.Config(ctx)
	if err != nil {
		return nil, err
	}
	f := &loadBalancerFinder{client: elbv2.NewFromConfig(cfg), props: props, filter: string(q.Props)}
	if props.ListenerArn != "" {
		out, err := f.client.DescribeListeners(ctx, &elbv2.DescribeListenersInput{ListenerArns: []string{props.ListenerArn}})
		if _, notFound := errors.AsType[*types.ListenerNotFoundException](err); err != nil && !notFound {
			return nil, err
		}
		if err != nil || len(out.Listeners) == 0 {
			return nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "ListenerNotFound", Msg: "No load balancer listeners found matching arn " + props.ListenerArn, Err: err}
		}
		f.listener = &out.Listeners[0]
		if arn := aws.ToString(f.listener.LoadBalancerArn); arn != "" {
			f.props.LoadBalancerArn = arn
			f.filter = withMember(q, "loadBalancerArn", arn)
		}
	}
	return f, nil
}

func (f *loadBalancerFinder) loadBalancer(ctx context.Context) (types.LoadBalancer, error) {
	lbs, err := f.loadBalancers(ctx)
	if err != nil {
		return types.LoadBalancer{}, err
	}
	switch len(lbs) {
	case 0:
		return types.LoadBalancer{}, providerError("LoadBalancerNotFound", "No load balancers found matching %s", f.filter)
	case 1:
		return lbs[0], nil
	default:
		return types.LoadBalancer{}, providerError("MultipleLoadBalancersFound", "Multiple load balancers found matching %s - please provide more specific criteria", f.filter)
	}
}

type listenerContext struct {
	ListenerArn      string   `json:"listenerArn"`
	ListenerPort     int32    `json:"listenerPort"`
	SecurityGroupIDs []string `json:"securityGroupIds"`
}

func (f *loadBalancerFinder) findListener(ctx context.Context) (any, error) {
	if f.listener != nil {
		lb, err := f.loadBalancer(ctx)
		if err != nil {
			_, missing := errors.AsType[*types.LoadBalancerNotFoundException](err)
			if e, ok := errors.AsType[*cdkerr.Error](err); missing || ok && e.Code == "LoadBalancerNotFound" {
				return nil, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "LoadBalancerForListenerNotFound", Msg: "No associated load balancer found for listener arn " + f.props.ListenerArn, Err: err}
			}
			return nil, err
		}
		return listenerContext{aws.ToString(f.listener.ListenerArn), aws.ToInt32(f.listener.Port), securityGroups(lb)}, nil
	}

	lbs, err := f.loadBalancers(ctx)
	if err != nil {
		return nil, err
	}
	if len(lbs) == 0 {
		return nil, providerError("NoLoadBalancersForListener", "No associated load balancers found for load balancer listener query %s", f.filter)
	}
	var listeners []types.Listener
	for _, lb := range lbs {
		for p := elbv2.NewDescribeListenersPaginator(f.client, &elbv2.DescribeListenersInput{LoadBalancerArn: lb.LoadBalancerArn}); p.HasMorePages(); {
			page, err := p.NextPage(ctx)
			if err != nil {
				return nil, err
			}
			for _, l := range page.Listeners {
				if (f.props.ListenerPort == 0 || aws.ToInt32(l.Port) == f.props.ListenerPort) && (f.props.ListenerProtocol == "" || string(l.Protocol) == f.props.ListenerProtocol) {
					listeners = append(listeners, l)
				}
			}
		}
	}
	switch len(listeners) {
	case 0:
		return nil, providerError("ListenerNotFound", "No load balancer listeners found matching %s", f.filter)
	case 1:
	default:
		return nil, providerError("MultipleListenersFound", "Multiple load balancer listeners found matching %s - please provide more specific criteria", f.filter)
	}
	l := listeners[0]
	var sgs []string
	if i := slices.IndexFunc(lbs, func(lb types.LoadBalancer) bool {
		return aws.ToString(lb.LoadBalancerArn) == aws.ToString(l.LoadBalancerArn)
	}); i >= 0 {
		sgs = lbs[i].SecurityGroups
	}
	if sgs == nil {
		sgs = []string{}
	}
	return listenerContext{aws.ToString(l.ListenerArn), aws.ToInt32(l.Port), sgs}, nil
}

// loadBalancers returns the load balancers of the query's type, with its ARN and its tags.
func (f *loadBalancerFinder) loadBalancers(ctx context.Context) ([]types.LoadBalancer, error) {
	in := &elbv2.DescribeLoadBalancersInput{}
	if f.props.LoadBalancerArn != "" {
		in.LoadBalancerArns = []string{f.props.LoadBalancerArn}
	}
	var lbs []types.LoadBalancer
	for p := elbv2.NewDescribeLoadBalancersPaginator(f.client, in); p.HasMorePages(); {
		page, err := p.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, lb := range page.LoadBalancers {
			if string(lb.Type) == f.props.LoadBalancerType {
				lbs = append(lbs, lb)
			}
		}
	}
	if f.props.LoadBalancerTags == nil {
		return lbs, nil
	}

	// DescribeTags takes at most 20 ARNs; the result is in the order of the tag descriptions, as upstream's is.
	var arns []string
	for _, lb := range lbs {
		arns = append(arns, aws.ToString(lb.LoadBalancerArn))
	}
	var matched []types.LoadBalancer
	for chunk := range slices.Chunk(arns, 20) {
		out, err := f.client.DescribeTags(ctx, &elbv2.DescribeTagsInput{ResourceArns: chunk})
		if err != nil {
			return nil, err
		}
		for _, d := range out.TagDescriptions {
			if !hasAllTags(d.Tags, f.props.LoadBalancerTags) {
				continue
			}
			for _, lb := range lbs {
				if aws.ToString(lb.LoadBalancerArn) == aws.ToString(d.ResourceArn) {
					matched = append(matched, lb)
				}
			}
		}
	}
	return matched, nil
}

func hasAllTags(tags []types.Tag, want []loadBalancerTag) bool {
	for _, w := range want {
		if !slices.ContainsFunc(tags, func(t types.Tag) bool { return aws.ToString(t.Key) == w.Key && aws.ToString(t.Value) == w.Value }) {
			return false
		}
	}
	return true
}

func securityGroups(lb types.LoadBalancer) []string {
	if lb.SecurityGroups == nil {
		return []string{}
	}
	return lb.SecurityGroups
}
