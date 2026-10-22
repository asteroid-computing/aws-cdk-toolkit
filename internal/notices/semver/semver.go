// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from node-semver (github.com/npm/node-semver), Copyright (c) Isaac Z. Schlueter and Contributors, licensed under the ISC License, and modified; see the LICENSE file beside this one.

// Package semver matches versions against ranges as node-semver does, for the notices filter: a port of node-semver 7's satisfies and coerce (M.7-D9).
//
// Upstream's notices filter matches each component's version with semver.satisfies(version, range, {includePrerelease: true}), and turns a bootstrap version into a version with semver.coerce.
// This package ports the parts of node-semver those two calls reach, in its strict grammar: the comparators, x-ranges, tilde and caret ranges, hyphen ranges and "||", and the rule that a prerelease version satisfies a range only when one of its comparators names a prerelease of the same version, unless includePrerelease is set.
// node-semver's loose mode is not ported, because the filter never asks for it.
//
// The regular expressions are node-semver's, from its re.js, and the range rewriting follows its classes/range.js step by step, so that each range desugars to the comparators node-semver's does.
// Two differences remain: Go's \s matches only ASCII white space, where JavaScript's also matches the other Unicode spaces, and lengths are counted in bytes rather than UTF-16 code units; neither matters for the ASCII ranges and versions notices use.
//
// node-semver is copyright Isaac Z. Schlueter and Contributors, under the ISC licence, which is in the LICENSE file beside this one.
package semver

import (
	"regexp"
	"strconv"
	"strings"
)

// Limits from node-semver's internal/constants.js.
const (
	maxLength      = 256
	maxSafeInteger = 1<<53 - 1
)

// The pieces of node-semver's regular expressions, from its internal/re.js.
const (
	numericIdentifier         = `0|[1-9]\d*`
	numericIdentifierLoose    = `\d+`
	nonNumericIdentifier      = `\d*[a-zA-Z-][a-zA-Z0-9-]*`
	mainVersion               = `(` + numericIdentifier + `)\.(` + numericIdentifier + `)\.(` + numericIdentifier + `)`
	mainVersionLoose          = `(` + numericIdentifierLoose + `)\.(` + numericIdentifierLoose + `)\.(` + numericIdentifierLoose + `)`
	prereleaseIdentifier      = `(?:` + nonNumericIdentifier + `|` + numericIdentifier + `)`
	prereleaseIdentifierLoose = `(?:` + nonNumericIdentifier + `|` + numericIdentifierLoose + `)`
	prerelease                = `(?:-(` + prereleaseIdentifier + `(?:\.` + prereleaseIdentifier + `)*))`
	prereleaseLoose           = `(?:-?(` + prereleaseIdentifierLoose + `(?:\.` + prereleaseIdentifierLoose + `)*))`
	buildIdentifier           = `[a-zA-Z0-9-]+`
	build                     = `(?:\+(` + buildIdentifier + `(?:\.` + buildIdentifier + `)*))`
	fullPlain                 = `v?` + mainVersion + prerelease + `?` + build + `?`
	loosePlain                = `[v=\s]*` + mainVersionLoose + prereleaseLoose + `?` + build + `?`
	gtlt                      = `((?:<|>)?=?)`
	xRangeIdentifier          = numericIdentifier + `|x|X|\*`
	xRangePlain               = `[v=\s]*(` + xRangeIdentifier + `)(?:\.(` + xRangeIdentifier + `)(?:\.(` + xRangeIdentifier + `)(?:` + prerelease + `)?` + build + `?)?)?`
	loneTilde                 = `(?:~>?)`
	loneCaret                 = `(?:\^)`
)

var (
	reFull           = regexp.MustCompile(`^` + fullPlain + `$`)
	reComparator     = regexp.MustCompile(`^` + gtlt + `\s*(` + fullPlain + `)$|^$`)
	reComparatorTrim = regexp.MustCompile(`(\s*)` + gtlt + `\s*(` + loosePlain + `|` + xRangePlain + `)`)
	reHyphenRange    = regexp.MustCompile(`^\s*(` + xRangePlain + `)\s+-\s+(` + xRangePlain + `)\s*$`)
	reTilde          = regexp.MustCompile(`^` + loneTilde + xRangePlain + `$`)
	reTildeTrim      = regexp.MustCompile(`(\s*)` + loneTilde + `\s+`)
	reCaret          = regexp.MustCompile(`^` + loneCaret + xRangePlain + `$`)
	reCaretTrim      = regexp.MustCompile(`(\s*)` + loneCaret + `\s+`)
	reXRange         = regexp.MustCompile(`^` + gtlt + `\s*` + xRangePlain + `$`)
	reStar           = regexp.MustCompile(`(<|>)?=?\s*\*`)
	reGTE0           = regexp.MustCompile(`^\s*>=\s*0\.0\.0\s*$`)
	reGTE0Pre        = regexp.MustCompile(`^\s*>=\s*0\.0\.0-0\s*$`)
	reCoerce         = regexp.MustCompile(`(^|[^\d])(\d{1,16})(?:\.(\d{1,16}))?(?:\.(\d{1,16}))?(?:$|[^\d])`)
	reSpaces         = regexp.MustCompile(`\s+`)
)

