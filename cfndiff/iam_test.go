// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The tests in this file are ported from upstream's packages/@aws-cdk/cloudformation-diff/test/iam/broadening.test.ts and test/iam/detect-changes.test.ts at the pinned commit, as J.4-D11 lists them; each names its upstream test.
// broadening.test.ts's "permissions diff can be printed" is J.5's (J.4-D5).
// The tables compare without colour; upstream's compare coloured cells with coloured cells.

import (
	"testing"
)

const (
	queuePolicySendMessage = `{"Effect": "Allow", "Action": "sqs:SendMessage", "Resource": "*", "Principal": {"Service": "sns.amazonaws.com"}}`
	queuePolicyLookAt      = `{"Effect": "Allow", "Action": "sqs:LookAtMessage", "Resource": "*", "Principal": {"Service": "sns.amazonaws.com"}}`
)

func queuePolicy(queue string, statements ...string) string {
	return cfnResource("AWS::SQS::QueuePolicy", `{"Queues": [{"Ref": "`+queue+`"}], "PolicyDocument": `+poldoc(statements...)+`}`)
}

func checkBroadened(t *testing.T, d *TemplateDiff, want bool) {
	t.Helper()
	if got := d.PermissionsBroadened(); got != want {
		t.Errorf("PermissionsBroadened() = %t, want %t", got, want)
	}
}

// broadening.test.ts: "broadening is adding of positive statements".
func TestBroadeningAddingPositiveStatements(t *testing.T) {
	checkBroadened(t, fullDiff(t, `{}`, templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage))), true)
}

// broadening.test.ts: "broadening is adding of positive statements to an existing policy".
func TestBroadeningAddingPositiveStatementsToExistingPolicy(t *testing.T) {
	checkBroadened(t, fullDiff(t,
		templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage)),
		templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage, queuePolicyLookAt)),
	), true)
}

// broadening.test.ts: "broadening is removal of not-statements".
func TestBroadeningRemovalOfNotStatements(t *testing.T) {
	checkBroadened(t, fullDiff(t,
		templateOf("QueuePolicy", queuePolicy("MyQueue", `{"Effect": "Allow", "Action": "sqs:SendMessage", "Resource": "*", "NotPrincipal": {"Service": "sns.amazonaws.com"}}`)),
		`{}`,
	), true)
}

// broadening.test.ts: "broadening is changing of resource target".
func TestBroadeningChangingResourceTarget(t *testing.T) {
	checkBroadened(t, fullDiff(t,
		templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage)),
		templateOf("QueuePolicy", queuePolicy("MyOtherQueue", queuePolicySendMessage)),
	), true)
}

// broadening.test.ts: "broadening is addition of ingress rules".
func TestBroadeningAdditionOfIngressRules(t *testing.T) {
	checkBroadened(t, fullDiff(t, templateOf(), templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [{"CidrIp": "1.2.3.4/8", "FromPort": 80, "ToPort": 80, "IpProtocol": "tcp"}]}`))), true)
}

// broadening.test.ts: "broadening is addition of egress rules".
func TestBroadeningAdditionOfEgressRules(t *testing.T) {
	checkBroadened(t, fullDiff(t, templateOf(), templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupEgress": [{"DestinationSecurityGroupId": {"Fn::GetAtt": ["ThatOtherGroup", "GroupId"]}, "FromPort": 80, "ToPort": 80, "IpProtocol": "tcp"}]}`))), true)
}

// broadening.test.ts: "broadening is not removal of positive statements from an existing policy".
func TestBroadeningIsNotRemovalOfPositiveStatements(t *testing.T) {
	checkBroadened(t, fullDiff(t,
		templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage, queuePolicyLookAt)),
		templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage)),
	), false)
}

