package main

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

	fmt.Fprintf(os.Stderr, "==> cdk %s ls and synth\n", upstream.CLIVersion)
	var diffs []string
	compared, comparedYAML, failing := 0, 0, 0
	for i, name := range names {
		app := copies[i]
		got := ours[app]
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
	fmt.Fprintf(os.Stderr, "walle: the CLI and the toolkit list the same stacks for %d fixtures, synthesize the same %d templates, and the same %d as YAML, both fail on %d stacks, and agree with --strict and --ignore-errors\n", len(names), compared, comparedYAML, failing)
	return nil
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

// cdkOutput runs the CLI in dir and returns its standard output and standard error.
func cdkOutput(dir, cdk string, args ...string) (string, string, error) {
	cmd := exec.Command(cdk, args...)
	cmd.Dir = dir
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
