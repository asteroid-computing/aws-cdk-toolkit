// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

// The tests in this file are J.4's own, each pinning a behaviour of the extraction J.4's recommendation (#74) confirmed by running upstream, or an upstream defect it fixes.

import (
	"math"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
)

const allowS3 = `{"Effect": "Allow", "Action": "s3:*", "Resource": "*"}`

func userWithPolicy(statements ...string) string {
	return templateOf("U", cfnResource("AWS::IAM::User", `{"Policies": [{"PolicyName": "P", "PolicyDocument": `+poldoc(statements...)+`}]}`))
}

func checkPermissions(t *testing.T, d *TemplateDiff, broadened, anyChanges bool) {
	t.Helper()
	if got := d.PermissionsBroadened(); got != broadened {
		t.Errorf("PermissionsBroadened() = %t, want %t", got, broadened)
	}
	if got := d.PermissionsAnyChanges(); got != anyChanges {
		t.Errorf("PermissionsAnyChanges() = %t, want %t", got, anyChanges)
	}
}

// PermissionChange is toolkit-lib's permissionTypeFromDiff, with its string values (J.4-D3).
func TestPermissionChange(t *testing.T) {
	for _, tt := range []struct {
		name, current, new string
		want               PermissionChange
	}{
		{"none", `{}`, `{}`, PermissionChangeNone},
		{"broadening", `{}`, userWithPolicy(allowS3), PermissionChangeBroadening},
		{"non-broadening", userWithPolicy(allowS3), `{}`, PermissionChangeNonBroadening},
		{"unrelated change", `{}`, templateOf("B", cfnResource("AWS::S3::Bucket", `{}`)), PermissionChangeNone},
	} {
		if got := fullDiff(t, tt.current, tt.new).PermissionChange(); got != tt.want {
			t.Errorf("%s: PermissionChange() = %q, want %q", tt.name, got, tt.want)
		}
	}
	for c, want := range map[PermissionChange]string{PermissionChangeNone: "none", PermissionChangeBroadening: "broadening", PermissionChangeNonBroadening: "non-broadening"} {
		if string(c) != want {
			t.Errorf("%q, want %q", c, want)
		}
	}
}

// The changes are computed when the templates are diffed, by DiffTemplate as well as FullDiff, and filtering Resources afterwards, as toolkit-lib does, leaves them as they are (J.4-D2).
func TestPermissionChangesComputedWhenDiffed(t *testing.T) {
	current, new := template(t, `{}`), template(t, userWithPolicy(allowS3))
	if d := DiffTemplate(current, new); !d.PermissionsBroadened() {
		t.Error("DiffTemplate: PermissionsBroadened() = false, want true")
	}
	d := diffTemplates(t, current, new, Options{})
	d.Resources.Delete("U")
	if !d.PermissionsBroadened() || len(d.IAM.Statements.Additions) != 1 {
		t.Errorf("after filtering: PermissionsBroadened() = %t, additions %d, want true, 1", d.PermissionsBroadened(), len(d.IAM.Statements.Additions))
	}
}