// Satisfies reports whether version satisfies rng, as node-semver's satisfies(version, rng, {includePrerelease}) does.
// A version or range that doesn't parse satisfies nothing, and neither does an empty version; an empty range is "*".
func Satisfies(version, rng string, includePrerelease bool) bool {
	set, ok := parseRange(rng, includePrerelease)
	if !ok {
		return false
	}
	v, ok := parseVersion(version)
	if !ok {
		return false
	}
	for _, comparators := range set {
		if testSet(comparators, v, includePrerelease) {
			return true
		}
	}
	return false
}

// Coerce returns the version node-semver's coerce finds in s, such as "22.0.0" in "22": the first run of up to three dot-separated numbers, with missing parts as 0.
// It reports false when s holds no number, as for "NaN", or the number found isn't a valid version.
func Coerce(s string) (string, bool) {
	m := reCoerce.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	minor, patch := m[3], m[4]
	if minor == "" {
		minor = "0"
	}
	if patch == "" {
		patch = "0"
	}
	v := m[2] + "." + minor + "." + patch
	if _, ok := parseVersion(v); !ok {
		return "", false
	}
	return v, true
}

// version is a parsed version: node-semver's SemVer, without the build metadata, which no comparison uses.
type version struct {
	major, minor, patch int64
	prerelease          []string
}

// parseVersion parses s as node-semver's SemVer constructor does in its strict mode.
func parseVersion(s string) (version, bool) {
	if len(s) > maxLength {
		return version{}, false
	}
	m := reFull.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return version{}, false
	}
	var v version
	for i, p := range []*int64{&v.major, &v.minor, &v.patch} {
		n, err := strconv.ParseInt(m[i+1], 10, 64)
		if err != nil || n > maxSafeInteger {
			return version{}, false
		}
		*p = n
	}
	if m[4] != "" {
		v.prerelease = strings.Split(m[4], ".")
	}
	return v, true
}

// compare compares a and b by precedence, as node-semver's SemVer.compare does: by major, minor and patch, then a version with a prerelease before one without, then by the prerelease identifiers.
func compare(a, b version) int {
	for _, d := range []int64{a.major - b.major, a.minor - b.minor, a.patch - b.patch} {
		if d != 0 {
			return sign(d)
		}
	}
	switch {
	case len(a.prerelease) > 0 && len(b.prerelease) == 0:
		return -1
	case len(a.prerelease) == 0 && len(b.prerelease) > 0:
		return 1
	}
	for i := 0; ; i++ {
		switch {
		case i == len(a.prerelease) && i == len(b.prerelease):
			return 0
		case i == len(b.prerelease):
			return 1
		case i == len(a.prerelease):
			return -1
		}
		if c := compareIdentifiers(a.prerelease[i], b.prerelease[i]); c != 0 {
			return c
		}
	}
}

func sign(d int64) int {
	if d < 0 {
		return -1
	}
	return 1
}

// compareIdentifiers compares two prerelease identifiers, as node-semver's compareIdentifiers does: numbers numerically and before words, words by their characters.
func compareIdentifiers(a, b string) int {
	an, aErr := numeric(a)
	bn, bErr := numeric(b)
	switch {
	case aErr == nil && bErr == nil:
		if an == bn {
			return 0
		} else if an < bn {
			return -1
		}
		return 1
	case aErr == nil:
		return -1
	case bErr == nil:
		return 1
	}
	return strings.Compare(a, b)
}

// numeric returns s as JavaScript's unary plus reads an identifier of digits, or an error when s isn't all digits.
func numeric(s string) (float64, error) {
	if strings.Trim(s, "0123456789") != "" {
		return 0, strconv.ErrSyntax
	}
	return strconv.ParseFloat(s, 64)
}

// comparator is an operator and a version, or any version: node-semver's Comparator.
type comparator struct {
	op  string // "", "=", "<", ">", "<=" or ">="
	any bool
	v   version
}

// parseComparator parses s as node-semver's Comparator constructor does.
func parseComparator(s string) (comparator, bool) {
	m := reComparator.FindStringSubmatch(strings.Join(strings.Fields(s), " "))
	if m == nil {
		return comparator{}, false
	}
	c := comparator{op: m[1]}
	if m[2] == "" {
		c.any = true
		return c, true
	}
	v, ok := parseVersion(m[2])
	c.v = v
	return c, ok
}

