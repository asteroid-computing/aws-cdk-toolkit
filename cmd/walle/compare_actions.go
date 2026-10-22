// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareActionsCmd compares what the CDK CLI and the toolkit report for every assembly in the fixture corpus (Epic K's EK-3).
//
// The CLI's `ls --long --show-dependencies --json` prints the stacks toolkit-lib's list returns, without their metadata; the toolkit's List must return the same.
// The CLI's `synth --exclusively --json <stack>` prints a stack's template as toolkit-lib's synth reports it, and `synth --exclusively <stack>` prints it as YAML; the toolkit's Synth must report the same, byte for byte, both ways.
// Besides the fixtures, it checks an assembly whose template holds a corpus of values that are awkward to write as YAML (F.2-D3).
// Given an assembly directory as its app, the CLI synthesizes nothing and needs no credentials.
//
// Both check the assembly's validation report and the stacks' annotations as they synthesize: the two must pass or fail alike, by default, with the CLI's --strict, and with its --ignore-errors.
//
// The CLI's `flags --unstable=flags --all` prints a table of the flags toolkit-lib's flags returns, with their recommended, user and effective values; the toolkit's Flags must give the same rows (M.6-D5).
// The CLI sorts the rows, so they are compared as a multiset, and the order Flags returns them in is left to its tests.
//
// Each fixture is copied to a temporary directory first, because the CLI can leave a lock file behind in the assembly's directory.
type compareActionsCmd struct{}

// fixtureCorpora are the directories, relative to the repository root, whose subdirectories hold the fixture assemblies, each in cdk.out.
var fixtureCorpora = []string{"internal/fixtures/testdata", "internal/fixtures/synth"}

// yamlCorpus is the template, relative to the repository root, of awkward values whose YAML is compared; its stack is named Corpus.
const yamlCorpus = "internal/cfntemplate/testdata/yaml-corpus.template.json"

// actionCheck is what internal/tools/actioncheck prints for one assembly.
type actionCheck struct {
	List      jsontext.Value `json:"list"`
	ListError string         `json:"listError"`
	Stacks    []struct {
		ID                string `json:"id"`
		Template          string `json:"template"`
		YAMLTemplate      string `json:"yamlTemplate"`
		Error             string `json:"error"`
		StrictError       string `json:"strictError"`
		IgnoreErrorsError string `json:"ignoreErrorsError"`
	} `json:"stacks"`
	Flags      []flagRow `json:"flags"`
	FlagsError string    `json:"flagsError"`
}

// flagRow is a feature flag as a row of the CLI's flags table, with the module named by the row above it.
type flagRow struct {
	Module      string `json:"module"`
	Name        string `json:"name"`
	Recommended string `json:"recommended"`
	User        string `json:"user"`
	Effective   string `json:"effective"`
}

