// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package assets

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests run real S3 clients against the AWS fake, with its STS model for the destinations' roles (Epic H's EH-4).
// Most port upstream's cdk-assets-lib tests: files.test.ts, zipping.test.ts, assetpublishing.test.ts, progress.test.ts and the file half of placeholders.test.ts.

const (
	account = "11111"
	region  = "us-north-50"
	role    = "arn:aws:iam::11111:role/file-publishing"
)

// testEnv is a publisher against the fake, for the stack environment 11111/us-north-50, with a manifest directory to put assets in.
type testEnv struct {
	f   *awsfake.Server
	rec *toolkittest.Recorder
	p   *Publisher
	dir string
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	f := awsfake.New(t)
	f.RegisterUser(account, "AKIDEXAMPLE", "")
	f.RegisterRole(account, role)
	cfg := f.ConfigFor(region)
	rec := &toolkittest.Recorder{}
	io := iohelper.New(rec, iohost.ActionDeploy)
	prov, err := awsauth.NewProvider(t.Context(), io, awsauth.Options{Config: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{f: f, rec: rec, p: New(io, awsauth.NewAccess(prov, io, nil), Docker{Command: "docker"}), dir: t.TempDir()}
}

// file writes content to name in the manifest directory.
func (e *testEnv) file(t *testing.T, name, content string) {
	t.Helper()
	p := filepath.Join(e.dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// dest is upstream's DEFAULT_DESTINATION, with a role the fake knows.
func dest() cloudassembly.FileDestination {
	return cloudassembly.FileDestination{AWSDestination: cloudassembly.AWSDestination{Region: region, AssumeRoleARN: role}, BucketName: "some_bucket", ObjectKey: "some_key"}
}

// fileEntry returns the entry of asset id, with destination theDestination, publishing src to d.
func (e *testEnv) entry(id string, src cloudassembly.FileSource, d cloudassembly.FileDestination) Entry {
	return Entry{
		Dir:      e.dir,
		Asset:    &cloudassembly.FileAssetEntry{ID: cloudassembly.AssetDestinationID{AssetID: id, DestinationID: "theDestination"}, Source: src, Destination: d},
		Env:      cloudassembly.MakeEnvironment(account, region),
		Manifest: "manifest",
	}
}

// simple is upstream's /simple/cdk.out: some_file, with FILE_CONTENTS, to some_bucket/some_key.
func (e *testEnv) simple(t *testing.T) Entry {
	t.Helper()
	e.file(t, "some_file", "FILE_CONTENTS")
	return e.entry("theAsset", cloudassembly.FileSource{Path: "some_file"}, dest())
}

// s3OK answers the bucket checks of a bucket the publisher owns, with no default encryption and no objects.
func (e *testEnv) s3OK() {
	e.f.On("GetBucketLocation", "<LocationConstraint/>")
	e.f.OnError("GetBucketEncryption", http.StatusNotFound, awsfake.S3Error("ServerSideEncryptionConfigurationNotFoundError", "none"))
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response())
	e.f.On("PutObject", "")
}

func (e *testEnv) publish(t *testing.T, en Entry, opts PublishOptions) {
	t.Helper()
	if err := e.p.Publish(t.Context(), en, opts); err != nil {
		t.Fatal(err)
	}
}

// messages returns the asset messages sent, CDK_ASSETS_*, leaving out the AWS calls' traces and the like.
func (e *testEnv) messages() []iohost.Message {
	var out []iohost.Message
	for _, m := range e.rec.Messages() {
		if strings.HasPrefix(m.Code, "CDK_ASSETS_") {
			out = append(out, m)
		}
	}
	return out
}

// texts returns the text of every asset message sent.
func (e *testEnv) texts() []string {
	var out []string
	for _, m := range e.messages() {
		out = append(out, m.Text)
	}
	return out
}

func (e *testEnv) wantText(t *testing.T, want string) {
	t.Helper()
	if !slices.Contains(e.texts(), want) {
		t.Errorf("no message %q in %q", want, e.texts())
	}
}

func wantPublishError(t *testing.T, err error, substring string) {
	t.Helper()
	e, ok := err.(*cdkerr.Error)
	if !ok || e.Kind != cdkerr.KindToolkit || e.Code != "AssetPublishFailed" || !strings.Contains(e.Error(), substring) {
		t.Errorf("error = %v, want an AssetPublishFailed error containing %q", err, substring)
	}
}

// cancelled returns a context that is done already.
func cancelled(t *testing.T) context.Context {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	return ctx
}
