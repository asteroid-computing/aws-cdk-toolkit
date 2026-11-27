// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/fixtures"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/workgraph"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The tests of upstream's actions/deploy.test.ts that publish assets, 462 to 551, against the AWS fake's S3 rather than mocks of Deployments and the work graph, then tests of the deployments with assets that K.7 carries: the default synthesizer's template asset, Lambda code, a container image, nested stacks, a template too large to pass directly, pruning and the asset build time.

// opIndex returns the index, among the calls, of the first call to op that match accepts, or -1.
func (e *deployEnv) opIndex(op string, match func(awsfake.Call) bool) int {
	for i, c := range e.f.Calls() {
		if c.Op == op && match(c) {
			return i
		}
	}
	return -1
}

// refusingHost records what it is sent, and refuses the messages refuse accepts, as a host whose output fails would.
type refusingHost struct {
	*toolkittest.Recorder
	refuse func(iohost.Message) bool
}

func (h refusingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if h.refuse(msg) {
		return errors.New("host refused " + msg.Code)
	}
	return h.Recorder.Notify(ctx, msg)
}

// refusing makes e's toolkit's host refuse the messages refuse accepts.
func (e *deployEnv) refusing(t *testing.T, refuse func(iohost.Message) bool) {
	e.rec = &toolkittest.Recorder{}
	e.tk = e.toolkitWith(t, refusingHost{Recorder: e.rec, refuse: refuse})
}

// anyCall accepts every call.
func anyCall(awsfake.Call) bool { return true }

// spans returns how many CDK_TOOLKIT_I5210 and CDK_TOOLKIT_I5220 messages were sent, the starts of the asset build and publish spans.
func spans(e *deployEnv) (builds, publishes int) {
	return len(e.rec.WithCode(iohost.ToolkitI5210.ID)), len(e.rec.WithCode(iohost.ToolkitI5220.ID))
}