// The permission changes are read before a change set is overlaid, so a role whose trust policy's Ref changes, with an empty change set, has no resource differences after the overlay but still broadens permissions: the security diff errs towards asking, as upstream's does (J.4-D2).
func TestPermissionChangesBeforeOverlay(t *testing.T) {
	role := func(ref string) string {
		return templateOf("R", cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "sts:AssumeRole", "Principal": {"AWS": {"Ref": "`+ref+`"}}}`)+`}`))
	}
	d := diffWithChangeSet(t, role("A"), role("B"), changeSetOf())
	checkCount(t, "resources.differenceCount", d.Resources.DifferenceCount(), 0)
	checkPermissions(t, d, true, true)
}

// A replacement propagated to a Lambda permission's FunctionName through a Ref is reported on the permission, but the permission changes are read from the first pass, before the propagation is copied back, as upstream's are: the permission was unchanged then, and its Ref renders the same on both sides anyway (J.4-D2).
func TestPermissionChangesReadBeforePropagation(t *testing.T) {
	stack := func(functionName string) string {
		return templateOf(
			"F", cfnResource("AWS::Lambda::Function", `{"FunctionName": "`+functionName+`"}`),
			"P", cfnResource("AWS::Lambda::Permission", `{"Action": "lambda:InvokeFunction", "FunctionName": {"Ref": "F"}, "Principal": "s3.amazonaws.com"}`),
		)
	}
	d := fullDiff(t, stack("one"), stack("two"))
	if got := changedResource(t, d, "P").ChangeImpact(); got != WillReplace {
		t.Fatalf("the permission's impact = %s, want WILL_REPLACE", got)
	}
	checkPermissions(t, d, false, false)
}

// Rows sort on their plain text by their resource cell, so additions and removals interleave: upstream's order without colour, which J.5 keeps with colour on, where upstream puts every removal first (J.4-D6).
func TestSummaryRowsSortWithoutColour(t *testing.T) {
	policy := func(buckets ...string) string {
		var members []string
		for _, b := range buckets {
			name, action, _ := strings.Cut(b, "=")
			members = append(members, name, bucketPolicyOn(name, action))
		}
		return templateOf(members...)
	}
	// Additions to a, b and c, and removals from b and d.
	d := fullDiff(t, policy("b=s3:GetObject", "d=s3:GetObject"), policy("a=s3:GetObject", "b=s3:PutObject", "c=s3:GetObject"))
	var got []string
	for _, row := range d.IAM.SummarizeStatements()[1:] {
		got = append(got, row[0]+row[1])
	}
	if want := "+a +b -b +c -d"; strings.Join(got, " ") != want {
		t.Errorf("rows = %q, want %q", strings.Join(got, " "), want)
	}

	rows := [][]string{{"-", "b"}, {"+", "c"}, {"+", "a"}, {"-", "d"}, {"+", "b"}}
	sortRows(rows, nil)
	got = got[:0]
	for _, row := range rows {
		got = append(got, row[0]+row[1])
	}
	if want := "+a -b +b +c -d"; strings.Join(got, " ") != want {
		t.Errorf("sortRows = %q, want %q (stable, so -b stays before +b)", strings.Join(got, " "), want)
	}
}

func bucketPolicyOn(bucket, action string) string {
	return cfnResource("AWS::S3::BucketPolicy", `{"Bucket": "`+bucket+`", "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "`+action+`", "Principal": "*"}`)+`}`)
}

// The security-group table sorts by group, then ingress before egress, keeping the order of rows that tie (J.4-D6).
func TestSecurityGroupRowsSort(t *testing.T) {
	group := func(ingress, egress string) string {
		return cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [`+ingress+`], "SecurityGroupEgress": [`+egress+`]}`)
	}
	tcp := func(port string) string {
		return `{"IpProtocol": "tcp", "FromPort": ` + port + `, "ToPort": ` + port + `, "CidrIp": "0.0.0.0/0"}`
	}
	d := fullDiff(t,
		templateOf("A", group(tcp("1"), tcp("2")), "B", group(tcp("3"), "")),
		templateOf("A", group(tcp("4"), tcp("5")), "B", group("", tcp("6"))),
	)
	checkRows(t, "security groups", d.SecurityGroups.Summarize(), [][]string{
		{"", "Group", "Dir", "Protocol", "Peer"},
		{"+", "${A.GroupId}", "In", "TCP 4", "Everyone (IPv4)"},
		{"-", "${A.GroupId}", "In", "TCP 1", "Everyone (IPv4)"},
		{"+", "${A.GroupId}", "Out", "TCP 5", "Everyone (IPv4)"},
		{"-", "${A.GroupId}", "Out", "TCP 2", "Everyone (IPv4)"},
		{"-", "${B.GroupId}", "In", "TCP 3", "Everyone (IPv4)"},
		{"+", "${B.GroupId}", "Out", "TCP 6", "Everyone (IPv4)"},
	})
}

// A statement whose effect is unknown broadens permissions whether it is added or removed (J.4-D7).
// Upstream reads it as negative unless it has a Not… target, so adding one doesn't broaden permissions and removing one does: in the three cases below, upstream's permissionsBroadened is false, true and false.
func TestUnknownEffectBroadens(t *testing.T) {
	conditional := `{"Fn::If": ["C", {"Effect": "Allow", "Action": "s3:*", "Resource": "*"}, {"Ref": "AWS::NoValue"}]}`
	refEffect := `{"Effect": {"Ref": "EffectParam"}, "Action": "s3:*", "Resource": "*"}`
	checkPermissions(t, fullDiff(t, `{}`, userWithPolicy(conditional)), true, true)
	checkPermissions(t, fullDiff(t, userWithPolicy(conditional), `{}`), true, true)
	checkPermissions(t, fullDiff(t, `{}`, userWithPolicy(refEffect)), true, true)

	for _, tt := range []struct {
		effect          Effect
		notTarget       bool
		negative        bool // upstream's isNegativeStatement, which IsNegative keeps
		added, removed  bool // whether adding or removing the statement broadens permissions
		upstreamAdded   bool // upstream's answer for an addition, which differs for an unknown effect
		upstreamRemoved bool // upstream's answer for a removal, which differs for an unknown effect
	}{
		{EffectAllow, false, false, true, false, true, false},
		{EffectAllow, true, true, false, true, false, true},
		{EffectDeny, false, true, false, true, false, true},
		{EffectDeny, true, false, true, false, true, false},
		{EffectUnknown, false, true, true, true, false, true},
		{EffectUnknown, true, false, true, true, true, false},
	} {
		s := &Statement{Effect: tt.effect, Actions: Targets{Not: tt.notTarget}}
		if got := isNegativeStatement(tt.effect, tt.notTarget); got != tt.negative || s.IsNegative() != tt.negative {
			t.Errorf("isNegativeStatement(%s, %t) = %t, want upstream's %t", tt.effect, tt.notTarget, got, tt.negative)
		}
		if got := broadens(s, true); got != tt.added {
			t.Errorf("broadens(%s, not target %t, added) = %t, want %t (upstream's: %t)", tt.effect, tt.notTarget, got, tt.added, tt.upstreamAdded)
		}
		if got := broadens(s, false); got != tt.removed {
			t.Errorf("broadens(%s, not target %t, removed) = %t, want %t (upstream's: %t)", tt.effect, tt.notTarget, got, tt.removed, tt.upstreamRemoved)
		}
	}
}

// Kept as upstream's, as limitations: an inline rule that doesn't render to an object is dropped, and so is a conditional rule list, and a conditional PolicyDocument yields no statements; each is no change at all (J.4-D7).
func TestMirroredLimitations(t *testing.T) {
	for name, new := range map[string]string{
		"conditional rule":   templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [{"Fn::If": ["C", {"IpProtocol": "-1", "CidrIp": "0.0.0.0/0"}, {"Ref": "AWS::NoValue"}]}]}`)),
		"conditional rules":  templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": {"Fn::If": ["C", [{"IpProtocol": "-1", "CidrIp": "0.0.0.0/0"}], []]}}`)),
		"conditional policy": templateOf("R", cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": {"Fn::If": ["C", `+poldoc(allowS3)+`, `+poldoc(allowS3)+`]}}`)),
	} {
		t.Run(name, func(t *testing.T) {
			checkPermissions(t, fullDiff(t, `{}`, new), false, false)
		})
	}
}

