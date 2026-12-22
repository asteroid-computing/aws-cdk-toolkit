// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// validateFile fails when a's source says how to treat symbolic links but isn't zipped: upstream's validateFileManifestEntry.
func validateFile(a *cloudassembly.FileAssetEntry) error {
	if a.Source.Symlinks != "" && a.Source.Packaging != cloudassembly.FileAssetPackagingZipDirectory {
		return textError(fmt.Sprintf("File manifest entry %s: symlinks can only be specified if packaging is set to ZIP_DIRECTORY", a.ID))
	}
	return nil
}

// resolveFile returns a's destination with its placeholders resolved with e's environment, as upstream's replaceAwsPlaceholders does (H.1-D3).
func (p *Publisher) resolveFile(ctx context.Context, e Entry, a *cloudassembly.FileAssetEntry) (cloudassembly.FileDestination, string, error) {
	dest, err := a.Destination.Resolve(ctx, p.access.Placeholders(e.Env))
	if err != nil {
		return dest, "", err
	}
	return dest, "s3://" + dest.BucketName + "/" + dest.ObjectKey, nil
}

// connect returns the client for dest, through its role, in its region or else e's: upstream's s3Client for the destination's client options.
func (p *Publisher) connect(ctx context.Context, e Entry, dest cloudassembly.FileDestination) (*s3.Client, awsauth.Target, error) {
	t, err := p.access.ForDestination(ctx, e.Env, dest.AWSDestination)
	if err != nil {
		return nil, t, err
	}
	return s3.NewFromConfig(t.Config, awsauth.S3Options), t, nil
}

// fileIsPublished is the file handler's isPublished.
func (p *Publisher) fileIsPublished(ctx context.Context, e Entry, a *cloudassembly.FileAssetEntry, allowCrossAccount bool) (bool, error) {
	if err := validateFile(a); err != nil {
		return false, err
	}
	dest, url, err := p.resolveFile(ctx, e, a)
	if err != nil {
		return false, err
	}
	found, err := p.checkFile(ctx, e, dest, url, allowCrossAccount)
	if err == nil {
		return found, nil
	}
	if _, ok := errors.AsType[notifyError](err); ok {
		return false, err
	}
	if nerr := p.event(ctx, e, iohost.AssetEventDebug, errorText(err)); nerr != nil {
		return false, nerr
	}
	return notPublishedAfter(err)
}

// checkFile is the part of isPublished upstream's catch covers: reaching the destination and listing its key.
func (p *Publisher) checkFile(ctx context.Context, e Entry, dest cloudassembly.FileDestination, url string, allowCrossAccount bool) (bool, error) {
	client, t, err := p.connect(ctx, e, dest)
	if err != nil {
		return false, err
	}
	if err := p.notify(ctx, e, iohost.AssetEventCheck, "Check "+url); err != nil {
		return false, err
	}
	ok, err := p.ownedForSkipping(ctx, client, t, dest, allowCrossAccount)
	if err != nil || !ok {
		return false, err
	}
	exists, err := objectExists(ctx, client, dest.BucketName, dest.ObjectKey)
	if err != nil || !exists {
		return false, err
	}
	return true, p.notify(ctx, e, iohost.AssetEventFound, "Found "+url)
}

// notPublishedAfter returns what IsPublished reports when checking failed with err, after its debug message: not published, as upstream's catch reports every failure, unless err is the context's.
//
// A cancelled or expired context is returned as the error, which errors.Is finds, so that a cancelled pruning stops rather than reporting as unpublished what it never checked (H.2-D9, #63, G.10); upstream has no cancellation, and its catch counts every failure as not published.
func notPublishedAfter(err error) (bool, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false, err
	}
	return false, nil
}

// ownedForSkipping reports whether IsPublished may go on to report the object found: always when allowCrossAccount is true, as upstream's check, and otherwise only when Publish's cached ownership check finds the bucket the publishing credentials' own.
//
// When cross-account publishing is forbidden, anything but the caller's own bucket is not published, so that Publish runs and refuses the bucket with upstream's error, which fixes an upstream defect (H.2-D5, #63): upstream's isPublished doesn't check the bucket's owner, so an object already in another account's bucket counts as published, its publish is pruned, and the stack is deployed from it.
func (p *Publisher) ownedForSkipping(ctx context.Context, client *s3.Client, t awsauth.Target, dest cloudassembly.FileDestination, allowCrossAccount bool) (bool, error) {
	if allowCrossAccount {
		return true, nil
	}
	account, err := p.account(ctx, t, dest)
	if err != nil {
		return false, err
	}
	owner, err := p.bucketOwnership(ctx, client, dest.BucketName, account)
	return owner == ownershipMine, err
}