func TestDeployAssetsUpstream(t *testing.T) {
	t.Run("forceAssetPublishing: true option is used for asset publishing", func(t *testing.T) {
		e := newDeployEnv(t)
		e.published()
		if _, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{ForceAssetPublishing: true}); err != nil {
			t.Fatal(err)
		}
		// Forced, nothing is checked, and the objects already there are uploaded again, which upstream's spy on publishSingleAsset stands for.
		if n := len(e.f.CallsTo("ListObjectsV2")); n != 0 {
			t.Errorf("%d ListObjectsV2 calls, want none", n)
		}
		if got, want := e.uploaded(), []string{stack1Code + ".zip", stack1Template + ".json"}; !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want %q", got, want)
		}
	})
	// Upstream mocks the work graph and checks the limits doParallel is given; here deployLimits gives them, and the last case checks that the run gets them.
	for _, tc := range []struct {
		name string
		opts DeployOptions
		want workgraph.Limits
	}{
		{"assetBuildConcurrency/is passed when assetParallelism is true", DeployOptions{AssetBuildConcurrency: 4}, workgraph.Limits{Stack: 1, AssetBuild: 4, AssetPublish: 8}},
		{"assetBuildConcurrency/is ignored when assetParallelism is false", DeployOptions{NoAssetParallelism: true, AssetBuildConcurrency: 4}, workgraph.Limits{Stack: 1, AssetBuild: 1, AssetPublish: 1}},
		{"assetBuildConcurrency/defaults to 1 when assetParallelism=true and assetBuildConcurrency is not specified", DeployOptions{}, workgraph.Limits{Stack: 1, AssetBuild: 1, AssetPublish: 8}},
		{"assetBuildConcurrency/defaults to 1 when assetParallelism=false and assetBuildConcurrency is not specified", DeployOptions{NoAssetParallelism: true}, workgraph.Limits{Stack: 1, AssetBuild: 1, AssetPublish: 1}},
		// Upstream's undefined assetParallelism is true, which NoAssetParallelism's zero value is.
		{"assetBuildConcurrency/defaults to 1 when assetParallelism=undefined and assetBuildConcurrency is not specified", DeployOptions{}, workgraph.Limits{Stack: 1, AssetBuild: 1, AssetPublish: 8}},
		{"the stack concurrency", DeployOptions{Concurrency: 3, AssetBuildConcurrency: 2}, workgraph.Limits{Stack: 3, AssetBuild: 2, AssetPublish: 8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := deployLimits(tc.opts); got != tc.want {
				t.Errorf("deployLimits(%+v) = %+v, want %+v", tc.opts, got, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		noParallelism bool
		want          int
	}{{false, 6}, {true, 1}} {
		t.Run(fmt.Sprintf("the run gets the limits: with NoAssetParallelism %t, %d uploads at once", tc.noParallelism, tc.want), func(t *testing.T) {
			e := newDeployEnv(t)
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
			if _, err := e.deploy(t, manyAssets(6), DeployOptions{NoAssetParallelism: tc.noParallelism}); err != nil {
				t.Fatal(err)
			}
			if most != tc.want || len(e.uploaded()) != 6 {
				t.Errorf("at most %d uploads at once, %d in all; want %d at once, 6 in all", most, len(e.uploaded()), tc.want)
			}
		})
	}
}

func TestDeployAssets(t *testing.T) {
	t.Run("a default synthesizer's stacks are deployed from the templates they publish", func(t *testing.T) {
		e := newDeployEnv(t)
		res, err := e.deploy(t, fixture("two-empty-stacks"), DeployOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Stacks) != 2 || len(e.uploaded()) != 2 {
			t.Fatalf("result %+v, uploaded %q; want both stacks deployed from their uploaded templates", res, e.uploaded())
		}
		for _, c := range e.f.CallsTo("CreateChangeSet") {
			u := c.Params.Get("TemplateURL")
			key := u[strings.LastIndex(u, "/")+1:]
			if !strings.HasPrefix(u, "https://s3.eu-west-3.amazonaws.com/cdk-hnb659fds-assets-11111-eu-west-3/") || !slices.Contains(e.uploaded(), key) || c.Params.Get("TemplateBody") != "" {
				t.Errorf("CreateChangeSet's TemplateURL %q, want an uploaded template's", u)
			}
			// Each template is uploaded before the change set that deploys from it is created.
			if put, created := e.opIndex("PutObject", func(p awsfake.Call) bool { return p.Params.Get("Key") == key }), e.opIndex("CreateChangeSet", func(p awsfake.Call) bool { return p.Params.Get("TemplateURL") == u }); put < 0 || put > created {
				t.Errorf("the template uploaded at call %d, its change set created at %d; want the upload first", put, created)
			}
		}
		if builds, publishes := spans(e); builds != 2 || publishes != 2 {
			t.Errorf("%d build and %d publish spans, want 2 of each", builds, publishes)
		}
		for _, m := range e.rec.WithCode(iohost.ToolkitI5220.ID) {
			if m.Action != iohost.ActionDeploy {
				t.Errorf("CDK_TOOLKIT_I5220 = %+v, want the deploy action", m)
			}
		}
	})
	t.Run("Lambda code assets deploy", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got, want := e.uploaded(), []string{stack1Code + ".zip", stack1Template + ".json"}; !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want %q", got, want)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("re-deploy performs no asset uploads", func(t *testing.T) {
		e := newDeployEnv(t)
		if _, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		e.published()
		e.from = len(e.f.Calls())
		e.rec = &toolkittest.Recorder{}
		e.tk = e.toolkitWith(t, e.rec)
		if _, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := e.calls("ListObjectsV2", "PutObject"); !slices.Equal(got, []string{"ListObjectsV2", "ListObjectsV2"}) {
			t.Errorf("calls %v, want both assets checked and nothing uploaded", got)
		}
		if builds, publishes := spans(e); builds != 0 || publishes != 0 {
			t.Errorf("%d build and %d publish spans, want none", builds, publishes)
		}
		successfulDeployment(t, e.rec)
	})
	t.Run("pruning reads the cross-account rule, and an object in another account's bucket isn't taken as published where that is forbidden (H.2-D5)", func(t *testing.T) {
		e := newDeployEnv(t)
		// A staging bucket and a bootstrap version below 21 forbid publishing to another account's bucket.
		e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{{OutputKey: aws.String("BucketName"), OutputValue: aws.String("cdk-hnb659fds-assets-11111-eu-west-3")}, {OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String("20")}}})
		e.published()
		e.f.On("GetBucketLocation")
		e.f.Handle("GetBucketLocation", func(c awsfake.Call) awsfake.Response {
			if c.Header.Get("X-Amz-Expected-Bucket-Owner") != "" {
				return awsfake.Response{Status: http.StatusForbidden, Body: awsfake.S3Error("AccessDenied", "Access Denied")}
			}
			return awsfake.Response{Status: http.StatusOK, Body: "<LocationConstraint/>"}
		})
		res, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{})
		if ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "AssetPublishFailed" }); ce == nil || !strings.Contains(err.Error(), "UNEXPECTED BUCKET OWNER DETECTED") {
			t.Fatalf("Deploy() = %v, want the publishes to refuse the bucket", err)
		}
		// Upstream's check lists the keys, finds them, prunes the publishes, and deploys the stack from the other account's objects.
		if got := e.calls("ListObjectsV2", "PutObject", "CreateChangeSet"); len(got) != 0 || res == nil || len(res.Stacks) != 0 {
			t.Errorf("calls %v, result %+v; want nothing listed, uploaded or deployed", got, res)
		}
		reads := 0
		for _, c := range e.f.CallsTo("DescribeStacks") {
			if c.Params.Get("StackName") == "CDKToolkit" {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("the toolkit stack read %d times, want once, for the environment", reads)
		}
	})
	t.Run("deploy of nested stacks", func(t *testing.T) {
		const parent, nested = "a9cd13a791f4aef397eef949b7375a06233528c6dc5559e0955ea3d260de5d6e", "84881fa3c56e505d58f036e6da9f57de51fa9de913ca7e21af7b485fad281b95"
		e := newDeployEnv(t)
		res, err := e.deploy(t, fixture("nested-stack"), DeployOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := e.uploaded(), []string{nested + ".json", parent + ".json"}; !slices.Equal(got, want) {
			t.Errorf("uploaded %q, want both templates, %q", got, want)
		}
		created := e.f.CallsTo("CreateChangeSet")
		if len(created) != 1 || !strings.HasSuffix(created[0].Params.Get("TemplateURL"), "/cdk-hnb659fds-assets-123456789012-us-east-1/"+parent+".json") {
			t.Errorf("CreateChangeSet calls %+v, want the parent's, from its template's URL", created)
		}
		if len(res.Stacks) != 1 || res.Stacks[0].Environment.Account != "123456789012" {
			t.Errorf("result %+v, want the parent stack", res)
		}
	})
	t.Run("an image-asset stack deploys", func(t *testing.T) {
		pe, log := imageEnv(t, "inspect) exit 1;;")
		e := &deployEnv{destroyEnv: pe.destroyEnv}
		// The fixture's stack has no resources, which would skip it, so it gets one.
		dir := fixtures.CloudAssembly(t, "stack-with-file-and-image-assets")
		if err := editJSON(filepath.Join(dir, "Assets.template.json"), func(m map[string]any) { m["Resources"] = handles("Handle") }); err != nil {
			t.Fatal(err)
		}
		// The stand-in docker CLI is a subprocess, so the deployment can't run in a synctest bubble.
		res, err := e.tk.Deploy(t.Context(), FromAssemblyDirectory(dir, AssemblyDirectoryOptions{}), DeployOptions{})
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		uri := "123456789012.dkr.ecr.us-east-1.amazonaws.com/cdk-hnb659fds-container-assets-123456789012-us-east-1:" + image
		if got := string(b); !strings.Contains(got, "build --tag cdkasset-"+image+" .\n") || !strings.Contains(got, " push "+uri+"\n") {
			t.Errorf("docker command lines:\n%s\nwant the image built and pushed", got)
		}
		if len(res.Stacks) != 1 || e.opIndex("ExecuteChangeSet", anyCall) < 0 {
			t.Errorf("result %+v, want the stack deployed", res)
		}
	})
	t.Run("a failed publish fails its stack before it is deployed", func(t *testing.T) {
		e := newDeployEnv(t)
		e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "denied"))
		res, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{})
		if ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "AssetPublishFailed" }); ce == nil {
			t.Fatalf("Deploy() = %v, want AssetPublishFailed", err)
		}
		if got := e.calls("CreateChangeSet", "CreateStack"); len(got) != 0 || res == nil || len(res.Stacks) != 0 {
			t.Errorf("calls %v, result %+v; want nothing deployed", got, res)
		}
	})
	t.Run("a failure while checking what is published fails the deployment before anything is built", func(t *testing.T) {
		e := newDeployEnv(t)
		// The existence check's messages are the first CDK_ASSETS_I5271 messages, sent while pruning.
		e.refusing(t, func(m iohost.Message) bool { return m.Code == iohost.AssetsI5271.ID })
		_, err := e.deploy(t, fixture("stack-with-asset"), DeployOptions{})
		if err == nil || !strings.Contains(err.Error(), "host refused") {
			t.Fatalf("Deploy() = %v, want the host's refusal", err)
		}
		if builds, publishes := spans(e); builds != 0 || publishes != 0 || len(e.uploaded()) != 0 {
			t.Errorf("%d build and %d publish spans, uploaded %q; want nothing built or published", builds, publishes, e.uploaded())
		}
	})
	t.Run("a negative asset build concurrency is refused before synthesis (I.1-D4)", func(t *testing.T) {
		e := newDeployEnv(t)
		synthesized := false
		src := FromAssemblyBuilder(func(context.Context, BuilderProps) (string, error) {
			synthesized = true
			return "", errors.New("synthesized")
		}, AssemblyBuilderOptions{})
		_, err := e.tk.Deploy(t.Context(), src, DeployOptions{AssetBuildConcurrency: -1})
		if !isKind(err, cdkerr.KindToolkit) || !strings.Contains(err.Error(), "asset build concurrency must not be negative") || synthesized {
			t.Errorf("Deploy() = %v, synthesized %v; want a toolkit error before synthesis", err, synthesized)
		}
	})
	// Consumer depends on Producer: built just in time, Consumer's assets are built once Producer is deployed; by default, every asset is built before any stack.
	const consumer = "b1752fd765534cd349a17bbfd4eec401451e867e9707f5305327ad65d411a64d"
	for _, tc := range []struct {
		time      AssetBuildTime
		afterward bool
	}{{AssetBuildAllBeforeDeploy, false}, {AssetBuildJustInTime, true}} {
		t.Run(fmt.Sprintf("asset build time %d builds Consumer's asset after Producer is deployed: %t", tc.time, tc.afterward), func(t *testing.T) {
			e := newDeployEnv(t)
			if _, err := e.deploy(t, fixture("cross-stack-references"), DeployOptions{AssetBuildTime: tc.time}); err != nil {
				t.Fatal(err)
			}
			build, deployed := -1, -1
			for i, m := range e.rec.Messages() {
				if d, ok := iohost.ToolkitI5210.Data(m); ok && d.Asset.Identifier().AssetID == consumer {
					build = i
				}
				if m.Code == iohost.ToolkitI5900.ID && strings.Contains(m.Text, "Producer") {
					deployed = i
				}
			}
			if build < 0 || deployed < 0 || (build > deployed) != tc.afterward {
				t.Errorf("Consumer's asset built at message %d, Producer deployed at %d; want the build after: %t", build, deployed, tc.afterward)
			}
		})
	}
}

