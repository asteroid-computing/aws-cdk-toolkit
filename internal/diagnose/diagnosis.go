// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package diagnose

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// Kind is the outcome of a diagnosis.
type Kind int

const (
	// NoProblem is a diagnosis that found nothing wrong.
	NoProblem Kind = iota

	// Problem is a diagnosis that found a problem, which [Diagnosis.Problem] describes.
	Problem

	// ErrorDiagnosing is a diagnosis that couldn't be made, which [Diagnosis.Message] explains.
	ErrorDiagnosing
)

// Diagnosis is the outcome of diagnosing a stack: upstream's Diagnosis.
type Diagnosis struct {
	Kind Kind

	// Problem is the problem found, for a diagnosis of kind [Problem].
	Problem *cdkerr.Diagnosis

	// Message says why the diagnosis couldn't be made, for a diagnosis of kind [ErrorDiagnosing], and Cause is the error that stopped it, if one did.
	Message string
	Cause   error
}

func noProblem() Diagnosis {
	return Diagnosis{Kind: NoProblem}
}

func problem(source cdkerr.ProblemSource, problems []cdkerr.ResourceProblem) Diagnosis {
	return Diagnosis{Kind: Problem, Problem: &cdkerr.Diagnosis{Source: source, Problems: problems}}
}

func errorDiagnosing(msg string) Diagnosis {
	return Diagnosis{Kind: ErrorDiagnosing, Message: msg}
}

func errorDiagnosingErr(err error) Diagnosis {
	return Diagnosis{Kind: ErrorDiagnosing, Message: errorMessage(err), Cause: err}
}

// Err returns nil for a diagnosis that found no problem, and otherwise the error upstream's throwOnError throws: a [cdkerr.Error] of Kind [cdkerr.KindDeployment].
// For a problem, its message is the diagnosis as [Format] writes it, its DeploymentCode the first problem's code, or by default one for what found the problem ("StackDeployFailed", "ChangeSetCreationFailed", "ChangeSetNotReady" or "EarlyValidationFailure"), and it carries the diagnosis.
// For an error while diagnosing, its DeploymentCode is "ErrorDiagnosisFailed", and it wraps the cause.
func (d Diagnosis) Err() error {
	switch d.Kind {
	case NoProblem:
		return nil
	case ErrorDiagnosing:
		return &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", Msg: d.Message, Err: d.Cause, DeploymentCode: "ErrorDiagnosisFailed"}
	}
	code := ""
	if len(d.Problem.Problems) > 0 {
		code = d.Problem.Problems[0].ErrorCode
	}
	if code == "" {
		code = defaultErrorCodes[d.Problem.Source.Kind]
	}
	return &cdkerr.Error{Kind: cdkerr.KindDeployment, Code: "DeploymentError", Msg: Format(d.Problem), DeploymentCode: code, Diagnosis: d.Problem}
}

// StackDiagnosis returns d as the diagnose action reports it, with its cause as Err (M.9-D1).
func (d Diagnosis) StackDiagnosis() iohost.StackDiagnosis {
	switch d.Kind {
	case NoProblem:
		return iohost.StackDiagnosis{Kind: iohost.DiagnosisNoProblem}
	case Problem:
		return iohost.StackDiagnosis{Kind: iohost.DiagnosisProblem, Problem: d.Problem}
	}
	return iohost.StackDiagnosis{Kind: iohost.DiagnosisError, Message: d.Message, Err: d.Cause}
}

var defaultErrorCodes = map[cdkerr.ProblemSourceKind]string{
	cdkerr.ProblemSourceChangeSet:         "ChangeSetCreationFailed",
	cdkerr.ProblemSourceChangeSetNotReady: "ChangeSetNotReady",
	cdkerr.ProblemSourceEarlyValidation:   "EarlyValidationFailure",
	cdkerr.ProblemSourceDeployment:        "StackDeployFailed",
}

// Format writes a problem for people to read: upstream's formatProblemDiagnosis.
// It gives a caption for what found the problem, then a block for each failed resource, sorted by location: the construct path, or the stack, its nested stacks and the logical ID; each message, wrapped at 120 characters; the source location; and the problem's additional context.
func Format(d *cdkerr.Diagnosis) string {
	s := d.Source
	switch s.Kind {
	case cdkerr.ProblemSourceChangeSet:
		caption := "Failed to create change set " + s.ChangeSetName
		if len(d.Problems) > 0 {
			return caption + ":\n" + formatProblems(d.Problems)
		}
		return caption + ": " + s.StatusReason
	case cdkerr.ProblemSourceChangeSetNotReady:
		if s.ChangeSetStatus == "CREATE_PENDING" || s.ChangeSetStatus == "CREATE_IN_PROGRESS" {
			return "Change set " + s.ChangeSetName + " is still being created (" + s.ChangeSetStatus + "). Try again when it's finished."
		}
		caption := "Change set " + s.ChangeSetName + " cannot be executed (" + s.ChangeSetStatus + ")"
		if s.StatusReason != "" {
			return caption + ": " + s.StatusReason
		}
		return caption
	case cdkerr.ProblemSourceEarlyValidation:
		caption := "Early validation failed for change set " + s.ChangeSetName
		if len(d.Problems) > 0 {
			return caption + ":\n" + formatProblems(d.Problems)
		}
		return caption
	default:
		caption := "Resource updates failed"
		if len(d.Problems) > 0 {
			return caption + ":\n" + formatProblems(d.Problems)
		}
		return caption + " (" + s.StackStatus + "): " + s.StatusReason
	}
}

// contextIndent indents the lines of a problem's additional context.
const contextIndent = "   "

