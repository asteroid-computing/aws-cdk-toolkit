// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// deployAssets runs the steps of the deploy action's asset publishing (K.3-D13, K.7), on stacks of their own, named with suffix, which it deletes at the end, whatever happened, with the objects and images it published; the region must be bootstrapped.
//
//   - Lambda code assets deploy: Toolkit.Deploy deploys walle-compare-lambda-<suffix>, compare assets' stack, whose custom resource fails unless the toolkit's zip of its code kept run.sh's mode; then re-deploy performs no asset uploads: a second deployment publishes nothing, and each object still has one version.
//   - The default synthesizer's fixture stacks: the fixture corpus's two-empty-stacks, as walle-compare-default1-<suffix> and walle-compare-default2-<suffix>, two at once, each deployed from its template asset, which the toolkit publishes unless an earlier run, or the CLI, did.
//   - Nested stacks: walle-compare-nested-<suffix>, written as the default synthesizer writes an environment-agnostic stack with a nested stack, both templates assets keyed by the run, so that the toolkit publishes both before CloudFormation reads them.
//   - A large template: walle-compare-large-<suffix>, whose template, with no template asset, is too large to pass directly, so that the toolkit uploads it to the staging bucket, under cdk/, where it stays, as the CLI's do.
//   - An image-asset stack deploys: walle-compare-image-<suffix>, compare images' stack, when docker, or the CLI CDK_DOCKER names, is on the PATH; otherwise the step is skipped, saying so.
//
// The stacks hold a function, its role, which has no permissions, a custom resource, a nested stack and wait condition handles, which cost nothing at rest.
func (c *compareDeployCmd) deployAssets(r *repo, work, suffix string, deploycheck, assetcheck func(...string) (string, error), ok func(...string) (appResult, error), want func(string, string, string, ...string) error) (err error) {
	// cleanup deletes the stack through its assembly in dir, and, with objects, the objects and images of the assembly's assets.
	cleanup := func(dir, stack string, objects bool) {
		fmt.Fprintf(os.Stderr, "==> deleting stack %s\n", stack)
		if _, derr := deploycheck("destroy", dir, stack); derr != nil {
			err = fmt.Errorf("%w; and deleting stack %s failed, so delete it yourself: %v", err, stack, derr)
		}
		if objects {
			if _, derr := assetcheck("delete", dir); derr != nil {
				err = fmt.Errorf("%w; and deleting the assets of %s failed, so delete them yourself: %v", err, dir, derr)
			}
		}
	}
	published := func(res appResult) bool {
		return slices.Contains(res.Codes, "CDK_TOOLKIT_I5220")
	}

	fmt.Fprintln(os.Stderr, "==> Lambda code assets deploy")
	lambda := "walle-compare-lambda-" + suffix
	// The stack's name, not the shorter suffix, makes the run, so that the data file is over 22 bytes, which the existence check would count as missing.
	lambdaDir, err := writeAssetsAssembly(work, "deploy-lambda", lambda, lambda, "deploy")
	if err != nil {
		return err
	}
	defer cleanup(lambdaDir, lambda, true)
	res, err := ok("deploy-app", lambdaDir)
	if err != nil {
		return err
	}
	if !published(res) {
		return fmt.Errorf("deploying %s gave %+v, want its assets published", lambda, res)
	}
	if err := want(lambdaDir, lambda, "CREATE_COMPLETE", "Check", "Handler", "HandlerRole"); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "==> re-deploy performs no asset uploads")
	if res, err = ok("deploy-app", lambdaDir); err != nil {
		return err
	}
	if published(res) {
		return fmt.Errorf("redeploying %s gave %+v, want nothing published", lambda, res)
	}
	if err := wantVersions(assetcheck, lambdaDir); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> the default synthesizer's fixture stacks, two at once")
	defaults := []string{"walle-compare-default1-" + suffix, "walle-compare-default2-" + suffix}
	defaultDir, err := writeFixtureAssembly(r, work, "deploy-default", "two-empty-stacks", map[string]string{"Stack1": defaults[0], "Stack2": defaults[1]})
	if err != nil {
		return err
	}
	for _, s := range defaults {
		defer cleanup(defaultDir, s, false)
	}
	if _, err := ok("-concurrency", "2", "deploy-app", defaultDir); err != nil {
		return err
	}
	for _, s := range defaults {
		if err := want(defaultDir, s, "CREATE_COMPLETE"); err != nil {
			return err
		}
	}

	fmt.Fprintln(os.Stderr, "==> nested stacks")
	nested := "walle-compare-nested-" + suffix
	nestedDir, err := writeNestedAssembly(work, "deploy-nested", nested, suffix)
	if err != nil {
		return err
	}
	defer cleanup(nestedDir, nested, true)
	if res, err = ok("deploy-app", nestedDir); err != nil {
		return err
	}
	if !published(res) {
		return fmt.Errorf("deploying %s gave %+v, want its templates published", nested, res)
	}
	if err := want(nestedDir, nested, "CREATE_COMPLETE", "Nested"); err != nil {
		return err
	}

	fmt.Fprintln(os.Stderr, "==> a template too large to pass directly")
	large := "walle-compare-large-" + suffix
	resources := map[string]any{}
	var names []string
	for i := range 40 {
		name := fmt.Sprintf("Handle%02d", i)
		names = append(names, name)
		resources[name] = map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle", "Metadata": map[string]any{"Padding": strings.Repeat("x", 1500)}}
	}
	largeDir, err := writeDeployTemplate(work, "deploy-large", large, resources)
	if err != nil {
		return err
	}
	defer cleanup(largeDir, large, false)
	if _, err := ok("deploy-app", largeDir); err != nil {
		return err
	}
	if err := want(largeDir, large, "CREATE_COMPLETE", names...); err != nil {
		return err
	}

	docker := os.Getenv("CDK_DOCKER")
	if docker == "" {
		docker = "docker"
	}
	if _, lerr := exec.LookPath(docker); lerr != nil {
		fmt.Fprintf(os.Stderr, "walle: %s isn't on the PATH, so the image-asset stack's step is skipped\n", docker)
		return nil
	}
	// A CLI on the PATH builds nothing without a daemon to talk to, which docker info asks for.
	if ierr := exec.Command(docker, "info").Run(); ierr != nil {
		fmt.Fprintf(os.Stderr, "walle: %s info failed, so no daemon answers and the image-asset stack's step is skipped: %v\n", docker, ierr)
		return nil
	}
	fmt.Fprintln(os.Stderr, "==> an image-asset stack deploys")
	img := "walle-compare-image-" + suffix
	imageDir, err := writeImageAssembly(work, "deploy-image", img, suffix, "deploy")
	if err != nil {
		return err
	}
	defer cleanup(imageDir, img, true)
	if res, err = ok("deploy-app", imageDir); err != nil {
		return err
	}
	if !published(res) {
		return fmt.Errorf("deploying %s gave %+v, want its image published", img, res)
	}
	return want(imageDir, img, "CREATE_COMPLETE", "Nothing")
}

