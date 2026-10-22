// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package contextprovider

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/jsonjs"
)

// Builtin returns the registry of every built-in provider aws-cdk-lib knows.
func Builtin() Registry {
	return Registry{
		cloudassembly.ContextProviderSecurityGroup:                    securityGroupProvider{},
		cloudassembly.ContextProviderLoadBalancer:                     loadBalancerProvider{},
		cloudassembly.ContextProviderLoadBalancerListener:             listenerProvider{},
		cloudassembly.ContextProviderKey:                              keyProvider{},
		cloudassembly.ContextProviderEndpointServiceAvailabilityZones: endpointServiceAZProvider{},
		cloudassembly.ContextProviderCloudControlAPI:                  ccAPIProvider{},
		cloudassembly.ContextProviderSSMParameter:                     ssmProvider{},
		cloudassembly.ContextProviderAvailabilityZones:                azProvider{},
		cloudassembly.ContextProviderVPC:                              vpcProvider{},
		cloudassembly.ContextProviderAMI:                              amiProvider{},
		cloudassembly.ContextProviderHostedZone:                       hostedZoneProvider{},
	}
}

// providerError returns the error a provider fails with: upstream's ContextProviderError.
func providerError(code, format string, args ...any) error {
	return &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: code, Msg: fmt.Sprintf(format, args...)}
}

// withMember returns the query with the named member set, as upstream's {...query, key: value} has it: an existing member keeps its place, and a new one goes last.
func withMember(q Query, key, value string) string {
	o, err := jsonjs.ParseObject(q.Props)
	if err != nil {
		return string(q.Props)
	}
	v, _ := json.Marshal(value)
	o.Set(key, v)
	b, err := o.Format(false)
	if err != nil {
		return string(q.Props)
	}
	compact := jsontext.Value(b)
	compact.Compact()
	return string(compact)
}

// decodeProps decodes a query's props into v.
func decodeProps(q Query, v any) error {
	if err := json.Unmarshal(q.Props, v); err != nil {
		return fmt.Errorf("decoding the query: %w", err)
	}
	return nil
}
