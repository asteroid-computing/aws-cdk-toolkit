package cfndiff

import (
	"errors"
	"os"
	"strings"
	"testing"
)

// oracleReaders run the Go reader for each reader the extraction oracle names, writing its result as extract.mjs writes upstream's.
var oracleReaders = map[string]func(v any, id string) (any, error){
	"statement": func(v any, _ string) (any, error) {
		s, err := newStatement(v)
		if err != nil {
			return nil, err
		}
		return statementsOracle([]*Statement{s}), nil
	},
	"lambda":                    statementReader(func(v any, _ string) ([]*Statement, error) { return readLambdaStatements(v, true) }),
	"identityPolicies":          statementReader(func(v any, id string) ([]*Statement, error) { return readIdentityPolicies(v, true, id) }),
	"identityPolicyResource":    statementReader(func(v any, _ string) ([]*Statement, error) { return readIdentityPolicyResource(v, true) }),
	"resourceStatements":        statementReader(func(v any, id string) ([]*Statement, error) { return readResourceStatements(v, true, id) }),
	"permissionSetInlinePolicy": statementReader(func(v any, id string) ([]*Statement, error) { return readPermissionSetInlinePolicy(v, true, id) }),
	"resourcePolicyResource":    statementReader(func(v any, _ string) ([]*Statement, error) { return readResourcePolicyResource(v, true) }),
	"managedPolicies": func(v any, id string) (any, error) {
		as, err := readManagedPolicies(v, true, id)
		if err != nil {
			return nil, err
		}
		l := []any{}
		for _, a := range as {
			o := &Object{}
			o.Set("identityArn", a.IdentityARN)
			o.Set("managedPolicyArn", a.ManagedPolicyARN)
			l = append(l, o)
		}
		return l, nil
	},
	"permissionSetSummary": func(v any, id string) (any, error) {
		s, err := readSSOPermissionSet(v, true, id)
		if err != nil {
			return nil, err
		}
		c := IAMChanges{SSOPermissionSets: Changes[*SSOPermissionSet]{Additions: s}}
		return rowsOracle(c.SummarizeSSOPermissionSets())
	},
	"acaSummary": func(v any, id string) (any, error) {
		s, err := readSSOInstanceACAConfig(v, true, id)
		if err != nil {
			return nil, err
		}
		c := IAMChanges{SSOInstanceACAConfigs: Changes[*SSOInstanceACAConfig]{Additions: s}}
		return rowsOracle(c.SummarizeSSOInstanceACAConfigs())
	},
	"inlineRules": ruleReader(func(v any, id string) ([]*SecurityGroupRule, error) { return readInlineRules(v, true, id) }),
	"ruleResource": ruleReader(func(v any, _ string) ([]*SecurityGroupRule, error) {
		return readRuleResource(v, true)
	}),
}

// rowsOracle writes a summary table as a list of lists of strings, or returns the error without the record it names, which upstream's message lacks.
func rowsOracle(rows [][]string, err error) (any, error) {
	if err != nil {
		return nil, errors.Unwrap(err)
	}
	l := []any{}
	for _, row := range rows {
		r := []any{}
		for _, cell := range row {
			r = append(r, cell)
		}
		l = append(l, r)
	}
	return l, nil
}

func statementReader(read func(v any, id string) ([]*Statement, error)) func(v any, id string) (any, error) {
	return func(v any, id string) (any, error) {
		s, err := read(v, id)
		if err != nil {
			return nil, err
		}
		return statementsOracle(s), nil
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

func ruleReader(read func(v any, id string) ([]*SecurityGroupRule, error)) func(v any, id string) (any, error) {
	return func(v any, id string) (any, error) {
		rs, err := read(v, id)
		if err != nil {
			return nil, err
		}
		l := []any{}
		for _, r := range rs {
			o := &Object{}
			o.Set("json", ruleJSON(r))
			o.Set("protocol", r.DescribeProtocol())
			o.Set("peer", r.DescribePeer())
			l = append(l, o)
		}
		return l, nil
	}
}

// The readers of IAM statements, managed policies and security-group rules agree with upstream's on every value in the oracle's table, which runs upstream's own code under Node, the values that make upstream throw included, with Node's messages (J.4-D10); regenerate it with extract.mjs.
func TestExtractionMatchesUpstream(t *testing.T) {
	b, err := os.ReadFile("testdata/security/extract.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	rows := parse(t, string(b)).([]any)
	if len(rows) < 100 {
		t.Fatalf("the oracle has %d rows", len(rows))
	}
	for _, row := range rows {
		r := row.([]any)
		reader, id, in, want := r[0].(string), r[1].(string), r[2].(string), r[3].(string)
		read, ok := oracleReaders[reader]
		if !ok {
			t.Fatalf("no reader %s", reader)
		}
		got, err := read(parse(t, in), id)
		if err != nil {
			if err.Error() != want {
				t.Errorf("%s(%s) failed: %v, want %s", reader, in, err, want)
			}
			continue
		}
		if strings.HasPrefix(want, "TypeError: ") {
			t.Errorf("%s(%s) = %s, want TypeError", reader, in, format(t, got))
			continue
		}
		if w := parse(t, want); !fastDeepEqual(got, w) {
			t.Errorf("%s(%s) = %s\nwant %s", reader, in, format(t, got), format(t, w))
		}
	}
}
