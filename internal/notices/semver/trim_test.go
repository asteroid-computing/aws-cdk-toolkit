// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from node-semver (github.com/npm/node-semver), Copyright (c) Isaac Z. Schlueter and Contributors, licensed under the ISC License, and modified; see the LICENSE file beside this one.

package semver

import (
	"regexp"
	"strings"
	"testing"
)

// These tests port node-semver 7.8.6's test/internal/trim-comparator-whitespace.js.
// Its tests hold the scan to safeRe[COMPARATORTRIM], node-semver's regular expression for the trim, which is reproduced below, bounds included, as node-semver builds it.
// Two of its tests have no Go form, and are left out: that the shared regular expression's lastIndex is left alone, since a Go regular expression keeps no such state, and that a Proxy over the string counts at most 40 reads per character, which TestTrimDigitRuns does with the scanner's own count of reads.
// The tests run over the ASCII white space of \s, the white space this package's regular expressions match, where upstream's run over every character of its WHITESPACE_CHARACTERS.

// The loose grammar's pieces, from node-semver's internal/re.js, which only the comparator trim uses.
const (
	numericIdentifierLoose    = `\d+`
	mainVersionLoose          = `(` + numericIdentifierLoose + `)\.(` + numericIdentifierLoose + `)\.(` + numericIdentifierLoose + `)`
	prereleaseIdentifierLoose = `(?:` + nonNumericIdentifier + `|` + numericIdentifierLoose + `)`
	prereleaseLoose           = `(?:-?(` + prereleaseIdentifierLoose + `(?:\.` + prereleaseIdentifierLoose + `)*))`
	loosePlain                = `[v=\s]*` + mainVersionLoose + prereleaseLoose + `?` + build + `?`
)

// boundRuns bounds the runs of digits and of identifier characters in an expression, as node-semver's makeSafeRegex does: \d* and \d+ become \d{0,256} and \d{1,256}, and [a-zA-Z0-9-]* and [a-zA-Z0-9-]+ become {0,250} and {1,250}.
// The \s* and \s+ it also bounds are already \s? and \s in this package's expressions.
var boundRuns = strings.NewReplacer(
	`\d*`, `\d{0,256}`,
	`\d+`, `\d{1,256}`,
	`[a-zA-Z0-9-]*`, `[a-zA-Z0-9-]{0,250}`,
	`[a-zA-Z0-9-]+`, `[a-zA-Z0-9-]{1,250}`,
)

// reTrimOracle is node-semver's safeRe[COMPARATORTRIM], the regular expression the scan finds the matches of.
var reTrimOracle = regexp.MustCompile(boundRuns.Replace(`(\s?)` + gtlt + `\s?(` + loosePlain + `|` + xRangePlain + `)`))

// trimOracle removes the white space after operators with reTrimOracle: what the scan must agree with.
func trimOracle(s string) string {
	return reTrimOracle.ReplaceAllString(s, "${1}${2}${3}")
}

// whitespace is the ASCII white space of \s.
var whitespace = []string{" ", "\t", "\n", "\f", "\r"}

// checkTrim checks that the scan gives what the regular expression gives, for each input.
// It reports the first few differences.
func checkTrim(t *testing.T, inputs []string) {
	t.Helper()
	mismatches := 0
	for _, input := range inputs {
		if got, want := trimComparatorWhitespace(input), trimOracle(input); got != want {
			t.Errorf("trimComparatorWhitespace(%q) = %q, want %q", input, got, want)
			if mismatches++; mismatches == 20 {
				t.Fatal("too many differences")
			}
		}
	}
}

// "matches legacy comparator trimming for range fixtures".
func TestTrimMatchesOracleForRangeFixtures(t *testing.T) {
	seen := map[string]bool{}
	var inputs []string
	for _, c := range rangeParse {
		input := strings.Join(strings.Fields(c.rng), " ")
		if !seen[input] {
			seen[input] = true
			inputs = append(inputs, input)
		}
	}
	checkTrim(t, inputs)
}

// "removes operator whitespace without rewriting version prefixes", and the example in the scan's documentation.
func TestTrimVersionPrefixes(t *testing.T) {
	for _, c := range []struct{ input, want string }{
		{" > 1", " >1"},
		{">= vvv1", ">=vvv1"},
		{">= v = 1", ">=v = 1"},
		{"v = 1", "v = 1"},
		{"= = 1", "== 1"},
		{"> = 1", ">= 1"},
		{"> invalid", "> invalid"},
		{"> 1.2.3 < 2", ">1.2.3 <2"},
	} {
		if got := trimComparatorWhitespace(c.input); got != c.want {
			t.Errorf("trimComparatorWhitespace(%q) = %q, want %q", c.input, got, c.want)
		}
	}
}

// "matches comparator trim behavior": every combination of white space, operator, prefix and version, in four positions.
func TestTrimMatchesOracleExhaustively(t *testing.T) {
	t.Parallel()
	operators := []string{"", "=", "==", "<", "<=", ">", ">="}
	versions := []string{
		"0", "1", "1.2", "1.2.3", "x", "X", "*",
		"0.0.0-928490632884417731e7af463c92b034d6a78268fc993bcb88a57944",
		"1.2.3-" + strings.Repeat("9", maxLength-len("1.2.3-a")) + "a",
	}
	var inputs []string
	for _, ws := range whitespace {
		prefixCharacters := []string{"v", "=", ws}
		prefixes := []string{"", "vvv", "===", "v=v"}
		for _, first := range prefixCharacters {
			prefixes = append(prefixes, first)
			for _, second := range prefixCharacters {
				prefixes = append(prefixes, first+second)
			}
		}
		for _, operator := range operators {
			for _, prefix := range prefixes {
				for _, version := range versions {
					inputs = append(inputs,
						operator+ws+prefix+version,
						ws+operator+ws+prefix+version,
						"1.2.3"+ws+operator+ws+prefix+version,
						operator+ws+prefix+version+ws+"<"+ws+"2.0.0",
					)
				}
			}
		}
	}
	checkTrim(t, inputs)
}

