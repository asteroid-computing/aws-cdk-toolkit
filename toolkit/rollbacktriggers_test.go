// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
)

const testAlarm = "arn:aws:cloudwatch:us-east-1:123456789012:alarm:MyAlarm"

// The toCloudFormationRollbackConfiguration suite of upstream's util/cloudformation.test.ts.
func TestRollbackConfigurationCloudFormation(t *testing.T) {
	alarm := func(arn string, typ string) types.RollbackTrigger {
		return types.RollbackTrigger{Arn: aws.String(arn), Type: aws.String(typ)}
	}
	valid := []struct {
		name string
		in   *RollbackConfiguration
		want *types.RollbackConfiguration
	}{
		{"returns undefined when no configuration is provided", nil, nil},
		// Upstream leaves out a monitoring time not given; a zero Duration can't tell none from 0, so 0 is sent.
		{"an empty configuration clears triggers", &RollbackConfiguration{}, &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{}, MonitoringTimeInMinutes: aws.Int32(0)}},
		{
			"defaults the trigger type to a metric alarm",
			&RollbackConfiguration{Triggers: []RollbackTrigger{{ARN: testAlarm}}, MonitoringTime: 15 * time.Minute},
			&types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{alarm(testAlarm, "AWS::CloudWatch::Alarm")}, MonitoringTimeInMinutes: aws.Int32(15)},
		},
		{
			"honours an explicit composite alarm type",
			&RollbackConfiguration{Triggers: []RollbackTrigger{{ARN: "arn:aws:cloudwatch:us-east-1:123456789012:alarm:MyComposite", Type: RollbackTriggerCompositeAlarm}}},
			&types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{alarm("arn:aws:cloudwatch:us-east-1:123456789012:alarm:MyComposite", "AWS::CloudWatch::CompositeAlarm")}, MonitoringTimeInMinutes: aws.Int32(0)},
		},
		{"accepts monitoring time 0 at the range boundary", &RollbackConfiguration{MonitoringTime: 0}, &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{}, MonitoringTimeInMinutes: aws.Int32(0)}},
		{"accepts monitoring time 180 at the range boundary", &RollbackConfiguration{MonitoringTime: 180 * time.Minute}, &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{}, MonitoringTimeInMinutes: aws.Int32(180)}},
	}
	for _, tt := range valid {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.in.cloudFormation()
			if err != nil {
				t.Fatalf("cloudFormation() = %v", err)
			}
			if g, w := rollbackString(got), rollbackString(tt.want); g != w {
				t.Errorf("cloudFormation() = %s, want %s", g, w)
			}
		})
	}
	t.Run("accepts 5 triggers", func(t *testing.T) {
		in := &RollbackConfiguration{Triggers: make([]RollbackTrigger, 5)}
		for i := range in.Triggers {
			in.Triggers[i].ARN = fmt.Sprintf("%s%d", testAlarm, i)
		}
		if got, err := in.cloudFormation(); err != nil || len(got.RollbackTriggers) != 5 {
			t.Errorf("cloudFormation() = %s, %v; want 5 triggers", rollbackString(got), err)
		}
	})

	sixTriggers := make([]RollbackTrigger, 6)
	for i := range sixTriggers {
		sixTriggers[i].ARN = fmt.Sprintf("arn:aws:cloudwatch:us-east-1:123456789012:alarm:Alarm%d", i)
	}
	invalid := []struct {
		name string
		in   *RollbackConfiguration
		msg  string
	}{
		{"throws when more than 5 triggers are specified", &RollbackConfiguration{Triggers: sixTriggers}, "a maximum of 5 rollback triggers can be specified, got 6"},
		{"throws on an invalid alarm arn", &RollbackConfiguration{Triggers: []RollbackTrigger{{ARN: "arn:aws:sns:us-east-1:123456789012:not-an-alarm"}}}, "rollback trigger arn arn:aws:sns:us-east-1:123456789012:not-an-alarm is not a valid CloudWatch alarm arn"},
		{"throws when monitoring time -1 is out of range", &RollbackConfiguration{MonitoringTime: -time.Minute}, "monitoring time must be a whole number between 0 and 180 minutes, got -1"},
		{"throws when monitoring time 181 is out of range", &RollbackConfiguration{MonitoringTime: 181 * time.Minute}, "monitoring time must be a whole number between 0 and 180 minutes, got 181"},
		{"throws when monitoring time 12.5 is not a whole number", &RollbackConfiguration{MonitoringTime: 12*time.Minute + 30*time.Second}, "monitoring time must be a whole number between 0 and 180 minutes, got 12.5"},
		{"throws when monitoring time 1ns is not a whole number", &RollbackConfiguration{MonitoringTime: 1}, "monitoring time must be a whole number between 0 and 180 minutes, got 1.6666666666666667e-11"},
	}
	for _, tt := range invalid {
		t.Run(tt.name, func(t *testing.T) {
			_, err := tt.in.cloudFormation()
			ce, ok := errors.AsType[*cdkerr.Error](err)
			if !ok || ce.Kind != cdkerr.KindToolkit || ce.Code != "InvalidRollbackConfiguration" || ce.Msg != tt.msg {
				t.Errorf("cloudFormation() = %#v, want a toolkit error with Code InvalidRollbackConfiguration and %q", err, tt.msg)
			}
		})
	}
}