// A template too large to pass to CloudFormation directly, of a stack that doesn't publish its template, is uploaded to the staging bucket before the stack is deployed, as F.3's BodyParameter adds it to the deployment's own asset manifest (F.3, H.2).
func TestDeployLargeTemplate(t *testing.T) {
	for _, tc := range []struct {
		method DeploymentMethod
		op     string
	}{{nil, "CreateChangeSet"}, {&DirectDeployment{}, "CreateStack"}} {
		t.Run("deployed by "+tc.op, func(t *testing.T) {
			e := newDeployEnv(t)
			toolkitStack(e, "23")
			if _, err := e.deploy(t, large, DeployOptions{Method: tc.method}); err != nil {
				t.Fatal(err)
			}
			wantLargeTemplateUploaded(t, e, tc.op)
			// Built and then published outside any span, with no stack name in the messages, as upstream's publishAssets sends them.
			if builds, publishes := spans(e); builds != 0 || publishes != 0 {
				t.Errorf("%d build and %d publish spans, want none", builds, publishes)
			}
			starts := e.rec.WithCode(iohost.AssetsI5270.ID)
			if len(starts) != 2 || !strings.HasPrefix(starts[0].Text, "start: Building ") || !strings.HasPrefix(starts[1].Text, "start: Publishing ") {
				t.Errorf("asset start messages %+v, want a build's, then a publish's, with no stack name", starts)
			}
		})
	}
	for _, tc := range []struct {
		version string
		want    []string
	}{{"23", nil}, {"20", []string{"11111"}}} {
		t.Run("with the cross-account rule of bootstrap version "+tc.version, func(t *testing.T) {
			e := newDeployEnv(t)
			toolkitStack(e, tc.version)
			if _, err := e.deploy(t, large, DeployOptions{}); err != nil {
				t.Fatal(err)
			}
			var owners []string
			for _, c := range e.f.CallsTo("GetBucketLocation") {
				if o := c.Header.Get("X-Amz-Expected-Bucket-Owner"); o != "" {
					owners = append(owners, o)
				}
			}
			if !slices.Equal(owners, tc.want) {
				t.Errorf("expected bucket owners %q, want %q", owners, tc.want)
			}
		})
	}
	// Each event's progress is its entry's own, 0 until it finishes and 100 once it has, and carries its asset (H.2-D8); upstream's publishAssets call has a publisher of its own, whose progress counts the build and the publish of its one entry, so that its starts are 0, 100, 0 and 100.
	t.Run("each stack's template counts its own progress (H.2-D8)", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "23")
		padded := func(id string) handStack {
			return handStack{id: id, resources: map[string]any{"Handle": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle", "Metadata": map[string]any{"Padding": strings.Repeat(id, 20*1024)}}}}
		}
		if _, err := e.deploy(t, inDir(writeAssembly(t, padded("Large1"), padded("Large2"))), DeployOptions{}); err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, code := range []iohost.Code[iohost.PublishAssetEvent]{iohost.AssetsI5270, iohost.AssetsI5275} {
			for _, m := range e.rec.WithCode(code.ID) {
				d, _ := code.Data(m)
				if d.Asset == nil {
					t.Errorf("message %q has no asset", m.Text)
				}
				got = append(got, d.ProgressPercentage)
			}
		}
		if !slices.Equal(got, []int{0, 0, 0, 0, 100, 100, 100, 100}) {
			t.Errorf("start and success messages' progress %v, want 0 for each start and 100 for each success", got)
		}
	})
	t.Run("a template the staging bucket has already isn't uploaded again", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "23")
		e.published()
		if _, err := e.deploy(t, large, DeployOptions{ForceAssetPublishing: true}); err != nil {
			t.Fatal(err)
		}
		// Unforced, as upstream's publishAssets publishes it, whatever ForceAssetPublishing says.
		if got := e.calls("ListObjectsV2", "PutObject", "CreateChangeSet"); !slices.Equal(got, []string{"ListObjectsV2", "CreateChangeSet"}) {
			t.Errorf("calls %v, want the template found and not uploaded", got)
		}
	})
	t.Run("a build that fails fails the stack before anything is uploaded", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "23")
		e.refusing(t, func(m iohost.Message) bool {
			return m.Code == iohost.AssetsI5270.ID && strings.HasPrefix(m.Text, "start: Building ")
		})
		_, err := e.deploy(t, large, DeployOptions{})
		if err == nil || !strings.Contains(err.Error(), "host refused") {
			t.Fatalf("Deploy() = %v, want the host's refusal", err)
		}
		if got := e.calls("PutObject", "CreateChangeSet"); len(got) != 0 {
			t.Errorf("calls %v, want nothing uploaded or deployed", got)
		}
	})
	t.Run("an upload that fails fails the stack before it is deployed", func(t *testing.T) {
		e := newDeployEnv(t)
		toolkitStack(e, "23")
		e.f.OnError("PutObject", http.StatusForbidden, awsfake.S3Error("AccessDenied", "denied"))
		_, err := e.deploy(t, large, DeployOptions{})
		if ce := findError(err, func(e *cdkerr.Error) bool { return e.Code == "AssetPublishFailed" }); ce == nil {
			t.Fatalf("Deploy() = %v, want AssetPublishFailed", err)
		}
		if got := e.calls("CreateChangeSet", "CreateStack"); len(got) != 0 {
			t.Errorf("calls %v, want nothing deployed", got)
		}
	})
	t.Run("an environment that isn't bootstrapped can't take it", func(t *testing.T) {
		e := newDeployEnv(t)
		_, err := e.deploy(t, large, DeployOptions{})
		if errorCode(err) != "TemplateTooLargeToDeploy" || len(e.uploaded()) != 0 {
			t.Errorf("Deploy() = %v, uploaded %q; want TemplateTooLargeToDeploy and nothing uploaded", err, e.uploaded())
		}
	})
}