// "preserves the preceding regex match boundary".
func TestTrimPreservesMatchBoundary(t *testing.T) {
	checkTrim(t, []string{
		"1.2.3 = 1.2.3",
		"1.2.3-dev = 1.2.3-dev",
		"1.2.3-vv = 1.2",
		"1.2.3-1.dev = x",
		"1.2.3-dev.1 = 1.2.3-dev.1",
		"1.2.3-dev= 1",
		"1.2.3dev = 1.2.3",
		"1.2.3-dev+build = 1.2.3-dev",
		"1.2.3-dev  = 1.2.3-dev",
		"1.2.3-dev   1.2.3",
		"1.2.3-dev = 1.2.3-dev = 1.2.3-dev",
		"1.2.3-dev || 1.2.3-dev= x",
		"^1.2.3-dev = 1.2.3-dev < 2.0.0",
		"< >= 1.2.3",
		"vvv< 1.2.3",
		"v v v",
		"= = =",
		">vvv",
	})
}

// "preserves partial versions and bounded identifier fragments".
func TestTrimBoundedFragments(t *testing.T) {
	fragments := []string{
		"x.x.x",
		"x.x.x-",
		"x.x.x-01.2",
		"x.x.x-a+build",
		"1.2.3-",
		"1.2.3-A",
		"1.2.3-a.",
		"1.2.3+",
		"1.2.3+build.more",
		"1.2.3+build.",
		"1..2",
		"1.2.",
	}
	for _, length := range []int{maxLength - 1, maxLength, maxLength + 1, maxLength + 2} {
		digits := strings.Repeat("9", length)
		fragments = append(fragments, digits+".1.2-v", "1.2.3-"+digits+"v", "x.x.x-"+digits+"v")
	}
	for _, length := range []int{maxSafeBuildLength - 1, maxSafeBuildLength, maxSafeBuildLength + 1, maxSafeBuildLength + 2} {
		identifier := strings.Repeat("v", length)
		fragments = append(fragments, "1.2.3-"+identifier, "1.2.3+"+identifier, "x.x.x-"+identifier)
	}
	// Around the strict and loose number bounds, in a main version, a prerelease and after it, and the hyphens, dots and plus signs that start or end an identifier.
	for _, length := range []int{maxLength - 1, maxLength, maxLength + 1, maxLength + 2} {
		nines := strings.Repeat("9", length)
		fragments = append(fragments, "1.2."+nines+"-v", nines+".1.2v", nines+".1.2-v", "1.2.3-1."+nines+"v")
	}
	fragments = append(fragments, "1.2.3--v", "x.x.x--v", "1.2.3-1--v", "1.2.3+-v", "1.2.3-.v", "1.2.3+a.-v")
	var inputs []string
	for _, version := range fragments {
		inputs = append(inputs, "> "+version+" = 1.2.3")
	}
	checkTrim(t, inputs)
}

// "skips long prefixes without retrying overlapping suffixes".
func TestTrimLongPrefixes(t *testing.T) {
	prefix := strings.Repeat("v= ", 100000)
	for _, operator := range []string{"", "<", ">"} {
		input := operator + " " + prefix + "invalid"
		if got := trimComparatorWhitespace(input); got != input {
			t.Errorf("an invalid prefix after %q was changed", operator)
		}
	}
	if got, want := trimComparatorWhitespace("> "+prefix+"1"), ">"+prefix+"1"; got != want {
		t.Error("a long valid prefix lost its internal white space")
	}
	if got, want := trimComparatorWhitespace(prefix+"< 1.2.3"), prefix+"<1.2.3"; got != want {
		t.Error("an invalid prefix hid a later comparator")
	}
}

// "digit-run lookahead does not repeatedly read overlapping suffixes": the scan reads at most 40 characters for each of the input's, and gives what the regular expression gives.
// The second input is also repeated until the regular expression would be too slow to compare with, and checked against what it must give.
func TestTrimDigitRuns(t *testing.T) {
	t.Parallel()
	failedVersion := strings.Repeat("0", maxLength) + ".1.x "
	for _, input := range []string{
		strings.Repeat("0", 4096),
		strings.Repeat(failedVersion, 16) + "< 1.2.3",
	} {
		sc := newScanner(input)
		if got, want := sc.trim(), trimOracle(input); got != want {
			t.Errorf("trim of %d characters differs from the regular expression's", len(input))
		}
		if budget := len(input) * 40; sc.reads > budget {
			t.Errorf("trim of %d characters made %d reads, over the linear budget of %d", len(input), sc.reads, budget)
		}
	}

	input := strings.Repeat(failedVersion, 4000)
	sc := newScanner(input + "< 1.2.3")
	if got, want := sc.trim(), input+"<1.2.3"; got != want {
		t.Errorf("trim of %d characters gave a different string", len(input))
	}
	if budget := len(input) * 40; sc.reads > budget {
		t.Errorf("trim of %d characters made %d reads, over the linear budget of %d", len(input), sc.reads, budget)
	}
}