// rollbackString formats rc for comparison, telling nil triggers, which leave the stack's alone, from none, which clear them.
func rollbackString(rc *types.RollbackConfiguration) string {
	if rc == nil {
		return "nil"
	}
	var b strings.Builder
	if rc.RollbackTriggers == nil {
		b.WriteString("triggers nil")
	} else {
		b.WriteString("triggers [")
		for _, tr := range rc.RollbackTriggers {
			fmt.Fprintf(&b, "%s %s;", aws.ToString(tr.Arn), aws.ToString(tr.Type))
		}
		b.WriteString("]")
	}
	if m := rc.MonitoringTimeInMinutes; m != nil {
		fmt.Fprintf(&b, " monitoring %d", *m)
	}
	return b.String()
}

func TestDeployRollbackConfiguration(t *testing.T) {
	t.Run("an invalid configuration is refused before synthesis", func(t *testing.T) {
		e := newDeployEnv(t)
		synthesized := false
		src := FromAssemblyBuilder(func(context.Context, BuilderProps) (string, error) {
			synthesized = true
			return "", errors.New("synthesized")
		}, AssemblyBuilderOptions{})
		_, err := e.tk.Deploy(t.Context(), src, DeployOptions{RollbackConfiguration: &RollbackConfiguration{MonitoringTime: 181 * time.Minute}})
		if errorCode(err) != "InvalidRollbackConfiguration" || synthesized {
			t.Errorf("Deploy() = %v, synthesized %v; want InvalidRollbackConfiguration before synthesis", err, synthesized)
		}
	})
	t.Run("the configuration is sent with the change set, and the stack gets it", func(t *testing.T) {
		e := newDeployEnv(t)
		opts := DeployOptions{RollbackConfiguration: &RollbackConfiguration{Triggers: []RollbackTrigger{{ARN: testAlarm}}, MonitoringTime: 10 * time.Minute}}
		if _, err := e.deploy(t, stripped("stack-with-role"), opts); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateChangeSet")[0], map[string]string{
			"RollbackConfiguration.RollbackTriggers.member.1.Arn":  testAlarm,
			"RollbackConfiguration.RollbackTriggers.member.1.Type": "AWS::CloudWatch::Alarm",
			"RollbackConfiguration.MonitoringTimeInMinutes":        "10",
		})
		for _, s := range e.m.Stacks() {
			if rc := s.RollbackConfiguration; rc == nil || len(rc.RollbackTriggers) != 1 || aws.ToInt32(rc.MonitoringTimeInMinutes) != 10 {
				t.Errorf("stack %s's rollback configuration = %+v, want the one sent", s.Name, rc)
			}
		}
	})
	t.Run("a deployment that changes nothing else isn't skipped when the configuration differs", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		before := len(e.f.CallsTo("CreateChangeSet"))
		opts := DeployOptions{RollbackConfiguration: &RollbackConfiguration{Triggers: []RollbackTrigger{{ARN: testAlarm}}}}
		if _, err := e.deploy(t, stripped("stack-with-role"), opts); err != nil {
			t.Fatal(err)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")) - before; n != 1 {
			t.Errorf("%d change sets for the new configuration, want 1", n)
		}
		before = len(e.f.CallsTo("CreateChangeSet"))
		if _, err := e.deploy(t, stripped("stack-with-role"), opts); err != nil {
			t.Fatal(err)
		}
		if n := len(e.f.CallsTo("CreateChangeSet")) - before; n != 0 {
			t.Errorf("%d change sets for the same configuration, want the deployment skipped", n)
		}
	})
	t.Run("a nil configuration sends none", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, stripped("stack-with-role"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		for k := range e.f.CallsTo("CreateChangeSet")[0].Params {
			if strings.HasPrefix(k, "RollbackConfiguration") {
				t.Errorf("CreateChangeSet sent %s, want no rollback configuration", k)
			}
		}
	})
	t.Run("a direct deployment sends the configuration", func(t *testing.T) {
		e := newDeployEnv(t)
		opts := DeployOptions{Method: &DirectDeployment{}, RollbackConfiguration: &RollbackConfiguration{}}
		if _, err := e.deploy(t, stripped("stack-with-role"), opts); err != nil {
			t.Fatal(err)
		}
		awsfake.WantParams(t, e.f.CallsTo("CreateStack")[0], map[string]string{"RollbackConfiguration.RollbackTriggers": "", "RollbackConfiguration.MonitoringTimeInMinutes": "0"})
	})
}
