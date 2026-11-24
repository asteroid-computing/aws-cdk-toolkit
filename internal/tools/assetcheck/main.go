// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command assetcheck runs the toolkit's asset publishing against a real AWS account, one step per invocation, so that `./walle compare assets` and `./walle compare images` can interleave it with the CDK CLI's (H.2-D9, H.3-D10).
//
// Run it from the repository root, with credentials for the account to publish to:
//
//	go run ./internal/tools/assetcheck [-profile name] [-region name] [-v] <command> <args>
//
// The commands are:
//
//   - publish <assembly dir>: build and publish every asset of the assembly's stacks, as the work graph does, with the cross-account rule the environment's toolkit stack gives, and print the assets uploaded and those found published already, as JSON: {"uploaded": ["<asset ID>:<destination ID>", ...], "found": [...]};
//   - is-published <assembly dir>: print whether each asset of the assembly's stacks is published, as JSON: {"<asset ID>:<destination ID>": true, ...};
//   - versions <assembly dir>: print how many versions of each file asset's object its bucket holds, as JSON: {"<asset ID>:<destination ID>": n, ...};
//   - pushed <assembly dir>: print when each container image asset's image was pushed to its repository, or "" when it wasn't, as JSON: {"<asset ID>:<destination ID>": "<RFC 3339 time>", ...};
//   - delete <assembly dir>: delete every version of each file asset's object, and each container image asset's image;
//   - zip <directory> <file>: zip the directory into the file, as the toolkit zips a directory asset;
//   - publish-assets <assembly dir>: publish the assets of the assembly's stacks with the toolkit's PublishAssets action, as cdk publish-assets does, and print the assets it published, as JSON: {"published": ["<asset ID>:<destination ID>", ...]} (H.5-D6).
package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/assets"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/bootstrap"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkit"
)

const usage = "usage: assetcheck [-profile name] [-region name] [-v] <publish|is-published|versions|pushed|delete|publish-assets> <assembly dir> | zip <directory> <file>"

func main() {
	profile := flag.String("profile", "", "AWS profile to use")
	region := flag.String("region", "", "AWS region to use instead of the profile's")
	verbose := flag.Bool("v", false, "show debug messages")
	flag.Parse()
	args := flag.Args()
	if len(args) < 2 || (args[0] == "zip") != (len(args) == 3) {
		fmt.Fprintln(os.Stderr, usage)
		os.Exit(2)
	}
	if err := run(context.Background(), args, *profile, *region, *verbose); err != nil {
		fmt.Fprintln(os.Stderr, "assetcheck:", err)
		os.Exit(1)
	}
}

// item is an asset entry and the stack it belongs to.
type item struct {
	entry assets.Entry
	stack *cloudassembly.Stack
}