// formatProblems writes a block for each resource's problems, sorted by location, with blank lines between them.
func formatProblems(problems []cdkerr.ResourceProblem) string {
	sorted := slices.Clone(problems)
	slices.SortStableFunc(sorted, func(a, b cdkerr.ResourceProblem) int { return compareLocale(location(a), location(b)) })

	var order []string
	groups := map[string][]cdkerr.ResourceProblem{}
	for _, p := range sorted {
		loc := location(p)
		if _, ok := groups[loc]; !ok {
			order = append(order, loc)
		}
		groups[loc] = append(groups[loc], p)
	}
	blocks := make([]string, len(order))
	for i, loc := range order {
		blocks[i] = formatBlock(groups[loc])
	}
	return strings.Join(blocks, "\n\n")
}

// formatBlock writes one resource's problems: a header with its location, each message, the source location, and each problem's additional context.
func formatBlock(group []cdkerr.ResourceProblem) string {
	first := group[0]
	lines := []string{strings.TrimSpace(location(first) + "  " + addendum(first.ResourceType, first.LogicalID))}
	for _, p := range group {
		lines = append(lines, sideBySide([]string{"  "}, "", wrapText(120, p.Message))...)
	}
	for _, p := range group {
		if p.SourceTrace != nil && p.SourceTrace.CreationStackTrace != nil {
			lines = append(lines, sideBySide([]string{"Source Location:"}, " ", p.SourceTrace.CreationStackTrace)...)
			break
		}
	}
	for _, p := range group {
		for _, c := range p.AdditionalContext {
			lines = append(lines, "")
			for _, m := range c.Messages {
				lines = append(lines, contextIndent+m)
			}
			if c.Link != "" {
				leader := ""
				if c.LinkLabel != "" {
					leader = c.LinkLabel + ": "
				}
				lines = append(lines, contextIndent+leader+c.Link)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// location returns the construct path of a problem's resource, or else its top-level stack, nested stacks and logical ID, joined by "/".
func location(p cdkerr.ResourceProblem) string {
	if p.SourceTrace != nil && p.SourceTrace.ConstructPath != "" {
		return p.SourceTrace.ConstructPath
	}
	parts := []string{p.TopLevelStackHierarchicalID}
	for _, id := range p.ParentStackLogicalIDs {
		parts = append(parts, "Nested stack "+id)
	}
	if p.LogicalID != "" {
		parts = append(parts, p.LogicalID)
	}
	return strings.Join(parts, "/")
}

// addendum returns the non-empty values in parentheses, separated by spaces, or "" when there are none.
func addendum(values ...string) string {
	values = slices.DeleteFunc(values, func(v string) bool { return v == "" })
	if len(values) == 0 {
		return ""
	}
	return "(" + strings.Join(values, " ") + ")"
}

// sideBySide writes left and right as columns, left padded to its widest line, separated by sep: upstream's sideBySide.
func sideBySide(left []string, sep string, right []string) []string {
	width := 0
	for _, l := range left {
		width = max(width, jsLen(l))
	}
	var out []string
	for i := 0; i < len(left) || i < len(right); i++ {
		l := strings.Repeat(" ", width)
		if i < len(left) {
			l = left[i]
		}
		r := ""
		if i < len(right) {
			r = right[i]
		}
		out = append(out, l+sep+r)
	}
	return out
}

// wrapText breaks text into lines of at most n characters at spaces and line breaks, letting a word longer than a line overflow it: upstream's wrapText.
// Characters are counted in UTF-16 code units, as JavaScript counts them.
func wrapText(n int, text string) []string {
	u := utf16.Encode([]rune(text))
	isBreaker := func(i int) bool { return u[i] == ' ' || u[i] == '\n' }
	var out []string
	for start := 0; start < len(u); {
		end := start + n
		for end > start && end < len(u) && !isBreaker(end) {
			end--
		}
		if end == start {
			// No space in this line: seek forward to the first one, for the smallest overflow.
			end = start + n
			for end < len(u) && !isBreaker(end) {
				end++
			}
		}
		out = append(out, string(utf16.Decode(u[start:min(end, len(u))])))
		start = end + 1
	}
	return out
}

// jsLen returns the length of s as JavaScript counts it, in UTF-16 code units.
func jsLen(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// compareLocale compares a and b in an approximation of the order of JavaScript's localeCompare, ICU's root collation (G.9-D5).
// It compares them first ignoring case, with white space, punctuation and symbols before digits before letters, then with lower case before upper case.
// That matches ICU for the characters construct paths and logical IDs use, without a collation library.
func compareLocale(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	for i := range min(len(ra), len(rb)) {
		if c := cmp.Compare(primaryKey(ra[i]), primaryKey(rb[i])); c != 0 {
			return c
		}
	}
	if c := cmp.Compare(len(ra), len(rb)); c != 0 {
		return c
	}
	for i := range ra {
		if ra[i] != rb[i] {
			// Equal ignoring case, so they differ only in case.
			if unicode.IsLower(ra[i]) {
				return -1
			}
			return 1
		}
	}
	return 0
}

// primaryKey orders characters by class, then case-insensitively within it, with ASCII white space, punctuation and symbols in ICU's order.
func primaryKey(r rune) int64 {
	var class int64
	switch {
	case unicode.IsLetter(r):
		class = 3
	case unicode.IsDigit(r):
		class = 2
	case r < 0x80:
		if i := strings.IndexRune(icuASCIIOrder, r); i >= 0 {
			return int64(i)
		}
	default:
		class = 1
	}
	return class<<32 | int64(unicode.ToLower(r))
}

// icuASCIIOrder is the order of ICU's root collation for ASCII white space, punctuation and symbols, which all come before digits and letters.
const icuASCIIOrder = "\t\n\v\f\r _-,;:!?.'\"()[]{}@*/\\&#%`^+<=>|~$"
