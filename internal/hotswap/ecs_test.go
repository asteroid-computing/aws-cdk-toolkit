// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package hotswap

import (
	"strconv"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// The tests of upstream's ecs-services-hotswap-deployments.test.ts: its tests in both modes, its table of hotswap properties, and its table of stabilization timeouts.

const (
	serviceARN  = "arn:aws:ecs:region:account:service/my-cluster/my-service"
	revisionARN = "arn:aws:ecs:region:account:task-definition/my-task-def:3"
	updateWant  = `{"service": "` + serviceARN + `", "cluster": "my-cluster", "taskDefinition": "` + revisionARN + `", "deploymentConfiguration": {"minimumHealthyPercent": 0}, "forceNewDeployment": true}`
)

// taskDef is a stack whose task definition TaskDef has the properties, as JSON, beside other resources, as JSON members, by default a service that refers to it.
func taskDef(props, other string) string {
	r := `"TaskDef": {"Type": "AWS::ECS::TaskDefinition", "Properties": {` + props + `}}`
	if other != "" {
		r += ", " + other
	}
	return `{"Resources": {` + r + `}}`
}

// serviceOfTaskDef is a service that refers to the task definition TaskDef.
const serviceOfTaskDef = `"Service": {"Type": "AWS::ECS::Service", "Properties": {"TaskDefinition": {"Ref": "TaskDef"}}}`

// registers makes RegisterTaskDefinition answer with the revision upstream's tests register.
func (e *env) registers() {
	e.f.On("RegisterTaskDefinition", `{"taskDefinition": {"taskDefinitionArn": "`+revisionARN+`"}}`)
}

// tryECS attempts a hotswap deployment of stack with the ECS properties, as upstream's tryHotswapDeployment with hotswap property overrides.
func (e *env) tryECS(t *testing.T, mode iohost.HotswapMode, stack *cloudassembly.Stack, ecs ECSProperties) (*deploy.Deployed, error) {
	t.Helper()
	ctx := t.Context()
	cfn := cloudformation.NewFromConfig(e.f.ConfigFor(testEnv.Region))
	deployed, err := cfnstack.Lookup(ctx, cfn, stack.StackName, false)
	if err != nil {
		t.Fatal(err)
	}
	template, err := cfntemplate.ReadTemplateFile(stack.TemplatePath())
	if err != nil {
		t.Fatal(err)
	}
	return Try(ctx, Options{IO: iohelper.New(e.rec, iohost.ActionDeploy), Stack: stack, Template: template, Environment: testEnv, Credentials: e.credentials, Deployed: deployed, Mode: mode, ECS: ecs})
}

func TestECSServicesUpstream(t *testing.T) {
	runModes(t, "should call registerTaskDefinition and updateService for a difference only in the TaskDefinition with a Family property", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}]}`)
		e.wantCall(t, "UpdateService", updateWant)
	})
	for _, c := range []struct{ name, updated string }{
		{"any other TaskDefinition property change besides ContainerDefinition cannot be hotswapped in CLASSIC mode but does not block HOTSWAP_ONLY mode deployments", `"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}], "Cpu": "512"`},
		{"deleting any other TaskDefinition property besides ContainerDefinition results in a full deployment in CLASSIC mode and a hotswap deployment in HOTSWAP_ONLY mode", `"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`},
	} {
		runModes(t, c.name, func(t *testing.T, e *env, mode iohost.HotswapMode) {
			e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}], "Cpu": "256"`, serviceOfTaskDef))
			e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
			e.registers()
			res, err := e.try(t, mode, artifact(t, stackName, taskDef(c.updated, serviceOfTaskDef), nil), nil)
			if mode == iohost.HotswapFallBack {
				wantResult(t, res, err, true, false)
				e.wantNoCall(t, "RegisterTaskDefinition")
				e.wantNoCall(t, "UpdateService")
				return
			}
			wantResult(t, res, err, false, false)
			// The old Cpu is registered, since a new one could replace the service.
			e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}], "cpu": "256"}`)
			e.wantCall(t, "UpdateService", updateWant)
		})
	}
	runModes(t, "should call registerTaskDefinition and updateService for a difference only in the TaskDefinition without a Family property", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, taskDef(`"ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
		e.resources(stackName, summary("TaskDef", "AWS::ECS::TaskDefinition", "arn:aws:ecs:region:account:task-definition/my-task-def:2"), summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}]}`)
		e.wantCall(t, "UpdateService", updateWant)
	})
	runModes(t, "a difference just in a TaskDefinition, without any services using it, is not hotswappable in FALL_BACK mode", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, taskDef(`"ContainerDefinitions": [{"Image": "image1"}]`, ""))
		e.resources(stackName, summary("TaskDef", "AWS::ECS::TaskDefinition", "arn:aws:ecs:region:account:task-definition/my-task-def:2"))
		e.registers()
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"ContainerDefinitions": [{"Image": "image2"}]`, ""), nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoCall(t, "RegisterTaskDefinition")
			e.wantNoCall(t, "UpdateService")
			return
		}
		wantResult(t, res, err, false, false)
		e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}]}`)
		e.wantNoCall(t, "UpdateService")
	})
	runModes(t, "if anything besides an ECS Service references the changed TaskDefinition, hotswapping is not possible in CLASSIC mode but is possible in HOTSWAP_ONLY", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		function := `"Function": {"Type": "AWS::Lambda::Function", "Properties": {"Environment": {"Variables": {"TaskDefRevArn": {"Ref": "TaskDef"}}}}}`
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef+", "+function))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef+", "+function), nil), nil)
		if mode == iohost.HotswapFallBack {
			wantResult(t, res, err, true, false)
			e.wantNoCall(t, "RegisterTaskDefinition")
			e.wantNoCall(t, "UpdateService")
			return
		}
		wantResult(t, res, err, false, false)
		e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}]}`)
		e.wantCall(t, "UpdateService", updateWant)
	})
	runModes(t, "should call registerTaskDefinition with certain properties not lowercased", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		volumes := `"Volumes": [{"DockerVolumeConfiguration": {"DriverOpts": {"Option1": "option1"}, "Labels": {"Label1": "label1"}}}]`
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}], `+volumes, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		// The SDK requires the firelens configuration's Type and the log configuration's LogDriver, which upstream's test leaves out, since the JavaScript SDK doesn't check its input.
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2", "DockerLabels": {"Label1": "label1"}, "FirelensConfiguration": {"Type": "fluentbit", "Options": {"Name": "cloudwatch"}}, "LogConfiguration": {"LogDriver": "awslogs", "Options": {"Option1": "option1"}}}], `+volumes, serviceOfTaskDef), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2", "dockerLabels": {"Label1": "label1"}, "firelensConfiguration": {"type": "fluentbit", "options": {"Name": "cloudwatch"}}, "logConfiguration": {"logDriver": "awslogs", "options": {"Option1": "option1"}}}], "volumes": [{"dockerVolumeConfiguration": {"driverOpts": {"Option1": "option1"}, "labels": {"Label1": "label1"}}}]}`)
		e.wantCall(t, "UpdateService", updateWant)
	})
	runModes(t, "should correctly transform ProxyConfiguration.ProxyConfigurationProperties to proxyConfiguration.properties", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		proxy := `"ProxyConfiguration": {"ContainerName": "FargateApplication", "ProxyConfigurationProperties": [{"Name": "AppPorts", "Value": "8080"}, {"Name": "IgnoredUID", "Value": "1337"}], "Type": "APPMESH"}`
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}], `+proxy, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}], `+proxy, serviceOfTaskDef), nil), nil)
		wantResult(t, res, err, false, false)
		e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}], "proxyConfiguration": {"containerName": "FargateApplication", "properties": [{"name": "AppPorts", "value": "8080"}, {"name": "IgnoredUID", "value": "1337"}], "type": "APPMESH"}}`)
		e.wantCall(t, "UpdateService", updateWant)
	})

	for _, c := range []struct {
		name string
		ecs  ECSProperties
		want string
	}{
		{"hotswap properties: should handle all possible hotswap properties: minimum 10", ECSProperties{MinimumHealthyPercent: 10}, `{"minimumHealthyPercent": 10}`},
		{"hotswap properties: should handle all possible hotswap properties: minimum 10, maximum 100", ECSProperties{MinimumHealthyPercent: 10, MaximumHealthyPercent: 100}, `{"minimumHealthyPercent": 10, "maximumPercent": 100}`},
	} {
		run(t, c.name, func(t *testing.T, e *env) {
			e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
			e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
			e.registers()
			res, err := e.tryECS(t, iohost.HotswapOnly, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), c.ecs)
			wantResult(t, res, err, false, false)
			e.wantCall(t, "RegisterTaskDefinition", `{"family": "my-task-def", "containerDefinitions": [{"image": "image2"}]}`)
			e.wantCall(t, "UpdateService", `{"service": "`+serviceARN+`", "cluster": "my-cluster", "taskDefinition": "`+revisionARN+`", "deploymentConfiguration": `+c.want+`, "forceNewDeployment": true}`)
			e.wantCall(t, "DescribeServices", `{"cluster": "arn:aws:ecs:region:account:service/my-cluster", "services": ["`+serviceARN+`"]}`)
		})
	}

	for _, c := range []struct {
		attempts int
		timeout  time.Duration
	}{{101, 0}, {2, 10 * time.Second}, {11, 60 * time.Second}} {
		run(t, "DescribeServices is called "+strconv.Itoa(c.attempts)+" times when timeout is "+c.timeout.String(), func(t *testing.T, e *env) {
			e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
			e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
			e.registers()
			// The service never becomes stable, with fewer tasks running than desired.
			e.f.On("DescribeServices", `{"services": [{"serviceArn": "`+serviceARN+`", "taskDefinition": "`+revisionARN+`", "desiredCount": 1, "runningCount": 0}]}`)
			_, err := e.tryECS(t, iohost.HotswapOnly, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), ECSProperties{StabilizationTimeout: c.timeout})
			wantErrorContaining(t, err, "Resource is not in the expected state due to waiter status")
			if n := len(e.f.CallsTo("DescribeServices")); n != c.attempts {
				t.Errorf("DescribeServices calls = %d, want %d", n, c.attempts)
			}
		})
	}
}

