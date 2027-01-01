# Development

## Toolchain

The repository needs Go 1.27, and Node only to regenerate the fixtures our own Go CDK app synthesizes.
[mise](https://mise.jdx.dev) provisions both from `mise.toml`:

```bash
mise install
```

Go 1.27 turns on `encoding/json/v2` by default, and the library depends on it, so no `GOEXPERIMENT` setting is needed.
If an older `go` comes first on your `PATH`, it downloads a 1.27 toolchain to satisfy the `go` directive, unless `GOTOOLCHAIN=local` is set, in which case it refuses to build.

## walle

`./walle` runs every developer task.
It wraps a small Go program in `cmd/walle`, so it needs only the Go toolchain, and it acts on the whole repository from any directory.
List the commands with:

```bash
./walle --help
```

Before committing, run the gate that CI also runs:

```bash
./walle check
```

It fails at the first problem it finds, in this order: gofmt drift, generated code that is out of date, a Go file without the licence header or a module root without copies of `LICENSE` and `NOTICE` ([ADR 0002](adr-0002-licence-and-upstream-attribution.md)), then for each module `go vet`, `go vet` with `GOOS=windows` (CI runs on Linux, so this is what type-checks the Windows-only files), [staticcheck](https://staticcheck.dev/docs/), `go test -race` and `go mod tidy -diff`.

To read the package documentation as pkg.go.dev shows it, including the examples, serve the working tree with [pkgsite](https://pkg.go.dev/golang.org/x/pkgsite/cmd/pkgsite):

```bash
./walle docs
```

It listens on `localhost:8080`; `--addr` changes that, and `--open` opens a browser.
The tool is pinned by a `tool` directive in `cmd/walle/go.mod`, like staticcheck.

`./walle release check` and `./walle release gorelease` are the two checks the release pull request runs, described in [releasing](releasing.md).

## Modules

The repository holds three Go modules:

- `github.com/asteroid-computing/aws-cdk-toolkit` at the root is the library.
  Its `go.mod` should list only what the library itself needs, because every consumer inherits it.
- `github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle` is the task runner.
  It is a separate module so that its dependencies, such as kong and staticcheck, never reach the library's consumers.
  Developer tools are pinned there with `tool` directives.
  Add one with `go -C cmd/walle get -tool <package>@<version>`.
- `internal/fixtures/apps` is the Go CDK app that synthesizes our own fixtures, described below.
  It is a separate module so that aws-cdk-go never reaches the library's consumers, and its tests use the library through a `replace` directive pointing at the repository root.

## Fixtures

Tests read the fixtures through `internal/fixtures`: upstream's, copied by `./walle upstream fixtures`, and our own, synthesized by a Go CDK app with `./walle fixtures synth`.
[The corpus README](../../internal/fixtures/README.md) says where each comes from, and [upstream baseline](upstream-baseline.md) how to refresh upstream's.
Regenerating our own needs Node, which `mise install` provides; so do two opt-in tests.

The fixture app also runs as a CDK app, `go run . <fixture>`, when a toolkit sets `CDK_OUTDIR`.
An opt-in test synthesizes fixtures that way through `FromCdkApp`'s engine and checks the result matches the committed assemblies byte for byte; `./walle check` skips it:

```bash
SYNTH_FIXTURE_APP=1 go test ./internal/synth -run FixtureApp
```

The other synthesizes them in process, through `FromAssemblyBuilder`'s engine, with the same check.
It is in the fixture app's module, which requires the library through a `replace` directive, so it runs from there, and `./walle check` does not build it:

```bash
cd internal/fixtures/apps && SYNTH_FIXTURE_APP=1 go test -run FromBuilder
```

A test checks that every asset manifest in the corpus expands into the entries upstream's cdk-assets gives, against `cloudassembly/testdata/asset-entries/entries.golden.json`.
The golden file is written by upstream's own expansion code, copied into `expand.mjs` beside it, because the pinned CLI doesn't export it.
When the fixtures change, regenerate it from the repository root:

```bash
node cloudassembly/testdata/asset-entries/expand.mjs
```

Likewise, a test checks that the refactor digests of every template in the corpus are upstream's, against `internal/refactor/testdata/digest/digest.golden.json`, which `digest.mjs` beside it writes with upstream's own digest code.
When the fixtures change, regenerate it too:

```bash
node internal/refactor/testdata/digest/digest.mjs
```

A test checks that the watch actions' glob matcher agrees with upstream's on picomatch 4.0.7, against `internal/watch/testdata/picomatch/matcher.golden.json`, which `oracle.mjs` beside it writes with upstream's own matcher code.
picomatch is pinned in the `package.json` and `package-lock.json` beside it, and installed there, outside the repository's history, before the oracle runs.
When the cases change, or toolkit-lib moves to another picomatch, regenerate it from the repository root:

```bash
npm ci --prefix internal/watch/testdata/picomatch
```

```bash
node internal/watch/testdata/picomatch/oracle.mjs
```

## Upstream releases

`./walle upstream report` compares each toolkit-lib release since the [upstream baseline](upstream-baseline.md) with the release before it, the first with the pinned commit, and prints the issue it would open for each:

```bash
GITHUB_TOKEN=$(gh auth token) ./walle upstream report
```

- It lists upstream's releases through GitHub's API, downloads each release's source tarball, and compares the two locally.
- Each issue is titled `Upstream toolkit-lib <version> (CLI <version>, schema package <version>)` and labelled `upstream-release`.
  The body covers the message registry's codes, the cloud assembly schema's revision and files, the bootstrap template's version and diff, the changed files of the packages the port draws on, with diffs of toolkit-lib's public areas, the fixtures `./walle upstream fixtures` would change, the resource database's and mime's versions in `yarn.lock`, the licence files, and the release's changelog.
- `--open-issues` opens the issues; without it, nothing is written.
  A release a labelled issue's title already names is never opened again, and the next run starts after the newest one reported.
  A release that changes nothing watched is opened closed.
- `--release <tag>` reports one release, such as `@aws-cdk/toolkit-lib@v1.42.1`, even if it is already reported; it is printed, but not opened again.
- The token comes from `GITHUB_TOKEN` or `GH_TOKEN`; reading this repository's issues needs one, and listing upstream's releases goes further with one.
- It never moves the baseline.

The [Upstream Report](../../.github/workflows/upstream-report.yaml) workflow runs it with `--open-issues` and the workflow's `GITHUB_TOKEN`, which has `issues: write`.
It runs every Friday at 06:00 UTC, and by hand with an optional release.

## Comparing with the CDK CLI

`./walle compare` checks the toolkit against the TypeScript CDK CLI.
It needs the CLI release `mise.toml` pins: the one built from the [upstream baseline](upstream-baseline.md) commit, which `mise install` provides, with Node.
`./walle check` never runs it.

`./walle compare actions` runs the CLI's `flags`, `ls` and `synth` and the toolkit's `Flags`, `List` and `Synth` on every assembly in the fixture corpus, and fails if what they report differs:

```bash
./walle compare actions
```

- It needs no AWS credentials: given an assembly directory as its app, the CLI synthesizes nothing.
- `cdk ls --long --show-dependencies --json` must print the stacks `List` returns, without their metadata.
- `cdk synth --exclusively --json <stack>` must print, byte for byte, the template `Synth` reports for that stack alone, and `cdk synth --exclusively <stack>` the same template as YAML.
- Besides the fixtures, it checks an assembly whose template, `internal/cfntemplate/testdata/yaml-corpus.template.json`, holds values that are awkward to write as YAML.
  If you change the corpus, regenerate `yaml-corpus.yaml` beside it, which a test compares with the toolkit's YAML: copy the template into a directory as `Corpus.template.json`, beside the `manifest.json` that `writeYAMLCorpus` in `cmd/walle/compare_actions.go` writes, run the pinned CLI's `cdk synth --app <dir> Corpus --no-notices`, and save its output without the final newline it adds after the template.
- Both check the assembly's validation report and the stacks' annotations, so they must also pass or fail alike for each stack: by default, with the CLI's `--strict`, and with its `--ignore-errors`.
- `cdk flags --unstable=flags --all` must print a table row for each feature flag `Flags` returns, with the same module, name, and recommended, user and effective values, as JavaScript's `String()` writes them.
  The CLI sorts its rows, so they are compared regardless of order; the order `Flags` returns them in is checked by its tests.
  The `feature-flags` fixture configures two flags, so the user and effective values are exercised.
- It runs on copies of the fixtures in a temporary directory, because the CLI can leave a lock file behind; on a mismatch, walle keeps the directory and prints its path.

`./walle compare interop` catches each tool holding the lock on a cloud assembly directory while the other tries to take it:

```bash
./walle compare interop
```

- Each case runs an app that blocks, a shell script that waits for walle to release it: while the CLI's `cdk synth` runs it, the toolkit's `Synth` must be refused, from the directory and from an app into it; while the toolkit's `Synth` runs it, `cdk ls --app <dir>` and `cdk synth --output <dir>` must be refused; and while the toolkit holds an assembly read from the directory, `cdk synth --output <dir>` must be refused, and `cdk ls --app <dir>` must succeed.
- A refusal must name the other tool's PID, the refused tool must not run its app, and no lock file may be left afterwards.
- It needs no AWS: both tools run without any of the machine's AWS settings, with empty configuration and credentials files and instance metadata off, because the CLI looks up the default account even for an assembly directory.
- `--cli-reads-only` runs only the cases in which the CLI reads an assembly directory, so the CLI never runs an app.
- It runs in a temporary directory; on a failure, walle keeps it and prints its path.
- POSIX only, since the apps are shell scripts.

`./walle compare differential` runs the published `@aws-cdk/toolkit-lib` and the toolkit on the same stack selections and template diffs, and fails if the stacks they select or their diffs' models differ (L.4, #90):

```bash
./walle compare differential
```

- The reference is toolkit-lib itself, not the CLI, because the CLI exposes neither the selector's strategies and expansions nor the diff's model (L.4-D1).
  A small driver, `cmd/walle/internal/differential/js/driver.mjs`, runs it; the toolkit's side is `internal/tools/diffcheck`.
  It needs Node and npm, which `mise install` provides, and the network, for `npm ci --ignore-scripts`, which installs the harness from its committed lockfile in a temporary directory with no install script run; it needs no AWS, and runs the driver without any of the machine's AWS settings.
- The cases come from the fixture corpus (L.4-D4).
  Each assembly is listed with every strategy and expansion, against patterns made from its stacks and globs beyond the subset B.4 supports; each stack's template is diffed against `{}` and against itself; and so is each of `cfndiff`'s golden cases in `cfndiff/testdata/format`, with its options but without colour.
  A template pair in a directory of `internal/fixtures/diffpairs/`, as `old.json` and `new.json`, is diffed too: when a difference this finds is fixed, leave its case there.
- A selection must give the same stacks in the same order, or fail with the same error, toolkit-lib's error's name being our `cdkerr.Error`'s `Code`; a diff must give the same model, normalized as `diffcheck`'s `model` documents; the diffs' text is compared and reported, not failed, since [ADR 0001](adr-0001-port-toolkit-lib-to-go.md) defines our own (L.4-D3).
- A difference fails unless one of the `Divergences` in `cmd/walle/internal/differential` explains it, each naming the approved decision it comes from; a divergence that explains no difference fails too (L.4-D5).
  A pull request that fixes an upstream defect adds its entry.
- It runs on copies of the fixtures in a temporary directory; when anything differs, the text included, walle keeps it and prints its path, with each side's results and each differing text.
- This is part 1 of L.4-D6, the selection through each side's list action and the diff through each side's diff library; part 2, the diff through each side's diff action, waits for J.6.

The harness's `package.json` and `package-lock.json` pin toolkit-lib at the baseline's version, and the four packages whose ranges it lets float at the baseline's: `@aws-cdk/aws-service-spec` and `@aws-cdk/service-spec-types` as the pinned `yarn.lock` resolves them, and `@aws-cdk/cloudformation-diff` and `@aws-cdk/cloud-assembly-schema` as released from upstream last before the pinned commit (L.4-D2).
They also pin the other packages a selection or a diff loads whose ranges would let npm install a newer version than the pin's, `@aws-cdk/cx-api`, `fs-extra`, `jsonfile`, `picomatch` and `ajv`, each where the package on the path asks for it, at the version the pinned `yarn.lock` resolves that range to; `rangePins` in `cmd/walle/internal/differential` lists them, with the path to each.
`@aws-cdk/aws-service-spec`'s pin must also be the version `internal/spec/resources.tsv` was generated from.
`./walle upstream differential` regenerates both, and `--check` checks them; it needs Node, npm and the network, and reads the release tags through GitHub's API, with `GITHUB_TOKEN` or `GH_TOKEN` if set:

```bash
./walle upstream differential
```

A test under `./walle check` fails when the files don't match the baseline, and `./walle compare differential` refuses to run.

`./walle compare lookups` needs credentials for a real AWS account.

`./walle compare lookups` synthesizes the lookup fixture app in `internal/fixtures/apps/lookups` twice, once with the CLI and once with the toolkit's context providers, and fails if the context values they find differ:

```bash
./walle compare lookups --profile <profile> --region eu-west-2
```

- The region must be bootstrapped, and still have its default VPC.
- Without `--profile`, the default credentials are used, which may come from instance metadata.
  Off EC2, the CLI turns instance metadata off unless `AWS_EC2_METADATA_DISABLED` is set, so walle sets it to `false` when it is unset.
  An endpoint other than `169.254.169.254` goes in `AWS_EC2_METADATA_SERVICE_ENDPOINT`.
- Both runs happen in a temporary directory, so nothing is written to the repository.
  On a mismatch, walle keeps the directory, with the CLI's `cdk.context.json` and the toolkit's `toolkit.context.json`, and prints its path.

`./walle compare deploy` needs credentials for a real AWS account, and creates and deletes a stack in it.

`./walle compare deploy` checks that change sets prepared by either tool deploy with the other, as the CLI's `--method=prepare-change-set` and `--method=execute-change-set` let a deployment be split between them (G.1-D11):

```bash
./walle compare deploy --profile <profile> --region eu-west-2
```

- First it checks hotswap on a stack of its own, `walle-compare-hotswap-<random>`, a Lambda function with inline code and its role, which has no permissions:
  - the CLI deploys the stack, and the toolkit hotswaps the function's code with `HotswapDeployment`, which must change what the function returns while CloudFormation still holds the first template;
  - then each tool reverts a hotswap the other made, with `cdk deploy --hotswap` and `HotswapDeployment`, from one assembly directory; since CloudFormation's template already matches the reverted one, the function returns to its first answer only if the tool read the other's hotswap cache, in `.hotswap-cache` in the assembly directory;
  - the stack is deleted at the end of the step, whatever happened.
- Then the toolkit prepares a change set that creates a stack named `walle-compare-deploy-<random>`, and the CLI executes it; then the CLI prepares one that updates the stack, and the toolkit executes it.
  After each, the stack must be `CREATE_COMPLETE` or `UPDATE_COMPLETE`, with the resources its template declares.
  The toolkit must then find the stack unchanged and skip deploying it again, which checks its reading of the template CloudFormation holds (G.6-D6).
- Then it checks direct deployment on a second stack, `walle-compare-direct-<random>` (G.2-D6):
  - an empty `REVIEW_IN_PROGRESS` stack is replaced by the toolkit (G.2-D3); before that, it reports, without judging, whether the CLI's `--method=direct` succeeds on one, since that depends on whether CloudFormation accepts `CreateStack` for it, which it refused when G.2-D3 was decided and accepted in November 2026 (#48);
  - the stack is created, redeployed as a no-op, and updated;
  - an update that fails with rollback disabled leaves it `UPDATE_FAILED`, which the CLI's `--method=direct`, with rollback, fails on, and which the toolkit says needs a rollback first (G.2-D2);
  - an update with rollback disabled then deploys.
- Then it checks rollback (G.7-D8):
  - the second stack, paused in `UPDATE_FAILED` again, is rolled back by the toolkit to `UPDATE_ROLLBACK_COMPLETE` with its template restored, and a second rollback finds nothing to do;
  - a third stack, `walle-compare-rollback-<random>`, is put in `UPDATE_ROLLBACK_FAILED` on purpose, by a custom resource whose inline Lambda handler fails the rollback's update; a plain rollback can't recover it, and a forced one does, skipping the custom resource;
  - on that stack it reports, without judging, whether CloudFormation creates a change set for a stack in `UPDATE_ROLLBACK_FAILED`, the question open on #47.
- Then it checks destroy (G.8-D7): the CLI deploys an app of two stacks, `walle-compare-producer-<random>`, which exports an output, and `walle-compare-consumer-<random>`, which imports it and depends on it, and the toolkit destroys the app two stacks at once, which succeeds only if it deletes the consumer first, since CloudFormation refuses to delete an export in use.
- Then it checks the toolkit's deploy and rollback actions, `Toolkit.Deploy` and `Toolkit.Rollback` (K.3-D13), on stacks of their own:
  - the toolkit deploys an app like the destroy check's, `walle-compare-app-producer-<random>` and `walle-compare-app-consumer-<random>`, two stacks at once, writing an outputs file, which must parse to what the CLI's `--outputs-file` writes for the same stacks; and a redeploy must report both unchanged, with no approval asked;
  - a stack, `walle-compare-loop-<random>`, gets a change that replaces an SSM parameter, deployed with rollback disabled, which must ask whether to roll back and then deploy with rollback enabled (K.3-D5);
  - when the region's bootstrap stack is version 23 or later, which rolling back needs, the stack is left `UPDATE_FAILED` by a deployment with rollback disabled, then deployed with rollback, which must ask, roll back and deploy; then left `UPDATE_FAILED` again and rolled back by `Toolkit.Rollback`, which a second time must fail with `NoRollbackableStacks`;
  - then the stack's template loses its resources, and the deployment must delete it (`CDK_TOOLKIT_W5022`);
  - last, when the region is bootstrapped, the CLI prepares the change set of the fixture corpus's `two-empty-stacks` first stack, deployed as `walle-compare-asset-<random>`, whose template is an asset, with `--method=prepare-change-set`, which publishes it, and the toolkit executes it with `ExecuteChangeSetDeployment`.
  - Without a bootstrap stack of version 23 or later, walle says so and skips the steps that roll back and the last.
- The first two stacks hold only `AWS::CloudFormation::WaitConditionHandle` and `AWS::CloudFormation::WaitCondition` resources, the destroy check's only `AWS::CloudFormation::WaitConditionHandle` resources, and the third a Lambda function, its role, which has no permissions, and the custom resource, all of which cost nothing at rest; the actions' stacks add a standard SSM parameter and the CDK's metadata resource, which cost nothing at rest either; only the actions' last step has assets, so the region needn't be bootstrapped for the others.
- The stacks are deleted at the end, whatever happened; if deleting one fails, walle says so, and it must be deleted by hand.
- The toolkit's steps run through `internal/tools/deploycheck`, which can also be run on its own.
- Credentials and the region are found as for `./walle compare lookups`.

`./walle compare assets` needs credentials for a real AWS account whose region is bootstrapped with the default qualifier, and creates and deletes a stack and objects in the staging bucket.

`./walle compare assets` checks that file assets published by either tool deploy with the other (H.2-D9):

```bash
./walle compare assets --profile <profile> --region eu-west-2
```

- It writes an assembly with one stack, `walle-compare-assets-<random>`, whose Python Lambda function's code is a zip directory asset holding `index.py` and an executable `run.sh`, behind a custom resource whose handler fails unless `run.sh` is executable, and a plain file asset beside it.
- The toolkit publishes both assets, and the CLI deploys the stack, which must succeed, so Lambda took the toolkit's zip with `run.sh`'s mode; each object must then have one version, so the CLI found it published.
- Then the code changes, and the CLI's deployment publishes it; the toolkit must find every asset published, and publishing them must upload nothing.
- Last, the toolkit zips the changed code, and its zip must hold the same entries as the CLI's `.cache` zip: the same names, CRCs, sizes and modes; a difference in their order is reported, not failed, since the asset's key, not its bytes, decides what is published (H.2-D3).
- The stack and every version of the test objects are deleted at the end, whatever happened; if deleting fails, walle says so, and they must be deleted by hand.
- The toolkit's steps run through `internal/tools/assetcheck`, which can also be run on its own.
- Credentials and the region are found as for `./walle compare lookups`.

`./walle compare images` checks that a container image asset published by either tool is found published by the other (H.3-D10); it needs the same account and region, and docker running, and pushes and deletes images in the container assets repository:

```bash
./walle compare images --profile <profile> --region eu-west-2
```

- It writes an assembly with one stack, `walle-compare-images-<random>`, which is never deployed, holding one container image asset built from a Dockerfile, `FROM scratch` with one file copied in.
- The toolkit publishes the image, and the CLI's `cdk publish-assets --unstable=publish-assets` must then succeed and push nothing, so that the image's push time in ECR is unchanged.
- Then the image changes, and the CLI publishes it; the toolkit must find it published, and publishing it must push nothing.
- The pushed images are deleted from the repository at the end, whatever happened; the local images both tools built are left for `docker image prune`.
- The toolkit's steps run through `internal/tools/assetcheck`, as for `./walle compare assets`.

`./walle compare validate` checks that the toolkit's online validation reports what the CLI's `cdk validate --unstable=validate` reports, and that both leave nothing behind (M.10-D9); it needs credentials for a real account, and creates and deletes change sets and the empty stacks they make, but deploys nothing:

```bash
./walle compare validate --profile <profile> --region eu-west-2
```

- It writes two assemblies, each with one stack that doesn't exist: `walle-compare-validate-ok-<random>`, a wait condition handle, and `walle-compare-validate-bad-<random>`, an SSM parameter with a property its type doesn't have, which CloudFormation's early validation rejects.
- The toolkit's `Validate` must pass the first, and fail the second with a violation of its resource `Bad` in a report named `CloudFormation`; the CLI must pass the first, and fail the second, naming the same resource and description.
- After each tool's validation, neither stack may exist; one that does is deleted at the end, whatever happened.
- The toolkit's steps run through `internal/tools/deploycheck`'s `validate-app`.

`./walle compare orphan` checks that a resource the toolkit's `Orphan` detaches from its stack survives the stack's deletion (M.5-D10); it needs credentials for a real account, and creates and deletes a stack and an S3 bucket, but doesn't use the CDK CLI:

```bash
./walle compare orphan --profile <profile> --region eu-west-2
```

- It writes an assembly with one stack, `walle-compare-orphan-<random>`, holding an empty S3 bucket of the same name and a Lambda function, with a role that has no permissions, whose environment references the bucket by `Ref` and by `Fn::GetAtt`, so that all three of `Orphan`'s steps run; none of it costs anything at rest.
- The toolkit deploys the stack, and orphans the bucket, which must leave the stack holding only the function and its role, and report the bucket's name as its import identifier; it then destroys the stack, and the bucket must still exist.
- The bucket is deleted at the end, and the stack too if it is left, whatever happened; if deleting either fails, walle says so, and it must be deleted by hand.
- The toolkit's steps run through `internal/tools/deploycheck`'s `deploy-app`, `orphan-app`, `status`, `destroy-app`, `bucket` and `delete-bucket`.

`./walle compare refactor` checks that the toolkit's `Refactor` moves a resource between two stacks without replacing it; it needs credentials for a real account and a region bootstrapped with the default qualifier at version 28 or later, and creates and deletes two stacks and an S3 bucket, but doesn't use the CDK CLI:

```bash
./walle compare refactor --profile <profile> --region eu-west-2
```

- It writes two assemblies of the same two stacks, `walle-compare-refactor-from-<random>` and `walle-compare-refactor-to-<random>`, each holding an SNS topic, since CloudFormation allows no empty stack: in one the first stack also holds an empty S3 bucket with a generated name, and in the other the second does, under another logical ID; none of it costs anything at rest.
- The stacks have the roles aws-cdk-lib's default synthesizer gives them, so the refactor runs through the bootstrap stack's deploy role, found for an environment-agnostic stack.
- The toolkit deploys the first assembly, and refactors to the second, which must report the bucket's move alone; deploying the second again must then change nothing, and its output must name the bucket the first deployment made.
- Both stacks are deleted at the end, and the bucket with them, whatever happened; if deleting them fails, walle says so, and they must be deleted by hand.
- The toolkit's steps run through `internal/tools/deploycheck`'s `toolkit-stack`, `deploy-app`, `refactor-app`, `destroy-app`, `bucket` and `delete-bucket`.

`./walle compare watch` checks that the toolkit's `WatchDeploy` picks up a change to an app and hotswaps it; it needs credentials for a real account, and creates and deletes a stack, but doesn't use the CDK CLI:

```bash
./walle compare watch --profile <profile> --region eu-west-2
```

- It writes an app directory holding an assembly with one stack, `walle-compare-watch-<random>`, a Lambda function whose inline code returns `v1`, with a role that has no permissions, so none of it costs anything at rest, and a file, `app.txt`, that stands for the app's source.
- The toolkit deploys the stack, then watches the app directory by a hotswap: the first deployment must be a no-op; then the function's code changes to return `v2` and `app.txt` is written, and the watch must hotswap the change, so that the function returns `v2` while CloudFormation still holds the first template.
- The stack is deleted at the end, whatever happened; if deleting it fails, walle says so, and it must be deleted by hand.
- The toolkit's steps run through `internal/tools/deploycheck`'s `deploy-app`, `watch-app`, `invoke`, `skip` and `destroy`.

The content types file assets are uploaded with come from a table, `internal/assets/mime_gen.go`, generated from the type lists of the mime package upstream's cdk-assets-lib uses, at the version its `yarn.lock` resolves.
`./walle upstream mime` downloads that package from the npm registry, keeps its lists in `cmd/walle/internal/mimetypes`, and regenerates the table, which `./walle check` verifies against them; until it has run, the table is empty, and every file asset but a zip is uploaded as `application/octet-stream`.