// AWS::IAM::RolePolicy, UserPolicy and GroupPolicy name their principal in RoleName, UserName and GroupName, so they yield statements and can broaden permissions, as AWS::IAM::Policy with Roles does (J.4-D8).
// Upstream reads only Groups, Users and Roles, so the three yield no statements and never broaden.
// An AWS::IAM::ManagedPolicy that names no identity yields nothing, rightly, since it grants nothing until it is attached.
func TestIdentityPolicyResourcePrincipals(t *testing.T) {
	doc := poldoc(`{"Effect": "Allow", "Action": "*", "Resource": "*"}`)
	for _, tt := range []struct {
		typ, props string
		principals string // the principals of the statements added, or none
	}{
		{"AWS::IAM::Policy", `{"PolicyName": "P", "Roles": [{"Ref": "R"}], "PolicyDocument": ` + doc + `}`, "AWS:${R}"},
		// Upstream yields no statements for the next three.
		{"AWS::IAM::RolePolicy", `{"PolicyName": "P", "RoleName": {"Ref": "R"}, "PolicyDocument": ` + doc + `}`, "AWS:${R}"},
		{"AWS::IAM::UserPolicy", `{"PolicyName": "P", "UserName": "u", "PolicyDocument": ` + doc + `}`, "AWS:u"},
		{"AWS::IAM::GroupPolicy", `{"PolicyName": "P", "GroupName": "g", "PolicyDocument": ` + doc + `}`, "AWS:g"},
		{"AWS::IAM::ManagedPolicy", `{"PolicyDocument": ` + doc + `}`, ""},
	} {
		d := fullDiff(t, `{}`, templateOf("X", cfnResource(tt.typ, tt.props)))
		checkPermissions(t, d, tt.principals != "", tt.principals != "")
		var got []string
		for _, s := range d.IAM.Statements.Additions {
			got = append(got, strings.Join(s.Principals.Values, ","))
		}
		if strings.Join(got, " ") != tt.principals {
			t.Errorf("%s: principals = %q, want %q", tt.typ, got, tt.principals)
		}
	}
	// The names are read after Groups, Users and Roles, and only when JavaScript judges them true.
	for _, tt := range []struct{ props, want string }{
		{`{"Groups": ["g"], "Users": ["u"], "Roles": ["r"], "GroupName": "gn", "UserName": "un", "RoleName": "rn"}`, `["g","u","r","gn","un","rn"]`},
		{`{"RoleName": "", "UserName": null, "GroupName": "gn"}`, `["gn"]`},
		{`{"Groups": "ab", "RoleName": "rn"}`, `["a","b","rn"]`},
	} {
		if got := format(t, identityPolicyPrincipals(parse(t, tt.props))); got != tt.want {
			t.Errorf("identityPolicyPrincipals(%s) = %s, want %s", tt.props, got, tt.want)
		}
	}
}

// A Groups that renders to a string, as a Ref to a list parameter does, string-concatenates with Users and Roles in JavaScript, and its characters are each a principal; upstream does this today, for a template CloudFormation accepts.
func TestIdentityPolicyGroupsString(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("X", cfnResource("AWS::IAM::Policy", `{"PolicyName": "P", "Groups": {"Ref": "G"}, "Roles": ["r"], "PolicyDocument": `+poldoc(allowS3)+`}`)))
	var got []string
	for _, s := range d.IAM.Statements.Additions {
		got = append(got, strings.Join(s.Principals.Values, ","))
	}
	if want := "AWS:$ AWS:{ AWS:G AWS:} AWS:r"; strings.Join(got, " ") != want {
		t.Errorf("principals = %q, want %q", strings.Join(got, " "), want)
	}
}

// A role's AssumeRolePolicyDocument is read before its Policies, in internal/spec's order, sorted by name (J.4-D9).
func TestScrutinizedPropertyOrder(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("R", cfnResource("AWS::IAM::Role", `{"Policies": [{"PolicyName": "P", "PolicyDocument": `+poldoc(allowS3)+`}], "AssumeRolePolicyDocument": `+poldoc(assumeLambda)+`}`)))
	var got []string
	for _, s := range d.IAM.Statements.Additions {
		got = append(got, strings.Join(s.Actions.Values, ","))
	}
	if want := "sts:AssumeRole s3:*"; strings.Join(got, " ") != want {
		t.Errorf("additions = %q, want %q", strings.Join(got, " "), want)
	}
}