func (c *compareActionsCmd) Run(r *repo) error {
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-")
	if err != nil {
		return err
	}
	var names, copies []string
	for _, corpus := range fixtureCorpora {
		found, err := filepath.Glob(filepath.Join(r.root, filepath.FromSlash(corpus), "*", "cdk.out"))
		if err != nil {
			return err
		}
		for _, dir := range found {
			name := filepath.Base(corpus) + "/" + filepath.Base(filepath.Dir(dir))
			dst := filepath.Join(work, strings.ReplaceAll(name, "/", "-"), "cdk.out")
			if err := os.CopyFS(dst, os.DirFS(dir)); err != nil {
				return err
			}
			names, copies = append(names, name), append(copies, dst)
		}
	}
	corpus, err := writeYAMLCorpus(r, work)
	if err != nil {
		return err
	}
	names, copies = append(names, "cfntemplate/yaml-corpus"), append(copies, corpus)

	fmt.Fprintf(os.Stderr, "==> actioncheck on %d fixture assemblies\n", len(copies))
	cmd := exec.Command("go", append([]string{"run", "./internal/tools/actioncheck"}, copies...)...)
	cmd.Dir = r.root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("actioncheck: %w (kept %s)", err, work)
	}
	var ours map[string]actionCheck
	if err := json.Unmarshal(out, &ours); err != nil {
		return fmt.Errorf("actioncheck's output: %w (kept %s)", err, work)
	}

	fmt.Fprintf(os.Stderr, "==> cdk %s flags, ls and synth\n", upstream.CLIVersion)
	var diffs []string
	compared, comparedYAML, failing, comparedFlags := 0, 0, 0, 0
	for i, name := range names {
		app := copies[i]
		got := ours[app]
		d, n := compareFlags(work, cdk, name, app, got)
		diffs, comparedFlags = append(diffs, d...), comparedFlags+n

		theirs, stderr, err := cdkOutput(work, cdk, "ls", "--long", "--show-dependencies", "--json", "--no-notices", "--app", app)
		switch {
		case err != nil && got.ListError != "":
			fmt.Fprintf(os.Stderr, "%s: both fail to list\n", name)
			continue
		case err != nil:
			diffs = append(diffs, fmt.Sprintf("%s: the CLI fails to list (%v), the toolkit doesn't:\n%s", name, err, stderr))
			continue
		case got.ListError != "":
			diffs = append(diffs, fmt.Sprintf("%s: the toolkit fails to list, the CLI doesn't: %s", name, got.ListError))
			continue
		}
		if d, err := jsonDiff(theirs, got.List); err != nil || d != "" {
			diffs = append(diffs, fmt.Sprintf("%s: the lists differ%v\n  CLI:     %s\n  toolkit: %s", name, errSuffix(err), strings.TrimSpace(theirs), got.List))
		}

		for _, s := range got.Stacks {
			template, stderr, err := cdkOutput(work, cdk, "synth", "--exclusively", "--json", "--no-notices", "--app", app, s.ID)
			switch {
			case err != nil && s.Error != "":
				failing++
				fmt.Fprintf(os.Stderr, "%s: both fail to synthesize %s (CLI: %s; toolkit: %s)\n", name, s.ID, lastLine(stderr), s.Error)
			case err != nil:
				diffs = append(diffs, fmt.Sprintf("%s: the CLI fails to synthesize %s, the toolkit doesn't: %s", name, s.ID, lastLine(stderr)))
			case s.Error != "":
				diffs = append(diffs, fmt.Sprintf("%s: the toolkit fails to synthesize %s, the CLI doesn't: %s", name, s.ID, s.Error))
			case strings.TrimRight(template, "\n") != s.Template:
				diffs = append(diffs, fmt.Sprintf("%s: the templates of %s differ\n  CLI:\n%s\n  toolkit:\n%s", name, s.ID, template, s.Template))
			default:
				compared++
			}
			if s.Error == "" {
				// the CLI prints a newline after the YAML, which ends with one of its own
				yaml, stderr, err := cdkOutput(work, cdk, "synth", "--exclusively", "--no-notices", "--app", app, s.ID)
				switch {
				case err != nil:
					diffs = append(diffs, fmt.Sprintf("%s: the CLI fails to synthesize %s as YAML: %s", name, s.ID, lastLine(stderr)))
				case yaml != s.YAMLTemplate+"\n":
					diffs = append(diffs, fmt.Sprintf("%s: the YAML templates of %s differ\n  CLI:\n%s\n  toolkit:\n%s", name, s.ID, yaml, s.YAMLTemplate))
				default:
					comparedYAML++
				}
			}
			for flag, ours := range map[string]string{"--strict": s.StrictError, "--ignore-errors": s.IgnoreErrorsError} {
				_, stderr, err := cdkOutput(work, cdk, "synth", "--exclusively", "--quiet", "--no-notices", flag, "--app", app, s.ID)
				if (err != nil) != (ours != "") {
					diffs = append(diffs, fmt.Sprintf("%s: with %s, synthesizing %s fails in one but not the other\n  CLI:     %v %s\n  toolkit: %s", name, flag, s.ID, err, lastLine(stderr), ours))
				}
			}
		}
	}
	if len(diffs) > 0 {
		for _, d := range diffs {
			fmt.Fprintln(os.Stderr, d)
		}
		return fmt.Errorf("%d differences between the CLI and the toolkit; the fixture copies are in %s", len(diffs), work)
	}
	os.RemoveAll(work)
	fmt.Fprintf(os.Stderr, "walle: the CLI and the toolkit list the same stacks for %d fixtures, synthesize the same %d templates, and the same %d as YAML, both fail on %d stacks, agree with --strict and --ignore-errors, and report the same %d feature flags\n", len(names), compared, comparedYAML, failing, comparedFlags)
	return nil
}

// compareFlags compares the feature flags the toolkit's Flags returns for one assembly with the table the CLI's `flags --unstable=flags --all` prints.
// It returns a description of each difference, and the number of flags that agree.
//
// The rows are compared as a multiset, because the CLI sorts them; an assembly without a feature flag report gives no rows on either side.
func compareFlags(work, cdk, name, app string, got actionCheck) ([]string, int) {
	stdout, stderr, err := cdkOutput(work, cdk, "flags", "--unstable=flags", "--all", "--no-notices", "--app", app)
	switch {
	case err != nil && got.FlagsError != "":
		fmt.Fprintf(os.Stderr, "%s: both fail to report feature flags (CLI: %s; toolkit: %s)\n", name, lastLine(stderr), got.FlagsError)
		return nil, 0
	case err != nil:
		return []string{fmt.Sprintf("%s: the CLI fails to report feature flags, the toolkit doesn't: %s", name, lastLine(stderr))}, 0
	case got.FlagsError != "":
		return []string{fmt.Sprintf("%s: the toolkit fails to report feature flags, the CLI doesn't: %s", name, got.FlagsError)}, 0
	}
	theirs, err := parseFlagsTable(stdout + stderr)
	if err != nil {
		return []string{fmt.Sprintf("%s: reading the CLI's feature flags table: %v", name, err)}, 0
	}
	onlyCLI, onlyToolkit := flagRowsDiff(theirs, got.Flags)
	if len(onlyCLI) > 0 || len(onlyToolkit) > 0 {
		return []string{fmt.Sprintf("%s: the feature flags differ\n  only the CLI's:     %v\n  only the toolkit's: %v", name, onlyCLI, onlyToolkit)}, 0
	}
	return nil, len(theirs)
}

