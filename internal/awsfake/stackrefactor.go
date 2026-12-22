// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"fmt"
	"slices"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// stackRefactor is a stack refactor in the model.
type stackRefactor struct {
	id          string
	definitions []types.StackDefinition
	mappings    []types.ResourceMapping
	stacks      []*FakeStack            // the stack of each definition, once the creation has found them
	templates   []*cfntemplate.Object   // the template each stack will have
	failure     *stackRefactorExecution // what its execution fails with; nil when it succeeds

	status                types.StackRefactorStatus
	statusReason          string
	executionStatus       types.StackRefactorExecutionStatus
	executionStatusReason string
}

type stackRefactorExecution struct {
	status types.StackRefactorExecutionStatus
	reason string
}

// FailNextStackRefactorExecution makes the execution of the next stack refactor created end in status, such as EXECUTE_FAILED, with reason, leaving its stacks UPDATE_ROLLBACK_COMPLETE with what they had.
func (m *CloudFormation) FailNextStackRefactorExecution(status types.StackRefactorExecutionStatus, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextRefactorFailure = &stackRefactorExecution{status, reason}
}

func (m *CloudFormation) createStackRefactor(r cfnRequest) (any, *cfnError) {
	rf := &stackRefactor{
		id:              fmt.Sprintf("00000000-0000-4000-8000-%012d", m.newID()),
		definitions:     r.stackDefinitions(),
		mappings:        r.resourceMappings(),
		failure:         m.nextRefactorFailure,
		status:          types.StackRefactorStatusCreateInProgress,
		executionStatus: types.StackRefactorExecutionStatusUnavailable,
	}
	if len(rf.definitions) == 0 {
		return nil, validationError("StackDefinitions must not be empty")
	}
	m.nextRefactorFailure = nil
	m.stackRefactors = append(m.stackRefactors, rf)
	m.after(func() {
		if reason := m.planStackRefactor(rf); reason != "" {
			rf.status, rf.statusReason = types.StackRefactorStatusCreateFailed, reason
			return
		}
		rf.status, rf.executionStatus = types.StackRefactorStatusCreateComplete, types.StackRefactorExecutionStatusAvailable
	})
	return &cloudformation.CreateStackRefactorOutput{StackRefactorId: aws.String(rf.id)}, nil
}

// planStackRefactor finds the stacks of rf and the template each will have, and returns why CloudFormation would refuse the refactor, or "".
func (m *CloudFormation) planStackRefactor(rf *stackRefactor) string {
	for _, d := range rf.definitions {
		st := m.stackByNameOrID(aws.ToString(d.StackName))
		if st == nil {
			return fmt.Sprintf("Stack %s does not exist", aws.ToString(d.StackName))
		}
		if err := requireStable(st); err != nil {
			return err.message
		}
		rf.stacks = append(rf.stacks, st)
	}
	// moved is each stack's resources with the mappings applied, a moved one as its source's template has it.
	moved := make([]*cfntemplate.Object, len(rf.stacks))
	for i, st := range rf.stacks {
		moved[i] = &cfntemplate.Object{}
		for _, id := range templateResources(st.Template).Keys() {
			if !slices.ContainsFunc(rf.mappings, func(rm types.ResourceMapping) bool { return m.isLocation(rm.Source, st, id) }) {
				moved[i].Set(id, field(templateResources(st.Template), id))
			}
		}
	}
	for _, rm := range rf.mappings {
		from, to := m.stackByNameOrID(aws.ToString(rm.Source.StackName)), slices.Index(rf.stacks, m.stackByNameOrID(aws.ToString(rm.Destination.StackName)))
		if !slices.Contains(rf.stacks, from) || to < 0 {
			return "A resource mapping names a stack that has no stack definition"
		}
		id := aws.ToString(rm.Source.LogicalResourceId)
		resource, ok := templateResources(from.Template).Get(id)
		if !ok {
			return fmt.Sprintf("Resource %s does not exist in stack %s", id, from.Name)
		}
		moved[to].Set(aws.ToString(rm.Destination.LogicalResourceId), resource)
	}
	for i, d := range rf.definitions {
		name := rf.stacks[i].Name
		if moved[i].Len() == 0 {
			return fmt.Sprintf("Stack %s would have no resources", name)
		}
		tpl := withResources(rf.stacks[i].Template, moved[i])
		if d.TemplateBody != nil {
			var err *cfnError
			if tpl, err = parseTemplate(*d.TemplateBody); err != nil {
				return err.message
			}
			resources := templateResources(tpl)
			for _, id := range resources.Keys() {
				if _, ok := moved[i].Get(id); !ok || resourceType(resources, id) != resourceType(moved[i], id) {
					return fmt.Sprintf("Stack Refactor does not support creating resources: %s in stack %s", id, name)
				}
			}
			for _, id := range moved[i].Keys() {
				if _, ok := resources.Get(id); !ok {
					return fmt.Sprintf("Stack Refactor does not support deleting resources: %s in stack %s", id, name)
				}
			}
		}
		rf.templates = append(rf.templates, tpl)
	}
	return ""
}