// Each input that makes upstream's extraction throw a TypeError, failing its whole diff, is read here as holding nothing, so the diff succeeds and the value yields no statement, rule or record (J.4-D10).
// The first four are the cases #74 confirmed by running; the rest are the other places upstream throws, which the extraction oracle confirms with Node's messages, given here as upstream's.
// Fn::GetAtt of null is read as Fn::GetAtt of a value without elements, so its statement is kept, its resource "${undefined.undefined}".
func TestExtractionReadsWhatUpstreamThrowsOn(t *testing.T) {
	policy := cfnResource("AWS::IAM::Policy", `{"PolicyName": "P", "Roles": ["r"], "PolicyDocument": `+poldoc(allowS3)+`}`)
	for _, tt := range []struct {
		name, current, new string
		statements         string // the resources of the statements added, or none
		upstream           string // what upstream's diff throws
	}{
		{"policy without document", `{}`, templateOf("X", cfnResource("AWS::IAM::Policy", `{"PolicyName": "P", "Roles": ["r"]}`)), "", "TypeError: Cannot read properties of undefined (reading 'Statement')"},
		{"resource policy NoValue", `{}`, templateOf("X", cfnResource("AWS::S3::BucketPolicy", `{"Bucket": "b", "PolicyDocument": {"Ref": "AWS::NoValue"}}`)), "", "TypeError: Cannot read properties of undefined (reading 'Statement')"},
		{"null statement", `{}`, userWithPolicy(`null`), "", "TypeError: Cannot read properties of null (reading 'Sid')"},
		{"null inline rule", `{}`, templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [null]}`)), "", "TypeError: Cannot read properties of null (reading 'IpProtocol')"},
		{"null policy", `{}`, templateOf("U", cfnResource("AWS::IAM::User", `{"Policies": [null]}`)), "", "TypeError: Cannot read properties of null (reading 'PolicyDocument')"},
		{"null trust policy", `{}`, templateOf("R", cfnResource("AWS::IAM::Role", `{"AssumeRolePolicyDocument": null}`)), "", "TypeError: Cannot read properties of null (reading 'Statement')"},
		{"number statement", `{}`, userWithPolicy(`5`), "", "TypeError: Cannot use 'in' operator to search for 'NotResource' in 5"},
		{"managed policies NoValue", `{}`, templateOf("R", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": {"Ref": "AWS::NoValue"}}`)), "", "TypeError: Cannot read properties of undefined (reading 'map')"},
		{"managed policies number", `{}`, templateOf("R", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": 5}`)), "", "TypeError: arns.map is not a function"},
		{"Fn::GetAtt of null", `{}`, userWithPolicy(`{"Effect": "Allow", "Action": "s3:*", "Resource": {"Fn::GetAtt": null}}`), "${undefined.undefined}", "TypeError: Cannot read properties of null (reading '0')"},
		{"Groups number", `{}`, templateOf("X", cfnResource("AWS::IAM::Policy", `{"PolicyName": "P", "Groups": 5, "PolicyDocument": `+poldoc(allowS3)+`}`)), "", "TypeError: (properties.Groups || []).concat is not a function"},
		{"Lambda properties NoValue", `{}`, templateOf("X", `{"Type": "AWS::Lambda::Permission", "Properties": {"Ref": "AWS::NoValue"}}`), "", "TypeError: Cannot read properties of undefined (reading 'Action')"},
		{"SSO properties NoValue", `{}`, templateOf("X", `{"Type": "AWS::SSO::Assignment", "Properties": {"Ref": "AWS::NoValue"}}`), "", "TypeError: Cannot read properties of undefined (reading 'InstanceArn')"},
		{"SSO properties null", `{}`, templateOf("X", `{"Type": "AWS::SSO::Assignment", "Properties": null}`), "", "TypeError: Cannot read properties of null (reading 'InstanceArn')"},
		{"rule resource NoValue", `{}`, templateOf("X", `{"Type": "AWS::EC2::SecurityGroupIngress", "Properties": {"Ref": "AWS::NoValue"}}`), "", "TypeError: Cannot read properties of undefined (reading 'IpProtocol')"},
		{"identity policy null props", `{}`, templateOf("X", `{"Type": "AWS::IAM::Policy", "Properties": null}`), "", "TypeError: Cannot read properties of null (reading 'Groups')"},
		{"resource policy null props", `{}`, templateOf("X", `{"Type": "AWS::SQS::QueuePolicy", "Properties": null}`), "", "TypeError: Cannot convert undefined or null to object"},
		// A resource that is null on one side and has a type on the other reaches the reader as null properties; the other side is read as usual.
		{"identity policy null object", `{"Resources": {"X": null}}`, templateOf("X", policy), "*", "TypeError: Cannot read properties of null (reading 'Groups')"},
		// The value that throws yields nothing, and the values beside it are read as usual.
		{"null statement among others", `{}`, userWithPolicy(`null`, allowS3), "*", "TypeError: Cannot read properties of null (reading 'Sid')"},
		{"null policy among others", `{}`, templateOf("U", cfnResource("AWS::IAM::User", `{"Policies": [null, {"PolicyName": "P", "PolicyDocument": `+poldoc(allowS3)+`}]}`)), "*", "TypeError: Cannot read properties of null (reading 'PolicyDocument')"},
		{"Groups number with Roles", `{}`, templateOf("X", cfnResource("AWS::IAM::Policy", `{"PolicyName": "P", "Groups": 5, "Roles": ["r"], "PolicyDocument": `+poldoc(allowS3)+`}`)), "*", "TypeError: (properties.Groups || []).concat is not a function"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			current, new := template(t, tt.current), template(t, tt.new)
			for name, d := range map[string]*TemplateDiff{"FullDiff": FullDiff(current, new, Options{}), "DiffTemplate": DiffTemplate(current, new)} {
				var got []string
				for _, s := range d.IAM.Statements.Additions {
					got = append(got, strings.Join(s.Resources.Values, ","))
				}
				if strings.Join(got, " ") != tt.statements {
					t.Errorf("%s: statements added on %q, want %q", name, got, tt.statements)
				}
				if anyChanges := tt.statements != ""; d.PermissionsAnyChanges() != anyChanges {
					t.Errorf("%s: PermissionsAnyChanges() = %t, want %t", name, d.PermissionsAnyChanges(), anyChanges)
				}
			}
		})
	}
}