// ansiEscape matches the ANSI escape sequences the CLI colours its output with when it thinks it can.
var ansiEscape = regexp.MustCompile("\x1b\\[[0-9;]*m")

// parseFlagsTable reads the rows of the flags table in the CLI's output: each row between "│" borders, after the header, under the "Module:" row above it.
// Output without a table, as for an assembly without a feature flag report, gives no rows.
func parseFlagsTable(out string) ([]flagRow, error) {
	var rows []flagRow
	module := ""
	for line := range strings.Lines(ansiEscape.ReplaceAllString(out, "")) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "│") {
			continue
		}
		cells := strings.Split(line, "│")
		if len(cells) != 6 {
			return nil, fmt.Errorf("a row without four cells: %s", line)
		}
		c := cells[1:5]
		for i := range c {
			c[i] = strings.TrimSpace(c[i])
		}
		if c[0] == "Feature Flag" && c[1] == "Recommended" {
			continue
		}
		if m, ok := strings.CutPrefix(c[0], "Module: "); ok && c[1] == "" && c[2] == "" && c[3] == "" {
			module = m
			continue
		}
		rows = append(rows, flagRow{Module: module, Name: c[0], Recommended: c[1], User: c[2], Effective: c[3]})
	}
	return rows, nil
}

// flagRowsDiff returns the rows only the CLI has and those only the toolkit has, counting repeats, with the toolkit's cells trimmed as the table trims them.
func flagRowsDiff(theirs, ours []flagRow) (onlyCLI, onlyToolkit []flagRow) {
	count := map[flagRow]int{}
	for _, r := range theirs {
		count[r]++
	}
	for _, r := range ours {
		r = flagRow{Module: strings.TrimSpace(r.Module), Name: strings.TrimSpace(r.Name), Recommended: strings.TrimSpace(r.Recommended), User: strings.TrimSpace(r.User), Effective: strings.TrimSpace(r.Effective)}
		if count[r] > 0 {
			count[r]--
		} else {
			onlyToolkit = append(onlyToolkit, r)
		}
	}
	for _, r := range theirs {
		if count[r] > 0 {
			count[r]--
			onlyCLI = append(onlyCLI, r)
		}
	}
	return onlyCLI, onlyToolkit
}

// writeYAMLCorpus writes an assembly in work whose one stack, Corpus, has the yamlCorpus template, and returns its directory.
func writeYAMLCorpus(r *repo, work string) (string, error) {
	template, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(yamlCorpus)))
	if err != nil {
		return "", err
	}
	dir := filepath.Join(work, "cfntemplate-yaml-corpus", "cdk.out")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	manifest := `{"version": "54.0.0", "artifacts": {"Corpus": {"type": "aws:cloudformation:stack", "environment": "aws://unknown-account/unknown-region", "properties": {"templateFile": "Corpus.template.json"}}}}`
	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(manifest), 0o644); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "Corpus.template.json"), template, 0o644)
}

// cdkOutput runs the CLI in dir, with its telemetry off, and returns its standard output and standard error.
func cdkOutput(dir, cdk string, args ...string) (string, string, error) {
	cmd := exec.Command(cdk, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CDK_DISABLE_CLI_TELEMETRY=true")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

// jsonDiff returns a non-empty string when a and b are different JSON values; object member order doesn't matter, array order does.
func jsonDiff(a string, b jsontext.Value) (string, error) {
	ca, err := canonical(jsontext.Value(a))
	if err != nil {
		return "", err
	}
	cb, err := canonical(b)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(ca, cb) {
		return "differ", nil
	}
	return "", nil
}

func errSuffix(err error) string {
	if err == nil {
		return ""
	}
	return " (" + err.Error() + ")"
}

// lastLine returns the last non-empty line of s, which is where the CLI puts its error.
func lastLine(s string) string {
	lines := slices.DeleteFunc(strings.Split(s, "\n"), func(l string) bool { return strings.TrimSpace(l) == "" })
	if len(lines) == 0 {
		return "no output"
	}
	return lines[len(lines)-1]
}
