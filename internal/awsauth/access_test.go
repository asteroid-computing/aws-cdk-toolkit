package awsauth

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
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
