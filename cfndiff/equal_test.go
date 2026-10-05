package cfndiff

import (
	"fmt"
	"math"
	"os"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// parse returns a JSON value as a template value.
func parse(t testing.TB, s string) any {
	t.Helper()
	v, err := cfntemplate.ParseJSON([]byte(s))
	if err != nil {
		t.Fatalf("ParseJSON(%s): %v", s, err)
	}
	return v
}

// format returns a template value as compact JSON.
func format(t testing.TB, v any) string {
	t.Helper()
	b, err := cfntemplate.FormatJSON(v, "")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Equal agrees with upstream's deepEqual on every pair in the oracle's table, the rows of J.2-D4 included, since D4 mirrors upstream; regenerate it with equal.mjs.
func TestEqualMatchesUpstream(t *testing.T) {
	b, err := os.ReadFile("testdata/equal/equal.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	rows := parse(t, string(b)).([]any)
	if len(rows) < 100 {
		t.Fatalf("the oracle has %d rows", len(rows))
	}
	for _, row := range rows {
		r := row.([]any)
		a, b, want := r[0], r[1], r[2].(bool)
		if got := Equal(a, b); got != want {
			t.Errorf("Equal(%s, %s) = %t, want %t", format(t, a), format(t, b), got, want)
		}
	}
}

// The pairs the oracle can't write as JSON: negative zero, infinity, and an object compared with itself, which JavaScript's === makes equal before any other rule.
func TestEqualBeyondJSON(t *testing.T) {
	inf := parse(t, `1e400`)
	selfDepends := parse(t, `{"DependsOn": "A"}`)
	tests := []struct {
		a, b any
		want bool
	}{
		{math.Copysign(0, -1), 0.0, true},
		{inf, inf, true},
		{inf, "Infinity", true},
		{inf, "1e400", true},
		{parse(t, `-1e400`), "-Infinity", true},
		{inf, 1e308, false},
		// Two DependsOn strings differ, unless they are the same object.
		{selfDepends, selfDepends, true},
		{selfDepends, parse(t, `{"DependsOn": "A"}`), false},
		{[]any{selfDepends}, []any{selfDepends}, true},
	}
	for _, tt := range tests {
		if got := Equal(tt.a, tt.b); got != tt.want {
			t.Errorf("Equal(%#v, %#v) = %t, want %t", tt.a, tt.b, got, tt.want)
		}
	}
}

// equalAsNumbers mirrors deepEqual's numeric rule, pending review of J.2-D4: when either value is a string, Number() of both decides.
// Each row marked fix changes when D4's fix is approved; the others hold either way.
func TestEqualAsNumbers(t *testing.T) {
	tests := []struct {
		a, b any
		want bool
		fix  bool // the fix, which applies the rule only between a string and a number, gives the opposite
	}{
		{"10", 10.0, true, false},
		{10.0, "10", true, false},
		{" 10 ", 10.0, true, false},
		{"0x10", 16.0, true, false},
		{"0o17", 15.0, true, false},
		{"", 0.0, true, false},
		{"10", 11.0, false, false},
		{"abc", 0.0, false, false},
		{"1.10", "1.1", true, true},
		{"007", "7", true, true},
		{"1e1", "10", true, true},
		{"", "  ", true, true},
		{"", nil, true, true},
		{"0", nil, true, true},
		{"0", false, true, true},
		{"1", true, true, true},
		{"5", []any{"5"}, true, true},
		{"5", []any{[]any{5.0}}, true, true},
		{"", []any{}, true, true},
		{"", []any{nil}, true, true},
		{"1,2", []any{"1", "2"}, false, false},
		{"0", &Object{}, false, false},
		{"abc", "abc", false, false},
		// Without a string, the rule doesn't apply, though Number() of the two is the same.
		{1.0, true, false, false},
		{0.0, nil, false, false},
		{[]any{"5"}, 5.0, false, false},
	}
	for _, tt := range tests {
		if got := equalAsNumbers(tt.a, tt.b); got != tt.want {
			t.Errorf("equalAsNumbers(%#v, %#v) = %t, want %t (fix: %t)", tt.a, tt.b, got, tt.want, tt.want != tt.fix)
		}
	}
}

func TestJSString(t *testing.T) {
	tests := []struct {
		v    any
		want string
	}{
		{nil, "null"},
		{true, "true"},
		{"s", "s"},
		{1.5, "1.5"},
		{1e21, "1e+21"},
		{math.Inf(1), "Infinity"},
		{math.Inf(-1), "-Infinity"},
		{math.NaN(), "NaN"},
		{[]any{"a", nil, 1.0, []any{"b", "c"}}, "a,,1,b,c"},
		{&Object{}, "[object Object]"},
	}
	for _, tt := range tests {
		if got := jsString(tt.v); got != tt.want {
			t.Errorf("jsString(%#v) = %q, want %q", tt.v, got, tt.want)
		}
	}
}

// dependsOnEqual compares DependsOn values as multisets, and a one-element array as its element.
func TestDependsOnEqual(t *testing.T) {
	tests := []struct {
		a, b string
		want bool
	}{
		{`["A","B"]`, `["B","A"]`, true},
		{`["A","A","B"]`, `["A","B","A"]`, true},
		{`["A","A","B"]`, `["A","B","B"]`, false},
		{`["A","B"]`, `["A","B","C"]`, false},
		{`["A","B","C"]`, `["A","B"]`, false},
		{`["A","B"]`, `["A","C"]`, false},
		{`["A"]`, `"A"`, true},
		{`"A"`, `["A"]`, true},
		{`["A"]`, `"B"`, false},
		{`"B"`, `["A"]`, false},
		{`["A","B"]`, `"A"`, false},
		{`"A"`, `["A","B"]`, false},
		{`"A"`, `"A"`, false},
		{`[]`, `[]`, true},
		{`["1"]`, `[1]`, true},
	}
	for _, tt := range tests {
		if got := dependsOnEqual(parse(t, tt.a), parse(t, tt.b)); got != tt.want {
			t.Errorf("dependsOnEqual(%s, %s) = %t, want %t", tt.a, tt.b, got, tt.want)
		}
	}
}

// Keys JavaScript objects inherit from Object.prototype, which upstream's deepEqual trips on, compare as any other key (J.2-D8).
func TestEqualPrototypeKeys(t *testing.T) {
	for _, key := range []string{"hasOwnProperty", "constructor", "toString", "__proto__", "valueOf"} {
		same := fmt.Sprintf(`{%q: "x", "a": 1}`, key)
		if !Equal(parse(t, same), parse(t, same)) {
			t.Errorf("%s: two equal objects differ", key)
		}
		if Equal(parse(t, same), parse(t, fmt.Sprintf(`{%q: "y", "a": 1}`, key))) {
			t.Errorf("%s: objects with different values are equal", key)
		}
		if Equal(parse(t, same), parse(t, `{"other": "x", "a": 1}`)) {
			t.Errorf("%s: objects with different keys are equal", key)
		}
	}
}
