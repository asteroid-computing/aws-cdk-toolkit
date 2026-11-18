// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from node-semver (github.com/npm/node-semver), Copyright (c) Isaac Z. Schlueter and Contributors, licensed under the ISC License, and modified; see the LICENSE file beside this one.

package semver

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The tables below are node-semver's range fixtures, ported from its test/fixtures/range-include.js, range-exclude.js and range-parse.js at the tag v7.8.6, in their order and with their comments.
// The rows that run in loose mode, which this package doesn't port, are left out, and so is one whose version isn't a string; each is a comment where it was.

// Number.MAX_SAFE_INTEGER, and one either side of it, as range-parse.js writes them into ranges.
const (
	maxSafe       = "9007199254740991"
	maxSafeMinus1 = "9007199254740990"
	maxSafePlus1  = "9007199254740992"
)

// rangeInclude is range-include.js: each version satisfies its range.
var rangeInclude = []rangeCase{
	{"1.0.0 - 2.0.0", "1.2.3", false},
	{"^1.2.3+build", "1.2.3", false},
	{"^1.2.3+build", "1.3.0", false},
	{"1.2.3-pre+asdf - 2.4.3-pre+asdf", "1.2.3", false},
	// Loose mode: '1.2.3pre+asdf - 2.4.3-pre+asdf', '1.2.3', true
	// Loose mode: '1.2.3-pre+asdf - 2.4.3pre+asdf', '1.2.3', true
	// Loose mode: '1.2.3pre+asdf - 2.4.3pre+asdf', '1.2.3', true
	{"1.2.3-pre+asdf - 2.4.3-pre+asdf", "1.2.3-pre.2", false},
	{"1.2.3-pre+asdf - 2.4.3-pre+asdf", "2.4.3-alpha", false},
	{"1.2.3+asdf - 2.4.3+asdf", "1.2.3", false},
	{"1.0.0", "1.0.0", false},
	{">=*", "0.2.4", false},
	{"", "1.0.0", false},
	{"*", "1.2.3", false},
	// Loose mode: '*', 'v1.2.3', { loose: 123 }
	{">=1.0.0", "1.0.0", false},
	{">=1.0.0", "1.0.1", false},
	{">=1.0.0", "1.1.0", false},
	{">1.0.0", "1.0.1", false},
	{">1.0.0", "1.1.0", false},
	{"<=2.0.0", "2.0.0", false},
	{"<=2.0.0", "1.9999.9999", false},
	{"<=2.0.0", "0.2.9", false},
	{"<2.0.0", "1.9999.9999", false},
	{"<2.0.0", "0.2.9", false},
	{">= 1.0.0", "1.0.0", false},
	{">=  1.0.0", "1.0.1", false},
	{">=   1.0.0", "1.1.0", false},
	{"> 1.0.0", "1.0.1", false},
	{">  1.0.0", "1.1.0", false},
	{"<=   2.0.0", "2.0.0", false},
	{"<= 2.0.0", "1.9999.9999", false},
	{"<=  2.0.0", "0.2.9", false},
	{"<    2.0.0", "1.9999.9999", false},
	{"<\t2.0.0", "0.2.9", false},
	// Loose mode: '>=0.1.97', 'v0.1.97', true
	{">=0.1.97", "0.1.97", false},
	{"0.1.20 || 1.2.4", "1.2.4", false},
	{">=0.2.3 || <0.0.1", "0.0.0", false},
	{">=0.2.3 || <0.0.1", "0.2.3", false},
	{">=0.2.3 || <0.0.1", "0.2.4", false},
	{"||", "1.3.4", false},
	{"2.x.x", "2.1.3", false},
	{"1.2.x", "1.2.3", false},
	{"1.2.x || 2.x", "2.1.3", false},
	{"1.2.x || 2.x", "1.2.3", false},
	{"x", "1.2.3", false},
	{"2.*.*", "2.1.3", false},
	{"1.2.*", "1.2.3", false},
	{"1.2.* || 2.*", "2.1.3", false},
	{"1.2.* || 2.*", "1.2.3", false},
	{"*", "1.2.3", false},
	{"2", "2.1.2", false},
	{"2.3", "2.3.1", false},
	{"~0.0.1", "0.0.1", false},
	{"~0.0.1", "0.0.2", false},
	{"~x", "0.0.9", false},
	{"~2", "2.0.9", false},
	{"~2.4", "2.4.0", false},
	{"~2.4", "2.4.5", false},
	{"~>3.2.1", "3.2.2", false},
	{"~1", "1.2.3", false},
	{"~>1", "1.2.3", false},
	{"~> 1", "1.2.3", false},
	{"~1.0", "1.0.2", false},
	{"~ 1.0", "1.0.2", false},
	{"~ 1.0.3", "1.0.12", false},
	// Loose mode: '~ 1.0.3alpha', '1.0.12', { loose: true }
	{">=1", "1.0.0", false},
	{">= 1", "1.0.0", false},
	{"<1.2", "1.1.1", false},
	{"< 1.2", "1.1.1", false},
	{"~v0.5.4-pre", "0.5.5", false},
	{"~v0.5.4-pre", "0.5.4", false},
	{"=0.7.x", "0.7.2", false},
	{"<=0.7.x", "0.7.2", false},
	{">=0.7.x", "0.7.2", false},
	{"<=0.7.x", "0.6.2", false},
	{"~1.2.1 >=1.2.3", "1.2.3", false},
	{"~1.2.1 =1.2.3", "1.2.3", false},
	{"~1.2.1 1.2.3", "1.2.3", false},
	{"~1.2.1 >=1.2.3 1.2.3", "1.2.3", false},
	{"~1.2.1 1.2.3 >=1.2.3", "1.2.3", false},
	{">=1.2.1 1.2.3", "1.2.3", false},
	{"1.2.3 >=1.2.1", "1.2.3", false},
	{">=1.2.3 >=1.2.1", "1.2.3", false},
	{">=1.2.1 >=1.2.3", "1.2.3", false},
	{">=1.2", "1.2.8", false},
	{"^1.2.3", "1.8.1", false},
	{"^0.1.2", "0.1.2", false},
	{"^0.1", "0.1.2", false},
	{"^0.0.1", "0.0.1", false},
	{"^1.2", "1.4.2", false},
	{"^1.2 ^1", "1.4.2", false},
	{"^1.2.3-alpha", "1.2.3-pre", false},
	{"^1.2.0-alpha", "1.2.0-pre", false},
	{"^0.0.1-alpha", "0.0.1-beta", false},
	{"^0.0.1-alpha", "0.0.1", false},
	{"^0.1.1-alpha", "0.1.1-beta", false},
	{"^x", "1.2.3", false},
	{"x - 1.0.0", "0.9.7", false},
	{"x - 1.x", "0.9.7", false},
	{"1.0.0 - x", "1.9.7", false},
	{"1.x - x", "1.9.7", false},
	{"<=7.x", "7.9.9", false},
	{"2.x", "2.0.0-pre.0", true},
	{"2.x", "2.1.0-pre.0", true},
	{"1.1.x", "1.1.0-a", true},
	{"1.1.x", "1.1.1-a", true},
	// tilde ranges are documented as equivalent to the matching x-range, so with includePrerelease they must accept the same prereleases. #512
	{"~1.1", "1.1.0-a", true},
	{"~1.1.x", "1.1.0-a", true},
	{"~1.1", "1.1.1-a", true},
	{"~2", "2.0.0-pre.0", true},
	{"~2.x", "2.0.0-pre.0", true},
	{"*", "1.0.0-rc1", true},
	{"^1.0.0-0", "1.0.1-rc1", true},
	{"^1.0.0-rc2", "1.0.1-rc1", true},
	{"^1.0.0", "1.0.1-rc1", true},
	{"^1.0.0", "1.1.0-rc1", true},
	{"1 - 2", "2.0.0-pre", true},
	{"1 - 2", "1.0.0-pre", true},
	{"1.0 - 2", "1.0.0-pre", true},
	{"=0.7.x", "0.7.0-asdf", true},
	{">=0.7.x", "0.7.0-asdf", true},
	{"<=0.7.x", "0.7.0-asdf", true},
	{">=1.0.0 <=1.1.0", "1.1.0-pre", true},
}