// large is the source of a stack named Large, in account 11111 in eu-west-3, with no template asset and a template too large to pass to CloudFormation directly.
func large(t *testing.T) Source {
	return inDir(writeAssembly(t, handStack{id: "Large", resources: map[string]any{"Handle": map[string]any{"Type": "AWS::CloudFormation::WaitConditionHandle", "Metadata": map[string]any{"Padding": strings.Repeat("x", 60*1024)}}}}))(t)
}

// toolkitStack sets up the bootstrap stack of account 11111 in eu-west-3, at version, whose staging bucket a large template is uploaded to.
func toolkitStack(e *deployEnv, version string) {
	e.m.CreateStackSync(awsfake.StackSetup{Name: "CDKToolkit", Outputs: []types.Output{
		{OutputKey: aws.String("BucketName"), OutputValue: aws.String("cdk-hnb659fds-assets-11111-eu-west-3")},
		{OutputKey: aws.String("BucketDomainName"), OutputValue: aws.String("staging.example")},
		{OutputKey: aws.String("BootstrapVersion"), OutputValue: aws.String(version)},
	}})
}

// wantLargeTemplateUploaded fails the test unless large's template was uploaded once, to the staging bucket, before the first op call that names its URL.
func wantLargeTemplateUploaded(t *testing.T, e *deployEnv, op string) {
	t.Helper()
	puts := e.f.CallsTo("PutObject")
	if len(puts) != 1 {
		t.Fatalf("%d uploads, want the template's", len(puts))
	}
	key := puts[0].Params.Get("Key")
	if !strings.HasPrefix(key, "cdk/Large/") || !strings.HasSuffix(key, ".yml") || puts[0].Params.Get("Bucket") != "cdk-hnb659fds-assets-11111-eu-west-3" {
		t.Errorf("uploaded %s to %s, want cdk/Large/<hash>.yml in the staging bucket", key, puts[0].Params.Get("Bucket"))
	}
	u := "https://staging.example/" + key
	if put, created := e.opIndex("PutObject", anyCall), e.opIndex(op, func(c awsfake.Call) bool { return c.Params.Get("TemplateURL") == u }); created < 0 || put > created {
		t.Errorf("uploaded at call %d, %s from %s at %d; want the upload first", put, op, u, created)
	}
}