// A managed-policy ARN that isn't a string is compared as JSON text, so an object equal to the one on the other side is no change; a number still differs from its string (J.4-D10).
// Upstream compares with ===, so an object ARN is both added and removed, broadening, whenever its resource changes.
func TestManagedPolicyARNIdentity(t *testing.T) {
	role := func(arns, description string) string {
		return templateOf("R", cfnResource("AWS::IAM::Role", `{"ManagedPolicyArns": `+arns+`, "Description": "`+description+`"}`))
	}
	// Upstream adds and removes [object Object] here, broadening.
	checkPermissions(t, fullDiff(t, role(`[{"a": 1}]`, "one"), role(`[{"a": 1}]`, "two")), false, false)
	checkPermissions(t, fullDiff(t, role(`[["x"]]`, "one"), role(`[["x"]]`, "two")), false, false)
	d := fullDiff(t, role(`[{"a": 1}]`, "one"), role(`[{"a": 2}]`, "two"))
	checkPermissions(t, d, true, true)
	checkRows(t, "managed policies", d.IAM.SummarizeManagedPolicies(), [][]string{
		{"", "Resource", "Managed Policy ARN"},
		{"+", "${R}", "[object Object]"},
		{"-", "${R}", "[object Object]"},
	})
	checkPermissions(t, fullDiff(t, role(`[5]`, "one"), role(`["5"]`, "two")), true, true)
	checkPermissions(t, fullDiff(t, role(`["arn", 5]`, "one"), role(`["arn", 5]`, "two")), false, false)
	a := newManagedPolicyAttachment("${R}", parse(t, `{"a": 1}`))
	for _, tt := range []struct {
		arn  string
		want bool
	}{
		{`{"a": 1}`, true},
		{`{"a": 2}`, false},
		{`"[object Object]"`, false},
	} {
		if got := managedPolicyARNsEqual(a, newManagedPolicyAttachment("${R}", parse(t, tt.arn))); got != tt.want {
			t.Errorf("managedPolicyARNsEqual({\"a\": 1}, %s) = %t, want %t", tt.arn, got, tt.want)
		}
	}
}

// A null Condition equals a missing one, since CloudFormation rejects a null condition (J.4-D10); upstream tells them apart, as fast-deep-equal tells null from undefined, adding one statement and removing the other.
func TestNullConditionEqualsMissing(t *testing.T) {
	d := fullDiff(t, userWithPolicy(`{"Effect": "Allow", "Action": "s3:*", "Resource": "*", "Condition": null}`), userWithPolicy(allowS3))
	if d.PermissionsAnyChanges() {
		t.Errorf("additions %d, removals %d, want none", len(d.IAM.Statements.Additions), len(d.IAM.Statements.Removals))
	}
	a, b, c := statement(t, `{"Condition": null}`), statement(t, `{}`), statement(t, `{"Condition": {}}`)
	if !conditionsEqual(a, b) || !conditionsEqual(b, a) || !conditionsEqual(a, a) || !conditionsEqual(b, b) {
		t.Error("conditionsEqual tells a null condition from a missing one")
	}
	if conditionsEqual(a, c) || conditionsEqual(c, b) {
		t.Error("conditionsEqual calls an empty condition equal to a null or missing one")
	}
}