// rangeExclude is range-exclude.js: no version satisfies its range, and each range is valid.
var rangeExclude = []rangeCase{
	{"1.0.0 - 2.0.0", "2.2.3", false},
	{"1.2.3+asdf - 2.4.3+asdf", "1.2.3-pre.2", false},
	{"1.2.3+asdf - 2.4.3+asdf", "2.4.3-alpha", false},
	{"^1.2.3+build", "2.0.0", false},
	{"^1.2.3+build", "1.2.0", false},
	{"^1.2.3", "1.2.3-pre", false},
	{"^1.2", "1.2.0-pre", false},
	{">1.2", "1.3.0-beta", false},
	{"<=1.2.3", "1.2.3-beta", false},
	{"^1.2.3", "1.2.3-beta", false},
	{"=0.7.x", "0.7.0-asdf", false},
	{">=0.7.x", "0.7.0-asdf", false},
	{"<=0.7.x", "0.7.0-asdf", false},
	// Loose mode: '1', '1.0.0beta', { loose: 420 }
	// Loose mode: '<1', '1.0.0beta', true
	// Loose mode: '< 1', '1.0.0beta', true
	{"1.0.0", "1.0.1", false},
	{">=1.0.0", "0.0.0", false},
	{">=1.0.0", "0.0.1", false},
	{">=1.0.0", "0.1.0", false},
	{">1.0.0", "0.0.1", false},
	{">1.0.0", "0.1.0", false},
	{"<=2.0.0", "3.0.0", false},
	{"<=2.0.0", "2.9999.9999", false},
	{"<=2.0.0", "2.2.9", false},
	{"<2.0.0", "2.9999.9999", false},
	{"<2.0.0", "2.2.9", false},
	// Loose mode: '>=0.1.97', 'v0.1.93', true
	{">=0.1.97", "0.1.93", false},
	{"0.1.20 || 1.2.4", "1.2.3", false},
	{">=0.2.3 || <0.0.1", "0.0.3", false},
	{">=0.2.3 || <0.0.1", "0.2.2", false},
	{"2.x.x", "1.1.3", false},
	{"2.x.x", "3.1.3", false},
	{"1.2.x", "1.3.3", false},
	{"1.2.x || 2.x", "3.1.3", false},
	{"1.2.x || 2.x", "1.1.3", false},
	{"2.*.*", "1.1.3", false},
	{"2.*.*", "3.1.3", false},
	{"1.2.*", "1.3.3", false},
	{"1.2.* || 2.*", "3.1.3", false},
	{"1.2.* || 2.*", "1.1.3", false},
	{"2", "1.1.2", false},
	{"2.3", "2.4.1", false},
	{"~0.0.1", "0.1.0-alpha", false},
	{"~0.0.1", "0.1.0", false},
	{"~2.4", "2.5.0", false},
	{"~2.4", "2.3.9", false},
	{"~>3.2.1", "3.3.2", false},
	{"~>3.2.1", "3.2.0", false},
	{"~1", "0.2.3", false},
	{"~>1", "2.2.3", false},
	{"~1.0", "1.1.0", false},
	{"<1", "1.0.0", false},
	{">=1.2", "1.1.1", false},
	// Loose mode: '1', '2.0.0beta', true
	{"~v0.5.4-beta", "0.5.4-alpha", false},
	{"=0.7.x", "0.8.2", false},
	{">=0.7.x", "0.6.2", false},
	{"<0.7.x", "0.7.2", false},
	{"<1.2.3", "1.2.3-beta", false},
	{"=1.2.3", "1.2.3-beta", false},
	{">1.2", "1.2.8", false},
	{"^0.0.1", "0.0.2-alpha", false},
	{"^0.0.1", "0.0.2", false},
	{"^1.2.3", "2.0.0-alpha", false},
	{"^1.2.3", "1.2.2", false},
	{"^1.2", "1.1.9", false},
	// Loose mode: '*', 'v1.2.3-foo', true
	// invalid versions never satisfy, but shouldn't throw
	{"*", "not a version", false},
	{">=2", "glorp", false},
	// Not a string: '>=2', false
	{"2.x", "3.0.0-pre.0", true},
	{"^0.0.3", "0.0.3-alpha", true},
	{"^0.2.3", "0.2.3-alpha", true},
	{"^1.0.0", "1.0.0-rc1", true},
	{"^1.0.0", "2.0.0-rc1", true},
	{"^1.2.3-rc2", "2.0.0", true},
	{"^1.0.0", "2.0.0-rc1", false},
	{"1 - 2", "3.0.0-pre", true},
	{"1 - 2", "2.0.0-pre", false},
	{"1 - 2", "1.0.0-pre", false},
	{"1.0 - 2", "1.0.0-pre", false},
	{"1.1.x", "1.0.0-a", false},
	{"1.1.x", "1.1.0-a", false},
	{"1.1.x", "1.2.0-a", false},
	{"1.1.x", "1.2.0-a", true},
	{"1.1.x", "1.0.0-a", true},
	{"1.x", "1.0.0-a", false},
	{"1.x", "1.1.0-a", false},
	{"1.x", "1.2.0-a", false},
	{"1.x", "0.0.0-a", true},
	{"1.x", "2.0.0-a", true},
	{">=1.0.0 <1.1.0", "1.1.0", false},
	{">=1.0.0 <1.1.0", "1.1.0", true},
	{">=1.0.0 <1.1.0", "1.1.0-pre", false},
	{">=1.0.0 <1.1.0-pre", "1.1.0-pre", false},
	// Loose mode: '== 1.0.0 || foo', '2.0.0', { loose: true }
}

