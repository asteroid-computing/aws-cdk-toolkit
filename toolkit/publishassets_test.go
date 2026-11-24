// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's actions/publish-assets.test.ts, against the AWS fake's STS, CloudFormation and S3 rather than mocks of Deployments, so that an asset is published when its object is in the bucket, then tests of H.5's decisions (H.5-D6).

// publishEnv is newDestroyEnv's toolkit and models, with the file-publishing roles of the environments the fixtures resolve to, the bootstrap version parameter at 23, and a staging bucket the publisher owns, with no default encryption and no objects.
type publishEnv struct {
	*destroyEnv
}

func newPublishEnv(t *testing.T) *publishEnv {
	t.Helper()
	e := &publishEnv{destroyEnv: newDestroyEnv(t)}
	e.withStaging()
	e.f.On("GetParameter", `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"23"}}`)
	return e
}

// withStaging adds the file-publishing roles of the environments the fixtures resolve to, and the deploy roles of two of them, and a staging bucket the publisher owns, with no default encryption and no objects.
func (e *destroyEnv) withStaging() {
	e.f.RegisterRole("11111", "arn:aws:iam::11111:role/cdk-hnb659fds-file-publishing-role-11111-eu-west-3")
	for _, region := range []string{"us-east-1", "us-east-2"} {
		for _, role := range []string{"deploy-role", "file-publishing-role"} {
			e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-"+role+"-123456789012-"+region, "11111")
		}
	}
	e.f.On("GetBucketLocation", "<LocationConstraint/>")
	e.f.OnError("GetBucketEncryption", http.StatusNotFound, awsfake.S3Error("ServerSideEncryptionConfigurationNotFoundError", "none"))
	e.f.On("ListObjectsV2", awsfake.ListObjectsV2Response())
	e.f.On("PutObject", "")
}

// published makes every object the publisher looks for present, as ListObjectsV2 lists the key it is given as its prefix.
func (e *destroyEnv) published() {
	e.f.On("ListObjectsV2")
	size := int64(100)
	e.f.Handle("ListObjectsV2", func(c awsfake.Call) awsfake.Response {
		return awsfake.Response{Status: http.StatusOK, Body: awsfake.ListObjectsV2Response(awsfake.S3Object{Key: c.Params.Get("prefix"), Size: &size})}
	})
}

// publish publishes the assets of src in a synctest bubble.
func (e *publishEnv) publish(t *testing.T, src func(t *testing.T) Source, opts PublishAssetsOptions) (*PublishAssetsResult, error) {
	t.Helper()
	var res *PublishAssetsResult
	var err error
	synctest.Test(t, func(t *testing.T) {
		res, err = e.tk.PublishAssets(t.Context(), src(t), opts)
	})
	return res, err
}

// uploaded returns the object keys PutObject was called for, sorted.
func (e *destroyEnv) uploaded() []string {
	var out []string
	for _, c := range e.f.CallsTo("PutObject") {
		out = append(out, c.Params.Get("Key"))
	}
	slices.Sort(out)
	return out
}

// ids returns the identifiers of the entries, as "<asset ID>:<destination ID>".
func ids(entries []cloudassembly.AssetEntry) []string {
	var out []string
	for _, a := range entries {
		out = append(out, a.Identifier().String())
	}
	return out
}

// wantResultMessage fails unless CDK_TOOLKIT_I9402 was sent once, at result level.
func wantResultMessage(t *testing.T, rec *toolkittest.Recorder) {
	t.Helper()
	m := oneMessage(t, rec, iohost.ToolkitI9402.ID)
	if m.Level != iohost.LevelResult || !strings.Contains(m.Text, "Assets published successfully") {
		t.Errorf("I9402 = %+v, want \"Assets published successfully\" at result level", m)
	}
}

const (
	stack1Code     = "282b08e098be248e5f225b8abf945177517791ba7fce85c257904c6305d7f304"
	stack1Template = "28a406a51a66f9f35f9d46f5fae1219317cb4673b13cbb4577159abd4b98e229"
)