func (c comparator) test(v version) bool {
	if c.any {
		return true
	}
	d := compare(v, c.v)
	switch c.op {
	case "<":
		return d < 0
	case ">":
		return d > 0
	case "<=":
		return d <= 0
	case ">=":
		return d >= 0
	}
	return d == 0 // "" or "="
}

// testSet reports whether v satisfies every comparator in set, as node-semver's testSet does.
// Without includePrerelease, a prerelease version also needs a comparator that names a prerelease of the same major, minor and patch.
func testSet(set []comparator, v version, includePrerelease bool) bool {
	for _, c := range set {
		if !c.test(v) {
			return false
		}
	}
	if len(v.prerelease) == 0 || includePrerelease {
		return true
	}
	for _, c := range set {
		if !c.any && len(c.v.prerelease) > 0 && c.v.major == v.major && c.v.minor == v.minor && c.v.patch == v.patch {
			return true
		}
	}
	return false
}

// parseRange parses rng into its alternatives, each a set of comparators that must all hold, as node-semver's Range constructor does.
// It reports false where the constructor throws.
func parseRange(rng string, includePrerelease bool) ([][]comparator, bool) {
	var set [][]comparator
	for _, r := range strings.Split(strings.Join(strings.Fields(rng), " "), "||") {
		comparators, ok := parseComparators(strings.TrimSpace(r), includePrerelease)
		if !ok {
			return nil, false
		}
		set = append(set, comparators)
	}
	return set, true
}

// parseComparators parses one alternative of a range, as node-semver's Range.parseRange does: it rewrites hyphen ranges, removes the white space after operators, tildes and carets, desugars each part into plain comparators, and parses them.
func parseComparators(r string, includePrerelease bool) ([]comparator, bool) {
	if m := reHyphenRange.FindStringSubmatch(r); m != nil {
		r = hyphenReplace(m, includePrerelease)
	}
	r = reComparatorTrim.ReplaceAllString(r, "${1}${2}${3}")
	r = reTildeTrim.ReplaceAllString(r, "${1}~")
	r = reCaretTrim.ReplaceAllString(r, "${1}^")
	var parts []string
	for _, p := range strings.Split(r, " ") {
		p = each(p, func(s string) string { return replaceCaret(s, includePrerelease) })
		p = each(p, replaceTilde)
		p = each(p, func(s string) string { return replaceXRange(s, includePrerelease) })
		parts = append(parts, replaceStars(p))
	}
	var comparators []comparator
	for _, p := range reSpaces.Split(strings.Join(parts, " "), -1) {
		c, ok := parseComparator(replaceGTE0(p, includePrerelease))
		if !ok {
			return nil, false
		}
		comparators = append(comparators, c)
	}
	return comparators, true
}

// each applies f to every white-space-separated part of s, and joins the results with spaces.
func each(s string, f func(string) string) string {
	parts := strings.Fields(s)
	for i, p := range parts {
		parts[i] = f(p)
	}
	return strings.Join(parts, " ")
}

// isX reports whether a part of an x-range stands for any value: missing, "x", "X" or "*".
func isX(id string) bool {
	return id == "" || id == "x" || id == "X" || id == "*"
}

// inc returns the decimal number s plus one, as JavaScript's +s + 1 does.
// A number too large to parse is returned as it is, which no version accepts, as JavaScript's result is too large for a version.
func inc(s string) string {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return s
	}
	return strconv.FormatInt(n+1, 10)
}

// hyphenReplace rewrites a hyphen range, "1.2 - 3.4.5", into comparators, as node-semver's hyphenReplace does; m is the match of reHyphenRange.
func hyphenReplace(m []string, includePrerelease bool) string {
	from, fM, fm, fp, fpr := m[1], m[2], m[3], m[4], m[5]
	to, tM, tm, tp, tpr := m[7], m[8], m[9], m[10], m[11]
	z := ""
	if includePrerelease {
		z = "-0"
	}
	switch {
	case isX(fM):
		from = ""
	case isX(fm):
		from = ">=" + fM + ".0.0" + z
	case isX(fp):
		from = ">=" + fM + "." + fm + ".0" + z
	case fpr != "":
		from = ">=" + from
	default:
		from = ">=" + from + z
	}
	switch {
	case isX(tM):
		to = ""
	case isX(tm):
		to = "<" + inc(tM) + ".0.0-0"
	case isX(tp):
		to = "<" + tM + "." + inc(tm) + ".0-0"
	case tpr != "":
		to = "<=" + tM + "." + tm + "." + tp + "-" + tpr
	case includePrerelease:
		to = "<" + tM + "." + tm + "." + inc(tp) + "-0"
	default:
		to = "<=" + to
	}
	return strings.TrimSpace(from + " " + to)
}

