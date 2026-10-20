// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

func TestTypeWidth(t *testing.T) {
	dir := t.TempDir()
	const template = `{"Resources": {
		"Short": {"Type": "AWS::S3::Bucket"},
		"Long": {"Type": "AWS::EC2::TransitGatewayRouteTableAssociation"},
		"Untyped": {}
	}}`
	if err := os.WriteFile(filepath.Join(dir, "t.json"), []byte(template), 0o644); err != nil {
		t.Fatal(err)
	}
	stack := func(file string) *cloudassembly.Stack {
		return &cloudassembly.Stack{ArtifactInfo: cloudassembly.ArtifactInfo{Assembly: &cloudassembly.Assembly{Dir: dir}}, TemplateFile: file}
	}

	tests := []struct {
		name  string
		stack *cloudassembly.Stack
		want  int
	}{
		{"no stack", nil, minTypeWidth},
		{"longest type", stack("t.json"), len("AWS::EC2::TransitGatewayRouteTableAssociation")},
		{"unreadable template", stack("missing.json"), minTypeWidth},
	}
	for _, tt := range tests {
		if got := typeWidth(tt.stack); got != tt.want {
			t.Errorf("%s: typeWidth = %d, want %d", tt.name, got, tt.want)
		}
	}

	var tr tracker
	tr.start(iohost.StackMonitoringControlEvent{Stack: stack("t.json")})
	if tr.typeWidth != len("AWS::EC2::TransitGatewayRouteTableAssociation") {
		t.Errorf("tracker's typeWidth after start = %d, want the template's longest type", tr.typeWidth)
	}
}