func TestPublishAssetsUpstream(t *testing.T) {
	t.Run("publishes assets for a single stack", func(t *testing.T) {
		e := newPublishEnv(t)
		res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := ids(res.Assets), []string{stack1Code + ":current_account-current_region-f43b737b", stack1Template + ":current_account-current_region-064a3fa4"}; !slices.Equal(got, want) {
			t.Errorf("assets = %q, want %q", got, want)
		}
		if got, want := e.uploaded(), []string{stack1Code + ".zip", stack1Template + ".json"}; !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want %q", got, want)
		}
		wantResultMessage(t, e.rec)
	})
	t.Run("publishes assets for multiple stacks", func(t *testing.T) {
		e := newPublishEnv(t)
		res, err := e.publish(t, fixture("two-different-stacks"), PublishAssetsOptions{Stacks: all()})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Assets) != 2 || len(e.uploaded()) != 2 {
			t.Errorf("assets = %q, uploaded %q; want both stacks' templates", ids(res.Assets), e.uploaded())
		}
		wantResultMessage(t, e.rec)
	})
	t.Run("returns result when no stacks are selected", func(t *testing.T) {
		e := newPublishEnv(t)
		res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{Stacks: patterns("NonExistentStack")})
		if err != nil {
			t.Fatal(err)
		}
		if res.Assets == nil || len(res.Assets) != 0 {
			t.Errorf("assets = %#v, want empty", res.Assets)
		}
		if m := oneMessage(t, e.rec, iohost.ToolkitE5001.ID); m.Level != iohost.LevelError || m.Text != "No stacks selected" {
			t.Errorf("E5001 = %+v", m)
		}
		if n := len(e.f.Calls()); n != 0 {
			t.Errorf("%d AWS calls, want none", n)
		}
	})
	t.Run("can invoke publish action without options", func(t *testing.T) {
		e := newPublishEnv(t)
		res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Assets) != 2 {
			t.Errorf("assets = %q, want 2", ids(res.Assets))
		}
		wantResultMessage(t, e.rec)
	})
	t.Run("respects force option", func(t *testing.T) {
		e := newPublishEnv(t)
		e.published()
		res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{Stacks: all(), Force: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Assets) != 2 {
			t.Errorf("assets = %q, want 2", ids(res.Assets))
		}
		// Forced, nothing is checked, and the objects already there are uploaded again, which upstream's mocks can't show.
		if n := len(e.f.CallsTo("ListObjectsV2")); n != 0 {
			t.Errorf("%d ListObjectsV2 calls, want none", n)
		}
		if len(e.uploaded()) != 2 {
			t.Errorf("uploaded %q, want both objects again", e.uploaded())
		}
		wantResultMessage(t, e.rec)
	})
	t.Run("skips already published assets when force is false", func(t *testing.T) {
		e := newPublishEnv(t)
		e.published()
		res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{Stacks: all(), Force: false})
		if err != nil {
			t.Fatal(err)
		}
		if res.Assets == nil || len(res.Assets) != 0 {
			t.Errorf("assets = %#v, want empty", res.Assets)
		}
		if m := oneMessage(t, e.rec, iohost.ToolkitI9400.ID); m.Level != iohost.LevelInfo || !strings.Contains(m.Text, "All assets are already published") {
			t.Errorf("I9400 = %+v", m)
		}
		if n := len(e.f.CallsTo("ListObjectsV2")); n != 2 {
			t.Errorf("%d ListObjectsV2 calls, want one per asset", n)
		}
		if len(e.uploaded()) != 0 || len(e.rec.WithCode(iohost.ToolkitI9401.ID)) != 0 || len(e.rec.WithCode(iohost.ToolkitI9402.ID)) != 0 {
			t.Errorf("uploaded %q, with I9401 or I9402; want nothing published", e.uploaded())
		}
		// The check reads the toolkit stack for the cross-account rule, once for the environment, where upstream's reads nothing (H.2-D5).
		if n := len(e.f.CallsTo("DescribeStacks")); n != 1 {
			t.Errorf("%d DescribeStacks calls, want the toolkit stack read once while checking what is published", n)
		}
	})
	t.Run("an object in another account's bucket isn't published where the rule forbids publishing there (H.2-D5)", func(t *testing.T) {
		e := newPublishEnv(t)
		e.published()
		// A staging bucket and a bootstrap version below 21 forbid publishing to another account's bucket.
		e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{{OutputKey: aws.String("BucketName"), OutputValue: aws.String("cdk-hnb659fds-assets-123456789012-us-east-1")}, {OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("20")}}})
		e.f.On("GetBucketLocation")
		e.f.Handle("GetBucketLocation", func(c awsfake.Call) awsfake.Response {
			if c.Header.Get("X-Amz-Expected-Bucket-Owner") != "" {
				return awsfake.Response{Status: http.StatusForbidden, Body: awsfake.S3Error("AccessDenied", "Access Denied")}
			}
			return awsfake.Response{Status: http.StatusOK, Body: "<LocationConstraint/>"}
		})
		_, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{Stacks: all()})
		if ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "AssetPublishFailed" }); ce == nil || !strings.Contains(err.Error(), "UNEXPECTED BUCKET OWNER DETECTED") {
			t.Fatalf("PublishAssets() error = %v, want the publishes to refuse the bucket", err)
		}
		// Upstream's check lists the keys, finds them, and leaves the assets out: I9400, with nothing published and no error.
		if len(e.rec.WithCode(iohost.ToolkitI9400.ID)) != 0 || len(e.rec.WithCode(iohost.ToolkitI9401.ID)) != 1 {
			t.Errorf("messages %+v, want the assets to publish listed, none taken as published", e.rec.Messages())
		}
		if len(e.uploaded()) != 0 || len(e.f.CallsTo("ListObjectsV2")) != 0 {
			t.Errorf("uploaded %q after %d listings, want neither", e.uploaded(), len(e.f.CallsTo("ListObjectsV2")))
		}
	})
}

