// Command actioncheck runs the toolkit's List and Synth actions on cloud assemblies, and prints what they report in the form the CDK CLI prints it, for `./walle compare actions` to compare with the CLI (Epic K's EK-3).
//
// Run it from the repository root:
//
//	go run ./internal/tools/actioncheck <assembly dir>...
//
// It prints one JSON object, keyed by assembly directory.
// Each entry holds:
//
//   - list: what List returns, as `cdk ls --long --show-dependencies --json` prints it, or listError when List fails;
//   - stacks: for each stack List returns, its hierarchical ID and the template Synth reports when it selects that stack alone, as `cdk synth --exclusively --json <stack>` prints it and as `cdk synth --exclusively <stack>` prints it in YAML, or the error when Synth fails;
//     and whether Synth fails with AssemblyFailureAt set to warn and to none, as the CLI's --strict and --ignore-errors set it.
//
// Nothing is written to the assembly directories but the toolkit's lock files, which it removes again.
//
// `actioncheck lock` is the toolkit's side of `./walle compare interop` instead, which catches the toolkit and the CLI holding a lock on one directory; see [lockCheck].
package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "lock" {
		if err := lockCheck(context.Background(), os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "actioncheck lock:", err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: actioncheck <assembly dir>...")
		os.Exit(2)
	}
	out := map[string]result{}
	for _, dir := range os.Args[1:] {
		r, err := check(context.Background(), dir)
		if err != nil {
			fmt.Fprintln(os.Stderr, "actioncheck:", err)
			os.Exit(1)
		}
		out[dir] = r
	}
	b, err := json.Marshal(out, json.Deterministic(true))
	if err != nil {
		fmt.Fprintln(os.Stderr, "actioncheck:", err)
		os.Exit(1)
	}
	os.Stdout.Write(append(b, '\n'))
}

type result struct {
	List      []listed `json:"list,omitzero"`
	ListError string   `json:"listError,omitzero"`
	Stacks    []stack  `json:"stacks,omitzero"`
}

// listed is a stack as `cdk ls --long --show-dependencies` prints it: StackDetails without its metadata.
type listed struct {
	ID           string       `json:"id"`
	Name         string       `json:"name"`
	Environment  environment  `json:"environment"`
	Dependencies []dependency `json:"dependencies"`
}

type environment struct {
	Account string `json:"account"`
	Region  string `json:"region"`
	Name    string `json:"name"`
}

type dependency struct {
	ID           string       `json:"id"`
	Dependencies []dependency `json:"dependencies"`
}

type stack struct {
	ID           string `json:"id"`
	Template     string `json:"template,omitzero"`
	YAMLTemplate string `json:"yamlTemplate,omitzero"`
	Error        string `json:"error,omitzero"`

	// StrictError and IgnoreErrorsError are Synth's errors with AssemblyFailureAt warn and none, or empty when it succeeds.
	StrictError       string `json:"strictError,omitzero"`
	IgnoreErrorsError string `json:"ignoreErrorsError,omitzero"`
}

func check(ctx context.Context, dir string) (result, error) {
	tk, err := toolkit.New(toolkit.Options{Host: &toolkittest.Recorder{}})
	if err != nil {
		return result{}, err
	}
	// The CLI reads an assembly directory given as its app without checking for missing context, unlike toolkit-lib's fromAssemblyDirectory.
	src := toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{AllowMissingContext: true})
	details, err := tk.List(ctx, src, toolkit.ListOptions{})
	if err != nil {
		return result{ListError: err.Error()}, nil
	}
	var r result
	for _, d := range details {
		r.List = append(r.List, listed{
			ID:           d.ID,
			Name:         d.Name,
			Environment:  environment{Account: d.Environment.Account, Region: d.Environment.Region, Name: d.Environment.Name},
			Dependencies: dependencies(d.Dependencies),
		})
	}

	// List doesn't return hierarchical IDs, so they come from the assembly itself, in the same order.
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		return result{}, err
	}
	for _, s := range a.StacksRecursively() {
		st := synthOne(ctx, src, s.HierarchicalID(), toolkit.SeverityError)
		st.StrictError = synthOne(ctx, src, s.HierarchicalID(), toolkit.SeverityWarning).Error
		st.IgnoreErrorsError = synthOne(ctx, src, s.HierarchicalID(), toolkit.SeverityNone).Error
		r.Stacks = append(r.Stacks, st)
	}
	return r, nil
}

// synthOne synthesizes src selecting the one stack id names, and returns the template Synth reports.
func synthOne(ctx context.Context, src toolkit.Source, id string, failAt toolkit.MinimumSeverity) stack {
	rec := &toolkittest.Recorder{}
	tk, err := toolkit.New(toolkit.Options{Host: rec, AssemblyFailureAt: failAt})
	if err != nil {
		return stack{ID: id, Error: err.Error()}
	}
	sel := cloudassembly.Selector{Strategy: cloudassembly.StrategyPatternMustMatchSingle, Patterns: []string{id}}
	a, err := tk.Synth(ctx, src, toolkit.SynthOptions{Stacks: sel})
	if err != nil {
		return stack{ID: id, Error: err.Error()}
	}
	defer a.Close()
	for _, m := range rec.Messages() {
		if data, ok := iohost.ToolkitI1901.Data(m); ok {
			return stack{ID: id, Template: data.Stack.StringifiedJSON, YAMLTemplate: data.Stack.StringifiedYAML}
		}
	}
	return stack{ID: id, Error: "Synth sent no CDK_TOOLKIT_I1901"}
}

func dependencies(ds []iohost.StackDependency) []dependency {
	out := []dependency{}
	for _, d := range ds {
		out = append(out, dependency{ID: d.ID, Dependencies: dependencies(d.Dependencies)})
	}
	return out
}
