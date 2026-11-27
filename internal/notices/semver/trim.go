// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0 AND ISC
//
// Portions derived from node-semver (github.com/npm/node-semver), Copyright (c) Isaac Z. Schlueter and Contributors, licensed under the ISC License, and modified; see the LICENSE file beside this one.

package semver

import "strings"

// trimComparatorWhitespace removes the white space between each comparator's operator and its version, so that "> 1.2.3 < 2" becomes ">1.2.3 <2".
// It follows node-semver 7.8.6's internal/trim-comparator-whitespace.js, a linear scan that finds the same matches as node-semver's regular expression for the trim, safeRe's COMPARATORTRIM, and keeps that expression's bounds: a number of at most 257 digits, in a loose version 256, a prerelease identifier of at most 250 characters after its first, and a build identifier of at most 250.
// What counts as white space here is what the regular expressions of this package count, the ASCII characters of \s; parseRange has collapsed every run of white space into one space, though stripping build metadata can leave two side by side, and the scan removes only one of them, as the regular expression's bounded white space does.
func trimComparatorWhitespace(s string) string {
	return newScanner(s).trim()
}

// scanner finds where each match of node-semver's regular expression for the comparator trim ends, without backtracking.
type scanner struct {
	s     string
	runs  digitRuns
	reads int // the characters read, which a test holds to a linear budget
}

// digitRuns remembers the last two rows of digits the scanner found, so that it needn't read them again.
// Positions are -1 until a row has been found.
type digitRuns struct {
	start, end                 int // the most recently found row: its first character, and the position after its last
	previousStart, previousEnd int // the row found before it
}

// newScanner returns a scanner for s, which has found no digit runs yet.
func newScanner(s string) *scanner {
	return &scanner{s: s, runs: digitRuns{start: -1, end: -1, previousStart: -1, previousEnd: -1}}
}

// at returns the character at i, or 0 past the end of the string, which none of the checks below accepts.
func (sc *scanner) at(i int) byte {
	sc.reads++
	if i < 0 || i >= len(sc.s) {
		return 0
	}
	return sc.s[i]
}

// isWhitespace reports whether c is one of the ASCII characters of \s, which is what the regular expressions of this package match.
func isWhitespace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}

// isVersionPrefix reports whether c is v, = or white space, the characters the loose version grammar allows before a version.
// < and > aren't prefixes: they are operators, and tildes and carets are handled apart.
func isVersionPrefix(c byte) bool {
	return c == 'v' || c == '=' || isWhitespace(c)
}

// isDigit reports whether c is one of the ASCII digits.
func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

// isLetter reports whether c is one of the ASCII letters.
func isLetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

// isIdentifierCharacter reports whether c is a letter, digit or hyphen, the characters of a prerelease or build identifier.
func isIdentifierCharacter(c byte) bool {
	return isDigit(c) || isLetter(c) || c == '-'
}

// isVersionStart reports whether a version component can begin with c: a digit, or x, X or *.
func isVersionStart(c byte) bool {
	return isDigit(c) || c == 'x' || c == 'X' || c == '*'
}

// digitsEnd returns the position after the digits that begin at start, or after limit of them if there are more, or start if there are none.
// It reads a row of digits once, and answers from the last two rows after that.
func (sc *scanner) digitsEnd(start, limit int) int {
	if !isDigit(sc.at(start)) {
		return start
	}
	r := &sc.runs
	if start >= r.start && start < r.end {
		return min(start+limit, r.end)
	}
	if start >= r.previousStart && start < r.previousEnd {
		return min(start+limit, r.previousEnd)
	}
	end := start + 1
	for isDigit(sc.at(end)) {
		end++
	}
	// A full version that fails can rewind from its second row to its first, which is why two rows are kept.
	r.previousStart, r.previousEnd = r.start, r.end
	r.start, r.end = start, end
	return min(start+limit, end)
}

// numberEnd returns the position after the number at start, by the length and leading-zero rules of the regular expressions: in the strict grammar a 0 stands alone and another number has at most 257 digits, and in the loose grammar a number has at most 256 digits, zeros first included.
func (sc *scanner) numberEnd(start int, loose bool) int {
	if !loose && sc.at(start) == '0' {
		return start + 1
	}
	if loose {
		return sc.digitsEnd(start, maxLength)
	}
	return sc.digitsEnd(start, maxLength+1)
}

// prereleaseIdentifierEnd returns the position after the prerelease identifier at start, or start if there is none.
// A non-numeric identifier is tried first, as the regular expression does: digits that a letter or hyphen follows, then up to 250 identifier characters.
func (sc *scanner) prereleaseIdentifierEnd(start int, loose bool) int {
	digitsEnd := sc.digitsEnd(start, maxLength)
	if c := sc.at(digitsEnd); isLetter(c) || c == '-' {
		end := digitsEnd + 1
		limit := end + maxSafeBuildLength
		for end < limit && isIdentifierCharacter(sc.at(end)) {
			end++
		}
		return end
	}
	return sc.numberEnd(start, loose)
}

