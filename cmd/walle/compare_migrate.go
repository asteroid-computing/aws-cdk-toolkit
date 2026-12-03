// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
)

// migrate runs the migrate step of Toolkit.Deploy on a stack of its own, walle-compare-migrate-<suffix>, as upstream's migrate integration test does: the stack is deployed, holding a standard SSM parameter that the stack retains and the CDK's metadata resource, with an output; the stack is deleted, which leaves the parameter; and Toolkit.Deploy, given a migrate file with the source localfile naming the parameter, imports it into a new stack and deploys the stack's output and metadata resource after, deleting the file.
// The stack ends UPDATE_COMPLETE with both resources and the output, the migration sends CDK_TOOLKIT_I5002, and the file is gone.
// At the end, whatever happened, the stack is deployed again with the parameter's DeletionPolicy Delete and deleted, and the parameter deleted if it is still there.
func (c *compareDeployCmd) migrate(work, suffix string, deploycheck func(...string) (string, error), app func(...string) (appResult, error), want func(string, string, string, ...string) error) (err error) {
	stack := "walle-compare-migrate-" + suffix
	retain, err := writeMigrateAssembly(work, "migrate-retain", stack, "Retain")
	if err != nil {
		return err
	}
	remove, err := writeMigrateAssembly(work, "migrate-delete", stack, "Delete")
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s and its parameter\n", stack)
		// Deploying with the policy Delete first lets deleting the stack delete the parameter; a deployment that fails, as when the parameter is outside the stack, leaves it to delete-parameter, so its result is left unread.
		_, _ = app("deploy-app", remove)
		_, ddErr := deploycheck("destroy", remove, stack)
		_, dpErr := deploycheck("delete-parameter", stack)
		if derr := errors.Join(ddErr, dpErr); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s and its SSM parameter %s failed, so delete them yourself: %v", err, stack, stack, derr)
		}
	}()

	fmt.Fprintf(os.Stderr, "==> toolkit deploys %s, then deletes it, retaining its parameter\n", stack)
	if res, err := app("deploy-app", retain); err != nil || res.Error != "" {
		return errors.Join(err, fmt.Errorf("deploying %s: %s", stack, res.Error))
	}
	if err := want(retain, stack, "CREATE_COMPLETE", "CDKMetadata", "Parameter"); err != nil {
		return err
	}
	if _, err := deploycheck("destroy", retain, stack); err != nil {
		return err
	}
	if err := want(retain, stack, "NOT_FOUND"); err != nil {
		return err
	}

	file := filepath.Join(work, "migrate.json")
	content, err := json.Marshal(map[string]any{"Source": "localfile", "Resources": []any{map[string]any{"ResourceType": "AWS::SSM::Parameter", "LogicalResourceId": "Parameter", "ResourceIdentifier": map[string]string{"Name": stack}}}})
	if err != nil {
		return err
	}
	if err := os.WriteFile(file, content, 0o644); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> toolkit migrates the parameter into a new stack, then deploys it")
	res, err := app("-migrate-file", file, "deploy-app", retain)
	if err != nil {
		return err
	}
	if res.Error != "" {
		return fmt.Errorf("the migration failed: %s", res.Error)
	}
	if !slices.Contains(res.Codes, "CDK_TOOLKIT_I5002") {
		return fmt.Errorf("the deployment sent %q, want CDK_TOOLKIT_I5002 for the migration", res.Codes)
	}
	if err := want(retain, stack, "UPDATE_COMPLETE", "CDKMetadata", "Parameter"); err != nil {
		return err
	}
	if len(res.Stacks) != 1 || res.Stacks[0].Outputs["ParameterName"] != stack {
		return fmt.Errorf("the deployment returned %+v, want the stack with its output ParameterName %s", res.Stacks, stack)
	}
	if _, err := os.Stat(file); !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the migrate file is still there (%v), want it deleted", err)
	}
	return nil
}

// writeMigrateAssembly writes an assembly of stack, holding a standard SSM parameter of the stack's name, with the DeletionPolicy deletion, the CDK's metadata resource and the output ParameterName, to work/name, and returns its directory.
func writeMigrateAssembly(work, name, stack, deletion string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	template, err := json.Marshal(map[string]any{
		"Resources": map[string]any{
			"Parameter":   map[string]any{"Type": "AWS::SSM::Parameter", "DeletionPolicy": deletion, "UpdateReplacePolicy": deletion, "Properties": map[string]any{"Name": stack, "Type": "String", "Value": "migrated"}},
			"CDKMetadata": map[string]any{"Type": "AWS::CDK::Metadata", "Properties": map[string]any{"Analytics": "v2:deflate64:H4sIAAAAAAAA/wMAAAAAAAAAAAA="}},
		},
		"Outputs": map[string]any{"ParameterName": map[string]any{"Value": map[string]any{"Ref": "Parameter"}}},
	}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{stack: map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties":  map[string]string{"templateFile": stack + ".template.json"},
		}},
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, stack+".template.json"), template, 0o644); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
}