// Every asset is built at the start, as upstream's prebuild builds it, not once the stacks its stack depends on are done: Consumer's build doesn't wait for Producer's upload.
func TestPublishAssetsPrebuilds(t *testing.T) {
	const consumer = "b1752fd765534cd349a17bbfd4eec401451e867e9707f5305327ad65d411a64d"
	e := newPublishEnv(t)
	e.f.On("PutObject")
	e.f.Handle("PutObject", func(c awsfake.Call) awsfake.Response {
		if !strings.HasPrefix(c.Params.Get("Key"), consumer) {
			time.Sleep(time.Minute)
		}
		return awsfake.Response{Status: http.StatusOK}
	})
	if _, err := e.publish(t, fixture("cross-stack-references"), PublishAssetsOptions{}); err != nil {
		t.Fatal(err)
	}
	builds := map[bool]time.Time{}
	for _, m := range e.rec.WithCode(iohost.ToolkitI5210.ID) {
		d, _ := iohost.ToolkitI5210.Data(m)
		builds[d.Asset.Identifier().AssetID == consumer] = m.Time
	}
	if len(builds) != 2 || !builds[true].Equal(builds[false]) {
		t.Errorf("builds started at %v, want Consumer's and Producer's together", builds)
	}
}

// The texts reach the host with their surrounding newlines trimmed, as every message's do, as upstream's withTrimmedWhitespace trims them.
func TestPublishAssetsMessages(t *testing.T) {
	e := newPublishEnv(t)
	res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	start := oneMessage(t, e.rec, iohost.ToolkitI9401.ID)
	startData, _ := iohost.ToolkitI9401.Data(start)
	if start.Text != "Publishing assets" || start.Level != iohost.LevelInfo || start.Action != iohost.ActionPublishAssets || !slices.Equal(ids(startData.Assets), ids(res.Assets)) {
		t.Errorf("I9401 = %+v, data %q; want the assets to publish", start, ids(startData.Assets))
	}
	end := oneMessage(t, e.rec, iohost.ToolkitI9402.ID)
	endData, _ := iohost.ToolkitI9402.Data(end)
	if end.Text != "✨  Assets published successfully" || !slices.Equal(ids(endData.Assets), ids(res.Assets)) {
		t.Errorf("I9402 = %+v, data %q; want the assets published", end, ids(endData.Assets))
	}

	e = newPublishEnv(t)
	e.published()
	if _, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{}); err != nil {
		t.Fatal(err)
	}
	if m := oneMessage(t, e.rec, iohost.ToolkitI9400.ID); m.Text != "✨  All assets are already published" || m.Data != nil {
		t.Errorf("I9400 = %+v", m)
	}
}