// invalid is the canonical form of a range that doesn't parse, null in range-parse.js.
const invalid = ""

// rangeParse is range-parse.js's ranges: each range and the canonical form node-semver's Range gives it without options, "*" for any version.
var rangeParse = []struct{ rng, want string }{
	{"1.0.0 - 2.0.0", ">=1.0.0 <=2.0.0"},
	{"1 - 2", ">=1.0.0 <3.0.0-0"},
	{"1.0 - 2.0", ">=1.0.0 <2.1.0-0"},
	{"1.0.0", "1.0.0"},
	{">=*", "*"},
	{"", "*"},
	{"*", "*"},
	{">=1.0.0", ">=1.0.0"},
	{">1.0.0", ">1.0.0"},
	{"<=2.0.0", "<=2.0.0"},
	{"1", ">=1.0.0 <2.0.0-0"},
	{"<2.0.0", "<2.0.0"},
	{">= 1.0.0", ">=1.0.0"},
	{">=  1.0.0", ">=1.0.0"},
	{">=   1.0.0", ">=1.0.0"},
	{"> 1.0.0", ">1.0.0"},
	{">  1.0.0", ">1.0.0"},
	{"<=   2.0.0", "<=2.0.0"},
	{"<= 2.0.0", "<=2.0.0"},
	{"<=  2.0.0", "<=2.0.0"},
	{"<    2.0.0", "<2.0.0"},
	{"<\t2.0.0", "<2.0.0"},
	{"1.2.3-dev = 1.2.3-dev", "1.2.3-dev"},
	{"<\u00a02.0.0", "<2.0.0"},
	{"<\ufeff2.0.0", "<2.0.0"},
	{"1.2.3 = 1.2.3", "1.2.3"},
	{"== 1", invalid},
	{">v= 1.2.3", invalid},
	{"> +foo 1.2.3", invalid},
	{"1 +a +b = 2", invalid},
	{"~ +build 1", ">=1.0.0 <2.0.0-0"},
	{"~> +build 1", ">=1.0.0 <2.0.0-0"},
	{"^ +build 1", ">=1.0.0 <2.0.0-0"},
	{">=\t1.2.3 <\n2.0.0", ">=1.2.3 <2.0.0"},
	{"= v1.2.3", "1.2.3"},
	{"1.2.3\t=\n1.2.3", "1.2.3"},
	{">= 1.2 < 2", ">=1.2.0 <2.0.0-0"},
	{"~ 1.2 >= 1.2.3", ">=1.2.0 <1.3.0-0 >=1.2.3"},
	{"^ 0.2.3 < 0.3.0", ">=0.2.3 <0.3.0-0 <0.3.0"},
	{">= 1.x <= 2.X", ">=1.0.0 <3.0.0-0"},
	{"> *", "<0.0.0-0"},
	{"<= 0.x", "<1.0.0-0"},
	{"1.2.3+dev = 1.2.3+build", "1.2.3"},
	{">= 1 +build < 2", ">=1.0.0 <2.0.0-0"},
	{"1.2.3 +build = 1.2.3", invalid},
	{"= 01.2.3", invalid},
	{"1.2.3 = 1.2.3 || >= 2 < 3", "1.2.3||>=2.0.0 <3.0.0-0"},
	{"1.2.3+build - 2.0.0+build", ">=1.2.3 <=2.0.0"},
	{">= 2 < 1", ">=2.0.0 <1.0.0-0"},
	{">= 1.2.3 > 1.2.3", ">=1.2.3 >1.2.3"},
	{"=>1.2.3", invalid},
	{"=<1.2.3", invalid},
	{"><1.2.3", invalid},
	{"> = 1.2.3", invalid},
	{"== 1.2.3", invalid},
	{"1.2.3-v = 1.2.3-v", "1.2.3-v"},
	{"1.2.3-vv = 1.2.3-vv", "1.2.3-vv"},
	{"1.2.3-1.dev = 1.2.3-1.dev", "1.2.3-1.dev"},
	{"1.2.3-dev.1 = 1.2.3-dev.1", "1.2.3-dev.1"},
	{"1.2.3-beta.1 = 1.2.3-beta.1", "1.2.3-beta.1"},
	{"1.2.3-preview = 1.2.3-preview", "1.2.3-preview"},
	{"1.2.3-dev\t=\n1.2.3-dev", "1.2.3-dev"},
	{"1.2.3-dev\u00a0=\ufeff1.2.3-dev", "1.2.3-dev"},
	{"1.2.3-dev+build = 1.2.3-dev", "1.2.3-dev"},
	{"1.2.3-dev +build = 1.2.3-dev", invalid},
	{">=1.2.3-dev = 1.2.3-dev", ">=1.2.3-dev 1.2.3-dev"},
	{"<=1.2.3-dev = 1.2.3-dev", "<=1.2.3-dev 1.2.3-dev"},
	{"~1.2.3-dev = 1.2.3-dev", ">=1.2.3-dev <1.3.0-0 1.2.3-dev"},
	{"^1.2.3-dev = 1.2.3-dev", ">=1.2.3-dev <2.0.0-0 1.2.3-dev"},
	{"1.2.3-dev <= 1.2.3", "1.2.3-dev <=1.2.3"},
	{"1.2.3-dev = 1", "1.2.3-dev >=1.0.0 <2.0.0-0"},
	{"1.2.3-dev = x", "1.2.3-dev"},
	{"1.2.3-dev = *", "1.2.3-dev"},
	{"1.2.3-dev || = 2.0.0", "1.2.3-dev||2.0.0"},
	{"1.2.3-dev - 2.0.0-dev", ">=1.2.3-dev <=2.0.0-dev"},
	{"1.2.3-dev= 1", invalid},
	{"1.2.3-dev== 1", invalid},
	{"1.2.3-dev= 1 || 2.0.0", invalid},
	{"1.2.3-dev || 1.2.3-dev= x", invalid},
	{"1.2.3 || 1.2.3= x", invalid},
	{">=0.1.97", ">=0.1.97"},
	{"0.1.20 || 1.2.4", "0.1.20||1.2.4"},
	{">=0.2.3 || <0.0.1", ">=0.2.3||<0.0.1"},
	{"||", "*"},
	{"2.x.x", ">=2.0.0 <3.0.0-0"},
	{"1.2.x", ">=1.2.0 <1.3.0-0"},
	{"1.2.x || 2.x", ">=1.2.0 <1.3.0-0||>=2.0.0 <3.0.0-0"},
	{"1.x.5", invalid},
	{"1.*.5", invalid},
	{"1.x.5 || 2.x", invalid},
	{"> invalid", invalid},
	{"x.1", invalid},
	{"x.1.2", invalid},
	{"x.x.1", invalid},
	{"x", "*"},
	{"vvv1", ">=1.0.0 <2.0.0-0"},
	{">= vvv1", ">=1.0.0"},
	{"vvv1.2.3", invalid},
	{"===1.2.3", invalid},
	{"v=1.2.3", invalid},
	{"2.*.*", ">=2.0.0 <3.0.0-0"},
	{"1.2.*", ">=1.2.0 <1.3.0-0"},
	{"1.2.* || 2.*", ">=1.2.0 <1.3.0-0||>=2.0.0 <3.0.0-0"},
	{"2", ">=2.0.0 <3.0.0-0"},
	{"2.3", ">=2.3.0 <2.4.0-0"},
	{"~2.4", ">=2.4.0 <2.5.0-0"},
	{"~>3.2.1", ">=3.2.1 <3.3.0-0"},
	{"~1", ">=1.0.0 <2.0.0-0"},
	{"~>1", ">=1.0.0 <2.0.0-0"},
	{"~> 1", ">=1.0.0 <2.0.0-0"},
	{"~1.0", ">=1.0.0 <1.1.0-0"},
	{"~ 1.0", ">=1.0.0 <1.1.0-0"},
	{"~1.x", ">=1.0.0 <2.0.0-0"},
	{"~1.2", ">=1.2.0 <1.3.0-0"},
	{"~1.2.x", ">=1.2.0 <1.3.0-0"},
	{"~1.2.3", ">=1.2.3 <1.3.0-0"},
	{"~1.2.3-beta.4", ">=1.2.3-beta.4 <1.3.0-0"},
	{"^0", "<1.0.0-0"},
	{"^ 1", ">=1.0.0 <2.0.0-0"},
	{"^0.1", ">=0.1.0 <0.2.0-0"},
	{"^1.0", ">=1.0.0 <2.0.0-0"},
	{"^1.2", ">=1.2.0 <2.0.0-0"},
	{"^0.0.1", ">=0.0.1 <0.0.2-0"},
	{"^0.0.1-beta", ">=0.0.1-beta <0.0.2-0"},
	{"^0.1.2", ">=0.1.2 <0.2.0-0"},
	{"^1.2.3", ">=1.2.3 <2.0.0-0"},
	{"^1.2.3-beta.4", ">=1.2.3-beta.4 <2.0.0-0"},
	{"<1", "<1.0.0-0"},
	{"< 1", "<1.0.0-0"},
	{">=1", ">=1.0.0"},
	{">= 1", ">=1.0.0"},
	{"<1.2", "<1.2.0-0"},
	{"< 1.2", "<1.2.0-0"},
	{">01.02.03", invalid},
	{"~1.2.3beta", invalid},
	{"^ 1.2 ^ 1", ">=1.2.0 <2.0.0-0 >=1.0.0"},
	{"1.2 - 3.4.5", ">=1.2.0 <=3.4.5"},
	{"1.2.3 - 3.4", ">=1.2.3 <3.5.0-0"},
	{"1.2 - 3.4", ">=1.2.0 <3.5.0-0"},
	{">1", ">=2.0.0"},
	{">1.2", ">=1.3.0"},
	{">X", "<0.0.0-0"},
	{"<X", "<0.0.0-0"},
	{"<x <* || >* 2.x", "<0.0.0-0"},
	{">x 2.x || * || <x", "*"},
	{">=09090", invalid},
	{">=09090-0", invalid},
	{"^" + maxSafe + ".0.0", invalid},
	{"=" + maxSafe + ".0.0", maxSafe + ".0.0"},
	{"^" + maxSafeMinus1 + ".0.0", ">=" + maxSafeMinus1 + ".0.0 <" + maxSafe + ".0.0-0"},
	// x-ranges with build metadata
	{"1.x.x+build >2.x+build", ">=1.0.0 <2.0.0-0 >=3.0.0"},
	{">=1.x+build <2.x.x+build", ">=1.0.0 <2.0.0-0"},
	{"1.x.x+build || 2.x.x+build", ">=1.0.0 <2.0.0-0||>=2.0.0 <3.0.0-0"},
	{"1.x+build.123", ">=1.0.0 <2.0.0-0"},
	{"1.x.x+meta-data", ">=1.0.0 <2.0.0-0"},
	{"1.x.x+build.123 >2.x.x+meta-data", ">=1.0.0 <2.0.0-0 >=3.0.0"},
	{"1.x.x+build <2.x.x+meta", ">=1.0.0 <2.0.0-0"},
	{">1.x+build <=2.x.x+meta", ">=2.0.0 <3.0.0-0"},
	{" 1.x.x+build   >2.x.x+build  ", ">=1.0.0 <2.0.0-0 >=3.0.0"},
	{"^1.x+build", ">=1.0.0 <2.0.0-0"},
	{"^1.x.x+build", ">=1.0.0 <2.0.0-0"},
	{"^1.2.x+build", ">=1.2.0 <2.0.0-0"},
	{"^1.x+meta-data", ">=1.0.0 <2.0.0-0"},
	{"^1.x.x+build.123", ">=1.0.0 <2.0.0-0"},
	{"~1.x+build", ">=1.0.0 <2.0.0-0"},
	{"~1.x.x+build", ">=1.0.0 <2.0.0-0"},
	{"~1.2.x+build", ">=1.2.0 <1.3.0-0"},
	{"~1.x+meta-data", ">=1.0.0 <2.0.0-0"},
	{"~1.x.x+build.123", ">=1.0.0 <2.0.0-0"},
	{"^1.x.x+build || ~2.x.x+meta", ">=1.0.0 <2.0.0-0||>=2.0.0 <3.0.0-0"},
	{"~1.x.x+build >2.x+meta", ">=1.0.0 <2.0.0-0 >=3.0.0"},
	{"^1.x+build.123 <2.x.x+meta-data", ">=1.0.0 <2.0.0-0"},
	// x-ranges with prerelease and build
	{"1.x.x-alpha+build", ">=1.0.0 <2.0.0-0"},
	{">1.x.x-alpha+build", ">=2.0.0"},
	{">=1.x.x-alpha+build <2.x.x+build", ">=1.0.0 <2.0.0-0"},
	{"1.x.x-alpha+build || 2.x.x+build", ">=1.0.0 <2.0.0-0||>=2.0.0 <3.0.0-0"},
	// Long build metadata and range normalization.
	{"4.17.0+" + strings.Repeat("a", 250) + "3", "4.17.0"},
	{"4.17.0+" + strings.Repeat("a", 251), "4.17.0"},
	{"v1.0+" + strings.Repeat("a", 249) + "x6", ">=1.0.0 <1.1.0-0"},
	{"1.2.3+" + strings.Repeat("a", 251) + " - 2.0.0", ">=1.2.3 <=2.0.0"},
	{"> 1.2.3+" + strings.Repeat("a", 251), ">1.2.3"},
	{">= 1.2.3+" + strings.Repeat("a", 251), ">=1.2.3"},
	{"~1.2.3+" + strings.Repeat("a", 251), ">=1.2.3 <1.3.0-0"},
	{"^1.2.3+" + strings.Repeat("a", 251), ">=1.2.3 <2.0.0-0"},
	{"1.2.3+sha512." + strings.Repeat("a", 251), "1.2.3"},
	{"1.2.3+sha256." + strings.Repeat("a", 200) + "." + strings.Repeat("b", 200), "1.2.3"},
	{"1.2.3+" + strings.Repeat("a", 251) + " || 2.0.0+" + strings.Repeat("b", 251), "1.2.3||2.0.0"},
	// Each comparison operator at every version precision, with wildcard aliases.
	{"1.2.3", "1.2.3"},
	{"1", ">=1.0.0 <2.0.0-0"},
	{"1.x", ">=1.0.0 <2.0.0-0"},
	{"1.X", ">=1.0.0 <2.0.0-0"},
	{"1.*", ">=1.0.0 <2.0.0-0"},
	{"1.x.x", ">=1.0.0 <2.0.0-0"},
	{"1.2", ">=1.2.0 <1.3.0-0"},
	{"1.2.x", ">=1.2.0 <1.3.0-0"},
	{"1.2.X", ">=1.2.0 <1.3.0-0"},
	{"1.2.*", ">=1.2.0 <1.3.0-0"},
	{"x", "*"},
	{"X", "*"},
	{"*", "*"},
	{"x.x", "*"},
	{"*.*.*", "*"},
	{"=1.2.3", "1.2.3"},
	{"=1", ">=1.0.0 <2.0.0-0"},
	{"=1.x", ">=1.0.0 <2.0.0-0"},
	{"=1.X", ">=1.0.0 <2.0.0-0"},
	{"=1.*", ">=1.0.0 <2.0.0-0"},
	{"=1.x.x", ">=1.0.0 <2.0.0-0"},
	{"=1.2", ">=1.2.0 <1.3.0-0"},
	{"=1.2.x", ">=1.2.0 <1.3.0-0"},
	{"=1.2.X", ">=1.2.0 <1.3.0-0"},
	{"=1.2.*", ">=1.2.0 <1.3.0-0"},
	{"=x", "*"},
	{"=X", "*"},
	{"=*", "*"},
	{"=x.x", "*"},
	{"=*.*.*", "*"},
	{">1.2.3", ">1.2.3"},
	{">1", ">=2.0.0"},
	{">1.x", ">=2.0.0"},
	{">1.X", ">=2.0.0"},
	{">1.*", ">=2.0.0"},
	{">1.x.x", ">=2.0.0"},
	{">1.2", ">=1.3.0"},
	{">1.2.x", ">=1.3.0"},
	{">1.2.X", ">=1.3.0"},
	{">1.2.*", ">=1.3.0"},
	{">x", "<0.0.0-0"},
	{">X", "<0.0.0-0"},
	{">*", "<0.0.0-0"},
	{">x.x", "<0.0.0-0"},
	{">*.*.*", "<0.0.0-0"},
	{">=1.2.3", ">=1.2.3"},
	{">=1", ">=1.0.0"},
	{">=1.x", ">=1.0.0"},
	{">=1.X", ">=1.0.0"},
	{">=1.*", ">=1.0.0"},
	{">=1.x.x", ">=1.0.0"},
	{">=1.2", ">=1.2.0"},
	{">=1.2.x", ">=1.2.0"},
	{">=1.2.X", ">=1.2.0"},
	{">=1.2.*", ">=1.2.0"},
	{">=x", "*"},
	{">=X", "*"},
	{">=*", "*"},
	{">=x.x", "*"},
	{">=*.*.*", "*"},
	{"<1.2.3", "<1.2.3"},
	{"<1", "<1.0.0-0"},
	{"<1.x", "<1.0.0-0"},
	{"<1.X", "<1.0.0-0"},
	{"<1.*", "<1.0.0-0"},
	{"<1.x.x", "<1.0.0-0"},
	{"<1.2", "<1.2.0-0"},
	{"<1.2.x", "<1.2.0-0"},
	{"<1.2.X", "<1.2.0-0"},
	{"<1.2.*", "<1.2.0-0"},
	{"<x", "<0.0.0-0"},
	{"<X", "<0.0.0-0"},
	{"<*", "<0.0.0-0"},
	{"<x.x", "<0.0.0-0"},
	{"<*.*.*", "<0.0.0-0"},
	{"<=1.2.3", "<=1.2.3"},
	{"<=1", "<2.0.0-0"},
	{"<=1.x", "<2.0.0-0"},
	{"<=1.X", "<2.0.0-0"},
	{"<=1.*", "<2.0.0-0"},
	{"<=1.x.x", "<2.0.0-0"},
	{"<=1.2", "<1.3.0-0"},
	{"<=1.2.x", "<1.3.0-0"},
	{"<=1.2.X", "<1.3.0-0"},
	{"<=1.2.*", "<1.3.0-0"},
	{"<=x", "*"},
	{"<=X", "*"},
	{"<=*", "*"},
	{"<=x.x", "*"},
	{"<=*.*.*", "*"},
	// Zero lower bounds and wildcard normalization.
	{">=0.0.0", "*"},
	{">=0.0.0-0", ">=0.0.0-0"},
	{"0", "<1.0.0-0"},
	{"0.0", "<0.1.0-0"},
	{"0.0.0", "0.0.0"},
	{"<0", "<0.0.0-0"},
	{"<=0.0", "<0.1.0-0"},
	// Wildcard and zero-major tilde/caret branches, including explicit prereleases.
	{"~*", "*"},
	{"~>x", "*"},
	{"^X", "*"},
	{"~0", "<1.0.0-0"},
	{"~0.0", "<0.1.0-0"},
	{"~0.0.1", ">=0.0.1 <0.1.0-0"},
	{"~0.2.3-beta.1", ">=0.2.3-beta.1 <0.3.0-0"},
	{"^0.0", "<0.1.0-0"},
	{"^0.0.x", "<0.1.0-0"},
	{"^0.0.0", "<0.0.1-0"},
	{"^0.1.2-beta.1", ">=0.1.2-beta.1 <0.2.0-0"},
	// Open hyphen bounds and asymmetric partial/prerelease endpoints.
	{"* - *", "*"},
	{"* - 2.3.4", "<=2.3.4"},
	{"1.2.3 - *", ">=1.2.3"},
	{"1.x - 2.3.x", ">=1.0.0 <2.4.0-0"},
	{"1.2 - 3", ">=1.2.0 <4.0.0-0"},
	{"1.2.3-beta.1 - 2.3.4", ">=1.2.3-beta.1 <=2.3.4"},
	{"1.2.3 - 2.3.4-beta.1", ">=1.2.3 <=2.3.4-beta.1"},
	{"1.2\t-\n2.3", ">=1.2.0 <2.4.0-0"},
	// AND deduplication, empty OR branches, and null-set/loose-mode filtering.
	{">=1.2.3 >=1.2.3 <2.0.0 <2.0.0", ">=1.2.3 <2.0.0"},
	{"* >=1.2.3 *", ">=1.2.3"},
	{">=1.2.3 <* <2.0.0", "<0.0.0-0"},
	{"<* || >=1.2.3", ">=1.2.3"},
	{">=1.2.3 || >*", ">=1.2.3"},
	{" || 1.2.3", "*"},
	{"1.2.3 || ", "*"},
	{"||||", "*"},
	{"1.2.3 || invalid", invalid},
	{"invalid || 1.2.3", invalid},
	{"invalid || invalid", invalid},
	{">=1.2.3 invalid <2.0.0", invalid},
	// Malformed versions, separators, and strict versus loose numeric identifiers.
	{"1.2.3-01", invalid},
	{"1.2.3-01alpha", "1.2.3-01alpha"},
	{"1.2.3-0", "1.2.3-0"},
	{"1.2.3+00", "1.2.3"},
	{"1.2.3-", invalid},
	{"1.2.3-alpha..1", invalid},
	{"1.2.3-alpha_1", invalid},
	{"1.2.3+", invalid},
	{"1.2.3+build..1", invalid},
	{"1.2.3.4", invalid},
	{"1.", invalid},
	{"1.2.", invalid},
	{"1.2.3, <2.0.0", invalid},
	{"1.2.3 | 2.0.0", invalid},
	{">=", invalid},
	{"~", invalid},
	{"^", invalid},
	{"1.2.3 -", invalid},
	{"- 2.0.0", invalid},
	{"1.2.3-2.0.0", "1.2.3-2.0.0"},
	{"~01.02.03", invalid},
	{"^01.02.03", invalid},
	{">=01.02 <02", invalid},
	// Numeric limits apply independently to each component and generated bound.
	{"1." + maxSafe + ".0", "1." + maxSafe + ".0"},
	{"1.2." + maxSafe, "1.2." + maxSafe},
	{maxSafePlus1 + ".0.0", invalid},
	{"1." + maxSafePlus1 + ".0", invalid},
	{"1.2." + maxSafePlus1, invalid},
	{"~1." + maxSafe + ".0", invalid},
	{"^0.0." + maxSafe, invalid},
	{">1." + maxSafe, invalid},
	{"<=" + maxSafe, invalid},
	{"1.2.3 - 1.2." + maxSafe, ">=1.2.3 <=1.2." + maxSafe},
}

