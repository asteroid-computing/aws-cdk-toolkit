// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cdkerr_test

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
)

// sentinels lists every sentinel with an error it must match.
var sentinels = []struct {
	name     string
	sentinel error
	match    *cdkerr.Error
}{
	{"ErrAuthentication", cdkerr.ErrAuthentication, &cdkerr.Error{Kind: cdkerr.KindAuthentication, Code: "NoCredentials", Msg: "no credentials"}},
	{"ErrAborted", cdkerr.ErrAborted, &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "DeployAborted", Msg: "deployment cancelled"}},
	{"ErrLock", cdkerr.ErrLock, &cdkerr.Error{Kind: cdkerr.KindLock, Code: "LockHeld", Msg: "cdk.out is locked"}},
	{"ErrBootstrap", cdkerr.ErrBootstrap, &cdkerr.Error{Kind: cdkerr.KindBootstrap, Code: "BootstrapStackNotFound", Msg: "not bootstrapped"}},
	{"ErrAssembly", cdkerr.ErrAssembly, &cdkerr.Error{Kind: cdkerr.KindAssembly, Code: "AssemblyError", Msg: "synthesis failed"}},
	{"ErrDeployment", cdkerr.ErrDeployment, &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", Msg: "deployment failed", DeploymentCode: "StackDeployFailed"}},
	{"ErrContextProvider", cdkerr.ErrContextProvider, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "SsmParameterNotFound", Msg: "no such parameter"}},
	{"ErrNoResultsFound", cdkerr.ErrNoResultsFound, &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: cdkerr.CodeNoResultsFound, Msg: "no matching VPC"}},
	{"ErrContextLookupsDisabled", cdkerr.ErrContextLookupsDisabled, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: cdkerr.CodeContextLookupsDisabled, Msg: "context lookups are disabled"}},
	{"ErrAssemblyVersionMismatch", cdkerr.ErrAssemblyVersionMismatch, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: cdkerr.CodeAssemblyVersionMismatch, Msg: "cloud assembly schema version mismatch"}},
}

func TestSentinelsMatchTheirOwnErrors(t *testing.T) {
	for _, tt := range sentinels {
		t.Run(tt.name, func(t *testing.T) {
			if !errors.Is(tt.match, tt.sentinel) {
				t.Errorf("errors.Is(%#v, %s) = false, want true", tt.match, tt.name)
			}
			wrapped := fmt.Errorf("deploying MyStack: %w", tt.match)
			if !errors.Is(wrapped, tt.sentinel) {
				t.Errorf("errors.Is(wrapped %#v, %s) = false, want true", tt.match, tt.name)
			}
		})
	}
}

// TestSentinelsMatchOnlyTheirOwnErrors checks every sentinel against every other sentinel's matching error.
// The only expected overlap is that ErrContextProvider, which names a Kind, also matches the NoResultsFound error of that Kind.
func TestSentinelsMatchOnlyTheirOwnErrors(t *testing.T) {
	for _, s := range sentinels {
		for _, other := range sentinels {
			if s.name == other.name {
				continue
			}
			want := s.name == "ErrContextProvider" && other.name == "ErrNoResultsFound"
			if got := errors.Is(other.match, s.sentinel); got != want {
				t.Errorf("errors.Is(%s's error, %s) = %v, want %v", other.name, s.name, got, want)
			}
		}
	}
}

func TestCodeQualifiedSentinelsNeedTheCode(t *testing.T) {
	otherLookupFailure := &cdkerr.Error{Kind: cdkerr.KindContextProvider, Code: "TooManyMatches", Msg: "more than one VPC matched"}
	if errors.Is(otherLookupFailure, cdkerr.ErrNoResultsFound) {
		t.Error("a context provider error with another code matched ErrNoResultsFound")
	}
	if !errors.Is(otherLookupFailure, cdkerr.ErrContextProvider) {
		t.Error("a context provider error did not match ErrContextProvider")
	}

	plainToolkit := &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "NoStacksInApp", Msg: "this app contains no stacks"}
	if errors.Is(plainToolkit, cdkerr.ErrContextLookupsDisabled) {
		t.Error("a toolkit error with another code matched ErrContextLookupsDisabled")
	}
}

func TestIsIgnoresOtherErrorTypes(t *testing.T) {
	err := &cdkerr.Error{Kind: cdkerr.KindAborted, Code: "DeployAborted", Msg: "deployment cancelled"}
	if errors.Is(err, io.EOF) {
		t.Error("errors.Is(*Error without a cause, io.EOF) = true, want false")
	}
	if errors.Is(io.EOF, cdkerr.ErrAborted) {
		t.Error("errors.Is(io.EOF, ErrAborted) = true, want false")
	}
}

func TestAsReachesTheDetails(t *testing.T) {
	env := &cdkerr.Environment{Account: "123456789012", Region: "eu-west-2"}
	err := fmt.Errorf("deploying MyStack: %w", &cdkerr.Error{Kind: cdkerr.KindBootstrap, Code: "BootstrapStackNotFound", Msg: "environment is not bootstrapped", Environment: env})

	var e *cdkerr.Error
	if !errors.As(err, &e) {
		t.Fatal("errors.As did not find the *cdkerr.Error")
	}
	if e.Code != "BootstrapStackNotFound" {
		t.Errorf("Code = %q, want %q", e.Code, "BootstrapStackNotFound")
	}
	if e.Environment != env {
		t.Errorf("Environment = %+v, want %+v", e.Environment, env)
	}
}

func TestUnwrapExposesTheCause(t *testing.T) {
	err := &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "SettingsReadOnly", Msg: "cannot write settings", Err: io.ErrUnexpectedEOF}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Error("errors.Is(err, cause) = false, want true")
	}
	if got := errors.Unwrap(err); got != io.ErrUnexpectedEOF {
		t.Errorf("errors.Unwrap(err) = %v, want %v", got, io.ErrUnexpectedEOF)
	}
}

func TestErrorMessage(t *testing.T) {
	cause := errors.New("access denied")
	tests := []struct {
		name string
		err  *cdkerr.Error
		want string
	}{
		{"message only", &cdkerr.Error{Msg: "deployment cancelled"}, "deployment cancelled"},
		{"message and cause", &cdkerr.Error{Msg: "cannot read bootstrap stack", Err: cause}, "cannot read bootstrap stack: access denied"},
		{"cause only", &cdkerr.Error{Err: cause}, "access denied"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}