// manyAssets returns a source of an assembly with one environment-agnostic stack whose asset manifest has n file assets, each a file to its own key, with the default bootstrap's roles and staging bucket.
func manyAssets(n int) func(t *testing.T) Source {
	return func(t *testing.T) Source {
		files := map[string]any{}
		for i := range n {
			id := fmt.Sprintf("asset%d", i)
			files[id] = map[string]any{
				"source": map[string]any{"path": id + ".txt", "packaging": "file"},
				"destinations": map[string]any{"current_account-current_region": map[string]any{
					"bucketName":    "cdk-hnb659fds-assets-${AWS::AccountId}-${AWS::Region}",
					"objectKey":     id + ".txt",
					"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-hnb659fds-file-publishing-role-${AWS::AccountId}-${AWS::Region}",
				}},
			}
		}
		return assetsAssembly(t, files, nil)
	}
}

// assetsAssembly returns a source of an assembly with one environment-agnostic stack, Stack1, with the default bootstrap's deploy role and an asset manifest of the file assets, each of whose source files it writes, and the stack's metadata.
func assetsAssembly(t *testing.T, files map[string]any, metadata map[string]any) Source {
	t.Helper()
	dir := t.TempDir()
	for _, f := range files {
		path := f.(map[string]any)["source"].(map[string]any)["path"].(string)
		writeTestFile(t, filepath.Join(dir, path), "content of "+path)
	}
	write := func(name string, v any) {
		b, err := json.Marshal(v, json.Deterministic(true))
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, name), string(b))
	}
	write("Stack1.assets.json", map[string]any{"version": "54.0.0", "files": files})
	write("Stack1.template.json", map[string]any{"Resources": handles("R")})
	stack := map[string]any{
		"type":        "aws:cloudformation:stack",
		"environment": "aws://unknown-account/unknown-region",
		"properties": map[string]any{
			"templateFile":  "Stack1.template.json",
			"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-hnb659fds-deploy-role-${AWS::AccountId}-${AWS::Region}",
		},
		"dependencies": []string{"Stack1.assets"},
	}
	if metadata != nil {
		stack["metadata"] = metadata
	}
	write("manifest.json", map[string]any{"version": "54.0.0", "artifacts": map[string]any{
		"Stack1.assets": map[string]any{
			"type":       "cdk:asset-manifest",
			"properties": map[string]any{"file": "Stack1.assets.json", "requiresBootstrapStackVersion": 6, "bootstrapStackVersionSsmParameter": "/cdk-bootstrap/hnb659fds/version"},
		},
		"Stack1": stack,
	}})
	return FromAssemblyDirectory(dir, AssemblyDirectoryOptions{})
}

func TestPublishAssetsConcurrency(t *testing.T) {
	t.Run("a negative concurrency is refused before synthesis (I.1-D4)", func(t *testing.T) {
		e := newPublishEnv(t)
		synthesized := false
		src := FromAssemblyBuilder(func(context.Context, BuilderProps) (string, error) {
			synthesized = true
			return "", errors.New("synthesized")
		}, AssemblyBuilderOptions{})
		_, err := e.tk.PublishAssets(t.Context(), src, PublishAssetsOptions{Concurrency: -1})
		if !isKind(err, cdkerr.KindToolkit) || !strings.Contains(err.Error(), "must not be negative") || synthesized {
			t.Errorf("PublishAssets() = %v, synthesized %v; want a toolkit error before synthesis", err, synthesized)
		}
	})
	for _, tc := range []struct {
		concurrency, want int
	}{{0, 4}, {2, 2}, {1, 1}} {
		t.Run(fmt.Sprintf("concurrency %d publishes %d at once", tc.concurrency, tc.want), func(t *testing.T) {
			e := newPublishEnv(t)
			var mu sync.Mutex
			running, most := 0, 0
			e.f.On("PutObject")
			e.f.Handle("PutObject", func(awsfake.Call) awsfake.Response {
				mu.Lock()
				running++
				most = max(most, running)
				mu.Unlock()
				time.Sleep(time.Second)
				mu.Lock()
				running--
				mu.Unlock()
				return awsfake.Response{Status: http.StatusOK}
			})
			res, err := e.publish(t, manyAssets(6), PublishAssetsOptions{Concurrency: tc.concurrency})
			if err != nil {
				t.Fatal(err)
			}
			if most != tc.want || len(res.Assets) != 6 {
				t.Errorf("at most %d uploads at once, %d assets; want %d at once, 6 assets", most, len(res.Assets), tc.want)
			}
		})
	}
}