func run(ctx context.Context, args []string, profile, region string, verbose bool) error {
	if args[0] == "zip" {
		return assets.ZipDirectory(ctx, args[1], args[2])
	}
	c := console.Default()
	if verbose {
		c.Level = iohost.LevelDebug
	}
	if args[0] == "publish-assets" {
		return publishAssets(ctx, c, args[1], profile, region)
	}
	host := &countingHost{Host: c}
	io := iohelper.New(host, iohost.ActionPublishAssets)
	p, err := awsauth.NewProvider(ctx, io, awsauth.Options{Profile: profile, Region: region})
	if err != nil {
		return err
	}
	registry := bootstrap.NewRegistry("", io)
	access := awsauth.NewAccess(p, io, registry)
	items, err := itemsOf(ctx, args[1], access)
	if err != nil {
		return err
	}
	env := os.Environ()
	pub := assets.New(io, access, assets.Docker{Command: assets.DockerCommand(env), Env: env})
	// allow reads, as the deploy action will, whether a stack's environment lets assets go to another account's bucket, from its toolkit stack, read with the stack's deploy role.
	allow := func(it item) (bool, error) {
		t, err := access.ForStack(ctx, it.stack, awsauth.ForReading)
		if err != nil {
			return false, err
		}
		info, err := registry.For(t.Environment, t.Config).Toolkit(ctx)
		if err != nil {
			return false, err
		}
		return assets.AllowCrossAccount(info), nil
	}

	switch args[0] {
	case "publish":
		out := struct {
			Uploaded []string `json:"uploaded"`
			Found    []string `json:"found"`
		}{Uploaded: []string{}, Found: []string{}}
		for _, it := range items {
			ok, err := allow(it)
			if err != nil {
				return err
			}
			if err := pub.Build(ctx, it.entry); err != nil {
				return err
			}
			before := host.uploadCount()
			if err := pub.Publish(ctx, it.entry, assets.PublishOptions{AllowCrossAccount: ok}); err != nil {
				return err
			}
			id := it.entry.Asset.Identifier().String()
			if host.uploadCount() > before {
				out.Uploaded = append(out.Uploaded, id)
			} else {
				out.Found = append(out.Found, id)
			}
		}
		return printJSON(out)
	case "is-published":
		out := map[string]bool{}
		for _, it := range items {
			ok, err := allow(it)
			if err != nil {
				return err
			}
			if out[it.entry.Asset.Identifier().String()], err = pub.IsPublished(ctx, it.entry, ok); err != nil {
				return err
			}
		}
		return printJSON(out)
	case "pushed":
		out := map[string]string{}
		for _, it := range items {
			if out[it.entry.Asset.Identifier().String()], err = pushed(ctx, access, it.entry, false); err != nil {
				return err
			}
		}
		return printJSON(out)
	case "versions", "delete":
		out := map[string]int{}
		for _, it := range items {
			if _, ok := it.entry.Asset.(*cloudassembly.DockerImageAssetEntry); ok && args[0] == "delete" {
				if _, err := pushed(ctx, access, it.entry, true); err != nil {
					return err
				}
				continue
			}
			n, err := versions(ctx, access, it.entry, args[0] == "delete")
			if err != nil {
				return err
			}
			out[it.entry.Asset.Identifier().String()] = n
		}
		if args[0] == "delete" {
			return nil
		}
		return printJSON(out)
	}
	return errors.New(usage)
}

// itemsOf returns an item for each asset destination of the assembly's stacks, in the work graph's order.
func itemsOf(ctx context.Context, dir string, access *awsauth.Access) ([]item, error) {
	a, err := cloudassembly.Load(dir, cloudassembly.LoadOptions{})
	if err != nil {
		return nil, err
	}
	g, err := workgraph.Build(a.Stacks(), workgraph.BuildOptions{})
	if err != nil {
		return nil, err
	}
	var out []item
	for n := range g.Nodes() {
		pn, ok := n.(*workgraph.AssetPublishNode)
		if !ok {
			continue
		}
		env, err := access.ResolveStackEnvironment(ctx, pn.ParentStack)
		if err != nil {
			return nil, err
		}
		e := assets.Entry{Dir: filepath.Dir(pn.Manifest.File), Asset: pn.Entry, Env: env, StackName: pn.ParentStack.DisplayName, Manifest: pn.Manifest.File}
		out = append(out, item{e, pn.ParentStack})
	}
	return out, nil
}

// versions returns how many versions of e's object its bucket holds, deleting them all, delete markers included, when del is set.
func versions(ctx context.Context, access *awsauth.Access, e assets.Entry, del bool) (int, error) {
	fe, ok := e.Asset.(*cloudassembly.FileAssetEntry)
	if !ok {
		return 0, fmt.Errorf("asset %s isn't a file asset", e.Asset.Label(true))
	}
	d, err := fe.Destination.Resolve(ctx, access.Placeholders(e.Env))
	if err != nil {
		return 0, err
	}
	t, err := access.ForDestination(ctx, e.Env, d.AWSDestination)
	if err != nil {
		return 0, err
	}
	client := s3.NewFromConfig(t.Config, awsauth.S3Options)
	out, err := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(d.BucketName), Prefix: aws.String(d.ObjectKey)})
	if err != nil {
		return 0, err
	}
	var ids []types.ObjectIdentifier
	n := 0
	for _, v := range out.Versions {
		if aws.ToString(v.Key) == d.ObjectKey {
			n++
			ids = append(ids, types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
		}
	}
	for _, m := range out.DeleteMarkers {
		if aws.ToString(m.Key) == d.ObjectKey {
			ids = append(ids, types.ObjectIdentifier{Key: m.Key, VersionId: m.VersionId})
		}
	}
	if del && len(ids) > 0 {
		if _, err := client.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(d.BucketName), Delete: &types.Delete{Objects: ids}, ChecksumAlgorithm: types.ChecksumAlgorithmSha256}); err != nil {
			return 0, err
		}
	}
	return n, nil
}