// replaceCaret desugars a caret range, as node-semver's replaceCaret does: "^1.2.3" allows changes that keep the first non-zero part.
func replaceCaret(s string, includePrerelease bool) string {
	m := reCaret.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	M, mi, p, pr := m[1], m[2], m[3], m[4]
	z := ""
	if includePrerelease {
		z = "-0"
	}
	switch {
	case isX(M):
		return ""
	case isX(mi):
		return ">=" + M + ".0.0" + z + " <" + inc(M) + ".0.0-0"
	case isX(p):
		if M == "0" {
			return ">=" + M + "." + mi + ".0" + z + " <" + M + "." + inc(mi) + ".0-0"
		}
		return ">=" + M + "." + mi + ".0" + z + " <" + inc(M) + ".0.0-0"
	case pr != "":
		lower := ">=" + M + "." + mi + "." + p + "-" + pr
		switch {
		case M == "0" && mi == "0":
			return lower + " <" + M + "." + mi + "." + inc(p) + "-0"
		case M == "0":
			return lower + " <" + M + "." + inc(mi) + ".0-0"
		}
		return lower + " <" + inc(M) + ".0.0-0"
	}
	switch {
	case M == "0" && mi == "0":
		return ">=" + M + "." + mi + "." + p + z + " <" + M + "." + mi + "." + inc(p) + "-0"
	case M == "0":
		return ">=" + M + "." + mi + "." + p + z + " <" + M + "." + inc(mi) + ".0-0"
	}
	return ">=" + M + "." + mi + "." + p + " <" + inc(M) + ".0.0-0"
}

// replaceTilde desugars a tilde range, as node-semver's replaceTilde does: "~1.2.3" allows patch-level changes.
func replaceTilde(s string) string {
	m := reTilde.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	M, mi, p, pr := m[1], m[2], m[3], m[4]
	switch {
	case isX(M):
		return ""
	case isX(mi):
		return ">=" + M + ".0.0 <" + inc(M) + ".0.0-0"
	case isX(p):
		return ">=" + M + "." + mi + ".0 <" + M + "." + inc(mi) + ".0-0"
	case pr != "":
		return ">=" + M + "." + mi + "." + p + "-" + pr + " <" + M + "." + inc(mi) + ".0-0"
	}
	return ">=" + M + "." + mi + "." + p + " <" + M + "." + inc(mi) + ".0-0"
}

// replaceXRange desugars an x-range, such as "1.2.x" or ">=14.x", as node-semver's replaceXRange does.
func replaceXRange(s string, includePrerelease bool) string {
	s = strings.TrimSpace(s)
	m := reXRange.FindStringSubmatch(s)
	if m == nil {
		return s
	}
	op, M, mi, p := m[1], m[2], m[3], m[4]
	xM := isX(M)
	xm := xM || isX(mi)
	xp := xm || isX(p)
	if op == "=" && xp {
		op = ""
	}
	pr := ""
	if includePrerelease {
		pr = "-0"
	}
	switch {
	case xM:
		if op == ">" || op == "<" {
			return "<0.0.0-0" // nothing is allowed
		}
		return "*" // nothing is forbidden
	case op != "" && xp:
		if xm {
			mi = "0"
		}
		p = "0"
		switch op {
		case ">":
			// >1 is >=2.0.0, and >1.2 is >=1.3.0.
			op = ">="
			if xm {
				M = inc(M)
			} else {
				mi = inc(mi)
			}
		case "<=":
			// <=0.7.x is <0.8.0, and <=7.x is <8.0.0.
			op = "<"
			if xm {
				M = inc(M)
			} else {
				mi = inc(mi)
			}
		}
		if op == "<" {
			pr = "-0"
		}
		return op + M + "." + mi + "." + p + pr
	case xm:
		return ">=" + M + ".0.0" + pr + " <" + inc(M) + ".0.0-0"
	case xp:
		return ">=" + M + "." + mi + ".0" + pr + " <" + M + "." + inc(mi) + ".0-0"
	}
	return s
}

// replaceStars removes the first "*", with any operator before it, as node-semver's replaceStars does: a star allows anything, which an empty comparator says.
func replaceStars(s string) string {
	s = strings.TrimSpace(s)
	if loc := reStar.FindStringIndex(s); loc != nil {
		s = s[:loc[0]] + s[loc[1]:]
	}
	return s
}

// replaceGTE0 turns ">=0.0.0", or ">=0.0.0-0" with includePrerelease, into an empty comparator, as node-semver's replaceGTE0 does.
func replaceGTE0(s string, includePrerelease bool) string {
	re := reGTE0
	if includePrerelease {
		re = reGTE0Pre
	}
	return re.ReplaceAllString(strings.TrimSpace(s), "")
}
