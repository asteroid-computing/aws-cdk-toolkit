// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/differential"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/spec"
	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// The directories, relative to the repository root, of the template pairs the diff cases add to the fixture corpus's stacks: cfndiff's golden cases, and the regressions any difference found and fixed leaves behind (L.4-D4).
const (
	goldenPairs     = "cfndiff/testdata/format"
	regressionPairs = "internal/fixtures/diffpairs"
)

// compareDifferentialCmd compares the toolkit's stack selection and template diff with the published toolkit-lib's on the fixture corpus (L.4, part 1); package differential describes what it compares.
//
// It checks the harness's pins offline first, and refuses to run if they don't match the baseline.
// It installs the harness with `npm ci --ignore-scripts` in a temporary directory, copies the fixture assemblies there, since reading an assembly takes a lock file in it, and runs the same cases through the driver and through internal/tools/diffcheck.
// It keeps the directory when anything differs, the text included, with each side's results and each differing text.
type compareDifferentialCmd struct{}

func (c *compareDifferentialCmd) Run(r *repo) error {
	files := map[string][]byte{}
	for _, name := range []string{differential.PackageJSONFile, differential.LockFile, differential.DriverFile} {
		b, err := differential.Harness.ReadFile("js/" + name)
		if err != nil {
			return err
		}
		files[name] = b
	}
	baseline, err := harnessBaseline(r)
	if err != nil {
		return err
	}
	pins, err := differential.CheckHarness(files[differential.PackageJSONFile], files[differential.LockFile], baseline)
	if err != nil {
		return err
	}
	for _, tool := range []string{"node", "npm"} {
		if _, err := exec.LookPath(tool); err != nil {
			return fmt.Errorf("comparing needs %s, which mise.toml pins; run mise install", tool)
		}
	}

	work, err := os.MkdirTemp("", "walle-differential-")
	if err != nil {
		return err
	}
	js := filepath.Join(work, "js")
	if err := os.MkdirAll(js, 0o755); err != nil {
		return err
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(js, name), b, 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "==> npm ci --ignore-scripts: %s %s\n", differential.ToolkitLib, pins[differential.ToolkitLib])
	if err := runWithoutAWS(js, "npm", "ci", "--ignore-scripts", "--no-audit", "--no-fund"); err != nil {
		return fmt.Errorf("%w (kept %s)", err, work)
	}

	cases, err := differentialCases(r, work)
	if err != nil {
		return fmt.Errorf("%w (kept %s)", err, work)
	}
	casesFile := filepath.Join(work, "cases.json")
	b, err := json.Marshal(cases)
	if err != nil {
		return err
	}
	if err := os.WriteFile(casesFile, b, 0o644); err != nil {
		return err
	}

	fmt.Fprintf(os.Stderr, "==> toolkit-lib on %d cases\n", len(cases))
	driver := exec.Command("node", filepath.Join(js, differential.DriverFile))
	driver.Dir = work
	driver.Env = append(withoutAWS(os.Environ()), "FORCE_COLOR=0", "AWS_REGION=us-east-1", "AWS_ACCESS_KEY_ID=AKIDWALLEDIFFERENTIAL", "AWS_SECRET_ACCESS_KEY=walle-differential", "AWS_EC2_METADATA_DISABLED=true")
	theirs, err := runCases(driver, casesFile, filepath.Join(work, "toolkit-lib.jsonl"))
	if err != nil {
		return fmt.Errorf("the driver: %w (kept %s)", err, work)
	}
	fmt.Fprintf(os.Stderr, "==> diffcheck on %d cases\n", len(cases))
	check := exec.Command("go", "run", "./internal/tools/diffcheck")
	check.Dir = r.root
	ours, err := runCases(check, casesFile, filepath.Join(work, "toolkit.jsonl"))
	if err != nil {
		return fmt.Errorf("diffcheck: %w (kept %s)", err, work)
	}

	report := differential.Compare(cases, ours, theirs, differential.Divergences)
	for i, explained := range report.Explained {
		if len(explained) > 0 {
			d := differential.Divergences[i]
			fmt.Fprintf(os.Stderr, "%s explains %d differences (%s), such as %s\n", d.Decision, len(explained), d.What, explained[0])
		}
	}
	if err := writeTextDiffs(work, report.TextDiffs, ours, theirs); err != nil {
		return err
	}
	for _, f := range report.Failures {
		fmt.Fprintln(os.Stderr, f)
	}
	for _, d := range report.Stale {
		fmt.Fprintf(os.Stderr, "the divergence from %s explains no difference: %s\n", d.Decision, d.What)
	}
	if report.Failed() {
		return fmt.Errorf("%d differences no divergence explains and %d divergences that explain none, of %d cases; the results are in %s", len(report.Failures), len(report.Stale), report.Compared, work)
	}
	if len(report.TextDiffs) > 0 {
		fmt.Fprintf(os.Stderr, "walle: the toolkit and toolkit-lib agree on %d cases, %d by known divergences, and the text of %d diffs differs, which is reported, not failed; each side's text is in %s\n", report.Compared, report.ExplainedCount(), len(report.TextDiffs), filepath.Join(work, "text"))
		return nil
	}
	os.RemoveAll(work)
	fmt.Fprintf(os.Stderr, "walle: the toolkit and toolkit-lib agree on %d cases, %d by known divergences, and write the same text for every diff\n", report.Compared, report.ExplainedCount())
	return nil
}