func TestPublishAssetsFailure(t *testing.T) {
	t.Run("the assets published before a failure are returned beside it (H.5-D4)", func(t *testing.T) {
		e := newPublishEnv(t)
		e.f.On("PutObject")
		e.f.Handle("PutObject", func(c awsfake.Call) awsfake.Response {
			if strings.HasSuffix(c.Params.Get("Key"), ".zip") {
				// Fails after the other upload has finished.
				time.Sleep(time.Minute)
				return awsfake.Response{Status: http.StatusForbidden, Body: awsfake.S3Error("AccessDenied", "denied")}
			}
			return awsfake.Response{Status: http.StatusOK}
		})
		res, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{})
		if ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "AssetPublishFailed" }); ce == nil || !strings.Contains(err.Error(), "denied") {
			t.Fatalf("PublishAssets() error = %v, want AssetPublishFailed", err)
		}
		if res == nil || !slices.Equal(ids(res.Assets), []string{stack1Template + ":current_account-current_region-064a3fa4"}) {
			t.Errorf("result = %+v, want the template, which was published", res)
		}
		if n := len(e.rec.WithCode(iohost.ToolkitI9402.ID)); n != 0 {
			t.Errorf("%d I9402 messages, want none", n)
		}
		// The failed publish's span is ended too, where upstream's is left open (K.3-D10).
		if starts, ends := len(e.rec.WithCode(iohost.ToolkitI5220.ID)), len(e.rec.WithCode(iohost.ToolkitI5221.ID)); starts != 2 || ends != 2 {
			t.Errorf("%d I5220 and %d I5221 messages, want 2 and 2", starts, ends)
		}
	})
	t.Run("every failure is returned, joined (EI-1)", func(t *testing.T) {
		e := newPublishEnv(t)
		var res *PublishAssetsResult
		var err error
		synctest.Test(t, func(t *testing.T) {
			// Each upload fails only once both are in flight.
			// Otherwise a failure could come before the slower asset's build finished, and its publish would never start (G.10-D3).
			// The channel is the bubble's, so a second upload that never comes fails the test as a deadlock rather than hanging it.
			var mu sync.Mutex
			arrived := 0
			both := make(chan struct{})
			e.f.On("PutObject")
			e.f.Handle("PutObject", func(awsfake.Call) awsfake.Response {
				mu.Lock()
				if arrived++; arrived == 2 {
					close(both)
				}
				mu.Unlock()
				<-both
				return awsfake.Response{Status: http.StatusForbidden, Body: awsfake.S3Error("AccessDenied", "denied")}
			})
			res, err = e.tk.PublishAssets(t.Context(), fixture("stack-with-asset")(t), PublishAssetsOptions{})
		})
		if err == nil || !strings.Contains(err.Error(), "Stack1 Template") || !strings.Contains(err.Error(), "Function1/Code") {
			t.Errorf("PublishAssets() error = %v, want both assets' failures", err)
		}
		if res == nil || res.Assets == nil || len(res.Assets) != 0 {
			t.Errorf("result = %+v, want an empty one", res)
		}
	})
	t.Run("a bootstrap stack below the manifest's version refuses the build before any upload", func(t *testing.T) {
		e := newPublishEnv(t)
		e.f.On("GetParameter", `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"5"}}`)
		// The error starts with the stack's name, not its display name, as upstream's does.
		_, err := e.publish(t, fixture("cross-stack-references"), PublishAssetsOptions{Stacks: patterns("Consumer"), Concurrency: 1})
		ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "BootstrapVersionValidation" })
		if ce == nil || !strings.HasPrefix(ce.Msg, "consumer-with-its-own-name: ") || !strings.Contains(ce.Msg, "requires bootstrap stack version '6', found '5'") {
			t.Fatalf("PublishAssets() error = %v, want BootstrapVersionValidation naming the stack", err)
		}
		if len(e.uploaded()) != 0 || len(e.rec.WithCode(iohost.AssetsI5270.ID)) != 0 {
			t.Errorf("uploaded %q, with %d asset start messages; want nothing built or published", e.uploaded(), len(e.rec.WithCode(iohost.AssetsI5270.ID)))
		}
		// The failed builds' spans are ended too, where upstream's are left open (K.3-D10).
		if starts, ends := len(e.rec.WithCode(iohost.ToolkitI5210.ID)), len(e.rec.WithCode(iohost.ToolkitI5211.ID)); starts == 0 || ends != starts {
			t.Errorf("%d I5210 and %d I5211 messages, want builds started and each ended", starts, ends)
		}
	})
	t.Run("validation findings fail the action before any AWS call", func(t *testing.T) {
		e := newPublishEnv(t)
		_, err := e.publish(t, fixture("stack-with-validation-report"), PublishAssetsOptions{})
		if ce, _ := errors.AsType[*cdkerr.Error](err); ce == nil || ce.SynthesisCode != "AnnotationErrors" {
			t.Errorf("PublishAssets() error = %v, want AnnotationErrors", err)
		}
		if n := len(e.f.Calls()); n != 0 {
			t.Errorf("%d AWS calls, want none", n)
		}
	})
}

