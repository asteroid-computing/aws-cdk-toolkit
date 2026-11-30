// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohost

import (
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
)

// RequireApproval is which deployments a person must approve: upstream's RequireApproval, the CDK CLI's --require-approval, whose default is [RequireApprovalBroadening].
// The toolkit asks CDK_TOOLKIT_I5060 before every deployment with changes, whatever the policy, as upstream's does; a host applies a policy with [NeedsApproval].
type RequireApproval string

// The policies the CDK CLI offers.
const (
	// RequireApprovalNever approves every deployment without asking.
	RequireApprovalNever RequireApproval = "never"
	// RequireApprovalAnyChange asks about every deployment it is asked to approve.
	RequireApprovalAnyChange RequireApproval = "any-change"
	// RequireApprovalBroadening asks about a deployment that broadens permissions.
	RequireApprovalBroadening RequireApproval = "broadening"
	// RequireApprovalDestructive asks about a deployment that replaces, deletes or orphans an existing resource.
	RequireApprovalDestructive RequireApproval = "destructive"
)

// NeedsApproval reports whether a host must put req to a person under policy, rather than answer yes itself: the CDK CLI's rule, its skipApprovalStep inverted.
//
// Only CDK_TOOLKIT_I5060 can be approved without asking: under [RequireApprovalNever] always; under [RequireApprovalBroadening] when its PermissionChangeType is none or non-broadening; and under [RequireApprovalDestructive] when it has no DestructiveChanges.
// Every other request needs approval, as does CDK_TOOLKIT_I5060 under [RequireApprovalAnyChange] or a policy that isn't one of the four.
// A CDK_TOOLKIT_I5060 whose payload isn't a [DeployConfirmationRequest] has no permission change and no destructive changes, as upstream reads a missing one, so it needs approval under [RequireApprovalBroadening] and not under [RequireApprovalDestructive].
func NeedsApproval(policy RequireApproval, req Request) bool {
	if !ToolkitI5060.Is(req.Message) {
		return true
	}
	data, _ := ToolkitI5060.Data(req.Message)
	switch policy {
	case RequireApprovalNever:
		return false
	case RequireApprovalBroadening:
		return data.PermissionChangeType != cfndiff.PermissionChangeNone && data.PermissionChangeType != cfndiff.PermissionChangeNonBroadening
	case RequireApprovalDestructive:
		return len(data.DestructiveChanges) > 0
	}
	return true
}