// prereleaseOverrides is range-parse.js's prereleaseOverrides: the canonical forms that differ with includePrerelease.
var prereleaseOverrides = map[string]string{
	"1.0.0 - 2.0.0":                    ">=1.0.0-0 <2.0.1-0",
	"1 - 2":                            ">=1.0.0-0 <3.0.0-0",
	"1.0 - 2.0":                        ">=1.0.0-0 <2.1.0-0",
	"1":                                ">=1.0.0-0 <2.0.0-0",
	"~ +build 1":                       ">=1.0.0-0 <2.0.0-0",
	"~> +build 1":                      ">=1.0.0-0 <2.0.0-0",
	"^ +build 1":                       ">=1.0.0-0 <2.0.0-0",
	">= 1.2 < 2":                       ">=1.2.0-0 <2.0.0-0",
	"~ 1.2 >= 1.2.3":                   ">=1.2.0-0 <1.3.0-0 >=1.2.3",
	">= 1.x <= 2.X":                    ">=1.0.0-0 <3.0.0-0",
	"<= 0.x":                           "<1.0.0-0",
	">= 1 +build < 2":                  ">=1.0.0-0 <2.0.0-0",
	"1.2.3 = 1.2.3 || >= 2 < 3":        "1.2.3||>=2.0.0-0 <3.0.0-0",
	"1.2.3+build - 2.0.0+build":        ">=1.2.3-0 <2.0.1-0",
	">= 2 < 1":                         ">=2.0.0-0 <1.0.0-0",
	"1.2.3-dev = 1":                    "1.2.3-dev >=1.0.0-0 <2.0.0-0",
	"2.x.x":                            ">=2.0.0-0 <3.0.0-0",
	"1.2.x":                            ">=1.2.0-0 <1.3.0-0",
	"1.2.x || 2.x":                     ">=1.2.0-0 <1.3.0-0||>=2.0.0-0 <3.0.0-0",
	"1.x.5":                            invalid,
	"1.*.5":                            invalid,
	"1.x.5 || 2.x":                     invalid,
	"vvv1":                             ">=1.0.0-0 <2.0.0-0",
	">= vvv1":                          ">=1.0.0-0",
	"2.*.*":                            ">=2.0.0-0 <3.0.0-0",
	"1.2.*":                            ">=1.2.0-0 <1.3.0-0",
	"1.2.* || 2.*":                     ">=1.2.0-0 <1.3.0-0||>=2.0.0-0 <3.0.0-0",
	"2":                                ">=2.0.0-0 <3.0.0-0",
	"2.3":                              ">=2.3.0-0 <2.4.0-0",
	"~2.4":                             ">=2.4.0-0 <2.5.0-0",
	"~1":                               ">=1.0.0-0 <2.0.0-0",
	"~>1":                              ">=1.0.0-0 <2.0.0-0",
	"~> 1":                             ">=1.0.0-0 <2.0.0-0",
	"~1.0":                             ">=1.0.0-0 <1.1.0-0",
	"~ 1.0":                            ">=1.0.0-0 <1.1.0-0",
	"~1.x":                             ">=1.0.0-0 <2.0.0-0",
	"~1.2":                             ">=1.2.0-0 <1.3.0-0",
	"~1.2.x":                           ">=1.2.0-0 <1.3.0-0",
	"^ 1":                              ">=1.0.0-0 <2.0.0-0",
	"^0.1":                             ">=0.1.0-0 <0.2.0-0",
	"^1.0":                             ">=1.0.0-0 <2.0.0-0",
	"^1.2":                             ">=1.2.0-0 <2.0.0-0",
	"<1":                               "<1.0.0-0",
	"< 1":                              "<1.0.0-0",
	">=1":                              ">=1.0.0-0",
	">= 1":                             ">=1.0.0-0",
	"<1.2":                             "<1.2.0-0",
	"< 1.2":                            "<1.2.0-0",
	"^ 1.2 ^ 1":                        ">=1.2.0-0 <2.0.0-0 >=1.0.0-0",
	"1.2 - 3.4.5":                      ">=1.2.0-0 <3.4.6-0",
	"1.2.3 - 3.4":                      ">=1.2.3-0 <3.5.0-0",
	"1.2 - 3.4":                        ">=1.2.0-0 <3.5.0-0",
	">1":                               ">=2.0.0-0",
	">1.2":                             ">=1.3.0-0",
	"<x <* || >* 2.x":                  "<0.0.0-0",
	">x 2.x || * || <x":                "*",
	"1.x.x+build >2.x+build":           ">=1.0.0-0 <2.0.0-0 >=3.0.0-0",
	">=1.x+build <2.x.x+build":         ">=1.0.0-0 <2.0.0-0",
	"1.x.x+build || 2.x.x+build":       ">=1.0.0-0 <2.0.0-0||>=2.0.0-0 <3.0.0-0",
	"1.x+build.123":                    ">=1.0.0-0 <2.0.0-0",
	"1.x.x+meta-data":                  ">=1.0.0-0 <2.0.0-0",
	"1.x.x+build.123 >2.x.x+meta-data": ">=1.0.0-0 <2.0.0-0 >=3.0.0-0",
	"1.x.x+build <2.x.x+meta":          ">=1.0.0-0 <2.0.0-0",
	">1.x+build <=2.x.x+meta":          ">=2.0.0-0 <3.0.0-0",
	" 1.x.x+build   >2.x.x+build  ":    ">=1.0.0-0 <2.0.0-0 >=3.0.0-0",
	"^1.x+build":                       ">=1.0.0-0 <2.0.0-0",
	"^1.x.x+build":                     ">=1.0.0-0 <2.0.0-0",
	"^1.2.x+build":                     ">=1.2.0-0 <2.0.0-0",
	"^1.x+meta-data":                   ">=1.0.0-0 <2.0.0-0",
	"^1.x.x+build.123":                 ">=1.0.0-0 <2.0.0-0",
	"~1.x+build":                       ">=1.0.0-0 <2.0.0-0",
	"~1.x.x+build":                     ">=1.0.0-0 <2.0.0-0",
	"~1.2.x+build":                     ">=1.2.0-0 <1.3.0-0",
	"~1.x+meta-data":                   ">=1.0.0-0 <2.0.0-0",
	"~1.x.x+build.123":                 ">=1.0.0-0 <2.0.0-0",
	"^1.x.x+build || ~2.x.x+meta":      ">=1.0.0-0 <2.0.0-0||>=2.0.0-0 <3.0.0-0",
	"~1.x.x+build >2.x+meta":           ">=1.0.0-0 <2.0.0-0 >=3.0.0-0",
	"^1.x+build.123 <2.x.x+meta-data":  ">=1.0.0-0 <2.0.0-0",
	"1.x.x-alpha+build":                ">=1.0.0-0 <2.0.0-0",
	">1.x.x-alpha+build":               ">=2.0.0-0",
	">=1.x.x-alpha+build <2.x.x+build": ">=1.0.0-0 <2.0.0-0",
	"1.x.x-alpha+build || 2.x.x+build": ">=1.0.0-0 <2.0.0-0||>=2.0.0-0 <3.0.0-0",
	"v1.0+" + strings.Repeat("a", 249) + "x6":        ">=1.0.0-0 <1.1.0-0",
	"1.2.3+" + strings.Repeat("a", 251) + " - 2.0.0": ">=1.2.3-0 <2.0.1-0",
	"1.x":                    ">=1.0.0-0 <2.0.0-0",
	"1.X":                    ">=1.0.0-0 <2.0.0-0",
	"1.*":                    ">=1.0.0-0 <2.0.0-0",
	"1.x.x":                  ">=1.0.0-0 <2.0.0-0",
	"1.2":                    ">=1.2.0-0 <1.3.0-0",
	"1.2.X":                  ">=1.2.0-0 <1.3.0-0",
	"=1":                     ">=1.0.0-0 <2.0.0-0",
	"=1.x":                   ">=1.0.0-0 <2.0.0-0",
	"=1.X":                   ">=1.0.0-0 <2.0.0-0",
	"=1.*":                   ">=1.0.0-0 <2.0.0-0",
	"=1.x.x":                 ">=1.0.0-0 <2.0.0-0",
	"=1.2":                   ">=1.2.0-0 <1.3.0-0",
	"=1.2.x":                 ">=1.2.0-0 <1.3.0-0",
	"=1.2.X":                 ">=1.2.0-0 <1.3.0-0",
	"=1.2.*":                 ">=1.2.0-0 <1.3.0-0",
	">1.x":                   ">=2.0.0-0",
	">1.X":                   ">=2.0.0-0",
	">1.*":                   ">=2.0.0-0",
	">1.x.x":                 ">=2.0.0-0",
	">1.2.x":                 ">=1.3.0-0",
	">1.2.X":                 ">=1.3.0-0",
	">1.2.*":                 ">=1.3.0-0",
	">=1.x":                  ">=1.0.0-0",
	">=1.X":                  ">=1.0.0-0",
	">=1.*":                  ">=1.0.0-0",
	">=1.x.x":                ">=1.0.0-0",
	">=1.2":                  ">=1.2.0-0",
	">=1.2.x":                ">=1.2.0-0",
	">=1.2.X":                ">=1.2.0-0",
	">=1.2.*":                ">=1.2.0-0",
	"<1.x":                   "<1.0.0-0",
	"<1.X":                   "<1.0.0-0",
	"<1.*":                   "<1.0.0-0",
	"<1.x.x":                 "<1.0.0-0",
	"<1.2.x":                 "<1.2.0-0",
	"<1.2.X":                 "<1.2.0-0",
	"<1.2.*":                 "<1.2.0-0",
	"<=1":                    "<2.0.0-0",
	"<=1.x":                  "<2.0.0-0",
	"<=1.X":                  "<2.0.0-0",
	"<=1.*":                  "<2.0.0-0",
	"<=1.x.x":                "<2.0.0-0",
	"<=1.2":                  "<1.3.0-0",
	"<=1.2.x":                "<1.3.0-0",
	"<=1.2.X":                "<1.3.0-0",
	"<=1.2.*":                "<1.3.0-0",
	">=0.0.0":                ">=0.0.0",
	">=0.0.0-0":              "*",
	"0":                      "<1.0.0-0",
	"0.0":                    "<0.1.0-0",
	"<0":                     "<0.0.0-0",
	"<=0.0":                  "<0.1.0-0",
	"^0.0.0":                 ">=0.0.0 <0.0.1-0",
	"* - 2.3.4":              "<2.3.5-0",
	"1.2.3 - *":              ">=1.2.3-0",
	"1.x - 2.3.x":            ">=1.0.0-0 <2.4.0-0",
	"1.2 - 3":                ">=1.2.0-0 <4.0.0-0",
	"1.2.3-beta.1 - 2.3.4":   ">=1.2.3-beta.1 <2.3.5-0",
	"1.2.3 - 2.3.4-beta.1":   ">=1.2.3-0 <=2.3.4-beta.1",
	"1.2\t-\n2.3":            ">=1.2.0-0 <2.4.0-0",
	"1.2.3 - 1.2." + maxSafe: invalid,
}

