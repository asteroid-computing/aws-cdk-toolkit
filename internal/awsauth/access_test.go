// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package awsauth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

// versionsFunc is a fake [BootstrapVersions].
type versionsFunc func(t Target, parameter string) (int, error)

func (f versionsFunc) VersionFromSSMParameter(_ context.Context, t Target, parameter string) (int, error) {
	return f(t, parameter)
}

func newAccess(t *testing.T, versions BootstrapVersions) (*Access, *Provider) {
	t.Helper()
	p, _ := newProvider(t, Options{})
	io, _ := newHelper()
	return NewAccess(p, io, versions), p
}

// stack returns a stack artifact in account 88888 whose deploy role and lookup role are those given, with placeholders.
func stack(deployRole string, lookupRole *cloudassembly.BootstrapRole) *cloudassembly.Stack {
	return &cloudassembly.Stack{DisplayName: "Stack", Environment: cloudassembly.MakeEnvironment("88888", "eu-west-1"), AssumeRoleARN: deployRole, LookupRole: lookupRole}
}

func TestAccessForStack(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	f.RegisterRole("88888", "arn:aws:iam::88888:role/deploy-eu-west-1", "11111")
	a, _ := newAccess(t, nil)
	s := stack("arn:${AWS::Partition}:iam::${AWS::AccountId}:role/deploy-${AWS::Region}", nil)

	tgt, err := a.ForStack(t.Context(), s, ForWriting)
	if err != nil {
		t.Fatal(err)
	}
	if !tgt.AssumedRole || tgt.FallbackCredentials || tgt.Environment != s.Environment || accountOf(t, tgt.Config) != "88888" {
		t.Errorf("target = %+v", tgt)
	}
	if r := f.AssumedRoles(); len(r) != 1 || r[0].RoleARN != "arn:aws:iam::88888:role/deploy-eu-west-1" {
		t.Errorf("assumed roles = %+v", r)
	}

	// The access is cached per environment, mode and role.
	if _, err := a.ForStack(t.Context(), s, ForWriting); err != nil {
		t.Fatal(err)
	}
	if len(f.AssumedRoles()) != 1 {
		t.Errorf("assumed the role %d times, want once", len(f.AssumedRoles()))
	}
	a.ForStack(t.Context(), s, ForReading)
	if len(f.AssumedRoles()) != 2 {
		t.Errorf("assumed the role %d times, want again for another mode", len(f.AssumedRoles()))
	}
}

func TestAccessShared(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	a, _ := newAccess(t, nil)
	s := stack("arn:aws:role", nil)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := a.ForStack(t.Context(), s, ForWriting); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(f.AssumedRoles()) != 1 {
		t.Errorf("assumed the role %d times, want once", len(f.AssumedRoles()))
	}
}

func TestAccessFallback(t *testing.T) {
	assumeRoleFake(t, "88888")
	a, _ := newAccess(t, nil)
	tgt, err := a.ForStack(t.Context(), stack("arn:aws:role", nil), ForWriting)
	if err != nil {
		t.Fatal(err)
	}
	if tgt.AssumedRole || !tgt.FallbackCredentials {
		t.Errorf("target = %+v, want fallback credentials", tgt)
	}
}

func TestAccessFailureNotCached(t *testing.T) {
	f := assumeRoleFake(t, "00000")
	a, _ := newAccess(t, nil)
	s := stack("arn:aws:iam::88888:role/later", nil)
	if _, err := a.ForStack(t.Context(), s, ForWriting); err == nil {
		t.Fatal("assumed a role that doesn't exist")
	}
	f.RegisterRole("88888", "arn:aws:iam::88888:role/later", "00000")
	if _, err := a.ForStack(t.Context(), s, ForWriting); err != nil {
		t.Errorf("after the role exists: %v", err)
	}
}