// The language's conversions to text are mirrored, since the tables show them: an object inside Fn::Join, a Ref to a non-string, and a rule without ports (J.4-D10).
func TestStringConversionsMirrorUpstream(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf("B", bucketPolicyOnResource(`{"Fn::Join": ["", ["arn:", {"a": 1}, ["x", "y"]]]}`)))
	if got := d.IAM.SummarizeStatements()[1][1]; got != "arn:[object Object]x,y" {
		t.Errorf("Fn::Join resource = %q", got)
	}
	d = fullDiff(t, `{}`, templateOf("B", bucketPolicyOnResource(`{"Ref": ["a", "b"]}`)))
	if got := d.IAM.SummarizeStatements()[1][1]; got != "${a,b}" {
		t.Errorf("Ref resource = %q", got)
	}
	d = fullDiff(t, `{}`, templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"SecurityGroupIngress": [{"IpProtocol": "icmp", "CidrIp": "10.0.0.0/8"}]}`)))
	if got := d.SecurityGroups.Summarize()[1][3]; got != "ICMP undefined" {
		t.Errorf("protocol = %q", got)
	}
}

func bucketPolicyOnResource(bucket string) string {
	return cfnResource("AWS::S3::BucketPolicy", `{"Bucket": `+bucket+`, "PolicyDocument": `+poldoc(`{"Effect": "Allow", "Action": "s3:GetObject", "Principal": "*"}`)+`}`)
}

// The SSO tables write each element of a list cell, and a missing or null list as nothing.
func TestSSOSummaryCells(t *testing.T) {
	d := fullDiff(t, `{}`, templateOf(
		"PS", cfnResource("AWS::SSO::PermissionSet", `{"Name": "n", "InstanceArn": "i", "CustomerManagedPolicyReferences": null}`),
		"ACA", cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{"InstanceArn": "i", "AccessControlAttributes": [{"Key": "k", "Value": {"Source": []}}, {"Key": null}, null, {"Value": null}, {"Key": "m", "Value": {"Source": ["a", null, "b"]}}]}`),
		"A", cfnResource("AWS::SSO::Assignment", `{"InstanceArn": "", "PermissionSetArn": 0, "PrincipalId": false, "PrincipalType": 5, "TargetId": ["t"], "TargetType": {"a": 1}}`),
	))
	checkRows(t, "assignments", d.IAM.SummarizeSSOAssignments()[1:], [][]string{{"+", "${A}", "", "", "", "5", "t", "[object Object]"}})
	if got := d.IAM.SummarizeSSOPermissionSets()[1][5]; got != "" {
		t.Errorf("references = %q", got)
	}
	if got, want := d.IAM.SummarizeSSOInstanceACAConfigs()[1][3], "Key: k, Values: []\nKey: null, Values: [undefined]\nKey: undefined, Values: [undefined]\nKey: undefined, Values: [undefined]\nKey: m, Values: [a, , b]"; got != want {
		t.Errorf("attributes = %q\nwant %q", got, want)
	}
}

// Summarizing an SSO table writes a list cell that is neither a list nor missing or null as its text, as an Fn::If around the list makes it, and an attribute's Value.Source that isn't a list as its text, "undefined" when it is missing (J.4-D10).
// Upstream throws when it prints the table, with the message given, though its diff succeeds.
func TestSSOSummaryWritesNonListsAsText(t *testing.T) {
	for _, tt := range []struct {
		name, resource, want string
		cell                 int
		summarize            func(*IAMChanges) [][]string
		upstream             string // what upstream's printing throws
	}{
		{"conditional references", cfnResource("AWS::SSO::PermissionSet", `{"Name": "n", "CustomerManagedPolicyReferences": {"Fn::If": ["C", [], []]}}`), `{"Fn::If":["C",[],[]]}`, 5, (*IAMChanges).SummarizeSSOPermissionSets, "TypeError: att.ssoCustomerManagedPolicyReferences?.map is not a function"},
		{"false references", cfnResource("AWS::SSO::PermissionSet", `{"CustomerManagedPolicyReferences": false}`), "", 5, (*IAMChanges).SummarizeSSOPermissionSets, "TypeError: att.ssoCustomerManagedPolicyReferences?.map is not a function"},
		{"object references", cfnResource("AWS::SSO::PermissionSet", `{"CustomerManagedPolicyReferences": {"Name": "x"}}`), "[object Object]", 5, (*IAMChanges).SummarizeSSOPermissionSets, "TypeError: att.ssoCustomerManagedPolicyReferences?.map is not a function"},
		{"conditional attributes", cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{"AccessControlAttributes": {"Fn::If": ["C", [], []]}}`), `{"Fn::If":["C",[],[]]}`, 3, (*IAMChanges).SummarizeSSOInstanceACAConfigs, "TypeError: att.accessControlAttributes?.map is not a function"},
		{"Value without Source", cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{"AccessControlAttributes": [{"Key": "k", "Value": {}}]}`), "Key: k, Values: [undefined]", 3, (*IAMChanges).SummarizeSSOInstanceACAConfigs, "TypeError: Cannot read properties of undefined (reading 'join')"},
		{"null Source", cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{"AccessControlAttributes": [{"Key": "k", "Value": {"Source": null}}]}`), "Key: k, Values: [null]", 3, (*IAMChanges).SummarizeSSOInstanceACAConfigs, "TypeError: Cannot read properties of null (reading 'join')"},
		{"string Source", cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{"AccessControlAttributes": [{"Key": "k", "Value": {"Source": "s"}}]}`), "Key: k, Values: [s]", 3, (*IAMChanges).SummarizeSSOInstanceACAConfigs, "TypeError: aca?.Value?.Source.join is not a function"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := fullDiff(t, `{}`, templateOf("X", tt.resource))
			checkPermissions(t, d, true, true)
			rows := tt.summarize(&d.IAM)
			if len(rows) != 2 || rows[1][tt.cell] != tt.want {
				t.Errorf("summary = %q, want cell %d of the row %q", rows, tt.cell, tt.want)
			}
		})
	}
}

// An IAM Identity Center record differs when a property goes from missing to null, as deepEqual tells undefined from null, and is equal when only an unscrutinized property changes.
func TestSSORecordEquality(t *testing.T) {
	assignment := func(props string) string { return templateOf("A", cfnResource("AWS::SSO::Assignment", props)) }
	d := fullDiff(t, assignment(`{"InstanceArn": "i"}`), assignment(`{"InstanceArn": "i", "TargetId": null}`))
	if !d.IAM.SSOAssignments.HasAdditions() || !d.IAM.SSOAssignments.HasRemovals() {
		t.Error("a null property doesn't differ from a missing one")
	}
	d = fullDiff(t, assignment(`{"InstanceArn": "i", "Other": 1}`), assignment(`{"InstanceArn": "i", "Other": 2}`))
	if d.PermissionsAnyChanges() {
		t.Error("an unscrutinized property changes the record")
	}
}

