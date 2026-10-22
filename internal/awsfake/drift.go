// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// driftDetection is a stack drift detection in the model.
type driftDetection struct {
	id               string
	stack            *FakeStack
	status           types.StackDriftDetectionStatus
	stackDriftStatus types.StackDriftStatus
	drifted          int32
	timestamp        time.Time
}

func (m *CloudFormation) detectStackDrift(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	d := &driftDetection{id: fmt.Sprintf("00000000-0000-4000-8000-%012d", m.newID()), stack: st, status: types.StackDriftDetectionStatusDetectionInProgress, timestamp: time.Now()}
	m.driftDetections = append(m.driftDetections, d)
	m.after(func() {
		found := slices.Clone(st.ResourceDrifts)
		d.stackDriftStatus = types.StackDriftStatusInSync
		for i := range found {
			rd := &found[i]
			if rd.StackId == nil {
				rd.StackId = aws.String(st.ID)
			}
			if rd.Timestamp == nil {
				rd.Timestamp = new(time.Now())
			}
			switch rd.StackResourceDriftStatus {
			case types.StackResourceDriftStatusModified, types.StackResourceDriftStatusDeleted:
				d.drifted++
				d.stackDriftStatus = types.StackDriftStatusDrifted
			case types.StackResourceDriftStatusUnknown:
				if d.stackDriftStatus != types.StackDriftStatusDrifted {
					d.stackDriftStatus = types.StackDriftStatusUnknown
				}
			}
		}
		st.detectedDrifts = found
		d.status = types.StackDriftDetectionStatusDetectionComplete
	})
	return &cloudformation.DetectStackDriftOutput{StackDriftDetectionId: aws.String(d.id)}, nil
}

func (m *CloudFormation) describeStackDriftDetectionStatus(r cfnRequest) (any, *cfnError) {
	id := r.Get("StackDriftDetectionId")
	i := slices.IndexFunc(m.driftDetections, func(d *driftDetection) bool { return d.id == id })
	if i < 0 {
		return nil, validationError("Drift detection with ID [%s] does not exist", id)
	}
	d := m.driftDetections[i]
	out := &cloudformation.DescribeStackDriftDetectionStatusOutput{
		StackId:               aws.String(d.stack.ID),
		StackDriftDetectionId: aws.String(d.id),
		DetectionStatus:       d.status,
		Timestamp:             new(d.timestamp),
	}
	if d.status == types.StackDriftDetectionStatusDetectionComplete {
		out.StackDriftStatus = d.stackDriftStatus
		out.DriftedStackResourceCount = aws.Int32(d.drifted)
	}
	return out, nil
}

func (m *CloudFormation) describeStackResourceDrifts(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	filter := r.list("StackResourceDriftStatusFilters")
	matching := []types.StackResourceDrift{}
	for _, rd := range st.detectedDrifts {
		if len(filter) == 0 || slices.Contains(filter, string(rd.StackResourceDriftStatus)) {
			matching = append(matching, rd)
		}
	}
	size := m.opts.PageSize
	if n, err := strconv.Atoi(r.Get("MaxResults")); err == nil && n > 0 {
		size = n
	}
	page, next := pageOf(matching, r.Get("NextToken"), size)
	return &cloudformation.DescribeStackResourceDriftsOutput{StackResourceDrifts: page, NextToken: optional(next)}, nil
}
