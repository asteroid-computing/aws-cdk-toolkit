// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package cfndiff

import (
	"os"
	"strings"
	"testing"
)

// oracleReaders run the Go reader for each reader the extraction oracle names, writing its result as extract.mjs writes upstream's.
var oracleReaders = map[string]func(v any, id string) any{
	"statement": func(v any, _ string) any {
		if s := newStatement(v); s != nil {
			return statementsOracle([]*Statement{s})
		}
		return statementsOracle(nil)
	},
	"lambda":                    statementReader(func(v any, _ string) []*Statement { return readLambdaStatements(v, true) }),
	"identityPolicies":          statementReader(func(v any, id string) []*Statement { return readIdentityPolicies(v, true, id) }),
	"identityPolicyResource":    statementReader(func(v any, _ string) []*Statement { return readIdentityPolicyResource(v, true) }),
	"resourceStatements":        statementReader(func(v any, id string) []*Statement { return readResourceStatements(v, true, id) }),
	"permissionSetInlinePolicy": statementReader(func(v any, id string) []*Statement { return readPermissionSetInlinePolicy(v, true, id) }),
	"resourcePolicyResource":    statementReader(func(v any, _ string) []*Statement { return readResourcePolicyResource(v, true) }),
	"managedPolicies": func(v any, id string) any {
		l := []any{}
		for _, a := range readManagedPolicies(v, true, id) {
			o := &Object{}
			o.Set("identityArn", a.IdentityARN)
			o.Set("managedPolicyArn", a.ManagedPolicyARN)
			l = append(l, o)
		}
		return l
	},
	"permissionSetSummary": func(v any, id string) any {
		c := IAMChanges{SSOPermissionSets: Changes[*SSOPermissionSet]{Additions: readSSOPermissionSet(v, true, id)}}
		return rowsOracle(c.SummarizeSSOPermissionSets())
	},
	"acaSummary": func(v any, id string) any {
		c := IAMChanges{SSOInstanceACAConfigs: Changes[*SSOInstanceACAConfig]{Additions: readSSOInstanceACAConfig(v, true, id)}}
		return rowsOracle(c.SummarizeSSOInstanceACAConfigs())
	},
	"inlineRules": ruleReader(func(v any, id string) []*SecurityGroupRule { return readInlineRules(v, true, id) }),
	"ruleResource": ruleReader(func(v any, _ string) []*SecurityGroupRule {
		return readRuleResource(v, true)
	}),
}

// rowsOracle writes a summary table as a list of lists of strings.
func rowsOracle(rows [][]string) any {
	l := []any{}
	for _, row := range rows {
		r := []any{}
		for _, cell := range row {
			r = append(r, cell)
		}
		l = append(l, r)
	}
	return l
}

func statementReader(read func(v any, id string) []*Statement) func(v any, id string) any {
	return func(v any, id string) any {
		return statementsOracle(read(v, id))
	}
}

func statementsOracle(ss []*Statement) []any {
	l := []any{}
	for _, s := range ss {
		r := s.Render()
		rendered := &Object{}
		rendered.Set("resource", r.Resource)
		rendered.Set("effect", r.Effect)
		rendered.Set("action", r.Action)
		rendered.Set("principal", r.Principal)
		rendered.Set("condition", r.Condition)
		o := &Object{}
		o.Set("json", statementJSON(s))
		o.Set("negative", s.IsNegative())
		o.Set("render", rendered)
		l = append(l, o)
	}
	return l
}

func ruleReader(read func(v any, id string) []*SecurityGroupRule) func(v any, id string) any {
	return func(v any, id string) any {
		l := []any{}
		for _, r := range read(v, id) {
			o := &Object{}
			o.Set("json", ruleJSON(r))
			o.Set("protocol", r.DescribeProtocol())
			o.Set("peer", r.DescribePeer())
			l = append(l, o)
		}
		return l
	}
}