// detect-changes.test.ts: "shows new AssumeRolePolicyDocument".
func TestShowsNewAssumeRolePolicyDocument(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MyRole", cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": `+poldoc(`{"Action": "sts:AssumeRole", "Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}}`)+`}`)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementAdditions": [{
		"effect": "Allow",
		"resources": {"not": false, "values": ["${MyRole.Arn}"]},
		"principals": {"not": false, "values": ["Service:lambda.amazonaws.com"]},
		"actions": {"not": false, "values": ["sts:AssumeRole"]}
	}]}`)
}

// detect-changes.test.ts: "implicitly knows principal of identity policy for all resource types".
func TestImplicitPrincipalOfIdentityPolicy(t *testing.T) {
	for _, attr := range []string{"Roles", "Users", "Groups"} {
		d := fullDiff(t, `{}`, templateOf("MyPolicy", cfnResource("AWS::IAM::Policy", `{"`+attr+`": [{"Ref": "MyRole"}], "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "s3:DoThatThing", "Resource": "*"}`)+`}`)))
		checkJSON(t, attr, iamJSON(d.IAM), `{"statementAdditions": [{
			"effect": "Allow",
			"resources": {"not": false, "values": ["*"]},
			"principals": {"not": false, "values": ["AWS:${MyRole}"]},
			"actions": {"not": false, "values": ["s3:DoThatThing"]}
		}]}`)
	}
}

// detect-changes.test.ts: "policies on an identity object".
func TestPoliciesOnIdentityObject(t *testing.T) {
	for _, typ := range []string{"Role", "User", "Group"} {
		d := fullDiff(t, `{}`, templateOf("MyIdentity", cfnResource("AWS::IAM::"+typ, `{"Policies": [{"PolicyName": "Polly", "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "s3:DoThatThing", "Resource": "*"}`)+`}]}`)))
		checkJSON(t, typ, iamJSON(d.IAM), `{"statementAdditions": [{
			"effect": "Allow",
			"resources": {"not": false, "values": ["*"]},
			"principals": {"not": false, "values": ["AWS:${MyIdentity}"]},
			"actions": {"not": false, "values": ["s3:DoThatThing"]}
		}]}`)
	}
}

// detect-changes.test.ts: "statement is an intrinsic".
func TestStatementIsAnIntrinsic(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MyIdentity", cfnResource("AWS::IAM::User", `{"Policies": [{"PolicyName": "Polly", "PolicyDocument": `+poldoc(`{"Fn::If": ["SomeCondition", {"Effect": "Allow", "Action": "s3:DoThatThing", "Resource": "*"}, {"Ref": "AWS::NoValue"}]}`)+`}]}`)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementAdditions": [{
		"type": "unparseable",
		"repr": "{\"Fn::If\":[\"SomeCondition\",{\"Effect\":\"Allow\",\"Action\":\"s3:DoThatThing\",\"Resource\":\"*\"}]}"
	}]}`)
}

// detect-changes.test.ts: "if policy is attached to multiple roles all are shown".
func TestPolicyAttachedToMultipleRoles(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MyPolicy", cfnResource("AWS::IAM::Policy", `{"Roles": [{"Ref": "MyRole"}, {"Ref": "ThyRole"}], "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "s3:DoThatThing", "Resource": "*"}`)+`}`)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementAdditions": [
		{"effect": "Allow", "resources": {"not": false, "values": ["*"]}, "principals": {"not": false, "values": ["AWS:${MyRole}"]}, "actions": {"not": false, "values": ["s3:DoThatThing"]}},
		{"effect": "Allow", "resources": {"not": false, "values": ["*"]}, "principals": {"not": false, "values": ["AWS:${ThyRole}"]}, "actions": {"not": false, "values": ["s3:DoThatThing"]}}
	]}`)
}

// detect-changes.test.ts: "correctly parses Lambda permissions".
func TestParsesLambdaPermissions(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MyPermission", cfnResource("AWS::Lambda::Permission", `{"Action": "lambda:InvokeFunction", "FunctionName": {"Ref": "MyFunction"}, "Principal": "s3.amazonaws.com", "SourceAccount": {"Ref": "AWS::AccountId"}, "SourceArn": {"Fn::GetAtt": ["MyBucketF68F3FF0", "Arn"]}}`)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementAdditions": [{
		"effect": "Allow",
		"resources": {"not": false, "values": ["${MyFunction}"]},
		"principals": {"not": false, "values": ["Service:s3.amazonaws.com"]},
		"actions": {"not": false, "values": ["lambda:InvokeFunction"]},
		"condition": {"StringEquals": {"AWS:SourceAccount": "${AWS::AccountId}"}, "ArnLike": {"AWS:SourceArn": "${MyBucketF68F3FF0.Arn}"}}
	}]}`)
}