func TestRangeInclude(t *testing.T) {
	for _, c := range rangeInclude {
		if !Satisfies(c.version, c.rng, c.includePrerelease) {
			t.Errorf("Satisfies(%q, %q, %v) = false, want true", c.version, c.rng, c.includePrerelease)
		}
	}
}

func TestRangeExclude(t *testing.T) {
	for _, c := range rangeExclude {
		if _, ok := parseRange(c.rng, c.includePrerelease); !ok {
			t.Errorf("parseRange(%q, %v) failed, want a valid range", c.rng, c.includePrerelease)
		}
		if Satisfies(c.version, c.rng, c.includePrerelease) {
			t.Errorf("Satisfies(%q, %q, %v) = true, want false", c.version, c.rng, c.includePrerelease)
		}
	}
}

func TestRangeParse(t *testing.T) {
	// The counts node-semver's own test checks, so that a row lost in the port shows.
	distinct := map[string]bool{}
	for _, c := range rangeParse {
		distinct[c.rng] = true
	}
	if len(rangeParse) != 348 || len(distinct) != 335 {
		t.Errorf("rangeParse has %d rows and %d distinct ranges, want 348 and 335", len(rangeParse), len(distinct))
	}
	for rng := range prereleaseOverrides {
		if !distinct[rng] {
			t.Errorf("prereleaseOverrides has %q, which rangeParse doesn't", rng)
		}
	}

	for _, includePrerelease := range []bool{false, true} {
		for _, c := range rangeParse {
			want := c.want
			if o, ok := prereleaseOverrides[c.rng]; ok && includePrerelease {
				want = o
			}
			if strings.ContainsRune(c.rng, '\ufeff') {
				// node-semver reads U+FEFF as white space, and this package doesn't; see the package documentation.
				want = invalid
			}
			got, ok := canonicalRange(c.rng, includePrerelease)
			if want == invalid {
				if ok {
					t.Errorf("canonicalRange(%q, %v) = %q, want an invalid range", c.rng, includePrerelease, got)
				}
				continue
			}
			if !ok || cmp.Or(got, "*") != want {
				t.Errorf("canonicalRange(%q, %v) = %q, %v; want %q", c.rng, includePrerelease, got, ok, want)
				continue
			}
			// The canonical form parses to itself, as node-semver's test also checks.
			if again, _ := canonicalRange(want, includePrerelease); again != got {
				t.Errorf("canonicalRange(%q, %v) = %q, want %q", want, includePrerelease, again, got)
			}
		}
	}
}