func TestPublishAssetsCrossAccountPerEnvironment(t *testing.T) {
	toolkitLookups := func(e *publishEnv) int {
		n := 0
		for _, c := range e.f.CallsTo("DescribeStacks") {
			if strings.Contains(c.Body, "CDKToolkit") || c.Params.Get("StackName") == "CDKToolkit" {
				n++
			}
		}
		return n
	}
	t.Run("two stacks in one environment", func(t *testing.T) {
		e := newPublishEnv(t)
		if _, err := e.publish(t, fixture("two-different-stacks"), PublishAssetsOptions{}); err != nil {
			t.Fatal(err)
		}
		if n := toolkitLookups(e); n != 1 {
			t.Errorf("%d lookups of the toolkit stack, want 1", n)
		}
	})
	t.Run("two environments", func(t *testing.T) {
		e := newPublishEnv(t)
		if _, err := e.publish(t, fixture("multiple-environments"), PublishAssetsOptions{}); err != nil {
			t.Fatal(err)
		}
		if n := toolkitLookups(e); n != 2 {
			t.Errorf("%d lookups of the toolkit stack, want 2", n)
		}
	})
}

func TestPublishAssetsCancellation(t *testing.T) {
	e := newPublishEnv(t)
	var err error
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.On("PutObject")
		e.f.Handle("PutObject", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: http.StatusOK}
		})
		_, err = e.tk.PublishAssets(ctx, manyAssets(6)(t), PublishAssetsOptions{Concurrency: 1})
		n := len(e.f.Calls())
		time.Sleep(time.Hour)
		if got := len(e.f.Calls()); got != n {
			t.Errorf("%d calls after PublishAssets returned", got-n)
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("PublishAssets() = %v, want the context's error", err)
	}
	if n := len(e.f.CallsTo("PutObject")); n != 1 {
		t.Errorf("%d uploads, want only the one cancelled", n)
	}
}