// detect-changes.test.ts: "implicitly knows resource of (queue) resource policy even if * given".
func TestImplicitResourceOfQueuePolicy(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("QueuePolicy", queuePolicy("MyQueue", queuePolicySendMessage)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementAdditions": [{
		"effect": "Allow",
		"resources": {"not": false, "values": ["${MyQueue}"]},
		"principals": {"not": false, "values": ["Service:sns.amazonaws.com"]},
		"actions": {"not": false, "values": ["sqs:SendMessage"]}
	}]}`)
}

func bucketPolicy(statements ...string) string {
	return cfnResource("AWS::S3::BucketPolicy", `{"Bucket": {"Ref": "MyBucket"}, "PolicyDocument": `+poldoc(statements...)+`}`)
}

// detect-changes.test.ts: "finds sole statement removals".
func TestFindsSoleStatementRemovals(t *testing.T) {
	d := fullDiff(t, templateOf("BucketPolicy", bucketPolicy(`{"Effect": "Allow", "Action": "s3:PutObject", "Resource": "*", "Principal": {"AWS": "me"}}`)), `{}`)
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementRemovals": [{
		"effect": "Allow",
		"resources": {"not": false, "values": ["${MyBucket}"]},
		"principals": {"not": false, "values": ["AWS:me"]},
		"actions": {"not": false, "values": ["s3:PutObject"]}
	}]}`)
}

// detect-changes.test.ts: "finds one of many statement removals".
func TestFindsOneOfManyStatementRemovals(t *testing.T) {
	put := `{"Effect": "Allow", "Action": "s3:PutObject", "Resource": "*", "Principal": {"AWS": "me"}}`
	look := `{"Effect": "Allow", "Action": "s3:LookAtObject", "Resource": "*", "Principal": {"AWS": "me"}}`
	d := fullDiff(t, templateOf("BucketPolicy", bucketPolicy(put, look)), templateOf("BucketPolicy", bucketPolicy(look)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"statementRemovals": [{
		"effect": "Allow",
		"resources": {"not": false, "values": ["${MyBucket}"]},
		"principals": {"not": false, "values": ["AWS:me"]},
		"actions": {"not": false, "values": ["s3:PutObject"]}
	}]}`)
}

// detect-changes.test.ts: "finds policy attachments".
func TestFindsPolicyAttachments(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("SomeRole", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": ["arn:policy"]}`)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{"managedPolicyAdditions": [{"identityArn": "${SomeRole}", "managedPolicyArn": "arn:policy"}]}`)
}

// detect-changes.test.ts: "finds policy removals".
func TestFindsPolicyRemovals(t *testing.T) {
	d := fullDiff(t,
		templateOf("SomeRole", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": ["arn:policy", "arn:policy2"]}`)),
		templateOf("SomeRole", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": ["arn:policy2"]}`)),
	)
	checkJSON(t, "iam", iamJSON(d.IAM), `{"managedPolicyRemovals": [{"identityArn": "${SomeRole}", "managedPolicyArn": "arn:policy"}]}`)
}

