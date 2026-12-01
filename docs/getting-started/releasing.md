# Releasing

The library is released as one Go module, `github.com/asteroid-computing/aws-cdk-toolkit`, with one version for the whole project, tagged `vX.Y.Z` on `main` (L.5, #91).
[release-please](https://github.com/googleapis/release-please) cuts each release, through its official action, from the Conventional Commits that land on `main`.

## How a release happens

1. Every push to `main` runs the Release workflow, [`.github/workflows/release-please.yaml`](../../.github/workflows/release-please.yaml).
   release-please reads the commits since the last release and keeps one release pull request open, titled `chore(main): release X.Y.Z`, which adds the version's section to `CHANGELOG.md` and moves `.release-please-manifest.json`.
   Each later push to `main` rewrites that pull request, so it always proposes everything merged so far.
2. The release pull request runs the same checks as any other, since release-please opens it with a GitHub App's token rather than the default `GITHUB_TOKEN`, whose pull requests start no workflows.
3. Merging the release pull request is the release.
   The next run tags `vX.Y.Z` on the merge commit and creates the GitHub release, with the version's changelog section as its notes.
4. The same run then appends to the release's notes the line `./walle upstream baseline` prints, naming the upstream commit and the toolkit-lib version the release was translated from (L.5-D1), with `gh release edit`.
   The line is built from `upstream.Commit` and `upstream.ToolkitLibVersion` in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go), the pin's source of truth, so a release always names the pin of the commit it was tagged on.
   It goes in the GitHub release rather than `CHANGELOG.md`, since release-please rewrites the release pull request on every push to `main` and would drop a hand edit.
5. The tag is the module version, so `go get github.com/asteroid-computing/aws-cdk-toolkit@vX.Y.Z` resolves to it.
   No file in the repository carries the version: `internal/buildinfo` reads it back from a consumer's build, for `CDK_TOOLKIT_VERSION` and the AWS user agent.

Only the owner merges a release pull request.
It stays open between releases, and merging it early releases whatever `main` holds at that moment.

## Versions

- **Semantic versions of our own,** independent of upstream's numbers (L.5-D1).
  The project stays at `v0.x` while the API settles, so a release makes no compatibility promise until `v1`.
- **The first release is v0.1.0.**
  With no earlier release to compare against, release-please proposes `initial-version` from `release-please-config.json`; without it, it would propose `1.0.0`.
- **The next version comes from the commits since the last release.**
  Before `1.0.0`, a `feat` bumps the minor version, and so does a breaking change (`feat!:`, or a `BREAKING CHANGE:` footer), because `bump-minor-pre-major` is set; anything else bumps the patch version.
- **`v1` is a deliberate step,** not something a commit triggers: a commit whose body has the footer `Release-As: 1.0.0` makes release-please propose exactly that version.
- **From `v2`, Go needs a `/v2` suffix on the module path,** which release-please doesn't add, so a major version past 1 needs a module-path change first.

The repository is private for now (L.5-D6), so a consumer sets `GOPRIVATE=github.com/asteroid-computing` and gives git credentials for GitHub before `go get`.

## What goes in the changelog

release-please writes `CHANGELOG.md` from the commit subjects on `main`.
Pull requests are squash-merged, so each lands as one commit whose subject is the pull request's title, which is why titles follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/), as AGENTS.md asks.

- `feat`, `fix`, `perf` and `revert` commits are listed, grouped by type, with breaking changes first; `docs`, `test`, `ci`, `chore`, `refactor`, `build` and `style` commits are left out.
- A commit that touches only `cmd/walle` or `internal/fixtures/apps` is left out of the changelog and of the version bump (`exclude-paths`), since those are separate modules that are never released.
- The first release's section lists every listed commit since the repository began.

## The first release

v0.1.0 waits for the open MVP stacks to merge, for L.6's licence files (#104), and for `main` to be green (L.5-D6).
Until then the release pull request stays open and unmerged.

## Checks on the release pull request

The Release checks job in [`pull-request.yaml`](../../.github/workflows/pull-request.yaml) runs only on the release pull request, whose head branch is `release-please--branches--main`, beside the checks every pull request runs.
Both checks are `./walle` commands, so they run on a laptop too.

- **The pre-release checklist,** `./walle release check`, fails when:
  - `LICENSE` or `NOTICE` is missing or empty at the repository root;
  - `NOTICE` doesn't name `upstream.Commit`, the upstream commit pinned in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go);
  - the library's `go.mod` has a `replace` directive, which a consumer's build ignores;
  - `README.md` or a package comment still says "is being built", "are being built", "no usable API" or "not yet usable".
- **API compatibility,** `./walle release gorelease`, runs [`gorelease`](https://pkg.go.dev/golang.org/x/exp/cmd/gorelease) with the version the release pull request proposes, read from `.release-please-manifest.json`, and the latest earlier `vX.Y.Z` tag as the base.
  It fails when the version is too small for the API change, and says what version it would accept.
  It fetches the base version from the Go module proxy, so it needs the network, and it needs every tag fetched, which the job does with a full checkout.
  It does nothing when there is no earlier tag, as before v0.1.0, or when the manifest's version is already tagged, as on `main`, and it fails in a shallow clone, which may lack the tags.

## Mistakes

A tag, once pushed, is never moved or deleted: the Go module proxy and anyone who fetched it may already hold that version.
A bad version is fixed by a patch release, whose `go.mod` has a `retract` directive for the bad one.

## The release GitHub App

The Release workflow, and the Fixtures workflow's commit to a Dependabot pull request, act as the organisation's release GitHub App, with an installation token minted per run by [actions/create-github-app-token](https://github.com/actions/create-github-app-token).

- The App's client ID and private key are the organisation secrets `RELEASE_PLEASE_CLIENT_ID` and `RELEASE_PLEASE_PRIVATE_KEY`, which this repository must be given access to.
- A workflow run that Dependabot starts sees only Dependabot secrets, not Actions secrets ([GitHub's documentation](https://docs.github.com/en/code-security/dependabot/troubleshooting-dependabot/troubleshooting-dependabot-on-github-actions)), so the Fixtures workflow needs the same two as organisation Dependabot secrets too.
- The App's installation on this repository needs read and write access to contents, pull requests and issues; each workflow narrows its token to what it uses.
- The Fixtures workflow mints its token only in a job of its own, which runs on a fresh runner and executes nothing from the pull request; the job that runs the fixture app and its new dependencies references no secret, and hands the regenerated fixtures over as an artifact.
