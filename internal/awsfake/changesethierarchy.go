// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// deleteNestedChangeSets deletes the change sets in cs's hierarchy, those its changes name by ChangeSetId, and theirs, at every depth, as CloudFormation's DeleteChangeSet deletes every change set of a hierarchy created with IncludeNestedStacks.
// The model doesn't create nested stacks' change sets itself; a test sets them up and names them in the root's changes.
func (m *CloudFormation) deleteNestedChangeSets(cs FakeChangeSet) {
	if !cs.IncludeNestedStacks {
		return
	}
	var walk func(cs FakeChangeSet)
	walk = func(cs FakeChangeSet) {
		for _, c := range cs.Changes {
			if c.ResourceChange == nil || aws.ToString(c.ResourceChange.ChangeSetId) == "" {
				continue
			}
			st, nested, err := m.resolveChangeSet(aws.ToString(c.ResourceChange.ChangeSetId), "")
			if err != nil {
				continue
			}
			child, id := *nested, nested.ID
			st.ChangeSets = slices.DeleteFunc(st.ChangeSets, func(c FakeChangeSet) bool { return c.ID == id })
			walk(child)
		}
	}
	walk(cs)
}