// writeFixtureAssembly writes, in the directory name under work, the fixture corpus's upstream fixture with its stacks named as names gives them, by artifact ID, and returns the directory.
func writeFixtureAssembly(r *repo, work, name, fixture string, names map[string]string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.CopyFS(dir, os.DirFS(filepath.Join(r.root, "internal", "fixtures", "testdata", fixture, "cdk.out"))); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "manifest.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var manifest map[string]any
	if err := json.Unmarshal(data, &manifest); err != nil {
		return "", err
	}
	artifacts, _ := manifest["artifacts"].(map[string]any)
	for id, stack := range names {
		a, _ := artifacts[id].(map[string]any)
		props, _ := a["properties"].(map[string]any)
		if props == nil {
			return "", fmt.Errorf("%s has no stack %s", path, id)
		}
		props["stackName"] = stack
	}
	if data, err = json.Marshal(manifest); err != nil {
		return "", err
	}
	return dir, os.WriteFile(path, data, 0o644)
}

// writeNestedAssembly writes, in the directory name under work, an assembly with one environment-agnostic stack, named stack, holding a nested stack, Nested, whose template holds a wait condition handle, as aws-cdk-lib's default synthesizer writes them: both templates are file assets in the default bootstrap's staging bucket, published with its file publishing role, the stack deployed from its template's URL and the nested stack from its own; and returns the directory.
// The assets are keyed by the SHA-256 of their content and run, so that each run has objects of its own.
func writeNestedAssembly(work, name, stack, run string) (string, error) {
	dir := filepath.Join(work, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	hash := func(b []byte) string {
		s := sha256.Sum256(append(b, run...))
		return hex.EncodeToString(s[:])
	}
	const qualifier = "hnb659fds"
	bucket := "cdk-" + qualifier + "-assets-${AWS::AccountId}-${AWS::Region}"
	role := func(name string) string {
		return "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-" + qualifier + "-" + name + "-${AWS::AccountId}-${AWS::Region}"
	}

	nestedTemplate, err := json.Marshal(map[string]any{"Resources": map[string]any{"Handle": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"}}})
	if err != nil {
		return "", err
	}
	nestedID := hash(nestedTemplate)
	template, err := json.Marshal(map[string]any{"Resources": map[string]any{"Nested": map[string]any{
		"Type":       "AWS::CloudFormation::Stack",
		"Properties": map[string]any{"TemplateURL": map[string]any{"Fn::Sub": "https://s3.${AWS::Region}.${AWS::URLSuffix}/" + bucket + "/" + nestedID + ".json"}},
	}}})
	if err != nil {
		return "", err
	}
	templateID := hash(template)

	nestedFile, templateFile, assetsFile := stack+"Nested.nested.template.json", stack+".template.json", stack+".assets.json"
	file := func(displayName, path, id string) map[string]any {
		return map[string]any{
			"displayName": displayName,
			"source":      map[string]any{"path": path, "packaging": "file"},
			"destinations": map[string]any{"current_account-current_region": map[string]any{
				"bucketName":    bucket,
				"objectKey":     id + ".json",
				"assumeRoleArn": role("file-publishing-role"),
			}},
		}
	}
	manifest, err := json.Marshal(map[string]any{"version": "54.0.0", "files": map[string]any{
		nestedID:   file("Nested Template", nestedFile, nestedID),
		templateID: file(stack+" Template", templateFile, templateID),
	}})
	if err != nil {
		return "", err
	}
	versionParameter := "/cdk-bootstrap/" + qualifier + "/version"
	assembly, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"artifacts": map[string]any{
			stack + ".assets": map[string]any{
				"type":        "cdk:asset-manifest",
				"environment": "aws://unknown-account/unknown-region",
				"properties":  map[string]any{"file": assetsFile, "requiresBootstrapStackVersion": 6, "bootstrapStackVersionSsmParameter": versionParameter},
			},
			stack: map[string]any{
				"type":        "aws:cloudformation:stack",
				"environment": "aws://unknown-account/unknown-region",
				"properties": map[string]any{
					"templateFile":                      templateFile,
					"assumeRoleArn":                     role("deploy-role"),
					"cloudFormationExecutionRoleArn":    role("cfn-exec-role"),
					"stackTemplateAssetObjectUrl":       "s3://" + bucket + "/" + templateID + ".json",
					"requiresBootstrapStackVersion":     6,
					"bootstrapStackVersionSsmParameter": versionParameter,
				},
				"dependencies": []string{stack + ".assets"},
			},
		},
	})
	if err != nil {
		return "", err
	}
	for f, content := range map[string][]byte{nestedFile: nestedTemplate, templateFile: template, assetsFile: manifest, "manifest.json": assembly} {
		if err := os.WriteFile(filepath.Join(dir, f), content, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}