// canonicalRange returns rng as node-semver's Range formats it, its range property, and reports false where the Range constructor throws.
// The Range constructor also simplifies what it parses, which parseRange doesn't (see the package documentation), so this simplifies as Range does: an alternative with the null set "<0.0.0-0" is that alone, an alternative's repeated comparators and its "any version" among others are dropped, null-set alternatives are dropped unless every alternative is one, and an "any version" alternative among others is the whole range.
func canonicalRange(rng string, includePrerelease bool) (string, bool) {
	set, ok := parseRange(rng, includePrerelease)
	if !ok {
		return "", false
	}
	var alternatives [][]string
	for _, comparators := range set {
		var values []string
		seen := map[string]bool{}
		for _, c := range comparators {
			v := comparatorString(c)
			if v == "<0.0.0-0" {
				values = []string{v}
				break
			}
			if !seen[v] {
				seen[v] = true
				values = append(values, v)
			}
		}
		if len(values) > 1 && seen[""] {
			values = slices.DeleteFunc(values, func(v string) bool { return v == "" })
		}
		alternatives = append(alternatives, values)
	}
	if len(alternatives) > 1 {
		var kept [][]string
		for _, a := range alternatives {
			if a[0] != "<0.0.0-0" {
				kept = append(kept, a)
			}
		}
		switch {
		case len(kept) == 0:
			kept = alternatives[:1]
		case len(kept) > 1:
			for _, a := range kept {
				if len(a) == 1 && a[0] == "" {
					kept = [][]string{a}
					break
				}
			}
		}
		alternatives = kept
	}
	var joined []string
	for _, a := range alternatives {
		joined = append(joined, strings.Join(a, " "))
	}
	return strings.Join(joined, "||"), true
}

// comparatorString returns c as node-semver's Comparator formats it, its value property: the operator, without "=", and the version without build metadata, or "" for any version.
func comparatorString(c comparator) string {
	if c.any {
		return ""
	}
	op := c.op
	if op == "=" {
		op = ""
	}
	s := op + strconv.FormatInt(c.v.major, 10) + "." + strconv.FormatInt(c.v.minor, 10) + "." + strconv.FormatInt(c.v.patch, 10)
	if len(c.v.prerelease) > 0 {
		s += "-" + strings.Join(c.v.prerelease, ".")
	}
	return s
}