// d10Extracts are the oracle's rows on which upstream's extraction throws a TypeError, keyed by reader and input, with the fixed answer, written as the oracle writes one (J.4-D10).
// The value upstream couldn't read yields no statement, rule or record, so most are empty; the SSO summaries write a cell that isn't a list as its text; a statement list or a Groups is read without the value that threw.
var d10Extracts = map[string]string{
	`statement null`:                 `[]`,
	`statement 5`:                    `[]`,
	`statement true`:                 `[]`,
	`lambda {"Ref":"AWS::NoValue"}`:  `[]`,
	`identityPolicies ["text",5,[]]`: `[{"json":{"type":"unparseable","repr":"text"},"negative":true,"render":{"resource":"text","effect":"","action":"","principal":"AWS:${Id}","condition":""}}]`,
	`identityPolicies [null]`:        `[]`,
	`identityPolicies [{"PolicyDocument":{"Statement":[null]}}]`:                                                                                          `[]`,
	`identityPolicyResource {"Groups":5,"PolicyDocument":{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}}`:       `[]`,
	`identityPolicyResource {"Groups":{"a":1},"PolicyDocument":{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}}`: `[]`,
	`identityPolicyResource {"Roles":["r"]}`:                                              `[]`,
	`identityPolicyResource {"Roles":["r"],"PolicyDocument":null}`:                        `[]`,
	`identityPolicyResource null`:                                                         `[]`,
	`identityPolicyResource {"Ref":"AWS::NoValue"}`:                                       `[]`,
	`resourceStatements null`:                                                             `[]`,
	`resourceStatements {"Statement":null}`:                                               `[]`,
	`permissionSetInlinePolicy null`:                                                      `[]`,
	`resourcePolicyResource {"Bucket":"b","PolicyDocument":{"Ref":"AWS::NoValue"}}`:       `[]`,
	`resourcePolicyResource {"Bucket":"b","PolicyDocument":null}`:                         `[]`,
	`resourcePolicyResource {"Bucket":"b"}`:                                               `[]`,
	`resourcePolicyResource null`:                                                         `[]`,
	`resourcePolicyResource "ab"`:                                                         `[]`,
	`resourcePolicyResource 5`:                                                            `[]`,
	`managedPolicies 5`:                                                                   `[]`,
	`managedPolicies true`:                                                                `[]`,
	`managedPolicies {"a":1}`:                                                             `[]`,
	`managedPolicies {"Ref":"AWS::NoValue"}`:                                              `[]`,
	`inlineRules [null]`:                                                                  `[]`,
	`permissionSetSummary {"CustomerManagedPolicyReferences":{"Fn::If":["C",[],[]]}}`:     `[["","Resource","InstanceArn","PermissionSet name","PermissionsBoundary","CustomerManagedPolicyReferences"],["+","${PS}","","","","{\"Fn::If\":[\"C\",[],[]]}"]]`,
	`permissionSetSummary {"CustomerManagedPolicyReferences":false}`:                      `[["","Resource","InstanceArn","PermissionSet name","PermissionsBoundary","CustomerManagedPolicyReferences"],["+","${PS}","","","",""]]`,
	`permissionSetSummary {"CustomerManagedPolicyReferences":{"Name":"x"}}`:               `[["","Resource","InstanceArn","PermissionSet name","PermissionsBoundary","CustomerManagedPolicyReferences"],["+","${PS}","","","","[object Object]"]]`,
	`permissionSetSummary {"CustomerManagedPolicyReferences":5}`:                          `[["","Resource","InstanceArn","PermissionSet name","PermissionsBoundary","CustomerManagedPolicyReferences"],["+","${PS}","","","","5"]]`,
	`acaSummary {"AccessControlAttributes":[{"Value":"v"}]}`:                              `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","Key: undefined, Values: [undefined]"]]`,
	`acaSummary {"AccessControlAttributes":{"Fn::If":["C",[],[]]}}`:                       `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","{\"Fn::If\":[\"C\",[],[]]}"]]`,
	`acaSummary {"AccessControlAttributes":""}`:                                           `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","",""]]`,
	`acaSummary {"AccessControlAttributes":{"Key":"k"}}`:                                  `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","[object Object]"]]`,
	`acaSummary {"AccessControlAttributes":[{"Key":"k","Value":{}}]}`:                     `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","Key: k, Values: [undefined]"]]`,
	`acaSummary {"AccessControlAttributes":[{"Key":"k","Value":{"Source":null}}]}`:        `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","Key: k, Values: [null]"]]`,
	`acaSummary {"AccessControlAttributes":[{"Key":"k","Value":{"Source":"s"}}]}`:         `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","Key: k, Values: [s]"]]`,
	`acaSummary {"AccessControlAttributes":[{"Key":"k","Value":{"Source":{"Ref":"L"}}}]}`: `[["","Resource","InstanceArn","AccessControlAttributes"],["+","${ACA}","","Key: k, Values: [${L}]"]]`,
	`ruleResource {"Ref":"AWS::NoValue"}`:                                                 `[]`,
}