// detect-changes.test.ts: "queuepolicy queue change counts as removal+addition".
func TestQueuePolicyQueueChange(t *testing.T) {
	d := fullDiff(t, templateOf("QueuePolicy", queuePolicy("MyQueue1", queuePolicySendMessage)), templateOf("QueuePolicy", queuePolicy("MyQueue2", queuePolicySendMessage)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{
		"statementAdditions": [{"effect": "Allow", "resources": {"not": false, "values": ["${MyQueue2}"]}, "principals": {"not": false, "values": ["Service:sns.amazonaws.com"]}, "actions": {"not": false, "values": ["sqs:SendMessage"]}}],
		"statementRemovals": [{"effect": "Allow", "resources": {"not": false, "values": ["${MyQueue1}"]}, "principals": {"not": false, "values": ["Service:sns.amazonaws.com"]}, "actions": {"not": false, "values": ["sqs:SendMessage"]}}]
	}`)
}

const assumeLambda = `{"Action": "sts:AssumeRole", "Effect": "Allow", "Principal": {"Service": "lambda.amazonaws.com"}}`

// detect-changes.test.ts: "supports Fn::If in the top-level property value of Role".
func TestFnIfInTopLevelPropertyOfRole(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MyRole", cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": `+poldoc(assumeLambda)+`, "ManagedPolicyArns": {"Fn::If": ["SomeCondition", ["then-managed-policy-arn"], ["else-managed-policy-arn"]]}}`)))
	checkJSON(t, "iam", iamJSON(d.IAM), `{
		"managedPolicyAdditions": [{"identityArn": "${MyRole}", "managedPolicyArn": "{\"Fn::If\":[\"SomeCondition\",[\"then-managed-policy-arn\"],[\"else-managed-policy-arn\"]]}"}],
		"statementAdditions": [{"effect": "Allow", "principals": {"not": false, "values": ["Service:lambda.amazonaws.com"]}, "actions": {"not": false, "values": ["sts:AssumeRole"]}, "resources": {"not": false, "values": ["${MyRole.Arn}"]}}]
	}`)
}