// A resource whose type changes counts as removing a resource of its old type and adding one of its new, without property scrutiny; a Fn::ForEach entry and a resource the specification doesn't know are skipped.
func TestScrutinyOfResourceTypes(t *testing.T) {
	policyProps := `{"PolicyName": "P", "Roles": ["r"], "PolicyDocument": ` + poldoc(allowS3) + `}`
	// Without PolicyName, the old properties would also read as a resource policy on r, were they read for the new type.
	d := fullDiff(t, templateOf("X", cfnResource("AWS::IAM::Policy", `{"Roles": ["r"], "PolicyDocument": `+poldoc(allowS3)+`}`)), templateOf("X", cfnResource("AWS::S3::BucketPolicy", `{"Bucket": "b", "PolicyDocument": `+poldoc(allowS3)+`}`)))
	checkJSON(t, "type change", iamJSON(d.IAM), `{
		"statementAdditions": [{"effect": "Allow", "resources": {"not": false, "values": ["b"]}, "principals": {"not": false, "values": []}, "actions": {"not": false, "values": ["s3:*"]}}],
		"statementRemovals": [{"effect": "Allow", "resources": {"not": false, "values": ["*"]}, "principals": {"not": false, "values": ["AWS:r"]}, "actions": {"not": false, "values": ["s3:*"]}}]
	}`)
	// A role's Policies aren't read when it becomes a user, so removing them is no change.
	d = fullDiff(t, templateOf("X", cfnResource("AWS::IAM::Role", `{"Policies": [{"PolicyName": "P", "PolicyDocument": `+poldoc(allowS3)+`}]}`)), templateOf("X", cfnResource("AWS::IAM::User", `{}`)))
	checkPermissions(t, d, false, false)
	d = fullDiff(t, `{}`, `{"Resources": {"Fn::ForEach::Policies": ["X", ["a"], {"P${X}": `+cfnResource("AWS::IAM::Policy", policyProps)+`}], "C": `+cfnResource("Custom::Thing", policyProps)+`}}`)
	checkPermissions(t, d, false, false)
}

// Only changed resources are read, and an element on both sides cancels however often it appears; statements compare without the diff's coercions (J.4-D4).
func TestOnlyChangesAreRead(t *testing.T) {
	checkPermissions(t, fullDiff(t, userWithPolicy(allowS3), userWithPolicy(allowS3)), false, false)
	twice := templateOf("U", cfnResource("AWS::IAM::User", `{"Policies": [{"PolicyName": "P", "PolicyDocument": `+poldoc(allowS3, allowS3)+`}]}`))
	checkPermissions(t, fullDiff(t, twice, userWithPolicy(allowS3)), false, false)
	condition := func(port string) string {
		return userWithPolicy(`{"Effect": "Allow", "Action": "s3:*", "Resource": "*", "Condition": {"NumericEquals": {"p": ` + port + `}}}`)
	}
	// "80" and 80 are equal to the diff, so the resource is unchanged and not read; with another change, the statements differ.
	checkPermissions(t, fullDiff(t, condition(`"80"`), condition(`80`)), false, false)
	withPath := strings.Replace(condition(`80`), `"Policies"`, `"Path": "/p/", "Policies"`, 1)
	checkPermissions(t, fullDiff(t, condition(`"80"`), withPath), true, true)
}

// The fixture corpus's templates with roles broaden permissions when deployed afresh, change nothing against themselves, and change without broadening when removed.
func TestFixturesPermissionBroadening(t *testing.T) {
	for _, name := range []string{"stack-with-role", "stack-with-asset"} {
		v, err := cfntemplate.ParseJSON(fixtures.ReadFile(t, name+"/cdk.out/Stack1.template.json"))
		if err != nil {
			t.Fatal(err)
		}
		tmpl := v.(*Object)
		for _, tt := range []struct {
			what              string
			current, new      *Object
			broadened, change bool
		}{
			{"from empty", &Object{}, tmpl, true, true},
			{"against itself", tmpl, tmpl, false, false},
			{"to empty", tmpl, &Object{}, false, true},
		} {
			d := diffTemplates(t, tt.current, tt.new, Options{})
			if d.PermissionsBroadened() != tt.broadened || d.PermissionsAnyChanges() != tt.change {
				t.Errorf("%s %s: broadened %t, changes %t; want %t, %t", name, tt.what, d.PermissionsBroadened(), d.PermissionsAnyChanges(), tt.broadened, tt.change)
			}
		}
	}
}

// Adding an IAM Identity Center resource broadens permissions, whatever it holds, and removing one changes them without broadening.
func TestSSOBroadening(t *testing.T) {
	for _, r := range []string{
		cfnResource("AWS::SSO::PermissionSet", `{"Name": "n", "InstanceArn": "i"}`),
		cfnResource("AWS::SSO::Assignment", `{"InstanceArn": "i"}`),
		cfnResource("AWS::SSO::InstanceAccessControlAttributeConfiguration", `{"InstanceArn": "i"}`),
	} {
		checkPermissions(t, fullDiff(t, `{}`, templateOf("X", r)), true, true)
		checkPermissions(t, fullDiff(t, templateOf("X", r), `{}`), false, true)
	}
}