// d8Extracts are the oracle's rows on which upstream's identity-policy reader names no principal, so yields no statements, keyed as d10Extracts are, with the fixed answer, which reads RoleName, UserName and GroupName (J.4-D8).
var d8Extracts = map[string]string{
	`identityPolicyResource {"RoleName":"r","PolicyName":"p","PolicyDocument":{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"s3:*","Resource":"*"}]}}`: `[{"json":{"effect":"Allow","resources":{"not":false,"values":["*"]},"principals":{"not":false,"values":["AWS:r"]},"actions":{"not":false,"values":["s3:*"]}},"negative":false,"render":{"resource":"*","effect":"Allow","action":"s3:*","principal":"AWS:r","condition":""}}]`,
}

// The readers of IAM statements, managed policies and security-group rules agree with upstream's on every value in the oracle's table, which runs upstream's own code under Node; regenerate it with extract.mjs.
// The table is upstream's answer, unfixed, the values that make upstream throw included, with Node's messages: on those rows, which d10Extracts lists, and on the rows d8Extracts lists, the fixed answer is expected instead (J.4-D8, J.4-D10).
func TestExtractionMatchesUpstream(t *testing.T) {
	b, err := os.ReadFile("testdata/security/extract.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	rows := parse(t, string(b)).([]any)
	if len(rows) < 100 {
		t.Fatalf("the oracle has %d rows", len(rows))
	}
	fixed := 0
	for _, row := range rows {
		r := row.([]any)
		reader, id, in, want := r[0].(string), r[1].(string), r[2].(string), r[3].(string)
		read, ok := oracleReaders[reader]
		if !ok {
			t.Fatalf("no reader %s", reader)
		}
		got := read(parse(t, in), id)
		if w, ok := d8Extracts[reader+" "+in]; ok {
			if want != "[]" {
				t.Errorf("%s(%s): upstream yields %s, not no statements; remove it from d8Extracts", reader, in, want)
			}
			want = w
			fixed++
		} else if strings.HasPrefix(want, "TypeError: ") {
			w, ok := d10Extracts[reader+" "+in]
			if !ok {
				t.Errorf("%s(%s): upstream throws %s, and d10Extracts has no fixed answer; got %s", reader, in, want, format(t, got))
				continue
			}
			want = w
			fixed++
		}
		if w := parse(t, want); !fastDeepEqual(got, w) {
			t.Errorf("%s(%s) = %s\nwant %s", reader, in, format(t, got), format(t, w))
		}
	}
	if fixed != len(d10Extracts)+len(d8Extracts) {
		t.Errorf("%d of d10Extracts' and d8Extracts' %d rows are in the oracle", fixed, len(d10Extracts)+len(d8Extracts))
	}
}
