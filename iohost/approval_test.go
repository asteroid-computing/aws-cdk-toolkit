// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package iohost

import (
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
)

func TestNeedsApproval(t *testing.T) {
	deploy := func(change cfndiff.PermissionChange, destructive bool) Request {
		p := DeployConfirmationRequest{PermissionChangeType: change}
		if destructive {
			p.DestructiveChanges = []DestructiveChange{{StackName: "Stack1", LogicalID: "Bucket", Impact: cfndiff.WillReplace}}
		}
		return ToolkitI5060.Req("Do you wish to deploy these changes?", p)
	}
	requests := []struct {
		name string
		req  Request
	}{
		{"no permission change", deploy(cfndiff.PermissionChangeNone, false)},
		{"non-broadening", deploy(cfndiff.PermissionChangeNonBroadening, false)},
		{"broadening", deploy(cfndiff.PermissionChangeBroadening, false)},
		{"destructive", deploy(cfndiff.PermissionChangeNone, true)},
		{"broadening and destructive", deploy(cfndiff.PermissionChangeBroadening, true)},
		{"I5060 without its payload", Request{Message: Message{Code: ToolkitI5060.ID}, Default: true}},
		{"not I5060", ToolkitI5050.Req("Perform a deployment with rollback enabled", ConfirmationRequest{})},
	}
	// want[policy] lists the answer for each request, in the order above.
	want := map[RequireApproval][]bool{
		RequireApprovalNever:       {false, false, false, false, false, false, true},
		RequireApprovalAnyChange:   {true, true, true, true, true, true, true},
		RequireApprovalBroadening:  {false, false, true, false, true, true, true},
		RequireApprovalDestructive: {false, false, false, true, true, false, true},
		"":                         {true, true, true, true, true, true, true},
		"sometimes":                {true, true, true, true, true, true, true},
	}
	for policy, answers := range want {
		for i, r := range requests {
			if got := NeedsApproval(policy, r.req); got != answers[i] {
				t.Errorf("NeedsApproval(%q, %s) = %t, want %t", policy, r.name, got, answers[i])
			}
		}
	}
}