func TestECSRules(t *testing.T) {
	runModes(t, "a task definition whose family can't be found can't be hotswapped, where upstream fails the stack", func(t *testing.T, e *env, mode iohost.HotswapMode) {
		e.deployed(stackName, taskDef(`"ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		res, err := e.try(t, mode, artifact(t, stackName, taskDef(`"ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), nil)
		wantSkipped(t, mode, res, err)
		e.wantNoCall(t, "RegisterTaskDefinition")
		plan := e.rec.WithCode(iohost.ToolkitI5401.ID)
		if len(plan) != 1 {
			t.Fatalf("I5401 messages = %d, want 1", len(plan))
		}
		details := plan[0].Data.(iohost.HotswapDeploymentDetails)
		if len(details.NonHotswappableChanges) != 1 || details.NonHotswappableChanges[0].Reason != iohost.ReasonDependencyUnsupported || details.NonHotswappableChanges[0].Description != "Could not determine the family of the task definition" {
			t.Errorf("rejected = %+v, want the family's rejection", details.NonHotswappableChanges)
		}
	})
	run(t, "a service whose deployment is draining fails the wait", func(t *testing.T, e *env) {
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		e.f.On("DescribeServices", `{"services": [{"status": "DRAINING"}]}`)
		_, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), nil)
		wantErrorContaining(t, err, "[ecs-service] Resource is not in the expected state due to waiter status: FAILURE.")
	})
	run(t, "an answer without services isn't stable, and is read again", func(t *testing.T, e *env) {
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		e.registers()
		e.f.On("DescribeServices", `{"services": [], "failures": [{"reason": "ACCESS_DENIED"}]}`, `{"services": [{"deployments": [{}], "desiredCount": 1, "runningCount": 1}]}`)
		res, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image2"}]`, serviceOfTaskDef), nil), nil)
		wantResult(t, res, err, false, false)
		if n := len(e.f.CallsTo("DescribeServices")); n != 2 {
			t.Errorf("DescribeServices calls = %d, want 2", n)
		}
	})
	run(t, "a container definition that doesn't fit the API fails the operation before it is sent", func(t *testing.T, e *env) {
		e.deployed(stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": "image1"}]`, serviceOfTaskDef))
		e.resources(stackName, summary("Service", "AWS::ECS::Service", serviceARN))
		_, err := e.try(t, iohost.HotswapOnly, artifact(t, stackName, taskDef(`"Family": "my-task-def", "ContainerDefinitions": [{"Image": ["not", "text"]}]`, serviceOfTaskDef), nil), nil)
		wantErrorContaining(t, err, "[ecs-service] the template's value doesn't fit the API's input")
		e.wantNoCall(t, "RegisterTaskDefinition")
	})
}