// detect-changes.test.ts: "supports Fn::If in the elements of an array-typed property of Role".
func TestFnIfInElementsOfRoleProperty(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MyRole", cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": `+poldoc(assumeLambda)+`, "Policies": [{"Fn::If": ["SomeCondition", {"PolicyName": "S3", "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "s3:GetObject", "Resource": "*"}`)+`}, {"Ref": "AWS::NoValue"}]}]}`)))
	rows := d.IAM.SummarizeStatements()
	// There are two rows of changes, one for the AssumeRolePolicyDocument and one for the Policies, and a row of headers.
	if len(rows) != 3 {
		t.Fatalf("rows = %q, want 3", rows)
	}
	const resourceColumn, principalColumn = 1, 4
	if want := `{"Fn::If":["SomeCondition",{"PolicyName":"S3","PolicyDocument":{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:GetObject","Resource":"*"}]}}]}`; rows[2][resourceColumn] != want {
		t.Errorf("resource = %q, want %q", rows[2][resourceColumn], want)
	}
	if want := "AWS:${MyRole}"; rows[2][principalColumn] != want {
		t.Errorf("principal = %q, want %q", rows[2][principalColumn], want)
	}
}

// detect-changes.test.ts: "removal of managedPolicies is detected".
func TestRemovalOfManagedPoliciesDetected(t *testing.T) {
	d := fullDiff(t, templateOf("SomeRole", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": ["arn:policy"]}`)), `{}`)
	checkRows(t, "managed policies", d.IAM.SummarizeManagedPolicies(), [][]string{
		{"", "Resource", "Managed Policy ARN"},
		{"-", "${SomeRole}", "arn:policy"},
	})
}

// detect-changes.test.ts: "can summarize ssoPermissionSet changes with PermissionsBoundary.ManagedPolicyArn".
func TestSummarizeSSOPermissionSetManagedPolicyArn(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("MySsoPermissionSet", cfnResource("AWS::SSO::PermissionSet", `{
		"Name": "BestName",
		"InstanceArn": "arn:aws:sso:::instance/ssoins-1111111111111111",
		"ManagedPolicies": ["arn:aws:iam::aws:policy/AlwaysBeManaging"],
		"PermissionsBoundary": {"ManagedPolicyArn": "arn:aws:iam::aws:policy/GreatAtManaging"},
		"CustomerManagedPolicyReferences": [],
		"InlinePolicy": {}
	}`)))
	checkRows(t, "permission sets", d.IAM.SummarizeSSOPermissionSets(), [][]string{
		{"", "Resource", "InstanceArn", "PermissionSet name", "PermissionsBoundary", "CustomerManagedPolicyReferences"},
		{"+", "${MySsoPermissionSet}", "arn:aws:sso:::instance/ssoins-1111111111111111", "BestName", "ManagedPolicyArn: arn:aws:iam::aws:policy/GreatAtManaging", ""},
	})
	checkRows(t, "managed policies", d.IAM.SummarizeManagedPolicies(), [][]string{
		{"", "Resource", "Managed Policy ARN"},
		{"+", "${MySsoPermissionSet}", "arn:aws:iam::aws:policy/AlwaysBeManaging"},
	})
}

// largeSSOPermissionSet is upstream's test helper largeSsoPermissionSet.
var largeSSOPermissionSet = templateOf("MySsoPermissionSet", cfnResource("AWS::SSO::PermissionSet", `{
	"CustomerManagedPolicyReferences": [{"Name": "arn:aws:iam::aws:role/Silly", "Path": "/my"}, {"Name": "LIFE"}],
	"InlinePolicy": {"Version": "2012-10-17", "Statement": [{"Sid": "VisualEditor0", "Effect": "Allow", "Action": "iam:CreateServiceLinkedRole", "Resource": ["*"]}]},
	"InstanceArn": "arn:aws:sso:::instance/ssoins-1111111111111111",
	"ManagedPolicies": {"Fn::If": ["SomeCondition", ["then-managed-policy-arn"], ["else-managed-policy-arn"]]},
	"Name": "PleaseWork",
	"PermissionsBoundary": {"CustomerManagedPolicyReference": {"Name": "why", "Path": {"Fn::If": ["SomeCondition", "/how", "/work"]}}}
}`))

// checkLargeSSOPermissionSet checks the three tables of largeSSOPermissionSet's addition or removal.
func checkLargeSSOPermissionSet(t *testing.T, d *TemplateDiff, sign string) {
	t.Helper()
	checkRows(t, "permission sets", d.IAM.SummarizeSSOPermissionSets(), [][]string{
		{"", "Resource", "InstanceArn", "PermissionSet name", "PermissionsBoundary", "CustomerManagedPolicyReferences"},
		{sign, "${MySsoPermissionSet}", "arn:aws:sso:::instance/ssoins-1111111111111111", "PleaseWork", "CustomerManagedPolicyReference: {\n  Name: why, Path: {\"Fn::If\":[\"SomeCondition\",\"/how\",\"/work\"]}\n}", "Name: arn:aws:iam::aws:role/Silly, Path: /my\nName: LIFE, Path: "},
	})
	checkRows(t, "managed policies", d.IAM.SummarizeManagedPolicies(), [][]string{
		{"", "Resource", "Managed Policy ARN"},
		{sign, "${MySsoPermissionSet}", `{"Fn::If":["SomeCondition",["then-managed-policy-arn"],["else-managed-policy-arn"]]}`},
	})
	checkRows(t, "statements", d.IAM.SummarizeStatements(), [][]string{
		{"", "Resource", "Effect", "Action", "Principal", "Condition"},
		{sign, "${MySsoPermissionSet.Arn}", "Allow", "iam:CreateServiceLinkedRole", "AWS:${MySsoPermissionSet}", ""},
	})
}

// detect-changes.test.ts: "can summarize negative ssoPermissionSet changes with PermissionsBoundary.CustomerManagedPolicyReference".
func TestSummarizeSSOPermissionSetRemoval(t *testing.T) {
	checkLargeSSOPermissionSet(t, fullDiff(t, largeSSOPermissionSet, `{}`), "-")
}

// detect-changes.test.ts: "can summarize ssoPermissionSet changes with PermissionsBoundary.CustomerManagedPolicyReference".
func TestSummarizeSSOPermissionSetAddition(t *testing.T) {
	checkLargeSSOPermissionSet(t, fullDiff(t, `{}`, largeSSOPermissionSet), "+")
}

// emptyResourceTemplate is upstream's template(resource(”, {})): a Resources section whose members are Type and Properties.
const emptyResourceTemplate = `{"Resources": {"Type": "", "Properties": {}}}`

var ssoAssignment = templateOf("MyAssignment", cfnResource("AWS::SSO::Assignment", `{
	"InstanceArn": "arn:aws:sso:::instance/ssoins-1111111111111111",
	"PermissionSetArn": {"Fn::GetAtt": ["MyOtherCfnPermissionSet", "PermissionSetArn"]},
	"PrincipalId": "33333333-3333-4444-5555-777777777777",
	"PrincipalType": "USER",
	"TargetId": "222222222222",
	"TargetType": "AWS_ACCOUNT"
}`))

var acaConfig = templateOf("MyIACAConfiguration", cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{
	"AccessControlAttributes": [
		{"Key": "first", "Value": {"Source": ["a"]}},
		{"Key": "second", "Value": {"Source": ["b"]}},
		{"Key": "third", "Value": {"Source": ["c"]}},
		{"Key": "fourth", "Value": {"Source": ["d"]}},
		{"Key": "fifth", "Value": {"Source": ["e"]}},
		{"Key": "sixth", "Value": {"Source": ["f"]}}
	],
	"InstanceArn": "arn:aws:sso:::instance/ssoins-72234e1d20e1e68d"
}`))

// checkNoStatementsOrPolicies checks that a diff's managed-policy and statement tables have only their headers.
func checkNoStatementsOrPolicies(t *testing.T, d *TemplateDiff) {
	t.Helper()
	checkRows(t, "managed policies", d.IAM.SummarizeManagedPolicies(), [][]string{{"", "Resource", "Managed Policy ARN"}})
	checkRows(t, "statements", d.IAM.SummarizeStatements(), [][]string{{"", "Resource", "Effect", "Action", "Principal", "Condition"}})
}

func checkSSOAssignment(t *testing.T, d *TemplateDiff, sign string) {
	t.Helper()
	checkNoStatementsOrPolicies(t, d)
	checkRows(t, "assignments", d.IAM.SummarizeSSOAssignments(), [][]string{
		{"", "Resource", "InstanceArn", "PermissionSetArn", "PrincipalId", "PrincipalType", "TargetId", "TargetType"},
		{sign, "${MyAssignment}", "arn:aws:sso:::instance/ssoins-1111111111111111", "${MyOtherCfnPermissionSet.PermissionSetArn}", "33333333-3333-4444-5555-777777777777", "USER", "222222222222", "AWS_ACCOUNT"},
	})
}

func checkACAConfig(t *testing.T, d *TemplateDiff, sign string) {
	t.Helper()
	checkNoStatementsOrPolicies(t, d)
	checkRows(t, "configurations", d.IAM.SummarizeSSOInstanceACAConfigs(), [][]string{
		{"", "Resource", "InstanceArn", "AccessControlAttributes"},
		{sign, "${MyIACAConfiguration}", "arn:aws:sso:::instance/ssoins-72234e1d20e1e68d", "Key: first, Values: [a]\nKey: second, Values: [b]\nKey: third, Values: [c]\nKey: fourth, Values: [d]\nKey: fifth, Values: [e]\nKey: sixth, Values: [f]"},
	})
}

// detect-changes.test.ts: "can summarize addition of ssoAssignment".
func TestSummarizeAdditionOfSSOAssignment(t *testing.T) {
	checkSSOAssignment(t, fullDiff(t, emptyResourceTemplate, ssoAssignment), "+")
}

// detect-changes.test.ts: "can summarize addition of SsoInstanceACAConfigs".
func TestSummarizeAdditionOfACAConfig(t *testing.T) {
	checkACAConfig(t, fullDiff(t, emptyResourceTemplate, acaConfig), "+")
}

// detect-changes.test.ts: "can summarize negation of SsoInstanceACAConfigs".
func TestSummarizeNegationOfACAConfig(t *testing.T) {
	checkACAConfig(t, fullDiff(t, acaConfig, emptyResourceTemplate), "-")
}

// detect-changes.test.ts: "can summarize negation of ssoAssignment".
func TestSummarizeNegationOfSSOAssignment(t *testing.T) {
	checkSSOAssignment(t, fullDiff(t, ssoAssignment, emptyResourceTemplate), "-")
}