// A cancelled publish's span is ended, with a context that isn't done, where upstream's is left open (K.3-D10).
func TestPublishAssetsCancelledSpanEnds(t *testing.T) {
	e := newPublishEnv(t)
	var err error
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.On("PutObject")
		e.f.Handle("PutObject", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: http.StatusOK}
		})
		tk, nerr := New(Options{Host: strictHost{e.rec}, AWS: e.tk.aws})
		if nerr != nil {
			t.Fatal(nerr)
		}
		_, err = tk.PublishAssets(ctx, manyAssets(1)(t), PublishAssetsOptions{Concurrency: 1})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PublishAssets() = %v, want the context's error", err)
	}
	if starts, ends := len(e.rec.WithCode(iohost.ToolkitI5220.ID)), len(e.rec.WithCode(iohost.ToolkitI5221.ID)); starts != 1 || ends != 1 {
		t.Errorf("%d I5220 and %d I5221 messages, want 1 and 1", starts, ends)
	}

	// A build cancelled while it checks the bootstrap version.
	e = newPublishEnv(t)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		e.f.On("GetParameter")
		e.f.Handle("GetParameter", func(awsfake.Call) awsfake.Response {
			cancel()
			return awsfake.Response{Status: http.StatusOK, Body: `{"Parameter":{"Name":"/cdk-bootstrap/hnb659fds/version","Value":"23"}}`}
		})
		tk, nerr := New(Options{Host: strictHost{e.rec}, AWS: e.tk.aws})
		if nerr != nil {
			t.Fatal(nerr)
		}
		_, err = tk.PublishAssets(ctx, manyAssets(1)(t), PublishAssetsOptions{Concurrency: 1})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("PublishAssets() = %v, want the context's error", err)
	}
	if starts, ends := len(e.rec.WithCode(iohost.ToolkitI5210.ID)), len(e.rec.WithCode(iohost.ToolkitI5211.ID)); starts != 1 || ends != 1 {
		t.Errorf("%d I5210 and %d I5211 messages, want 1 and 1", starts, ends)
	}
}

func TestPublishAssetsIgnoresMetadataAssets(t *testing.T) {
	e := newPublishEnv(t)
	files := map[string]any{"manifested": map[string]any{
		"source": map[string]any{"path": "manifested.txt", "packaging": "file"},
		"destinations": map[string]any{"current_account-current_region": map[string]any{
			"bucketName":    "cdk-hnb659fds-assets-${AWS::AccountId}-${AWS::Region}",
			"objectKey":     "manifested.txt",
			"assumeRoleArn": "arn:${AWS::Partition}:iam::${AWS::AccountId}:role/cdk-hnb659fds-file-publishing-role-${AWS::AccountId}-${AWS::Region}",
		}},
	}}
	metadata := map[string]any{"/Stack1": []any{map[string]any{"type": "aws:cdk:asset", "data": map[string]any{
		"packaging": "file", "id": "legacy", "sourceHash": "legacy", "path": "legacy.txt",
		"s3BucketParameter": "LegacyBucket", "s3KeyParameter": "LegacyKey", "artifactHashParameter": "LegacyHash",
	}}}}
	res, err := e.publish(t, func(t *testing.T) Source { return assetsAssembly(t, files, metadata) }, PublishAssetsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(res.Assets), []string{"manifested:current_account-current_region"}) || !slices.Equal(e.uploaded(), []string{"manifested.txt"}) {
		t.Errorf("assets = %q, uploaded %q; want the manifest's asset only", ids(res.Assets), e.uploaded())
	}
	for _, m := range e.rec.Messages() {
		if m.Level == iohost.LevelWarn || m.Level == iohost.LevelError {
			t.Errorf("message %+v, want none about the metadata asset", m)
		}
	}
}