// prereleaseEnd returns the position after the prerelease at start, "-beta.1", or start if there is none.
// In the loose grammar the hyphen is optional, and a lone hyphen can itself be the identifier.
func (sc *scanner) prereleaseEnd(start int, loose bool) int {
	hyphen := sc.at(start) == '-'
	if !loose && !hyphen {
		return start
	}
	identifierStart := start
	if hyphen {
		identifierStart++
	}
	end := sc.prereleaseIdentifierEnd(identifierStart, loose)
	if end == identifierStart {
		if !loose || !hyphen {
			return start
		}
		end = sc.prereleaseIdentifierEnd(start, loose)
	}
	for sc.at(end) == '.' {
		next := sc.prereleaseIdentifierEnd(end+1, loose)
		if next == end+1 {
			break
		}
		end = next
	}
	return end
}

// buildIdentifierEnd returns the position after the build identifier at start, which has at most 250 characters.
func (sc *scanner) buildIdentifierEnd(start int) int {
	end := start
	for end-start < maxSafeBuildLength && isIdentifierCharacter(sc.at(end)) {
		end++
	}
	return end
}

// buildEnd returns the position after the build metadata at start, "+sha.123", or start if there is none.
func (sc *scanner) buildEnd(start int) int {
	if sc.at(start) != '+' {
		return start
	}
	end := sc.buildIdentifierEnd(start + 1)
	if end == start+1 {
		return start
	}
	for sc.at(end) == '.' {
		next := sc.buildIdentifierEnd(end + 1)
		if next == end+1 {
			break
		}
		end = next
	}
	return end
}

// looseFullVersionEnd returns the position after the loose full version at start, three numbers and their prerelease and build metadata, or start if there is none.
func (sc *scanner) looseFullVersionEnd(start int) int {
	end := start
	for component := range 3 {
		next := sc.numberEnd(end, true)
		if next == end {
			return start
		}
		end = next
		if component < 2 {
			if sc.at(end) != '.' {
				return start
			}
			end++
		}
	}
	return sc.buildEnd(sc.prereleaseEnd(end, true))
}

// partialVersionComponentEnd returns the position after the number or wildcard at start, or start if there is none.
func (sc *scanner) partialVersionComponentEnd(start int) int {
	if isDigit(sc.at(start)) {
		return sc.numberEnd(start, false)
	}
	if isVersionStart(sc.at(start)) {
		return start + 1
	}
	return start
}

// partialVersionEnd returns the position after the partial or wildcard version at start, "1", "1.2" or "1.x", with a prerelease and build metadata after a third component.
func (sc *scanner) partialVersionEnd(start int) int {
	end := sc.partialVersionComponentEnd(start)
	for range 2 {
		if sc.at(end) != '.' {
			return end
		}
		next := sc.partialVersionComponentEnd(end + 1)
		if next == end+1 {
			return end
		}
		end = next
	}
	return sc.buildEnd(sc.prereleaseEnd(end, false))
}

// versionEnd returns the position where the version at start ends, whether or not it is a valid one: a loose full version if there is one, else a partial version, as the regular expression's alternatives go.
func (sc *scanner) versionEnd(start int) int {
	if end := sc.looseFullVersionEnd(start); end != start {
		return end
	}
	return sc.partialVersionEnd(start)
}

// removableWhitespace returns the position of the one white-space character the replacement removes from the match that begins at matchStart: the one after the operator, with leading white space kept.
// It returns -1 when there is none.
func (sc *scanner) removableWhitespace(matchStart int) int {
	position := matchStart
	if isWhitespace(sc.at(position)) {
		position++
	}
	if c := sc.at(position); c == '<' || c == '>' {
		position++
	}
	if sc.at(position) == '=' {
		position++
	}
	if isWhitespace(sc.at(position)) {
		return position
	}
	return -1
}

// trim returns the scanner's string without the white space after its comparators' operators.
// It moves forward over prefixes and whole versions, so that no character is read again for each candidate match, which the regular expression does.
func (sc *scanner) trim() string {
	var out strings.Builder
	copyFrom, cursor := 0, 0
	for cursor < len(sc.s) {
		matchStart := cursor
		if c := sc.at(cursor); c == '<' || c == '>' {
			cursor++
		} else if !isVersionPrefix(c) && !isVersionStart(c) {
			cursor++
			continue
		}

		// A run of prefixes is consumed once, even when no version follows it.
		for cursor < len(sc.s) && isVersionPrefix(sc.at(cursor)) {
			cursor++
		}
		if !isVersionStart(sc.at(cursor)) {
			continue
		}

		if position := sc.removableWhitespace(matchStart); position != -1 {
			out.WriteString(sc.s[copyFrom:position])
			copyFrom = position + 1
		}

		// The whole version is skipped, so that a prerelease's trailing v isn't taken for the prefix of another version.
		cursor = sc.versionEnd(cursor)
	}
	out.WriteString(sc.s[copyFrom:])
	return out.String()
}