// notify sends an event about e, wrapping a failure to send it so that it fails the action rather than the asset.
func (p *Publisher) notify(ctx context.Context, e Entry, t iohost.AssetEventType, text string) error {
	if err := p.event(ctx, e, t, text); err != nil {
		return notifyError{err}
	}
	return nil
}

// publishFile is the file handler's publish.
func (p *Publisher) publishFile(ctx context.Context, e Entry, a *cloudassembly.FileAssetEntry, opts PublishOptions) error {
	if err := validateFile(a); err != nil {
		return err
	}
	dest, url, err := p.resolveFile(ctx, e, a)
	if err != nil {
		return err
	}
	client, t, err := p.connect(ctx, e, dest)
	if err != nil {
		return err
	}
	if err := p.notify(ctx, e, iohost.AssetEventCheck, "Check "+url); err != nil {
		return err
	}

	// The account is looked up only when an error message or a forbidden cross-account publish needs it, as upstream's thunk is.
	account := func() (string, error) { return p.account(ctx, t, dest) }
	expected := ""
	if !opts.AllowCrossAccount {
		if expected, err = account(); err != nil {
			return err
		}
	}
	owner, err := p.bucketOwnership(ctx, client, dest.BucketName, expected)
	if err != nil {
		return err
	}
	switch owner {
	case ownershipDoesNotExist:
		acc, err := account()
		if err != nil {
			return err
		}
		return textError(fmt.Sprintf("No bucket named '%s'. Is account %s bootstrapped?", dest.BucketName, acc))
	case ownershipNoAccess:
		return textError(fmt.Sprintf("Bucket named '%s' exists, but we dont have access to it.", dest.BucketName))
	case ownershipSomeoneElses:
		if !opts.AllowCrossAccount {
			acc, err := account()
			if err != nil {
				return err
			}
			return textError(unexpectedOwner(dest.BucketName, acc))
		}
	}

	if !opts.Force {
		exists, err := objectExists(ctx, client, dest.BucketName, dest.ObjectKey)
		if err != nil {
			return err
		}
		if exists {
			return p.notify(ctx, e, iohost.AssetEventFound, "Found "+url)
		}
	}

	enc, err := p.bucketEncryption(ctx, client, dest.BucketName)
	if err != nil {
		return err
	}
	switch enc.kind {
	case encryptionDoesNotExist:
		acc, err := account()
		if err != nil {
			return err
		}
		if err := p.notify(ctx, e, iohost.AssetEventDebug, fmt.Sprintf("No bucket named '%s'. Is account %s bootstrapped?", dest.BucketName, acc)); err != nil {
			return err
		}
	case encryptionAccessDenied:
		if err := p.notify(ctx, e, iohost.AssetEventDebug, fmt.Sprintf(`Could not read encryption settings of bucket '%s': uploading with default settings ("cdk bootstrap" to version 9 if your organization's policies prevent a successful upload or to get rid of this message).`, dest.BucketName)); err != nil {
			return err
		}
	}

	// Upstream stops here when aborted; a done context is this port's abort.
	if err := ctx.Err(); err != nil {
		return err
	}
	pkg, err := p.packageOnce(ctx, e, a)
	if err != nil {
		return err
	}
	if err := p.notify(ctx, e, iohost.AssetEventUpload, "Upload "+url); err != nil {
		return err
	}
	return upload(ctx, client, uploadInput{bucket: dest.BucketName, key: dest.ObjectKey, path: pkg.path, contentType: pkg.contentType, encryption: enc})
}

// account returns the account of t's credentials, the destination's: upstream's discoverTargetAccount, cached per destination's access, as upstream's SDK caches it.
func (p *Publisher) account(ctx context.Context, t awsauth.Target, dest cloudassembly.FileDestination) (string, error) {
	key := strings.Join([]string{t.Environment.Account, t.Environment.Region, dest.AssumeRoleARN, dest.AssumeRoleExternalID}, "|")
	return p.accounts.get(key, func() (string, error) {
		a, err := p.access.Provider().CurrentAccount(ctx, t.Config)
		return a.ID, err
	})
}

// textError is an error with upstream's text, which can start with a capital and end with a full stop, as upstream's errors do.
type textError string

func (e textError) Error() string { return string(e) }

// unexpectedOwner is upstream's error for a bucket that has moved to another account, word for word, its indentation included.
func unexpectedOwner(bucket, account string) string {
	return `❗❗ UNEXPECTED BUCKET OWNER DETECTED ❗❗

              We've detected that the S3 bucket ` + bucket + ` was
              originally created in account ` + account + ` as part of the CloudFormation stack CDKToolkit,
              but now resides in a different AWS account. To prevent cross-account asset bucket access of your
              deployments, CDK will stop now.

              If this situation is intentional and you own the AWS account that the bucket has moved to, remove the
              resource named StagingBucket from the template of CloudFormation stack CDKToolkit and try again.

              If this situation is not intentional, we strongly recommend auditing your account to make sure all
              resources are configured the way you expect them [1]. For questions or concerns, please contact
              AWS Support [2].

              [1] https://repost.aws/knowledge-center/potential-account-compromise

              [2] https://aws.amazon.com/support`
}

