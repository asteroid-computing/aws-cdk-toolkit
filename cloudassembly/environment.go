// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cloudassembly

import (
	"fmt"
	"regexp"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// The account and region of an environment-agnostic stack, which deploys to whatever account and region the credentials give.
const (
	UnknownAccount = "unknown-account"
	UnknownRegion  = "unknown-region"
)

// Environment is an AWS account and region, as a stack artifact names it.
type Environment struct {
	// Name is the environment in the form aws://account/region.
	Name string

	Account string
	Region  string
}

// environmentPattern is upstream's, which is not anchored: it finds aws://account/region anywhere in the string.
// Upstream's comment calls the parser "not super strict to allow users to do some magical things"; accounts may hold "@", "." and "_".
var environmentPattern = regexp.MustCompile(`aws://([a-z0-9A-Z\-@._]+)/([a-z\-0-9]+)`)

// ParseEnvironment parses an environment in the form aws://account/region.
// It returns a [cdkerr.Error] of Kind [cdkerr.KindAssembly] if s is not one.
func ParseEnvironment(s string) (Environment, error) {
	m := environmentPattern.FindStringSubmatch(s)
	if m == nil {
		return Environment{}, &cdkerr.Error{Kind: cdkerr.KindAssembly, Msg: fmt.Sprintf("unable to parse environment specification %q: expected format aws://account/region", s)}
	}
	return Environment{Name: s, Account: m[1], Region: m[2]}, nil
}

// FormatEnvironment returns the environment of account and region in the form aws://account/region.
func FormatEnvironment(account, region string) string {
	return "aws://" + account + "/" + region
}

// MakeEnvironment returns the environment of account and region.
func MakeEnvironment(account, region string) Environment {
	return Environment{Name: FormatEnvironment(account, region), Account: account, Region: region}
}
