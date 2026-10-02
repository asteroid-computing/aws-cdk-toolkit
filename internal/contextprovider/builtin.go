package contextprovider

import (
	"encoding/json/v2"
	"fmt"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
)

// Builtin returns the registry of the providers this module ports: SSM parameters, availability zones, VPCs, AMIs and hosted zones.
// The other providers aws-cdk-lib knows are not ported yet, and fail the synthesis as unrecognized.
func Builtin() Registry {
	return Registry{
		cloudassembly.ContextProviderSSMParameter:      ssmProvider{},
		cloudassembly.ContextProviderAvailabilityZones: azProvider{},
		cloudassembly.ContextProviderVPC:               vpcProvider{},
		cloudassembly.ContextProviderAMI:               amiProvider{},
		cloudassembly.ContextProviderHostedZone:        hostedZoneProvider{},
	}
}

// providerError returns the error a provider fails with: upstream's ContextProviderError.
func providerError(code, format string, args ...any) error {
	return &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: code, Msg: fmt.Sprintf(format, args...)}
}

// decodeProps decodes a query's props into v.
func decodeProps(q Query, v any) error {
	if err := json.Unmarshal(q.Props, v); err != nil {
		return fmt.Errorf("decoding the query: %w", err)
	}
	return nil
}
