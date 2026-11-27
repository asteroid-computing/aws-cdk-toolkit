// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

var (
	ecsServiceARN     = regexp.MustCompile(`^arn:[^:]+:ecs:[^:]*:[^:]*:service/([^/]+)/([^/]+)$`)
	lambdaFunctionARN = regexp.MustCompile(`^arn:[^:]+:lambda:[^:]*:[^:]*:function:([^:]+)`)
	cfnResponseStream = regexp.MustCompile(`CloudWatch Log Stream:\s*(\S+)`)
	lambdaStreamName  = regexp.MustCompile(`^\d{4}/\d{2}/\d{2}/.+`)
	assumedRoleARN    = regexp.MustCompile(`:assumed-role/[^/]+/(.+)$`)
)

// parseECSService returns the cluster, which may be "", and the service an ECS service's physical ID names: a service ARN, a cluster and a service joined by "/", or a bare service name, in the default cluster: upstream's parseEcsServiceIdentifier.
// It returns "" for the service when the ID is none of those.
func parseECSService(physicalID string) (cluster, service string) {
	if m := ecsServiceARN.FindStringSubmatch(physicalID); m != nil {
		return m[1], m[2]
	}
	parts := strings.Split(physicalID, "/")
	switch {
	case len(parts) == 2 && parts[0] != "" && parts[1] != "":
		return parts[0], parts[1]
	case len(parts) == 1 && parts[0] != "":
		return "", parts[0]
	}
	return "", ""
}

// serviceTokenReference returns the logical ID a custom resource's ServiceToken refers to by Fn::GetAtt, in its list or its "LogicalId.Attribute" form, or by Ref, or "" when it refers to none: upstream's serviceTokenReferencedLogicalId.
func serviceTokenReference(token any) string {
	o, ok := token.(*cfntemplate.Object)
	if !ok {
		return ""
	}
	switch getAtt, _ := o.Get("Fn::GetAtt"); g := getAtt.(type) {
	case []any:
		if len(g) > 0 {
			if id, ok := g[0].(string); ok {
				return id
			}
		}
	case string:
		id, _, _ := strings.Cut(g, ".")
		return id
	}
	ref, _ := o.Get("Ref")
	id, _ := ref.(string)
	return id
}

// functionName returns the name of the Lambda function a function ARN or a bare name names, or "" for an ARN of anything else: upstream's functionNameFromArnOrName.
func functionName(arnOrName string) string {
	if m := lambdaFunctionARN.FindStringSubmatch(arnOrName); m != nil {
		return m[1]
	}
	if strings.HasPrefix(arnOrName, "arn:") {
		return ""
	}
	return arnOrName
}

// logStreamFromReason returns the log stream that cfn-response names in a failure's reason, "See the details in CloudWatch Log Stream: <name>", or "": upstream's extractLogStreamName.
func logStreamFromReason(reason string) string {
	if m := cfnResponseStream.FindStringSubmatch(reason); m != nil {
		return m[1]
	}
	return ""
}

// logStreamFromPhysicalID returns a custom resource's physical ID when it is shaped like a Lambda log stream, YYYY/MM/DD/..., which cfn-response makes it by default, or "": upstream's logStreamNameFromPhysicalId.
func logStreamFromPhysicalID(physicalID string) string {
	if lambdaStreamName.MatchString(physicalID) {
		return physicalID
	}
	return ""
}

// ecsStoppedTasksURL returns the console page of a service's stopped tasks: upstream's ecsStoppedTasksConsoleUrl.
func ecsStoppedTasksURL(region, cluster, service string) string {
	return "https://" + region + ".console.aws.amazon.com/ecs/v2/clusters/" + cluster + "/services/" + service + "/tasks?status=STOPPED&region=" + region
}

// cloudWatchLogsURL returns the console page of a log group, whose name the page's fragment holds encoded twice, with "$" for "%": upstream's cloudWatchLogsConsoleUrl.
func cloudWatchLogsURL(region, logGroup string) string {
	encoded := strings.ReplaceAll(encodeURIComponent(encodeURIComponent(logGroup)), "%", "$")
	return "https://" + region + ".console.aws.amazon.com/cloudwatch/home?region=" + region + "#logsV2:log-groups/log-group/" + encoded
}

// encodeURIComponent escapes s as JavaScript's encodeURIComponent does: every byte of its UTF-8 encoding as %XX, except the letters, the digits and -_.!~*'().
func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&15])
	}
	return b.String()
}

// nameSegment returns the last "/"-separated segment of an ARN-shaped identifier, such as a role's name in its ARN, or "" when the value has no path or ends in "/": upstream's nameSegment.
func nameSegment(value string) string {
	i := strings.LastIndex(value, "/")
	if i < 0 {
		return ""
	}
	return value[i+1:]
}

// assumedRoleSessionName returns the session name of an assumed-role ARN, "arn:...:sts::<account>:assumed-role/<role>/<session>", or "" for any other: upstream's assumedRoleSessionName.
// A Lambda execution role's session name is the function's name; a service that assumes a role for a resource makes one up.
func assumedRoleSessionName(arn string) string {
	if m := assumedRoleARN.FindStringSubmatch(arn); m != nil {
		return m[1]
	}
	return ""
}

// identityMatches reports whether key occurs in haystack as whole ":"- or "/"-separated segments, so that a key that is a prefix of another resource's name doesn't match it: upstream's identityMatches.
// A key without separators must equal one segment; one with them must be bounded by separators or the ends of haystack.
func identityMatches(haystack, key string) bool {
	if haystack == key {
		return true
	}
	if !strings.ContainsAny(key, ":/") {
		return slices.Contains(strings.FieldsFunc(haystack, func(r rune) bool { return r == ':' || r == '/' }), key)
	}
	boundary := func(i int) bool { return i < 0 || i >= len(haystack) || haystack[i] == ':' || haystack[i] == '/' }
	for from := 0; ; {
		i := strings.Index(haystack[from:], key)
		if i < 0 {
			return false
		}
		i += from
		if boundary(i-1) && boundary(i+len(key)) {
			return true
		}
		from = i + 1
	}
}