// differentialCases copies the fixture assemblies into work, lists their stacks with diffcheck, and returns the cases.
func differentialCases(r *repo, work string) ([]differential.Case, error) {
	var names, dirs []string
	for _, corpus := range fixtureCorpora {
		found, err := filepath.Glob(filepath.Join(r.root, filepath.FromSlash(corpus), "*", "cdk.out"))
		if err != nil {
			return nil, err
		}
		for _, dir := range found {
			name := filepath.Base(corpus) + "/" + filepath.Base(filepath.Dir(dir))
			dst := filepath.Join(work, "assemblies", strings.ReplaceAll(name, "/", "-"), "cdk.out")
			if err := os.CopyFS(dst, os.DirFS(dir)); err != nil {
				return nil, err
			}
			names, dirs = append(names, name), append(dirs, dst)
		}
	}
	fmt.Fprintf(os.Stderr, "==> diffcheck inventory of %d fixture assemblies\n", len(dirs))
	out, err := output(r.root, "go", append([]string{"run", "./internal/tools/diffcheck", "inventory"}, dirs...)...)
	if err != nil {
		return nil, err
	}
	var inventory map[string]differential.Assembly
	if err := json.Unmarshal([]byte(out), &inventory); err != nil {
		return nil, fmt.Errorf("diffcheck's inventory: %w", err)
	}
	var cases []differential.Case
	var assemblies []differential.Assembly
	for i, dir := range dirs {
		a := inventory[dir]
		a.Name, a.Dir = names[i], dir
		assemblies = append(assemblies, a)
		cases = append(cases, differential.SelectionCases(a)...)
	}

	var pairs []differential.Pair
	for _, set := range []struct{ prefix, dir string }{{"golden", goldenPairs}, {"pair", regressionPairs}} {
		entries, err := os.ReadDir(filepath.Join(r.root, filepath.FromSlash(set.dir)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			p, err := differential.ReadPair(set.prefix+"/"+e.Name(), filepath.Join(r.root, filepath.FromSlash(set.dir), e.Name()))
			if err != nil {
				return nil, err
			}
			pairs = append(pairs, p)
		}
	}
	empty := filepath.Join(work, "empty.template.json")
	if err := os.WriteFile(empty, []byte(differential.EmptyTemplate), 0o644); err != nil {
		return nil, err
	}
	cases = append(cases, differential.DiffCases(assemblies, empty, pairs)...)
	if dups := differential.Duplicates(cases); len(dups) > 0 {
		return nil, fmt.Errorf("cases with the same name: %v", dups)
	}
	return cases, nil
}

// runCases runs cmd with the cases file as its standard input, keeps its standard output in out, and reads the results from it.
func runCases(cmd *exec.Cmd, casesFile, out string) (map[string]differential.Result, error) {
	in, err := os.Open(casesFile)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	var stdout bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = in, &stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	if err := os.WriteFile(out, stdout.Bytes(), 0o644); err != nil {
		return nil, err
	}
	return differential.ReadResults(&stdout)
}

// withoutAWS returns env without the AWS variables, so that toolkit-lib finds only the dummy credentials and region it is given and never the developer's, and npm sees none.
func withoutAWS(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(e string) bool { return strings.HasPrefix(e, "AWS_") })
}

// runWithoutAWS is run without the AWS variables in the environment the child inherits.
func runWithoutAWS(dir, name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = withoutAWS(os.Environ())
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %v: %w", name, args, err)
	}
	return nil
}

// harnessBaseline returns what the harness is checked against: the pin, and internal/spec's resource table.
func harnessBaseline(r *repo) (differential.Baseline, error) {
	table, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(spec.TablePath)))
	if err != nil {
		return differential.Baseline{}, err
	}
	return differential.Baseline{Repository: upstream.Repository, Commit: upstream.Commit, ToolkitLib: upstream.ToolkitLibVersion, ResourceTable: table}, nil
}

// writeTextDiffs writes each side's text of each case in names to work/text, as <n>.toolkit.txt and <n>.toolkit-lib.txt, with index.txt naming the case of each n, and prints each case's first differing line.
func writeTextDiffs(work string, names []string, ours, theirs map[string]differential.Result) error {
	if len(names) == 0 {
		return nil
	}
	dir := filepath.Join(work, "text")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var index strings.Builder
	for i, name := range names {
		o, t := ours[name].Text, theirs[name].Text
		fmt.Fprintf(&index, "%d\t%s\n", i, name)
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.toolkit.txt", i)), []byte(o), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.toolkit-lib.txt", i)), []byte(t), 0o644); err != nil {
			return err
		}
		line, a, b := firstDifference(o, t)
		fmt.Fprintf(os.Stderr, "%s: the text differs from line %d (%d)\n  toolkit:     %q\n  toolkit-lib: %q\n", name, line, i, a, b)
	}
	return os.WriteFile(filepath.Join(dir, "index.txt"), []byte(index.String()), 0o644)
}

// firstDifference returns the number of the first line two texts differ on, and each text's line there, empty past its end.
func firstDifference(a, b string) (int, string, string) {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; ; i++ {
		var x, y string
		if i < len(la) {
			x = la[i]
		}
		if i < len(lb) {
			y = lb[i]
		}
		if x != y || i >= len(la) || i >= len(lb) {
			return i + 1, x, y
		}
	}
}
