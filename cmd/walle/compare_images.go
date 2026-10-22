// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle/internal/upstream"
)

// compareImagesCmd checks the toolkit's container image publishing against a real account, beside the CLI's: H.3's interoperability check (H.3-D10); "Image-asset stack deploys" is compare deploy's step (K.7).
//
// It writes an assembly with one stack, walle-compare-images-<random>, which is never deployed, holding one container image asset built from a Dockerfile, FROM scratch with one file copied in, published to the default bootstrap's container assets repository with its image publishing role.
// The toolkit publishes the image, and the CLI's cdk publish-assets must then find it published and push nothing, so that the image's push time in ECR is unchanged.
// Then the image changes, and the CLI publishes it; the toolkit must find it published, and publishing it must push nothing.
//
// The images it pushed are deleted from the repository at the end, whatever happened; the local images both tools built and tagged are left for docker image prune.
// It needs docker, or the CLI CDK_DOCKER names, running.
type compareImagesCmd struct {
	Profile string `help:"AWS profile to use; empty means the default credentials, which may come from instance metadata."`
	Region  string `help:"AWS region to use; empty means AWS_REGION or AWS_DEFAULT_REGION, one of which must then be set."`
}

func (c *compareImagesCmd) Run(r *repo) (err error) {
	cdk, err := pinnedCDK(r)
	if err != nil {
		return err
	}
	region, env, err := awsEnv(c.Profile, c.Region)
	if err != nil {
		return err
	}
	work, err := os.MkdirTemp("", "walle-compare-images-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	suffix := make([]byte, 4)
	rand.Read(suffix)
	run := hex.EncodeToString(suffix)
	stack := "walle-compare-images-" + run

	assetcheck := func(args ...string) (string, error) {
		flags := []string{"run", "./internal/tools/assetcheck", "-region", region}
		if c.Profile != "" {
			flags = append(flags, "-profile", c.Profile)
		}
		cmd := exec.Command("go", append(flags, args...)...)
		cmd.Dir = r.root
		cmd.Env = append(os.Environ(), env...)
		cmd.Stderr = os.Stderr
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("assetcheck %v: %w", args, err)
		}
		return string(out), nil
	}
	cli := func(dir string, args ...string) error {
		fmt.Fprintf(os.Stderr, "==> cdk %s %v\n", upstream.CLIVersion, args)
		return runEnv(work, env, cdk, append(args, "--app", dir, "--no-notices")...)
	}

	first, err := writeImageAssembly(work, "first", stack, run, "first")
	if err != nil {
		return err
	}
	second, err := writeImageAssembly(work, "second", stack, run, "second")
	if err != nil {
		return err
	}
	defer func() {
		fmt.Fprintf(os.Stderr, "==> deleting the test images\n")
		for _, dir := range []string{first, second} {
			if _, derr := assetcheck("delete", dir); derr != nil {
				err = fmt.Errorf("%w; and deleting the images of %s failed, so delete them yourself: %v", err, dir, derr)
			}
		}
	}()

	// The toolkit publishes; the CLI finds the image published and pushes nothing.
	if err := wantPublished(assetcheck, first, 1, 0); err != nil {
		return err
	}
	before, err := assetcheck("pushed", first)
	if err != nil {
		return err
	}
	if err := cli(first, "publish-assets", stack, "--unstable=publish-assets"); err != nil {
		return fmt.Errorf("the CLI's publishing of the image the toolkit published failed: %w", err)
	}
	after, err := assetcheck("pushed", first)
	if err != nil {
		return err
	}
	if before != after {
		return fmt.Errorf("the CLI pushed the image the toolkit published: pushed at %s, then %s", strings.TrimSpace(before), strings.TrimSpace(after))
	}

	// The CLI publishes the changed image; the toolkit finds it published and pushes nothing.
	if err := cli(second, "publish-assets", stack, "--unstable=publish-assets"); err != nil {
		return err
	}
	out, err := assetcheck("is-published", second)
	if err != nil {
		return err
	}
	var published map[string]bool
	if err := json.Unmarshal([]byte(out), &published); err != nil {
		return fmt.Errorf("assetcheck is-published: %w", err)
	}
	for id, ok := range published {
		if !ok {
			return fmt.Errorf("the toolkit doesn't find image %s, which the CLI published, published", id)
		}
	}
	return wantPublished(assetcheck, second, 0, 1)
}

// writeImageAssembly writes, in the directory name under work, an assembly with one environment-agnostic stack, named stack, whose container image asset is built from a Dockerfile copying in a file holding run and version, published with the default bootstrap's image publishing role and container assets repository, and returns the directory.
// The asset is keyed by the SHA-256 of the Dockerfile and the file, so that each run, and each version, has an image of its own.
func writeImageAssembly(work, name, stack, run, version string) (string, error) {
	dir := filepath.Join(work, name)
	image := filepath.Join(dir, "asset.image")
	if err := os.MkdirAll(image, 0o755); err != nil {
		return "", err
	}
	const dockerfile = "FROM scratch\nCOPY marker /marker\n"
	marker := run + " " + version + "\n"
	for file, content := range map[string]string{"Dockerfile": dockerfile, "marker": marker} {
		if err := os.WriteFile(filepath.Join(image, file), []byte(content), 0o644); err != nil {
			return "", err
		}
	}
	sum := sha256.Sum256([]byte(dockerfile + "\x00" + marker))
	id := hex.EncodeToString(sum[:])

	const qualifier = "hnb659fds"
	role := func(name string) string {
		return "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-" + qualifier + "-" + name + "-${AWS::AccountId}-${AWS::Region}"
	}
	assetsFile := stack + ".assets.json"
	manifest, err := json.Marshal(map[string]any{
		"version": "54.0.0",
		"dockerImages": map[string]any{
			id: map[string]any{
				"displayName": "Image",
				"source":      map[string]any{"directory": "asset.image"},
				"destinations": map[string]any{"current_account-current_region": map[string]any{
					"repositoryName": "cdk-" + qualifier + "-container-assets-${AWS::AccountId}-${AWS::Region}",
					"imageTag":       id,
					"assumeRoleArn":  role("image-publishing-role"),
				}},
			},
		},
	})
	if err != nil {
		return "", err
	}
	template, err := json.Marshal(map[string]any{"Resources": map[string]any{"Nothing": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle"}}})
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
					"templateFile":                      stack + ".template.json",
					"assumeRoleArn":                     role("deploy-role"),
					"cloudFormationExecutionRoleArn":    role("cfn-exec-role"),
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
	for file, content := range map[string][]byte{assetsFile: manifest, stack + ".template.json": template, "manifest.json": assembly} {
		if err := os.WriteFile(filepath.Join(dir, file), content, 0o644); err != nil {
			return "", err
		}
	}
	return dir, nil
}