// isLocation reports whether l is the resource id of st.
func (m *CloudFormation) isLocation(l *types.ResourceLocation, st *FakeStack, id string) bool {
	return m.stackByNameOrID(aws.ToString(l.StackName)) == st && aws.ToString(l.LogicalResourceId) == id
}

// withResources returns a copy of tpl whose resources are resources.
func withResources(tpl, resources *cfntemplate.Object) *cfntemplate.Object {
	out := &cfntemplate.Object{}
	for _, k := range tpl.Keys() {
		out.Set(k, field(tpl, k))
	}
	out.Set("Resources", resources)
	return out
}

func (m *CloudFormation) executeStackRefactor(r cfnRequest) (any, *cfnError) {
	rf, err := m.stackRefactor(r.Get("StackRefactorId"))
	if err != nil {
		return nil, err
	}
	if rf.executionStatus != types.StackRefactorExecutionStatusAvailable {
		return nil, validationError("Stack refactor %s can't be executed in its execution status %s", rf.id, rf.executionStatus)
	}
	op := m.operationID()
	rf.executionStatus = types.StackRefactorExecutionStatusExecuteInProgress
	for _, st := range rf.stacks {
		m.transition(st, "UPDATE_IN_PROGRESS", "", op)
	}
	settle := func(status string) {
		m.after(func() {
			for _, st := range rf.stacks {
				m.transition(st, status, "", op)
			}
		})
	}
	m.after(func() {
		if f := rf.failure; f != nil {
			rf.executionStatus, rf.executionStatusReason = f.status, f.reason
			settle("UPDATE_ROLLBACK_COMPLETE")
			return
		}
		m.moveResources(rf)
		rf.executionStatus = types.StackRefactorExecutionStatusExecuteComplete
		settle("UPDATE_COMPLETE")
	})
	return nil, nil
}

// moveResources gives each stack of rf its new template, and each moved resource, with the physical ID it has, to the stack it moved to.
func (m *CloudFormation) moveResources(rf *stackRefactor) {
	physical := make([]string, len(rf.mappings))
	for i, rm := range rf.mappings {
		st := m.stackByNameOrID(aws.ToString(rm.Source.StackName))
		id := aws.ToString(rm.Source.LogicalResourceId)
		physical[i] = st.PhysicalIDs[id]
		delete(st.PhysicalIDs, id)
	}
	for i, rm := range rf.mappings {
		st := m.stackByNameOrID(aws.ToString(rm.Destination.StackName))
		if st.PhysicalIDs == nil {
			st.PhysicalIDs = map[string]string{}
		}
		st.PhysicalIDs[aws.ToString(rm.Destination.LogicalResourceId)] = physical[i]
	}
	for i, st := range rf.stacks {
		// The resources gone from the old template moved, so none is retained or deleted, as completing the deployment from it would have them.
		from := withResources(st.Template, &cfntemplate.Object{})
		st.Template = rf.templates[i]
		m.completeDeployment(st, from, st.Template)
	}
}

func (m *CloudFormation) describeStackRefactor(r cfnRequest) (any, *cfnError) {
	rf, err := m.stackRefactor(r.Get("StackRefactorId"))
	if err != nil {
		return nil, err
	}
	out := &cloudformation.DescribeStackRefactorOutput{
		StackRefactorId:       aws.String(rf.id),
		Status:                rf.status,
		StatusReason:          optional(rf.statusReason),
		ExecutionStatus:       rf.executionStatus,
		ExecutionStatusReason: optional(rf.executionStatusReason),
	}
	for _, st := range rf.stacks {
		out.StackIds = append(out.StackIds, st.ID)
	}
	return out, nil
}

func (m *CloudFormation) stackRefactor(id string) (*stackRefactor, *cfnError) {
	for _, rf := range m.stackRefactors {
		if rf.id == id {
			return rf, nil
		}
	}
	return nil, &cfnError{"StackRefactorNotFoundException", fmt.Sprintf("Stack refactor [%s] does not exist", id)}
}

// stackDefinitions decodes the StackDefinitions parameter.
func (r cfnRequest) stackDefinitions() []types.StackDefinition {
	var out []types.StackDefinition
	for i := 1; r.Has(fmt.Sprintf("StackDefinitions.member.%d.StackName", i)); i++ {
		p := fmt.Sprintf("StackDefinitions.member.%d.", i)
		out = append(out, types.StackDefinition{StackName: r.optional(p + "StackName"), TemplateBody: r.optional(p + "TemplateBody"), TemplateURL: r.optional(p + "TemplateURL")})
	}
	return out
}

// resourceMappings decodes the ResourceMappings parameter.
func (r cfnRequest) resourceMappings() []types.ResourceMapping {
	location := func(p string) *types.ResourceLocation {
		return &types.ResourceLocation{StackName: r.optional(p + "StackName"), LogicalResourceId: r.optional(p + "LogicalResourceId")}
	}
	var out []types.ResourceMapping
	for i := 1; r.Has(fmt.Sprintf("ResourceMappings.member.%d.Source.StackName", i)); i++ {
		p := fmt.Sprintf("ResourceMappings.member.%d.", i)
		out = append(out, types.ResourceMapping{Source: location(p + "Source."), Destination: location(p + "Destination.")})
	}
	return out
}