func TestAccessForLookup(t *testing.T) {
	assumeRoleFake(t, "11111")
	role := &cloudassembly.BootstrapRole{ARN: "arn:aws:role", RequiresBootstrapStackVersion: 8, BootstrapStackVersionSSMParameter: "/cdk-bootstrap/hnb659fds/version"}
	var asked string
	version := 8
	a, _ := newAccess(t, versionsFunc(func(tgt Target, parameter string) (int, error) {
		asked = parameter
		if accountOf(t, tgt.Config) != "88888" {
			t.Errorf("the version was read in account %s", accountOf(t, tgt.Config))
		}
		return version, nil
	}))
	if tgt, err := a.ForLookup(t.Context(), stack("", role)); err != nil || !tgt.AssumedRole || asked != "/cdk-bootstrap/hnb659fds/version" {
		t.Errorf("ForLookup() = %+v, %v; asked for %q", tgt, err, asked)
	}

	version = 7
	a, _ = newAccess(t, versionsFunc(func(Target, string) (int, error) { return version, nil }))
	_, err := a.ForLookup(t.Context(), stack("", role))
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "InsufficientBootstrapStackVersion" || e.Msg != "Bootstrap stack version '8' is required, found version '7'. To get rid of this error, please upgrade to bootstrap version >= 8" {
		t.Errorf("old bootstrap stack: error = %v", err)
	}
}

func TestAccessForLookupFallback(t *testing.T) {
	assumeRoleFake(t, "88888")
	p, _ := newProvider(t, Options{})
	io, rec := newHelper()
	a := NewAccess(p, io, versionsFunc(func(Target, string) (int, error) {
		t.Error("the bootstrap version was read without the lookup role")
		return 0, nil
	}))
	role := &cloudassembly.BootstrapRole{ARN: "arn:${AWS::Partition}:role", RequiresBootstrapStackVersion: 8, BootstrapStackVersionSSMParameter: "/p"}
	tgt, err := a.ForLookup(t.Context(), stack("", role))
	if err != nil || !tgt.FallbackCredentials {
		t.Fatalf("ForLookup() = %+v, %v", tgt, err)
	}
	if w := warnings(rec); len(w) != 1 || w[0] != "Lookup role arn:aws:role was not assumed. Proceeding with default credentials." {
		t.Errorf("warnings = %q", w)
	}
}

func TestAccessForLookupWithoutRole(t *testing.T) {
	assumeRoleFake(t, "88888")
	a, _ := newAccess(t, nil)
	tgt, err := a.ForLookup(t.Context(), stack("", nil))
	if err != nil || tgt.AssumedRole || tgt.FallbackCredentials || accountOf(t, tgt.Config) != "88888" {
		t.Errorf("ForLookup() = %+v, %v, want the default credentials", tgt, err)
	}
}

// bestEffortStack returns a stack in account 88888 whose lookup role is arn:aws:role, which needs bootstrap version 8, and whose deploy role is arn:aws:iam::88888:role/deploy.
func bestEffortStack() *cloudassembly.Stack {
	return stack("arn:aws:iam::88888:role/deploy", &cloudassembly.BootstrapRole{ARN: "arn:aws:role", RequiresBootstrapStackVersion: 8, BootstrapStackVersionSSMParameter: "/p"})
}

func TestAccessForLookupBestEffort(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	f.RegisterRole("88888", "arn:aws:iam::88888:role/deploy", "11111")
	p, _ := newProvider(t, Options{})
	io, rec := newHelper()
	a := NewAccess(p, io, versionsFunc(func(Target, string) (int, error) { return 8, nil }))
	tgt, err := a.ForLookupBestEffort(t.Context(), bestEffortStack())
	if err != nil || !tgt.AssumedRole || accountOf(t, tgt.Config) != "88888" {
		t.Fatalf("ForLookupBestEffort() = %+v, %v", tgt, err)
	}
	if r := f.AssumedRoles(); len(r) != 1 || r[0].RoleARN != "arn:aws:role" {
		t.Errorf("assumed roles = %+v, want the lookup role alone", r)
	}
	if w := warnings(rec); len(w) != 0 {
		t.Errorf("warnings = %q, want none", w)
	}
}

