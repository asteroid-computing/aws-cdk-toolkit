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

It fails at the first problem it finds, in this order: gofmt drift, generated code that is out of date, then for each module `go vet`, `go vet` with `GOOS=windows` (CI runs on Linux, so this is what type-checks the Windows-only files), [staticcheck](https://staticcheck.dev/docs/), `go test -race` and `go mod tidy -diff`.

## Modules

`./walle check` covers three Go modules:

- `github.com/asteroid-computing/aws-cdk-toolkit` at the root is the library.
  Its `go.mod` should list only what the library itself needs, because every consumer inherits it.
- `github.com/asteroid-computing/aws-cdk-toolkit/cmd/walle` is the task runner.
  It is a separate module so that its dependencies, such as kong and staticcheck, never reach the library's consumers.
  Developer tools are pinned there with `tool` directives.
  Add one with `go -C cmd/walle get -tool <package>@<version>`.
- `github.com/asteroid-computing/aws-cdk-toolkit/cmd/docker-credential-cdk-assets` is the docker credential helper container image builds use to pull from registries listed in a CDK Docker credentials file; its package documentation describes it.
  It is a separate module so that its Secrets Manager and ECR clients never reach the library's consumers, and it doesn't depend on the library's module.
  Its `go.mod` must have no `replace` directives, because `go install <package>@<version>` refuses a module that has them.
  Its tests use a small `httptest` stand-in for AWS of their own, rather than `internal/awsfake`.

The fixture app in `internal/fixtures/apps` is a fourth module, which the gate doesn't build; see [Fixtures](#fixtures).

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

## Comparing with the CDK CLI

`./walle compare` checks the toolkit against the TypeScript CDK CLI.
It needs the CLI release `mise.toml` pins: the one built from the [upstream baseline](upstream-baseline.md) commit, which `mise install` provides, with Node.
`./walle check` never runs it.

`./walle compare actions` runs the CLI's `ls` and `synth` and the toolkit's `List` and `Synth` on every assembly in the fixture corpus, and fails if what they report differs:

```bash
./walle compare actions
```

- It needs no AWS credentials: given an assembly directory as its app, the CLI synthesizes nothing.
- `cdk ls --long --show-dependencies --json` must print the stacks `List` returns, without their metadata.
- `cdk synth --exclusively --json <stack>` must print, byte for byte, the template `Synth` reports for that stack alone, and `cdk synth --exclusively <stack>` the same template as YAML.
- Besides the fixtures, it checks an assembly whose template, `internal/cfntemplate/testdata/yaml-corpus.template.json`, holds values that are awkward to write as YAML.
  If you change the corpus, regenerate `yaml-corpus.yaml` beside it, which a test compares with the toolkit's YAML: copy the template into a directory as `Corpus.template.json`, beside the `manifest.json` that `writeYAMLCorpus` in `cmd/walle/compare_actions.go` writes, run the pinned CLI's `cdk synth --app <dir> Corpus --no-notices`, and save its output without the final newline it adds after the template.
- Both check the assembly's validation report and the stacks' annotations, so they must also pass or fail alike for each stack: by default, with the CLI's `--strict`, and with its `--ignore-errors`.
- It runs on copies of the fixtures in a temporary directory, because the CLI can leave a lock file behind; on a mismatch, walle keeps the directory and prints its path.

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

## The docker credential helper against a real account

An opt-in test runs the docker credential helper's `get` against a real account, with the credentials and region of its environment, as docker would run it.
It has two cases, each skipped unless its variable is set, as it is in CI:

- `DOCKER_CREDENTIAL_TEST_SECRET_ID` names a Secrets Manager secret whose string is a JSON object holding a test registry's login in its `username` and `secret` fields.
- `DOCKER_CREDENTIAL_TEST_ECR_ROLE_ARN` names a role in a second account that the environment's credentials can assume, and that may call `ecr:GetAuthorizationToken`; the helper assumes it and fetches a login to that account's registry.

```bash
cd cmd/docker-credential-cdk-assets
AWS_PROFILE=<profile> AWS_REGION=eu-west-2 DOCKER_CREDENTIAL_TEST_SECRET_ID=<secret> DOCKER_CREDENTIAL_TEST_ECR_ROLE_ARN=<role ARN> go test -run RealAccount -v
```

It checks that the helper succeeds and writes a login with a user and a secret, and never prints either.
Upstream's integration test `cdk-assets-docker-credential.integtest.ts` does the same for the ECR case.