// pushed returns when e's image was pushed to its repository, in RFC 3339, or "" when the repository hasn't got it, deleting it when del is set.
func pushed(ctx context.Context, access *awsauth.Access, e assets.Entry, del bool) (string, error) {
	ie, ok := e.Asset.(*cloudassembly.DockerImageAssetEntry)
	if !ok {
		return "", fmt.Errorf("asset %s isn't a container image asset", e.Asset.Label(true))
	}
	d, err := ie.Destination.Resolve(ctx, access.Placeholders(e.Env))
	if err != nil {
		return "", err
	}
	dest := d.AWSDestination
	if del {
		// The bootstrap template's image-publishing role may push an image but not delete it, so the base credentials delete it.
		dest = cloudassembly.AWSDestination{Region: dest.Region}
	}
	t, err := access.ForDestination(ctx, e.Env, dest)
	if err != nil {
		return "", err
	}
	client := ecr.NewFromConfig(t.Config)
	ids := []ecrtypes.ImageIdentifier{{ImageTag: aws.String(d.ImageTag)}}
	if del {
		_, err := client.BatchDeleteImage(ctx, &ecr.BatchDeleteImageInput{RepositoryName: aws.String(d.RepositoryName), ImageIds: ids})
		return "", err
	}
	out, err := client.DescribeImages(ctx, &ecr.DescribeImagesInput{RepositoryName: aws.String(d.RepositoryName), ImageIds: ids})
	if _, notFound := errors.AsType[*ecrtypes.ImageNotFoundException](err); notFound {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if len(out.ImageDetails) == 0 || out.ImageDetails[0].ImagePushedAt == nil {
		return "", nil
	}
	return out.ImageDetails[0].ImagePushedAt.Format(time.RFC3339Nano), nil
}

// publishAssets publishes the assets of the assembly in dir with the toolkit's PublishAssets action, sending its messages to host, and prints the assets it published.
func publishAssets(ctx context.Context, host iohost.Host, dir, profile, region string) error {
	tk, err := toolkit.New(toolkit.Options{Host: host, AWS: toolkit.AWSOptions{Profile: profile, Region: region}})
	if err != nil {
		return err
	}
	res, err := tk.PublishAssets(ctx, toolkit.FromAssemblyDirectory(dir, toolkit.AssemblyDirectoryOptions{}), toolkit.PublishAssetsOptions{})
	if err != nil {
		return err
	}
	out := struct {
		Published []string `json:"published"`
	}{Published: []string{}}
	for _, a := range res.Assets {
		out.Published = append(out.Published, a.Identifier().String())
	}
	return printJSON(out)
}

// countingHost counts the upload events it is sent, and passes every message on.
type countingHost struct {
	iohost.Host

	mu      sync.Mutex
	uploads int
}

func (h *countingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if e, ok := iohost.AssetsI5271.Data(msg); ok && e.Type == iohost.AssetEventUpload {
		h.mu.Lock()
		h.uploads++
		h.mu.Unlock()
	}
	return h.Host.Notify(ctx, msg)
}

func (h *countingHost) uploadCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.uploads
}

func printJSON(v any) error {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return err
	}
	fmt.Println(string(b))
	return nil
}