func TestAccessForLookupBestEffortFallback(t *testing.T) {
	for _, tt := range []struct {
		name    string
		setup   func(f *awsfake.Server)
		version int
		want    string
	}{
		{
			name:    "a bootstrap stack too old for the lookup role",
			version: 7,
			want:    "Bootstrap stack version '8' is required, found version '7'. To get rid of this error, please upgrade to bootstrap version >= 8",
		},
		{
			name:    "a lookup role that can't be assumed",
			setup:   func(f *awsfake.Server) { f.RegisterRole("88888", "arn:aws:role", "33333") },
			version: 8,
			want:    "Could not assume role in target account using current credentials (which are for account 11111) Identity from account: 11111 not allowed to assume arn:aws:role, must be one of: 33333 . Please make sure that this role exists in the account. If it doesn't exist, (re)-bootstrap the environment with the right '--trust', using the latest version of the CDK CLI.\nIdentity from account: 11111 not allowed to assume arn:aws:role, must be one of: 33333",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := assumeRoleFake(t, "11111")
			f.RegisterRole("88888", "arn:aws:iam::88888:role/deploy", "11111")
			if tt.setup != nil {
				tt.setup(f)
			}
			p, _ := newProvider(t, Options{})
			io, rec := newHelper()
			a := NewAccess(p, io, versionsFunc(func(Target, string) (int, error) { return tt.version, nil }))
			tgt, err := a.ForLookupBestEffort(t.Context(), bestEffortStack())
			if err != nil || !tgt.AssumedRole || accountOf(t, tgt.Config) != "88888" {
				t.Fatalf("ForLookupBestEffort() = %+v, %v", tgt, err)
			}
			if r := f.AssumedRoles(); len(r) == 0 || r[len(r)-1].RoleARN != "arn:aws:iam::88888:role/deploy" {
				t.Errorf("assumed roles = %+v, want the deploy role last", r)
			}
			// The fallback is the access for reading, so the cached access serves a later read.
			n := len(f.AssumedRoles())
			if _, err := a.ForStack(t.Context(), bestEffortStack(), ForReading); err != nil || len(f.AssumedRoles()) != n {
				t.Errorf("ForStack(ForReading) after the fallback: %v, assumed %d more roles, want the fallback's access", err, len(f.AssumedRoles())-n)
			}
			if w := warnings(rec); len(w) != 1 || w[0] != tt.want {
				t.Errorf("warnings = %q, want %q", w, tt.want)
			}
		})
	}
}

func TestFormatErrorMessage(t *testing.T) {
	cause := errors.New("the cause")
	for _, tt := range []struct {
		err  error
		want string
	}{
		{cause, "the cause"},
		{&cdkerr.Error{Msg: "the message"}, "the message"},
		{&cdkerr.Error{Msg: "outer", Err: &cdkerr.Error{Msg: "inner", Err: cause}}, "outer\ninner\nthe cause"},
		{&cdkerr.Error{Err: cause}, "the cause"},
	} {
		if got := formatErrorMessage(tt.err); got != tt.want {
			t.Errorf("formatErrorMessage(%#v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func TestAccessForLookupBestEffortFallbackFails(t *testing.T) {
	assumeRoleFake(t, "11111")
	p, _ := newProvider(t, Options{})
	io, rec := newHelper()
	a := NewAccess(p, io, versionsFunc(func(Target, string) (int, error) { return 7, nil }))
	_, err := a.ForLookupBestEffort(t.Context(), bestEffortStack())
	if e, ok := errors.AsType[*cdkerr.Error](err); !ok || e.Code != "AssumeRoleFailed" || !strings.Contains(e.Msg, "role/deploy") {
		t.Errorf("error = %v, want the deploy role's AssumeRoleFailed", err)
	}
	if w := warnings(rec); len(w) != 1 {
		t.Errorf("warnings = %q, want the lookup role's failure alone", w)
	}
}

func TestAccessForLookupBestEffortCancelled(t *testing.T) {
	f := assumeRoleFake(t, "11111")
	f.RegisterRole("88888", "arn:aws:iam::88888:role/deploy", "11111")
	p, _ := newProvider(t, Options{})
	io, rec := newHelper()
	a := NewAccess(p, io, versionsFunc(func(Target, string) (int, error) { return 8, nil }))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := a.ForLookupBestEffort(ctx, bestEffortStack())
	if err == nil {
		t.Error("ForLookupBestEffort() succeeded with a cancelled context")
	}
	if w := warnings(rec); len(w) != 0 {
		t.Errorf("warnings = %q, want none", w)
	}
	if r := f.AssumedRoles(); len(r) != 0 {
		t.Errorf("assumed roles = %+v, want none", r)
	}
}