// importCheck runs Toolkit.Import on a stack of its own, walle-compare-import-<suffix>, as the CLI's cdk import does with a mapping: a stack, walle-compare-import-src-<suffix>, is deployed holding a standard SSM parameter it retains, and deleted, which leaves the parameter; the stack is deployed holding another parameter, and Toolkit.Import, given a mapping naming the first, imports it into the stack, whose template adds it.
// The stack ends IMPORT_COMPLETE with both parameters, and the result's mapping is the one given.
// At the end, whatever happened, both stacks and both parameters are deleted.
func (c *compareDeployCmd) importCheck(work, suffix string, deploycheck func(...string) (string, error), app func(...string) (appResult, error), want func(string, string, string, ...string) error) (err error) {
	stack, src := "walle-compare-import-"+suffix, "walle-compare-import-src-"+suffix
	held, imported := stack+"-held", stack+"-imported"
	srcDir, err := writeParameterAssembly(work, "import-src", src, map[string][2]string{"Imported": {imported, "Retain"}})
	if err != nil {
		return err
	}
	first, err := writeParameterAssembly(work, "import-first", stack, map[string][2]string{"Held": {held, "Delete"}})
	if err != nil {
		return err
	}
	second, err := writeParameterAssembly(work, "import-second", stack, map[string][2]string{"Held": {held, "Delete"}, "Imported": {imported, "Delete"}})
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting stacks %s and %s and their parameters\n", stack, src)
		_, d1 := deploycheck("destroy", second, stack)
		_, d2 := deploycheck("destroy", srcDir, src)
		_, d3 := deploycheck("delete-parameter", held)
		_, d4 := deploycheck("delete-parameter", imported)
		if derr := errors.Join(d1, d2, d3, d4); derr != nil {
			err = fmt.Errorf("%w; and deleting stacks %s and %s and SSM parameters %s and %s failed, so delete them yourself: %v", err, stack, src, held, imported, derr)
		}
	}()

	fmt.Fprintf(os.Stderr, "==> toolkit deploys %s, then deletes it, retaining its parameter, and deploys %s\n", src, stack)
	if res, err := app("deploy-app", srcDir); err != nil || res.Error != "" {
		return errors.Join(err, fmt.Errorf("deploying %s: %s", src, res.Error))
	}
	if _, err := deploycheck("destroy", srcDir, src); err != nil {
		return err
	}
	if res, err := app("deploy-app", first); err != nil || res.Error != "" {
		return errors.Join(err, fmt.Errorf("deploying %s: %s", stack, res.Error))
	}
	fmt.Fprintln(os.Stderr, "==> toolkit imports the retained parameter into", stack)
	mapping, err := json.Marshal(map[string]map[string]string{"Imported": {"Name": imported}})
	if err != nil {
		return err
	}
	out, err := deploycheck("-mapping", string(mapping), "import-app", second)
	if err != nil {
		return err
	}
	var res struct {
		Mapping map[string]map[string]string `json:"mapping"`
		Error   string                       `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		return fmt.Errorf("deploycheck import-app: %w", err)
	}
	if res.Error != "" || res.Mapping["Imported"]["Name"] != imported {
		return fmt.Errorf("the import returned %+v, want the parameter imported", res)
	}
	return want(second, stack, "IMPORT_COMPLETE", "Held", "Imported")
}

// writeParameterAssembly writes an assembly of stack, holding a standard SSM parameter for each logical ID of params, with its name and DeletionPolicy, to work/name, and returns its directory.
func writeParameterAssembly(work, name, stack string, params map[string][2]string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	resources := map[string]any{}
	for id, p := range params {
		resources[id] = map[string]any{"Type": "AWS::SSM::Parameter", "DeletionPolicy": p[1], "UpdateReplacePolicy": p[1], "Properties": map[string]any{"Name": p[0], "Type": "String", "Value": "imported"}}
	}
	template, err := json.Marshal(map[string]any{"Resources": resources}, json.Deterministic(true))
	if err != nil {
		return "", err
	}
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{stack: map[string]any{
			"type":        "aws:cloudformation:stack",
			"environment": "aws://unknown-account/unknown-region",
			"properties":  map[string]string{"templateFile": stack + ".template.json"},
		}},
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(dir, stack+".template.json"), template, 0o644); err != nil {
		return "", err
	}
	return dir, os.WriteFile(filepath.Join(dir, "manifest.json"), manifest, 0o644)
}
