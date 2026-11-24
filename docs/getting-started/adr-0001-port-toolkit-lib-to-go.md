# ADR 0001: Port the AWS CDK Toolkit Library to Go

- **Status:** Accepted
- **Date:** 2026-09-28
- **Amended:** 2026-09-28, the package layout gains `cdkerr`, `iohost/console` and `internal/iohelper`, and the default host may read the process environment ([Epic A, EA-1](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/6), [A.1](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/7), [A.5](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/11))
- **Amended:** 2026-09-29, test fixtures are synthesized by a Go CDK app in the repository, and the schema canary is deferred ([Epic B, EB-3](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/14), [B.7](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/106), [#20](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/20))
- **Amended:** 2026-10-03, the library reads process globals in two more documented places: a CDK app's environment, and AWS credential resolution ([Epic C, EC-2](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/21), [Epic D, ED-2](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/30))
- **Amended:** 2026-10-04, the library also reads `AWS_ENDPOINT_URL_S3_FOR_CLOUDFORMATION`, as upstream does ([F.3-D4](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/44))
- **Amended:** 2026-10-05, the library reads process globals in one more documented place: the notices' default HTTP client, which reads the proxy environment ([M.7](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/99), M.7-D5)
- **Amended:** 2026-10-05, the library also reads `CDK_S3_FORCE_PATH_STYLE`, and `AWS_ENDPOINT_URL_S3` or `AWS_ENDPOINT_URL` for a loopback host, to choose S3's addressing, as upstream does ([H.2-D7](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/63))
- **Amended:** 2026-10-05, the docker CLI and container image executables inherit the process's environment, and `CDK_DOCKER` names the CLI, as upstream reads it ([Epic H, EH-2](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/61), [H.3-D2](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/64))
- **Amended:** 2026-10-06, the CDK CLI's own commands and executables that toolkit-lib doesn't contain are outside the port: `cdk migrate` and its `cdk-from-cfn` generator, and the `docker-credential-cdk-assets` helper ([M.8](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/100), [H.4](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/65))
- **Amended:** 2026-10-20, the Licensing consequence points to ADR 0002, which decides the licence ([L.6](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/104))
- **Upstream baseline:** `@aws-cdk/toolkit-lib` 1.42.0, [aws/aws-cdk-cli@00fb6f6](https://github.com/aws/aws-cdk-cli/tree/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091)
- **Tracking:** [Epic 0: Decide and set up](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/1), [0.1](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/2)

## Decision

We will build a full native Go port of the AWS CDK Toolkit Library (`@aws-cdk/toolkit-lib`) as an idiomatic Go module, following the Google Go Style Guide rather than mirroring the TypeScript structure.
Every upstream feature is in scope.
We build the deploy core first (the MVP), and the remaining features follow in priority order.
The backlog lives in [project 2](https://github.com/orgs/asteroid-computing/projects/2), one epic issue per area with a sub-issue per item.

The rest of this record summarises the assessment behind the decision: what the port covers, what does not translate directly, how the Go design differs, and what it costs.

## Context

All of our CDK applications are written in Go, using `aws-cdk-go` through jsii.
The programmatic toolkit AWS publishes for driving synth, diff, deploy and destroy is TypeScript only.
AWS has no Go option and none planned: the jsii toolkit promised in [RFC 300](https://github.com/aws/aws-cdk-rfcs/blob/main/text/0300-programmatic-toolkit.md) never shipped, the jsii-published `cli-lib-alpha` was removed in [aws/aws-cdk-cli#905](https://github.com/aws/aws-cdk-cli/pull/905), and the request for a jsii build ([aws/aws-cdk-cli#957](https://github.com/aws/aws-cdk-cli/issues/957)) is p2 with no votes.

### What the port covers

toolkit-lib is a thin public facade (`Toolkit`, 14 actions) over a large engine, and the `cdk` CLI is now mostly a front end on top of it.
A faithful port also brings in five sibling packages.

| Package                 | Lib LOC | Test LOC | Role                                                    |
| ----------------------- | ------: | -------: | ------------------------------------------------------- |
| `toolkit-lib`           |  37,596 |   53,298 | Actions, IO, synth, AWS auth, deploy, hotswap, diagnose |
| `cdk-assets-lib`        |   4,484 |    3,087 | File and container asset build and publish              |
| `cloudformation-diff`   |   4,273 |    4,822 | Template diff, IAM and security-group change tables     |
| `cloud-assembly-schema` |   3,058 |      886 | Manifest types and JSON Schemas (v54)                   |
| `cloud-assembly-api`    |   2,515 |    1,235 | Assembly loading, artifacts, nested assemblies          |
| `cli-plugin-contract`   |     222 |      — | Plugin types                                            |

About 3k lines disappear in Go (SDK client wrappers and hand-copied SDK types).
Every AWS API toolkit-lib calls exists in aws-sdk-go-v2.

The scope is toolkit-lib and what it calls, not the CDK CLI's own commands and executables.
`cdk migrate` is the CLI's, and toolkit-lib exports no migrate API, so it isn't ported; users run it from the pinned CLI, and toolkit-lib's `migrate.json` reader is ported (G.13).
The `docker-credential-cdk-assets` helper ships in the separate `cdk-assets` npm package, not in toolkit-lib, which only writes a docker config that names it; users of the Docker credentials file install that package, as CLI users do.

### Upstream activity

In the twelve months to the baseline, toolkit-lib had 258 commits and 67 releases, accelerating to about 30 commits a month.
The churn concentrates in deployments, the toolkit facade, cloud-assembly loading and AWS auth, which are the parts a port must contain.
The public API has been additive only since 1.0, and the IO message registry has a written compatibility contract (only a message's `code` and `data` are stable), so mirroring the upstream API release by release is practical.

### What does not translate directly

- **Synthesis still needs Node.**
  Go CDK apps run aws-cdk-lib through jsii, which starts a Node child process.
  A Go toolkit removes Node from the toolkit, not from synthesis.
  Deploying from an existing `cdk.out` is fully Node-free.
  The same holds for our tests: the fixtures upstream keeps only as TypeScript apps, and our own, are synthesized by a Go CDK app in the repository, which needs Node only to regenerate them.
- **Credential plugins** are npm modules loaded with `require()` at runtime.
  They become a Go interface, with `credential_process` as the migration path.
- **File watching.** chokidar watches recursively and reports readiness; fsnotify does neither, and needs a file descriptor per watched path on macOS.
- **Diff output** depends on JavaScript key order, `JSON.stringify`, jsdiff hunk boundaries and chalk escape codes.
  We port the diff semantics and define our own golden output rather than chase byte parity.
- **The resource spec database** the diff loads is 15 MB of JSON with no Go package.
  A generator extracts the replacement and scrutiny flags the diff uses, for every top-level property, embedded with `go:embed` as 627 KB of text, 85 KB gzipped, which adds about 650 KB to a binary that diffs (J.1-D2, J.1-D3, #71).
- **The manifest schema version** increments on every schema change, and the loader rejects newer majors.
  A canary that synthesizes with each new aws-cdk-go release finds out before anyone upgrades: Dependabot opens a pull request for the fixture app within about a day of each release, and the Fixtures workflow regenerates the fixtures with it and runs `./walle check` ([#20](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/20)).
- **Previously deployed templates** can be YAML with CloudFormation short-form tags, so the port needs a YAML reader that understands them.

Asset hashes are computed by aws-cdk-lib at synth time and read from the asset manifest, so asset zips only need to be deterministic within Go, not byte-identical to the TypeScript output.

## Go design

The public surface stays small and the engine lives in `internal/`.

```text
toolkit/          Toolkit, sources, actions, options, results
cdkerr/           Error, Kind and sentinel errors, shared by every package
cloudassembly/    manifest and artifact types, loading, stack selection; no IO messages
iohost/           Host interface, Message, Request, Level, message codes and payloads, slog host
iohost/console/   the default (non-interactive) host and the terminal host, with the activity printers
cfndiff/          template diff model, the diff, the change-set overlay, IAM and security-group changes, and rendering
toolkittest/      recording Host and fixture helpers for tests
internal/         iohelper (sending messages, spans), synth (producing assemblies), awsauth, deploy, assets, workgraph, bootstrap, contextprovider, cfntemplate (templates as values, JSON and YAML), cfnstack (deployed stacks and their templates, which deploy, diff, drift, destroy and rollback share), stackevents (a stack's events during an operation, which deploy, destroy, rollback and diagnosis share), diagnose (diagnosing failed deployments and change sets, and describing change sets, which deploy, bootstrap and diff share), lock, jsonjs (JSON as JavaScript writes it), spec, notices (fetching, caching and filtering CDK notices, with a port of node-semver's range matching), refactor (detecting moved and renamed resources, which diff and refactor share), hotswap (deploying changes through the resources' own APIs)
```

Imports run one way.
The error type has its own leaf package because the engine and `cloudassembly` create toolkit errors, and `toolkit` imports both, so a `toolkit.Error` would be an import cycle ([A.1](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/7)).
`iohost` imports `cloudassembly` for payloads that carry stacks, so `cloudassembly` cannot send IO messages: code that loads an assembly while reporting progress lives in the engine.
The hosts that render messages live in `iohost/console`, which imports `iohost`; the engine never imports it, and `toolkit` imports it only to pick the default host ([EA-1](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/6)).

Where the TypeScript shape and Go idiom disagree, Go idiom wins:

| Upstream (TypeScript)                                                | Go port                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                 |
| -------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `Toolkit extends CloudAssemblySourceBuilder`                         | A `*toolkit.Toolkit` struct; sources are package functions. No inheritance.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| Props bags with optional fields, several booleans defaulting to true | One option struct per action whose zero value is the default; default-true flags are inverted (`DisableLookups`) rather than `*bool`.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| Discriminated unions (`DeploymentMethod`, `BootstrapSource`)         | Sealed interfaces with an unexported marker method.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| async/await, `Promise.all`, `p-limit`, no cancellation               | Synchronous methods taking `ctx` first; concurrency stays inside; cleanup, and requests that start a CloudFormation operation, run under `context.WithoutCancel` ([G.10-D4](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/56)).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| `ToolkitError` subclasses with symbol brands and `isXError()`        | One `*cdkerr.Error` with a `Kind`, sentinel values for `errors.Is`, documented per function; a failed deployment's error carries its diagnosis as `Error.Diagnosis`, where upstream's carries only its text ([G.9-D2](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/55)).                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| `IIoHost` with 119 message codes                                     | `iohost.Host` (`Notify`, `Request`), safe for concurrent use; generated typed message codes; an slog adapter.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |
| `process.env`, `process.cwd()`, TTY checks inside the library        | Explicit options; the library never reads process globals, except `console.Default`, the host used when the caller passes none; a CDK app's subprocess, and the docker CLI and container image executables, which inherit the process's environment, and the CLI named by `CDK_DOCKER` (EH-2, H.3-D2); AWS credential resolution, which reads what the Go SDK's default resolution reads unless the caller passes its own `aws.Config`; the notices' default HTTP client, `http.DefaultClient`, whose transport reads `HTTPS_PROXY` and `NO_PROXY` unless the caller passes its own `NoticesOptions.HTTPClient`; `AWS_ENDPOINT_URL_S3_FOR_CLOUDFORMATION`, the S3 endpoint written into the URL of an uploaded template, as upstream reads it (F.3-D4); and `CDK_S3_FORCE_PATH_STYLE`, and `AWS_ENDPOINT_URL_S3` or `AWS_ENDPOINT_URL` when it names a loopback host, which make S3 clients use path-style addressing for an emulator, as upstream reads them (H.2-D7). |
| Coloured strings inside results                                      | Structured results; rendering is a separate step.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                       |
| jest and SDK client mocks                                            | The `testing` package and `cmp`; real SDK clients against an `httptest` fake; `testing/synctest` for pollers.                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                           |

## Compatibility with the TypeScript CLI

During migration the `cdk` CLI and this toolkit will act on the same accounts and working directories, so these must match exactly: the bootstrap contract (stack `CDKToolkit`, its outputs, the `/cdk-bootstrap/<qualifier>/version` parameter and version gates), role assumption and placeholder replacement, change-set naming (`cdk-deploy-change-set`), asset destinations and existence checks, the `cdk.out` lock files, `cdk.context.json` semantics, and the account cache under `~/.cdk/cache`.

## Upstream defects

The assessment found defects in the baseline that the port must decide to fix or mirror, one by one, as their epics are built.
Those verified against the source include: `synth`'s `validateStacks` defaulting to false despite documenting true; placeholder detection using `indexOf(...) > 1`, which turns a value starting with `${AWS::Region}` into `WONTHAPPEN`; the message registry key `CDK_TOOLKIT_I4509` emitting code `I4592`; the drift span starting with the diff code; and Cloud Control hotswap never waiting for its asynchronous update.
The default is to fix and document the divergence.

Decided so far:

- **Mirrored:** upstream writes YAML with the `yaml-1.1` schema but reads it with the `core` schema, so a string such as `"0o17"` is written unquoted and read back as the number 15 (F.2-D5, #43).
  Fixing the writer would change the bytes sent to CloudFormation and the hash of an uploaded template; fixing the reader would make diff disagree with upstream's.
  The defect doesn't reach the diff's verdict: a deployed template read back with 15 and a new one holding `"0o17"` compare equal, because the diff's equality gives `"0o17"` the number 15, as upstream's does (EJ-2, [#70](https://github.com/asteroid-computing/aws-cdk-toolkit/issues/70)).
  It still shows as the old value when something else in the same property changes, and in IAM statement comparisons, which have no such coercion (J.4).
- **Mirrored:** hotswap's Lambda and ECS waits keep upstream's limits, 600 s and ECS's override, as an exception to G.10's rule that the port's waits are bounded only by the context, since ECS's limit is a public option (M.1-D7, #93).
- **Fixed, and worth knowing:**
  - The example permissions boundary that bootstrap creates is the bootstrap template's, which denies creating roles and users without the boundary; upstream's code creates one that denies nothing (E.2-D3, #39).
    Both tools reuse the policy when it exists and never rewrite it.
  - Bootstrapping warns that a deployed permissions boundary is removed only when it is, because no boundary was given and the other parameters take the template's defaults; upstream warns of it whenever no boundary is given, though the parameter keeps its previous value (E.2-D2, as amended, #39).
  - A deployment executes the change set it prepared, by its ARN; upstream finds it again by name after approval, so it executes whatever another deployment of the stack has put there meanwhile (G.1-D6, #47).
  - A direct deployment of a stack paused in a failed state asks for a rollback first, as a change-set deployment does, rather than sending an update CloudFormation refuses; and one onto an empty REVIEW_IN_PROGRESS stack, which a change set left, deletes it and creates the stack, where upstream fails (G.2-D2, G.2-D3, #48).
  - An unchanged deployment through a change set is skipped, with no change-set calls; upstream prepares every change set with execute false, which its skip check refuses, so cdk deploy never skips, and a stack with nested stacks is updated every time (G.6-D2, #52).
  - A rollback succeeds only when the stack ends rolled back; upstream counts a rollback whose events showed no failure as a success, whatever status the stack ends in, so that a missed event, as when reading events is throttled, reports a failed rollback as done and the deploy action redeploys onto a stack that still needs one (G.7-D2, #53).
  - A work-graph limit below 1 is refused before anything starts; upstream's run starts nothing and never settles, which a concurrency of zero reaches through `??` defaults in publish-assets and deploy (I.1-D4, #68).
  - A dependency cycle in the work graph is found before anything starts; upstream deploys or destroys every stack outside the cycle first (I.1-D6, #68).
  - Removing the waits the work-graph builder adds for display never removes a publish's wait for its build; upstream's can, with just-in-time builds, so that a container image is pushed before it is built (I.1-D7, #68).
  - Only a deletion that fails is a failed deployment; upstream's destroyStack wraps every error as `StackDestroyFailed`, so that a refused `DeleteStack`, such as for a stack with termination protection, or an access-denied error, loses its cause (G.8-D3, #54).
  - Declining a destroy's confirmation fails with a `KindAborted` error, Code `DestroyAborted`, as the CDK CLI turns it into one; upstream's library returns success with no stacks, so a caller can't tell a declined destroy from an empty selection (G.8-D4, #54).
  - A negative destroy concurrency is refused before synthesis; upstream's `concurrency || 1` lets it through, and the work graph then starts nothing and never settles (G.8-D5, #54).
  - A destroyed stack's environment in the result is the one it was destroyed in, resolved, as upstream's `PhysicalStack` documents; upstream's is the manifest's, `unknown-account` and `unknown-region` for an environment-agnostic stack (G.8-D6, #54).
  - Termination protection is set when the change set is executed; upstream sets it when the change set is created, which protects the empty stack of a new one, so that declining the deployment can't clean it up (G.1-D7, #47).
  - The deploy action writes its outputs file once, when it returns, however it returns; upstream writes it after each stack that gets far enough, so that stacks finishing together write it at the same time, and a deployment that fails early leaves an earlier run's file (G.11-D3, #57).
  - An outputs file that can't be written is joined with the deployment's error, or returned beside the result of a deployment that succeeded; upstream's write error replaces the deployment's (G.11-D4, #57).
  - Two selected stacks with one name fail the deploy action before anything is deployed, when an outputs file is asked for; upstream writes the outputs of whichever finished last (G.11-D6, #57).
  - One asset's failed build or publish fails only its own work; upstream's publisher keeps every failure it has had, so that one failure fails every later build and publish of the same manifest (EH-5, #61).
  - The 50 KiB limit on a template passed inline is measured in bytes, as CloudFormation measures it, not in UTF-16 code units, so a template with enough text outside ASCII is uploaded rather than rejected (F.3-D2, #44).
  - A file asset with several destinations is packaged once, its zip made or its command run a single time for all of them; upstream packages it for each destination, concurrently, racing to rename into one cache file and running an executable twice (H.2-D4, #63).
  - Where cross-account publishing is forbidden, an object in a bucket another account owns isn't taken as published, so the publish runs and refuses the bucket; upstream's existence check reads no owner, so a moved bucket that holds the key prunes the publish and the stack deploys from another account's object (H.2-D5, #63).
  - A bucket whose default encryption is aws:kms:dsse gets an aws:kms:dsse encryption header on upload; upstream recognizes only AES256 and aws:kms, so a policy that requires the header denies the upload (H.2-D6, #63).
  - A publish event names the asset it is about, its percentage is that entry's own progress, 0 until it finishes and 100 when it succeeds or fails, and its prefix is its own stack's name; upstream never sets the asset, counts builds and publishes against one total, so that it passes 100%, and takes the prefix from the first stack (H.2-D8, #63).
  - Container images log in to each ECR registry once per action, for builds and publishes alike, and a failed login is tried again; upstream logs in once per stack's asset manifest, so a three-stack app logs in to one registry three times, its publishers racing (H.3-D3, #64).
  - A container image's build always leaves a local image, and each destination's publish tags and pushes it; upstream's build does nothing when its own destination has the image, so on a fresh machine a second destination that lacks it finds no image to push (H.3-D4, #64).
  - An executable image source's command line and stderr reach the host as CDK_TOOLKIT_I5271, and a command that prints no image name, or more than one line, fails saying so; upstream shows neither and passes the output to docker tag, which fails obscurely (H.3-D5, #64).
  - Build messages keep their text, an executable's command reads as a command line, and a missing repository's error names the stack environment's account; upstream's build messages are the event's type, and its error names the base credentials' account (H.3-D9, #64).
  - Every message of the rollback inside a deploy carries the deploy action; upstream's carry rollback, the monitor's included, which only a host that filters by action notices (K.3-D8, #82).
  - A stack's span ends when the stack fails too, in deploy, rollback, destroy and bootstrap, and so do drift's span and an asset's build and publish spans; upstream ends them only on success, so a host timing them waits for an end that never comes (K.3-D10, #82).
  - Drift detection reads every page of a stack's drift records; upstream reads the first only, so on a stack with more resources than a page holds the rest are reported unchecked and their drift is never seen (K.5-D1, #84).
  - A stack's drift detection error names the stack; upstream's doesn't say which stack failed (K.5-D6, #84).
  - Garbage collection's tagging of an isolated S3 object keeps the object's other tags; upstream replaces its tag set with the isolated tag, though untagging keeps them (M.3-D7, #95).
    An object that has S3's limit of 10 tags already is left untagged, with a warning, so it is never marked or deleted, and the pass goes on.
  - An isolated tag whose time is blank counts as no tag, so the asset is tagged again with the current time and gets the whole buffer; upstream reads a value of white space as 1970, old enough to delete, and never tags again an asset whose tag is empty (M.3-D13, #95).
  - An empty ListImages page with a next token follows the token; upstream's loop asks for the same page again until the context ends (M.3-D14, #95).
  - Only the images whose tagging succeeded are counted as tagged; upstream counts its failures too (M.3-D15, #95).
  - Orphan refuses a stack whose creation failed, ROLLBACK_COMPLETE or ROLLBACK_FAILED, before anything changes, since there is nothing to orphan; upstream's first step deletes it and creates it afresh from the deployed template, orphaning new resources while the originals are gone or untouched (M.5-D4, #97).
  - The diff compares a string and a number as numbers, and never two strings, nor a string and null, a boolean or a list; upstream's rule makes "1.10" equal "1.1" and "0" equal false, so cdk diff hides a real change (J.2-D4, #72).
  - The diff splits a short-form Fn::GetAtt at its first dot, as the long form has it; upstream splits at every dot, so the two forms of one attribute differ, and a property can be reported as replaced (J.2-D6, #72).
  - Removing a resource's Metadata leaves the diff without a metadata difference; upstream's change-set overlay throws, so cdk diff and the approval of a change-set deploy fail (J.3-D3, #73).
  - The security tables sort on their cells' text, whether or not colour is on; upstream sorts the coloured cells, so with colour every removal comes before every addition (J.4-D6, #74).
  - A policy statement whose effect is unknown, such as one inside an Fn::If, counts as broadening, added or removed; upstream doesn't count an added one as broadening, so the default approval level doesn't stop for it (J.4-D7, #74).
  - The diff's table rows are coloured after they are sorted, so their order is the same with colour on or off; upstream sorts the coloured rows (J.5-D9, #75).
  - A deployment with rollback disabled whose change set replaces a resource executes the change set approved again, with rollback enabled, once CDK_TOOLKIT_I5050 confirms it; upstream removes it and executes a new one nobody approved, though rollback is a parameter of the execution, not of the change set (K.3-D5, #82).
  - A stack with no resources that deploy deletes is deleted polling at the deployment's StackEventPollingInterval; upstream passes only the role, so a caller who raised the interval to stay under rate limits polls at the defaults (K.3-D9, #82).
  - A directory asset's zip lists its entries sorted by name, and a symbolic link that makes a cycle fails the zip, naming the link; upstream's are in fast-glob's breadth-first order, though its comment says they are sorted, and it follows a cycle as deep as the system resolves links, zipping the files again at every level (H.2-D3, #63).
    The zip's bytes needn't match the CLI's, since both tools check and upload the key the asset manifest's hash names.
  - A zip that fails for any reason removes its temporary file; upstream's leaves it beside the target (H.2-D3, #63).
  - An asset existence check cut short by cancellation returns the context's error, so a cancelled pruning stops; upstream, which has no cancellation, counts every failure to check as not published (H.2-D9, #63).
  - Online validation's change set gets the parameters a deployment would send, deployed values kept with UsePreviousValue and the template's defaults for the rest, as J.6-D8 has the diff's; upstream's gets the defaults alone, so an existing stack is validated with values a deployment wouldn't send, and one with a parameter without a default can't be validated at all (M.10-D4, #102).
  - An error from the host during a stack's online validation fails the action, as in every other action; upstream's catch reports it as CDK_TOOLKIT_W9602 to the host that just failed, and goes on (M.10-D7, #102).
  - An online validation violation's template path is the stack's template file; upstream's is "<stack name>.template.json", which names no file for a stack in a stage (M.10-D8, #102).
  - Garbage collection refuses a negative rollback or created buffer before any call, naming the option; upstream checks neither, so a negative rollback buffer counts as none, and a negative created buffer puts the cutoff in the future, protecting nothing, not even the assets a deployment has just uploaded (M.3-D4, #95).
    Part 1 has no public action, so internal/gc's Collect refuses it.
  - Garbage collection's errors keep their causes, with upstream's codes, so that errors.As finds an access-denied error; upstream passes the error where its ToolkitError takes a message, so only its text is kept, stringified again at each wrapping (M.3-D5, #95).
  - A failed background refresh of garbage collection's active set is kept, and the next batch's wait returns it at once, StackRefreshFailed with its cause, so no further batch is processed; upstream's refresh fails as an unhandled promise rejection, and the next batch times out 10 minutes later without the cause (M.3-D8, #95).
  - Each orphan step sends the parameters of the template it deploys, each keeping its deployed value; upstream builds them from the app's template while it deploys the deployed one, so a parameter only the deployed template declares takes its default, updating what reads it, and one only the app's declares fails the step (M.5-D3, #97).
  - Orphan writes a resolved value into an Fn::Sub string as it is; upstream's String.prototype.replace reads "$$", "$&", "$`" and "$'" in it as replacement patterns, so the resource that referenced it gets an altered value (M.5-D5, #97).
  - An orphan construct path matches the resource at the path itself as well as those below it, and each resource is listed once; upstream matches only those below it, so an L1 construct's path matches nothing, and lists a resource once for each overlapping path (M.5-D6, #97).
  - A change-set-only property takes a change-set detail's values only when the detail is for the whole property, its Path absent or /Properties/<Name>; upstream also takes those of a detail below the property, so the diff shows an element's value as the property's (J.3-D5, #73).
  - AWS::IAM::RolePolicy, UserPolicy and GroupPolicy take their principal from RoleName, UserName or GroupName, so their statements reach the security diff and can broaden; upstream reads principals only from Roles, Users and Groups, so these three types are invisible to it, and one granting everything deploys unasked (J.4-D8, #74).
  - The inputs that make upstream's IAM and security-group extraction throw a TypeError, such as a policy without a PolicyDocument or a null statement, yield no statement or rule, so FullDiff and DiffTemplate no longer return an error; upstream fails the diff (J.4-D10, #74).
    A non-string managed-policy ARN is compared as JSON text, where upstream's is added and removed on every diff, and broadens; a null Condition equals a missing one.
  - The diff renderer shows every changed value, descending only when both sides are objects; upstream prints nothing for a boolean that changes, throws on null against an object, and writes null as undefined (J.5-D6, #75).
  - The diff formatter reads each resource's aws:cdk:path from its metadata, old then new, where the paths it is given have none, as upstream documents; upstream's loop iterates the wrong object and adds nothing (J.5-D7, #75).
  - Diagnose uses the toolkit's bootstrap stack name, as deploy, rollback, bootstrap and destroy do; upstream's falls back to CDKToolkit unless each call names it, so the warning about the bootstrap version reads the wrong stack (M.9-D3, #101).
  - Notices about Node versions match only when the caller gives NodeVersion, since a Go library has no Node process to read; upstream always matches with process.version (M.7-D4, #99).
  - A toolkit stack whose bootstrap version isn't a number gives no bootstrap component for notice filtering; upstream records it as NaN and warns that it can't coerce it (M.7-D10, #99).
  - The diff formatter computes each nested stack's diff once per node of the tree; upstream caches diffs by name, so two new nested stacks with one logical ID under different parents share the first one's diff (J.6-D3, #76).
  - The diff's change set is cleaned up as a deployment's is, deleting a REVIEW_IN_PROGRESS stack only when no change sets are left on it; upstream deletes the stack whenever it didn't count as existing, taking with it change sets someone prepared (J.6-D7, #76).
  - The diff's display filter removes only the CheckBootstrapVersion rule from the Rules difference, and keeps the rest when it differs; upstream hides every change to Rules beside that rule, so cdk diff and the deploy approval omit a changed rule (J.6-D4, #76).
  - The mangled-character re-diff keeps the import marking and, after J.8, the moves, and the diff in the payload and the result is the one shown; upstream's re-diff loses the import flag, and its result keeps the unfiltered, unmangled diff (J.6-D5, #76).
  - The diff's change set gets the parameters a deployment with the same StackParameters would send, deployed values kept by default; upstream's gets the template's defaults, so a parameter deployed with another value shows as changing back, and one without a default fails the change set (J.6-D8, #76).
  - FormattedDiff.Security carries the security diff's text, empty without security changes; upstream fills it with the whole stack diff's text (J.6-D10, #76).
  - Cloud Control hotswaps wait for their update, polling GetResourceRequestStatus, and a failed update fails as HotswapFailed with the status message and error code; upstream returns once the request is accepted, so it reports success before the update finishes and never reports a failure (M.1-D6, #93).
  - Each hotswap operation's calls carry its own user agent, per call; upstream appends and removes it on the shared SDK configuration while operations run at once, so their calls carry each other's (M.1-D12, #93).
  - The diff describes the change sets CloudFormation created for nested stacks before it deletes the stack's diff change set, since deleting it deletes them; upstream deletes it first, so its nested descriptions race the deletion and can find them gone, and the port, which waits for the deletion, would always lose (J.6-D13, #76).
  - Detecting moved and renamed resources reads templates CloudFormation would reject leniently: a member of null reads as missing, an Fn::GetAtt that is neither a list nor a string names no resource, a Resources or Outputs section or a deployed template that isn't an object reads as empty, and an Fn::ImportValue of an Object.prototype name such as toString is no export; upstream throws a TypeError, iterates an array's or a string's elements, or finds the prototype's member (#202, #78).
  - A changed nested stack that isn't CDK-managed, without aws:asset:path metadata, is a change hotswap can't make, so fall-back mode deploys it through CloudFormation; upstream fails with a TypeError reading it (#205, #93).
  - Every hotswap operation runs to its end before the stack fails; upstream's Promise.all rejects at the first error and leaves the other updates running unwatched (#205, #93).
- **To fix, decided and not yet built:**
  - Import's stripped template is a copy, so the deploy that follows it, and its approval's diff, see the synthesized template with its Outputs and metadata; upstream strips the artifact's cached template, so a stack whose template isn't published as an asset never gets them (G.13-D5, #59).
  - The resource migration message, CDK_TOOLKIT_I5002, has no stray quotes; upstream's text wraps its quoted string in single quotes (G.13-D6, #59).
  - A log line, CDK_TOOLKIT_I5033, gives its time as 15:04:05, as stack events do (G.4-D7); upstream's form depends on the machine's locale (G.14-D7, #60).
  - A migration file the caller names that is missing or malformed fails before any AWS call, naming the file; upstream swallows the error and deploys as usual, which then fails to create the resources it should have imported (G.13-D3, #59).
  - A resource migration through a change set that isn't executed is refused before anything changes, naming the file; upstream prepares the import change set, reports success and deletes migrate.json, though nothing was imported (G.13-D4, #59).
  - An import into a stack that must be rolled back first cleans up its change set, sends CDK_TOOLKIT_E3900 and fails with Code ImportNeedsRollback, naming the stack and its status and pointing to Toolkit.Rollback; upstream leaves the change set and reports an internal error that asks users to report a bug (G.13-D10, #59).
  - The template the body parameter adds for upload is published before the diff's change set is created, in K.7 with the deploy's; upstream adds it to a builder it discards, so the change set refers to an object never uploaded and falls back (J.6-D9, #76).
  - The deploy approval's diff includes nested stacks, so the permission change is the most severe in the tree; upstream's reads the root alone, so a role added inside a nested stack deploys under the default broadening policy without a question (J.7-D2, #77).
  - After the deploy loop's rollback, CDK_TOOLKIT_I5060 asks again, with the re-read templates and the new change set, before the retry's change set is executed, unless it has no changes; upstream asks once, before the rollback, so changes the approved diff didn't show deploy unasked (J.7-D5, #77).
    It revisits K.3-D6, subject to K.3-D13's real-account check of the inferred mechanism.
  - A REVIEW_IN_PROGRESS stack's deployed template is empty, without a GetTemplate call, recorded on F.4's Template; upstream calls GetTemplate, though its own comment says such a stack has no template (J.7-D6, #77).
  - An environment-agnostic stack's refactor moves are looked up by its resolved environment; upstream looks them up by the manifest's unknown environment, so they are never shown (J.8-D2, #78).
  - Refactor move locations use the stack's CloudFormation name, the root's header keeping its display name; upstream builds them from the display name, so a stack in a stage or with its own stackName never has its moves marked (J.8-D3, #78).
  - Diagnosis's CloudTrail identities come from every page of ListStackResources; upstream's single DescribeStackResources returns the first 100 resources only, so the errored calls of the rest's principals are dropped as unrelated (G.12-D4, #58).
  - The stopped ECS tasks diagnosis shows are the service's, those of group service:<name>, newest first; upstream's fallback lists the whole cluster's and takes the first, so in a shared cluster it reports another service's task (G.12-D5, #58).
  - The ECS log window is 30 minutes before the failure to 2 minutes after it, from now only without a timestamp; upstream always reads from now, so a diagnosis more than 30 minutes later misses the failure's logs (G.12-D6, #58).
    The custom-resource windows are mirrored and documented.
  - FilterLogEvents follows nextToken up to 10 pages, keeping the last 50 lines and the count of the rest; upstream reads one page, so an empty first page reports no logs, and past 1000 events the lines shown are the oldest (G.12-D7, #58).
  - A failure to find a stack's log groups is sent as CDK_TOOLKIT_E5035 and never replaces the stack's result; upstream's finder runs in a finally, so its error replaces the deployment's and fails a successful deployment (G.14-D3, #60).
  - Stopping the log monitor reads once more, under context.WithoutCancel, before CDK_TOOLKIT_I5034; upstream's deactivate loses the events logged since its last read (G.14-D4, #60).
  - The log-group finder makes no STS call for the partition, which nothing it uses reads; upstream makes one per stack, whose failure fails the finder (G.14-D5, #60).
  - A Lambda function's referenced log group whose name isn't a string is skipped; upstream passes the object to FilterLogEvents as a name (G.14-D6, #60).
  - An ECS task definition whose family can't be found is a non-hotswappable change, so fall-back mode deploys it through CloudFormation; upstream reads a property of undefined and fails the stack (M.1-D11, #93).
  - Watch's patterns expand braces and refuse extglobs with a KindToolkit error naming the pattern, as stack patterns refuse them; upstream's picomatch matches extglobs (M.2-D5, #94).
  - A failed deployment in watch is sent as an error message with its text and the deployment's diagnosis, and the loop goes on; upstream drops it, saying the deployment shows it, which it doesn't (M.2-D9, #94).
  - Garbage collection reports each failed chunk, and each failed object or image from the response, naming it and the reason, counts only what was deleted, at its own size, carries on, and returns an error at the end giving the number not deleted; upstream sends failures at debug level, or carries on, and counts each chunk as the batch's first (M.3-D6, #95).
  - A declined garbage-collection confirmation, CDK_TOOLKIT_I9210, is a KindAborted error with Code DeletionAborted; upstream's arrives as a failure, its cause lost (M.3-D5, #95).
  - After an environment's refactor, the finalizing deploy deploys, forced, only that environment's local stacks the refactor changed; upstream deploys every stack of the app after each environment, sending other environments' templates before their refactors have run (M.4-D1, #96).
  - Refactor carries on through the environments, then returns their errors joined, each naming its environment, a decline as KindAborted; upstream turns every failure into a message and resolves, so cdk refactor exits 0 when every environment failed (M.4-D3, #96).
  - Refactor builds its stack definitions only after the dry-run, ambiguity and confirmation checks; upstream builds them first, so a dry run uploads large templates to the staging bucket, or fails in an environment that isn't bootstrapped (M.4-D4, #96).
  - Refactor finds the deploy role for environment-agnostic stacks by comparing resolved environments; upstream compares the manifest's, so it finds none and runs on the base credentials (M.4-D5, #96).
  - Refactor's waits poll DescribeStackRefactor every 6 s, bounded by the context, and a failed execution's message names its ExecutionStatus; upstream's stop at 600 s while CloudFormation carries on, and its message prints the creation status (M.4-D7, #96).
  - Refactor measures its template limit in bytes, as F.3-D2 does for deploy, and its messages carry no colour; upstream measures UTF-16 code units, so a template with enough text outside ASCII is passed inline and rejected (M.4-D10, #96).

## Consequences

- **Effort.**
  The MVP (synth, list, diff, deploy, destroy, rollback, bootstrap, file and container assets) is estimated at 55–80 engineer-weeks, about 5–7 months with three engineers, ±40%.
  The remaining features add about 25–35 engineer-weeks.
- **Ongoing cost.**
  Tracking upstream is estimated at 0.5–1 FTE: reviewing each release for fixes in ported areas, new message codes and schema bumps.
  AJ Beck owns it.
  The baseline is pinned ([upstream baseline](upstream-baseline.md)), and `./walle upstream report` supports the review: it opens an issue for each toolkit-lib release with what changed in the areas the port mirrors.
- **Node** remains a requirement for synthesizing Go CDK apps, but not for deploying an existing `cdk.out`.
- **Licensing.**
  The port is a derivative of Apache-2.0 code.
  [ADR 0002](adr-0002-licence-and-upstream-attribution.md) records its licence, Apache-2.0, and how files derived from upstream are attributed.

## Alternatives considered

- **A scoped native port** of only the deploy core.
  Cheaper to track, but leaves the remaining features to a later decision; the full port builds that core first anyway.
- **A Go facade over a Node sidecar** running the TypeScript library (5–8 engineer-weeks, near-zero upstream tracking).
  It keeps full parity from day one, but keeps Node in the deploy path and gives a Go API only at the surface, with payloads crossing a process boundary.
