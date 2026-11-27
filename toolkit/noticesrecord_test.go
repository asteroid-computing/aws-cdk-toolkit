// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// toolkitStackAt gives the fake a toolkit stack whose BootstrapVersion is version.
func toolkitStackAt(m *awsfake.CloudFormation, version string) {
	m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{
		{OutputKey: aws.String("BucketName"), OutputValue: aws.String("BUCKET_NAME")},
		{OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("BUCKET_ENDPOINT")},
		{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(version)},
	}})
}

// wantBootstrapNoticeFor checks that notices shows the bootstrap notice once, naming the environment.
func wantBootstrapNoticeFor(t *testing.T, n *Notices, r *toolkittest.Recorder, environment string) {
	t.Helper()
	display(t, n, NoticesDisplayOptions{})
	if got := r.WithCode(iohost.ToolkitI0101.ID); len(got) != 1 || !strings.Contains(got[0].Text, environment) {
		t.Errorf("notices shown = %+v, want the bootstrap notice naming %s", got, environment)
	}
}

// After a deployment reads an environment's bootstrap version, a notice about that version matches, whether the environment's bootstrap stack passes the check or is outdated.
func TestDeployRecordsBootstrapVersion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		required int
		wantErr  bool
	}{
		{"a bootstrap stack that passes the check", 20, false},
		{"an outdated bootstrap stack, whose check fails", 99, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newDeployEnv(t)
			toolkitStackAt(e.m, "21")
			r := &toolkittest.Recorder{}
			e.tk.notices = refreshed(t, r, "1.0.0", nil, basicBootstrapNotice)
			dir := writeAssembly(t, handStack{id: "boop", resources: handles("Handle"), props: map[string]any{"requiresBootstrapStackVersion": tc.required}})
			if _, err := e.deploy(t, inDir(dir), DeployOptions{}); (err != nil) != tc.wantErr {
				t.Fatalf("Deploy() = %v, want an error: %v", err, tc.wantErr)
			}
			wantBootstrapNoticeFor(t, e.tk.notices, r, "aws://11111/eu-west-3")
		})
	}
}

// The registry that records is the one every action builds, so that publishing assets records the version it reads too.
func TestPublishAssetsRecordsBootstrapVersion(t *testing.T) {
	e := newPublishEnv(t)
	toolkitStackAt(e.m, "21")
	r := &toolkittest.Recorder{}
	e.tk.notices = refreshed(t, r, "1.0.0", nil, basicBootstrapNotice)
	if _, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{}); err != nil {
		t.Fatal(err)
	}
	wantBootstrapNoticeFor(t, e.tk.notices, r, "aws://11111/eu-west-3")
}

// Each other action that checks a bootstrap version records it, because each builds its registry with the toolkit's.
func TestActionsRecordBootstrapVersion(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(t *testing.T, n *Notices)
	}{
		{"rollback", func(t *testing.T, n *Notices) {
			e := newDeployEnv(t)
			e.tk.notices = n
			e.paused("Stack1", "UPDATE_FAILED")
			e.paused("Stack2", "UPDATE_FAILED")
			if _, err := e.rollback(t, "two-empty-stacks", RollbackOptions{Stacks: all()}); err != nil {
				t.Fatal(err)
			}
		}},
		{"orphan", func(t *testing.T, n *Notices) {
			e := newOrphanEnv(t, orphanDeployed)
			e.tk.notices = n
			toolkitStackAt(e.m, "21")
			dir := orphanAssembly(t, map[string]any{"requiresBootstrapStackVersion": 6})
			if _, err := e.orphan(t, dir, OrphanOptions{ConstructPaths: []string{"TestStack/MyTable"}}); err != nil {
				t.Fatal(err)
			}
		}},
		{"validate", func(t *testing.T, n *Notices) {
			e := newDeployEnv(t)
			e.tk.notices = n
			if _, err := e.validate(t, fixture("stack-with-bucket"), ValidateOptions{}); err != nil {
				t.Fatal(err)
			}
		}},
		{"diff", func(t *testing.T, n *Notices) {
			e := newDiffEnv(t)
			e.tk.notices = n
			e.mustDiff(t, fixture("stack-with-bucket"), DiffOptions{Stacks: all()})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &toolkittest.Recorder{}
			n := refreshed(t, r, "1.0.0", nil, basicBootstrapNotice)
			tc.run(t, n)
			wantBootstrapNoticeFor(t, n, r, "aws://")
		})
	}
}

// A toolkit without notices still checks the bootstrap version.
func TestDeployWithoutNoticesChecksBootstrapVersion(t *testing.T) {
	e := newDeployEnv(t)
	toolkitStackAt(e.m, "21")
	dir := writeAssembly(t, handStack{id: "boop", resources: handles("Handle"), props: map[string]any{"requiresBootstrapStackVersion": 99}})
	if _, err := e.deploy(t, inDir(dir), DeployOptions{}); err == nil || !strings.Contains(err.Error(), "requires bootstrap stack version '99', found '21'") {
		t.Errorf("Deploy() = %v, want the outdated bootstrap stack", err)
	}
}