// packaged is a file ready to upload: upstream's PackagedFileAsset.
type packaged struct {
	path        string
	contentType string
}

// packageOnce packages a's source for publishing e, once for the action whatever its destinations: the packaging is cached on the manifest's directory and the asset ID, concurrent publishes of the asset wait for one packaging, and a failed one isn't remembered, so the next publish tries again.
//
// This fixes an upstream defect (H.2-D4, #63): upstream's handler is per destination, and each destination's publish packages the asset itself, so an asset with two destinations is zipped twice, concurrently, racing to rename into one .cache file, and its command runs twice.
func (p *Publisher) packageOnce(ctx context.Context, e Entry, a *cloudassembly.FileAssetEntry) (packaged, error) {
	return p.packages.get(e.Dir+"\x00"+a.ID.AssetID, func() (packaged, error) {
		// An empty executable counts, as an empty array is true in JavaScript, and fails to run.
		if a.Source.Executable != nil {
			return p.packageExternal(ctx, e, a.Source.Executable)
		}
		return p.packageFile(ctx, e, a)
	})
}

// packageFile packages a path source: a directory to zip into the manifest directory's .cache, reused when it is there, or a file to upload as it is, with the content type its name gives.
func (p *Publisher) packageFile(ctx context.Context, e Entry, a *cloudassembly.FileAssetEntry) (packaged, error) {
	src := a.Source
	if src.Path == "" {
		b, err := json.Marshal(src)
		if err != nil {
			return packaged{}, err
		}
		return packaged{}, fmt.Errorf("'path' is expected in the File asset source, got: %s", b)
	}
	full := src.Path
	if !filepath.IsAbs(full) {
		full = filepath.Join(e.Dir, full)
	}
	full = filepath.Clean(full)
	if src.Packaging != cloudassembly.FileAssetPackagingZipDirectory {
		return packaged{path: full, contentType: contentType(full)}, nil
	}

	cacheRoot := filepath.Join(e.Dir, ".cache")
	if err := os.MkdirAll(cacheRoot, 0o777); err != nil {
		return packaged{}, err
	}
	zipped := filepath.Join(cacheRoot, a.ID.AssetID+".zip")
	pkg := packaged{path: zipped, contentType: "application/zip"}
	exists, err := pathExists(zipped)
	if err != nil {
		return packaged{}, err
	}
	if exists {
		return pkg, p.notify(ctx, e, iohost.AssetEventCached, "From cache "+zipped)
	}
	if err := p.notify(ctx, e, iohost.AssetEventBuild, "Zip "+full+" -> "+zipped); err != nil {
		return packaged{}, err
	}
	debug := func(m string) error { return p.notify(ctx, e, iohost.AssetEventDebug, m) }
	return pkg, zipDirectory(ctx, full, zipped, zipOptions{debug: debug, rejectExternalSymlinks: src.Symlinks == cloudassembly.FileAssetSymlinksFollowInternalRejectExternal})
}

// pathExists reports whether path exists, failing on any error but its absence, as upstream's does.
func pathExists(path string) (bool, error) {
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// packageExternal runs an executable source, whose standard output, trimmed, is the path of the zip file to upload, as upstream's externalPackageFile does.
// The command runs in the process's directory, as upstream passes none; its command line is sent as a message, as upstream's is, and each line of its output too (Epic H's EH-2), where upstream discards it.
func (p *Publisher) packageExternal(ctx context.Context, e Entry, argv []string) (packaged, error) {
	// Upstream interpolates the array, which JavaScript joins with commas.
	if err := p.notify(ctx, e, iohost.AssetEventBuild, "Building asset source using command: '"+strings.Join(argv, ",")+"'"); err != nil {
		return packaged{}, err
	}
	if err := p.notify(ctx, e, iohost.AssetEventShellOpen, renderForDisplay(argv)); err != nil {
		return packaged{}, err
	}
	out, err := run(ctx, argv, func(stderr bool, line string) error {
		t := iohost.AssetEventShellStdout
		if stderr {
			t = iohost.AssetEventShellStderr
		}
		return p.notify(ctx, e, t, line)
	})
	if err != nil {
		return packaged{}, err
	}
	return packaged{path: strings.TrimSpace(out), contentType: "application/zip"}, nil
}