// Removing a security-group rule, ingress or egress, changes permissions without broadening them.
func TestSecurityGroupRemoval(t *testing.T) {
	rule := `[{"IpProtocol": "tcp", "FromPort": 22, "ToPort": 22, "CidrIp": "10.0.0.0/8"}]`
	for _, key := range []string{"SecurityGroupIngress", "SecurityGroupEgress"} {
		checkPermissions(t, fullDiff(t, templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{"`+key+`": `+rule+`}`)), templateOf("SG", cfnResource("AWS::EC2::SecurityGroup", `{}`))), false, true)
	}
}

func TestChangesPredicates(t *testing.T) {
	for _, tt := range []struct {
		c                            Changes[int]
		changes, additions, removals bool
	}{
		{Changes[int]{}, false, false, false},
		{Changes[int]{Additions: []int{1}}, true, true, false},
		{Changes[int]{Removals: []int{1}}, true, false, true},
	} {
		if tt.c.HasChanges() != tt.changes || tt.c.HasAdditions() != tt.additions || tt.c.HasRemovals() != tt.removals {
			t.Errorf("%+v: HasChanges, HasAdditions, HasRemovals = %t, %t, %t", tt.c, tt.c.HasChanges(), tt.c.HasAdditions(), tt.c.HasRemovals())
		}
	}
}

// Statements are equal as upstream's Statement.equal makes them: Sid, effect, text, each target and its negation, and the condition as fast-deep-equal compares it.
func TestStatementEqual(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{`{"Action": ["b", "a"]}`, `{"Action": ["a", "b"]}`, true},
		{`{"Sid": "", "Action": "a"}`, `{"Action": "a"}`, false},
		{`{"Sid": 5, "Action": "a"}`, `{"Action": "a"}`, true},
		{`""`, `{}`, false},
		{`"x"`, `"x"`, true},
		{`{"Action": "a"}`, `{"NotAction": "a"}`, false},
		{`{"Effect": "Allow"}`, `{"Effect": "Deny"}`, false},
		{`{"Principal": "a"}`, `{"Principal": "b"}`, false},
		{`{"Resource": "a"}`, `{"Resource": "b"}`, false},
		{`{"Condition": {"a": [1, 2]}}`, `{"Condition": {"a": [1, 2, 3]}}`, false},
		{`{"Condition": {"a": [1, 2, 3]}}`, `{"Condition": {"a": [1, 2]}}`, false},
		{`{"Condition": {"a": null}}`, `{"Condition": {"b": null}}`, false},
		{`{"Condition": {"a": 1, "b": 2}}`, `{"Condition": {"b": 2, "a": 1}}`, true},
		{`{"Condition": {"a": 1}}`, `{"Condition": {"a": "1"}}`, false},
	} {
		if got := statement(t, tt.a).Equal(statement(t, tt.b)); got != tt.want {
			t.Errorf("%s equal to %s = %t, want %t", tt.a, tt.b, got, tt.want)
		}
	}
	nan := []any{math.NaN()}
	if !fastDeepEqual(nan, nan) || !fastDeepEqual(math.NaN(), math.NaN()) || fastDeepEqual(math.NaN(), 1.0) {
		t.Error("fastDeepEqual doesn't hold NaN equal to NaN alone")
	}
}

// Rules are equal as upstream's SecurityGroupRule.equal makes them: group, protocol, ports and peer, each with ===.
func TestRuleEqual(t *testing.T) {
	for _, tt := range []struct {
		a, b string
		want bool
	}{
		{`{"IpProtocol": "tcp", "FromPort": 1, "ToPort": 2, "CidrIp": "x", "GroupId": "g"}`, `{"GroupId": "g", "CidrIp": "x", "ToPort": 2, "FromPort": 1, "IpProtocol": "tcp"}`, true},
		{`{"IpProtocol": "tcp"}`, `{"IpProtocol": "udp"}`, false},
		{`{"GroupId": "g"}`, `{"GroupId": "h"}`, false},
		{`{"FromPort": 1}`, `{"FromPort": 2}`, false},
		{`{"FromPort": null}`, `{}`, false},
		{`{"ToPort": 1}`, `{"ToPort": "1"}`, false},
		{`{"ToPort": null}`, `{}`, false},
		{`{"CidrIp": "x"}`, `{"SourceSecurityGroupId": "x"}`, false},
		{`{"CidrIp": "x"}`, `{}`, false},
		{`{}`, `{"CidrIp": "x"}`, false},
		{`{"CidrIp": "x"}`, `{"CidrIpv6": "x"}`, true},
		{`{"CidrIp": "x"}`, `{"CidrIp": "y"}`, false},
		{`{"CidrIp": {"a": 1}}`, `{"CidrIp": {"a": 1}}`, false},
	} {
		if got := rule(t, tt.a).Equal(rule(t, tt.b)); got != tt.want {
			t.Errorf("%s equal to %s = %t, want %t", tt.a, tt.b, got, tt.want)
		}
	}
}

// Attachments are equal when they attach the same policy to the same identity.
func TestManagedPolicyAttachmentEqual(t *testing.T) {
	a := newManagedPolicyAttachment("${A}", "arn")
	if !a.Equal(newManagedPolicyAttachment("${A}", "arn")) || a.Equal(newManagedPolicyAttachment("${B}", "arn")) || a.Equal(newManagedPolicyAttachment("${A}", "arn2")) {
		t.Error("attachment equality")
	}
}