// imageEnv is newPublishEnv with the image-publishing role and an ECR repository without the image, for stack-with-file-and-image-assets, and a stand-in for the docker CLI, named by CDK_DOCKER, that answers from cases, a shell case statement's branches on its first argument, and logs each command line to the file it returns, after the value of PUBLISH_ASSETS_TEST, which the test sets, so that the log shows the CLI runs with the process's environment.
func imageEnv(t *testing.T, cases string) (*publishEnv, string) {
	t.Helper()
	e := newPublishEnv(t)
	e.f.RegisterRole("123456789012", "arn:aws:iam::123456789012:role/cdk-hnb659fds-image-publishing-role-123456789012-us-east-1", "11111")
	e.f.On("DescribeRepositories", `{"repositories": [{"repositoryUri": "123456789012.dkr.ecr.us-east-1.amazonaws.com/cdk-hnb659fds-container-assets-123456789012-us-east-1"}]}`)
	e.f.OnError("DescribeImages", http.StatusBadRequest, `{"__type": "ImageNotFoundException", "message": "not found"}`)
	// user:pass in base64.
	e.f.On("GetAuthorizationToken", `{"authorizationData": [{"authorizationToken": "dXNlcjpwYXNz", "proxyEndpoint": "https://123456789012.dkr.ecr.us-east-1.amazonaws.com"}]}`)
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	docker := filepath.Join(dir, "fakedocker")
	writeTestFile(t, docker, "#!/bin/sh\ncat > /dev/null\necho \"$PUBLISH_ASSETS_TEST $*\" >> '"+log+"'\ncase \"$1\" in "+cases+" esac\n")
	if err := os.Chmod(docker, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PUBLISH_ASSETS_TEST", "inherited")
	t.Setenv("CDK_DOCKER", docker)
	return e, log
}

const image = "e109c164367906a3ba2e316941fc8a80aaaa4adefa43a52eac8cb1c3b0ee0746"

// A container image is built and pushed through the same publisher as a file asset (H.3), with the docker CLI CDK_DOCKER names: a stand-in, never a Docker daemon.
func TestPublishAssetsImage(t *testing.T) {
	e, log := imageEnv(t, "inspect) exit 1;;")
	res, err := e.tk.PublishAssets(t.Context(), fixture("stack-with-file-and-image-assets")(t), PublishAssetsOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(res.Assets); len(got) != 3 || !slices.Contains(got, image+":123456789012-us-east-1-4fbef469") {
		t.Errorf("assets = %q, want the two files and the image", got)
	}
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	uri := "123456789012.dkr.ecr.us-east-1.amazonaws.com/cdk-hnb659fds-container-assets-123456789012-us-east-1:" + image
	if got := string(b); !strings.Contains(got, "build --tag cdkasset-"+image+" .\n") || !strings.HasSuffix(got, "inherited push "+uri+"\n") {
		t.Errorf("docker command lines:\n%s\nwant the image built and pushed", got)
	}
}

func TestPublishAssetsImageBuildFails(t *testing.T) {
	e, log := imageEnv(t, "inspect) exit 1;; build) echo no space >&2; exit 1;;")
	res, err := e.tk.PublishAssets(t.Context(), fixture("stack-with-file-and-image-assets")(t), PublishAssetsOptions{})
	if ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "AssetBuildFailed" }); ce == nil {
		t.Fatalf("PublishAssets() error = %v, want AssetBuildFailed", err)
	}
	if b, _ := os.ReadFile(log); strings.Contains(string(b), " push ") {
		t.Errorf("docker command lines:\n%s\nwant no push", b)
	}
	if res == nil || slices.Contains(ids(res.Assets), image+":123456789012-us-east-1-4fbef469") {
		t.Errorf("result = %+v, want the files only, if any", res)
	}
}

// The cross-account rule of the stack's environment, read from its toolkit stack, reaches the publisher: an old bootstrap stack with a staging bucket forbids another account's bucket, so the bucket's owner is checked with the expected owner too.
func TestPublishAssetsCrossAccountRule(t *testing.T) {
	expectedOwners := func(e *publishEnv) []string {
		var out []string
		for _, c := range e.f.CallsTo("GetBucketLocation") {
			if o := c.Header.Get("X-Amz-Expected-Bucket-Owner"); o != "" {
				out = append(out, o)
			}
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		version string // the toolkit stack's BootstrapVersion; empty means no toolkit stack
		want    []string
	}{
		{"no toolkit stack allows it", "", nil},
		{"bootstrap version 21 allows it", "21", nil},
		{"bootstrap version 20 forbids it", "20", []string{"11111"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPublishEnv(t)
			if tc.version != "" {
				e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{
					{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(tc.version)},
					{OutputKey: aws.String("BucketName"), OutputValue: aws.String("cdk-hnb659fds-assets-11111-eu-west-3")},
				}})
			}
			if _, err := e.publish(t, fixture("stack-with-asset"), PublishAssetsOptions{}); err != nil {
				t.Fatal(err)
			}
			if got := expectedOwners(e); !slices.Equal(got, tc.want) {
				t.Errorf("expected bucket owners %q, want %q", got, tc.want)
			}
		})
	}
}
