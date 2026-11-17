// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command diffcheck is the toolkit's side of `./walle compare differential` (L.4): it runs the toolkit's List and cfndiff's FullDiff and Format on the cases toolkit-lib's driver runs, and writes what they report in the driver's form.
//
// Run it from the repository root:
//
//	go run ./internal/tools/diffcheck inventory <assembly dir>... # the stacks the cases are made from
//	go run ./internal/tools/diffcheck < cases.json               # the toolkit's result for each case
//
// inventory prints one JSON object, keyed by assembly directory: each stack, those in nested assemblies included, with its artifact ID, hierarchical ID, display name and template file, or the error loading the assembly.
//
// Without arguments it reads a JSON array of cases on standard input and writes one JSON result per line, in the cases' order, as the driver in cmd/walle/internal/differential/js does; package differential describes both.
//
//   - A selection case lists the assembly with the case's selector and gives the IDs List returns, in order, or the failing error's code, where toolkit-lib gives its error's name.
//   - A diff case diffs two template files with cfndiff.FullDiff and gives the model, normalized, and the text cfndiff.Format writes, without colour, or cfndiff.FormatSecurity with the case's security option.
//
// Both sides accept an assembly whose manifest still lists missing context, as actioncheck does, and the driver does with failOnMissingContext off.
// An error without a code, which toolkit-lib's errors all have, is named "(no code)".
package main

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func main() {
	var err error
	if len(os.Args) > 1 && os.Args[1] == "inventory" {
		err = inventory(os.Args[2:], os.Stdout)
	} else if len(os.Args) == 1 {
		err = run(context.Background(), os.Stdin, os.Stdout)
	} else {
		fmt.Fprintln(os.Stderr, "usage: diffcheck inventory <assembly dir>... | diffcheck < cases.json")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "diffcheck:", err)
		os.Exit(1)
	}
}

// assembly is what inventory prints for one assembly directory.
type assembly struct {
	Stacks []stack `json:"stacks"`
	Error  string  `json:"error,omitzero"`
}

type stack struct {
	ID             string `json:"id"`
	HierarchicalID string `json:"hierarchicalId"`
	DisplayName    string `json:"displayName"`
	TemplateFile   string `json:"templateFile"`
}

func inventory(dirs []string, w io.Writer) error {
	out := map[string]assembly{}
	for _, dir := range dirs {
		a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
		if err != nil {
			out[dir] = assembly{Stacks: []stack{}, Error: err.Error()}
			continue
		}
		stacks := []stack{}
		for _, s := range a.StacksRecursively() {
			stacks = append(stacks, stack{ID: s.ID, HierarchicalID: s.HierarchicalID(), DisplayName: s.DisplayName, TemplateFile: filepath.Join(s.Assembly.Dir, s.TemplateFile)})
		}
		out[dir] = assembly{Stacks: stacks}
	}
	b, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// testCase is a case, as package differential writes it.
type testCase struct {
	Name   string      `json:"name"`
	Select *selectCase `json:"select"`
	Diff   *diffCase   `json:"diff"`
}

type selectCase struct {
	Assembly string   `json:"assembly"`
	Strategy string   `json:"strategy"`
	Patterns []string `json:"patterns"`
	Expand   string   `json:"expand"`
}

type diffCase struct {
	Old          string            `json:"old"`
	New          string            `json:"new"`
	Import       bool              `json:"import"`
	Security     bool              `json:"security"`
	Paths        map[string]string `json:"paths"`
	ContextLines int               `json:"contextLines"`
}

// result is what the toolkit reports for a case.
// Stacks is set, perhaps empty, for a selection that succeeds, Model and Text for a diff, and Error, with Message, for a case that fails.
type result struct {
	Name    string   `json:"name"`
	Stacks  []string `json:"stacks,omitzero"`
	Error   string   `json:"error,omitzero"`
	Message string   `json:"message,omitzero"`
	Model   *model   `json:"model,omitzero"`
	Text    string   `json:"text,omitzero"`
}

func run(ctx context.Context, r io.Reader, w io.Writer) error {
	var cases []testCase
	if err := json.UnmarshalRead(r, &cases); err != nil {
		return fmt.Errorf("reading the cases: %w", err)
	}
	bw := bufio.NewWriter(w)
	for _, c := range cases {
		var res result
		switch {
		case c.Select != nil:
			res = selectStacks(ctx, *c.Select)
		case c.Diff != nil:
			res = diff(*c.Diff)
		default:
			return fmt.Errorf("case %q is neither a selection nor a diff", c.Name)
		}
		res.Name = c.Name
		b, err := json.Marshal(res, json.Deterministic(true))
		if err != nil {
			return err
		}
		bw.Write(append(b, '\n'))
	}
	return bw.Flush()
}

// uncoded is the error name given for an error without a code, which toolkit-lib's errors all have.
const uncoded = "(no code)"

func selectStacks(ctx context.Context, c selectCase) result {
	tk, err := toolkit.New(toolkit.Options{Host: &toolkittest.Recorder{}})
	if err != nil {
		return failed(err)
	}
	src := toolkit.FromAssemblyDirectory(c.Assembly, toolkit.AssemblyDirectoryOptions{AllowMissingContext: true})
	sel := cloudassembly.Selector{Strategy: cloudassembly.Strategy(c.Strategy), Patterns: c.Patterns, Expand: cloudassembly.Expand(c.Expand)}
	details, err := tk.List(ctx, src, toolkit.ListOptions{Stacks: sel})
	if err != nil {
		return failed(err)
	}
	ids := []string{}
	for _, d := range details {
		ids = append(ids, d.ID)
	}
	return result{Stacks: ids}
}

// failed returns the result of a case that fails with err: its code, as toolkit-lib's error's name is its code, and its message.
func failed(err error) result {
	name := uncoded
	if e, ok := errors.AsType[*cdkerr.Error](err); ok && e.Code != "" {
		name = e.Code
	}
	return result{Error: name, Message: err.Error()}
}

func diff(c diffCase) result {
	old, err := cfntemplate.ReadTemplateFile(c.Old)
	if err != nil {
		return failed(err)
	}
	new, err := cfntemplate.ReadTemplateFile(c.New)
	if err != nil {
		return failed(err)
	}
	d := cfndiff.FullDiff(old, new, cfndiff.Options{Import: c.Import})
	write := cfndiff.Format
	if c.Security {
		write = cfndiff.FormatSecurity
	}
	var text strings.Builder
	if err := write(&text, d, cfndiff.FormatOptions{Paths: c.Paths, ContextLines: c.ContextLines}); err != nil {
		text.WriteString("--- error: " + err.Error() + "\n")
	}
	return result{Model: normalize(d), Text: text.String()}
}
