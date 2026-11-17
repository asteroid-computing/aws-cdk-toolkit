// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake_test

import (
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

func TestDeleteChangeSetHierarchy(t *testing.T) {
	// nestedChange is a change of the nested stack logical ID, whose own change set is id.
	nestedChange := func(logicalID, id string) []types.Change {
		return []types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String(logicalID), ResourceType: aws.String("AWS::CloudFormation::Stack"), ChangeSetId: aws.String(id)}}}
	}
	setup := func(m *awsfake.CloudFormation, includeNested bool) {
		for _, s := range []string{"Root", "Child", "Grandchild"} {
			m.CreateStackSync(awsfake.StackSetup{Name: s})
		}
		grandchild := m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Grandchild", Name: "g", Changes: []types.Change{}})
		child := m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Child", Name: "c", Changes: nestedChange("Grandchild", grandchild), IncludeNestedStacks: true})
		m.CreateChangeSetSync(awsfake.ChangeSetSetup{StackName: "Root", Name: "r", Changes: nestedChange("Child", child), IncludeNestedStacks: includeNested})
	}
	count := func(m *awsfake.CloudFormation) int {
		n := 0
		for _, s := range m.Stacks() {
			n += len(s.ChangeSets)
		}
		return n
	}
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		setup(m, true)
		if _, err := cfn.DeleteChangeSet(t.Context(), &cloudformation.DeleteChangeSetInput{StackName: aws.String("Root"), ChangeSetName: aws.String("r")}); err != nil {
			t.Fatal(err)
		}
		if n := count(m); n != 0 {
			t.Errorf("%d change sets left, want the hierarchy deleted", n)
		}
	})
	run(t, func(t *testing.T, m *awsfake.CloudFormation, cfn *cloudformation.Client) {
		setup(m, false)
		if _, err := cfn.DeleteChangeSet(t.Context(), &cloudformation.DeleteChangeSetInput{StackName: aws.String("Root"), ChangeSetName: aws.String("r")}); err != nil {
			t.Fatal(err)
		}
		if n := count(m); n != 2 {
			t.Errorf("%d change sets left, want the nested ones kept without IncludeNestedStacks", n)
		}
	})
}
