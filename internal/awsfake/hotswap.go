// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"
)

// What hotswap deployments read and call besides the CloudFormation model's stacks (M.1): the CloudFormation registry's schemas and the region's exports, which the model answers, and Cloud Control's resource requests, which [CloudControl] models.

// SetResourceSchema makes DescribeType answer for the resource type typeName with schema, the type's registry schema as JSON.
// DescribeType of a type with no schema set fails with TypeNotFoundException.
func (m *CloudFormation) SetResourceSchema(typeName, schema string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.schemas == nil {
		m.schemas = map[string]string{}
	}
	m.schemas[typeName] = schema
}

// serveHotswap answers DescribeType and ListExports.
//
//   - DescribeType: the schema [CloudFormation.SetResourceSchema] set for TypeName, with Type RESOURCE, else TypeNotFoundException.
//   - ListExports: the outputs with an ExportName of every stack but deleted ones, in the order the stacks were created, a page at a time, each with its stack's ID.
func (m *CloudFormation) serveHotswap(op string, r cfnRequest) (any, *cfnError) {
	switch op {
	case "DescribeType":
		name := r.Get("TypeName")
		schema, ok := m.schemas[name]
		if !ok {
			return nil, &cfnError{"TypeNotFoundException", fmt.Sprintf("The type '%s' cannot be found.", name)}
		}
		return &cloudformation.DescribeTypeOutput{Type: types.RegistryTypeResource, TypeName: aws.String(name), Schema: aws.String(schema)}, nil
	case "ListExports":
		var exports []types.Export
		for _, st := range m.stacks {
			if st.Status == "DELETE_COMPLETE" {
				continue
			}
			for _, o := range st.Outputs {
				if aws.ToString(o.ExportName) != "" {
					exports = append(exports, types.Export{ExportingStackId: aws.String(st.ID), Name: o.ExportName, Value: o.OutputValue})
				}
			}
		}
		page, next := pageOf(exports, r.Get("NextToken"), m.opts.PageSize)
		return &cloudformation.ListExportsOutput{Exports: page, NextToken: optional(next)}, nil
	}
	return nil, validationError("the CloudFormation model doesn't answer %s", op)
}

// CloudControl is a model of Cloud Control's resource requests, for tests that hotswap through it (M.1-D6).
//
//   - UpdateResource records the request and answers with a progress event IN_PROGRESS and a new request token; after the model's delay, 20 ms by default, on the clock of the goroutine that made the call, the request is SUCCESS, or FAILED with the error code and status message [CloudControl.FailNextUpdate] set.
//   - GetResourceRequestStatus answers with the request's progress event, or fails with RequestTokenNotFoundException.
//   - GetResource answers with the properties [CloudControl.SetResource] set for the type and identifier, or fails with ResourceNotFoundException.
//
// Every progress event has the request's type name, identifier and token, and the operation UPDATE.
// The model doesn't apply patches; tests read the requests from the server's calls.
// Responses set with [Server.On] still win over the model.
type CloudControl struct {
	f     *Server
	delay time.Duration

	mu        sync.Mutex
	requests  map[string]*progressEvent
	resources map[string]string
	failures  []progressEvent
	nextID    int
}

// progressEvent is a Cloud Control progress event as the JSON protocol writes it, with its time in seconds since the epoch.
type progressEvent struct {
	TypeName        string  `json:"TypeName,omitempty"`
	Identifier      string  `json:"Identifier,omitempty"`
	RequestToken    string  `json:"RequestToken,omitempty"`
	Operation       string  `json:"Operation,omitempty"`
	OperationStatus string  `json:"OperationStatus,omitempty"`
	EventTime       float64 `json:"EventTime,omitzero"`
	ErrorCode       string  `json:"ErrorCode,omitempty"`
	StatusMessage   string  `json:"StatusMessage,omitempty"`
}

// NewCloudControl returns a model whose asynchronous steps take delay, or 20 ms when it is zero, answering f's calls to UpdateResource, GetResourceRequestStatus and GetResource.
func NewCloudControl(f *Server, delay time.Duration) *CloudControl {
	if delay == 0 {
		delay = 20 * time.Millisecond
	}
	m := &CloudControl{f: f, delay: delay, requests: map[string]*progressEvent{}, resources: map[string]string{}}
	for _, op := range []string{"UpdateResource", "GetResourceRequestStatus", "GetResource"} {
		f.Handle(op, m.Serve)
	}
	return m
}

// SetResource makes GetResource answer for the resource of type typeName and identifier with properties, its model as JSON.
func (m *CloudControl) SetResource(typeName, identifier, properties string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resources[typeName+"|"+identifier] = properties
}

// FailNextUpdate makes the next UpdateResource request, after those already set to fail, end FAILED with errorCode and statusMessage.
func (m *CloudControl) FailNextUpdate(errorCode, statusMessage string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.failures = append(m.failures, progressEvent{OperationStatus: "FAILED", ErrorCode: errorCode, StatusMessage: statusMessage})
}

// Serve answers a call to one of the operations the model covers.
func (m *CloudControl) Serve(c Call) Response {
	m.mu.Lock()
	defer m.mu.Unlock()
	var in struct {
		TypeName, Identifier, RequestToken string
	}
	if err := json.Unmarshal([]byte(c.Body), &in); err != nil {
		return ccError("ValidationException", err.Error())
	}
	switch c.Op {
	case "UpdateResource":
		m.nextID++
		ev := &progressEvent{TypeName: in.TypeName, Identifier: in.Identifier, RequestToken: fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID), Operation: "UPDATE", OperationStatus: "IN_PROGRESS", EventTime: float64(time.Now().Unix())}
		m.requests[ev.RequestToken] = ev
		outcome := progressEvent{OperationStatus: "SUCCESS"}
		if len(m.failures) > 0 {
			outcome, m.failures = m.failures[0], m.failures[1:]
		}
		answer := *ev
		time.AfterFunc(m.delay, func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			ev.OperationStatus, ev.ErrorCode, ev.StatusMessage, ev.EventTime = outcome.OperationStatus, outcome.ErrorCode, outcome.StatusMessage, float64(time.Now().Unix())
		})
		return ccResult(map[string]any{"ProgressEvent": answer})
	case "GetResourceRequestStatus":
		ev, ok := m.requests[in.RequestToken]
		if !ok {
			return ccError("RequestTokenNotFoundException", fmt.Sprintf("Request with token %s was not found", in.RequestToken))
		}
		return ccResult(map[string]any{"ProgressEvent": *ev})
	case "GetResource":
		props, ok := m.resources[in.TypeName+"|"+in.Identifier]
		if !ok {
			return ccError("ResourceNotFoundException", fmt.Sprintf("Resource of type '%s' with identifier '%s' was not found.", in.TypeName, in.Identifier))
		}
		return ccResult(map[string]any{"TypeName": in.TypeName, "ResourceDescription": map[string]string{"Identifier": in.Identifier, "Properties": props}})
	}
	return ccError("ValidationException", "the Cloud Control model doesn't answer "+c.Op)
}

func ccResult(v any) Response {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		panic(err)
	}
	return Response{Status: http.StatusOK, Body: string(b)}
}

// ccError is an error as Cloud Control's JSON protocol sends it.
func ccError(code, message string) Response {
	b, err := json.Marshal(map[string]string{"__type": code, "message": message}, json.Deterministic(true))
	if err != nil {
		panic(err)
	}
	return Response{Status: http.StatusBadRequest, Body: string(b)}
}
