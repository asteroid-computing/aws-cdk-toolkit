# AGENTS.md

Guidance for coding agents, and for people, working in this repository.

## What this is

A native Go port of [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/main/packages/%40aws-cdk/toolkit-lib), the TypeScript library behind the AWS CDK CLI.
The decision and its reasoning are in [ADR 0001](docs/getting-started/adr-0001-port-toolkit-lib-to-go.md).
The port is translated from one pinned upstream commit, recorded in [upstream baseline](docs/getting-started/upstream-baseline.md).
When asking how something should behave, read the upstream source at that commit, not upstream `main`.

## Where things are written

- **Doc comments say what the code is and does; other comments say why the code does what it does where its names cannot.**
  Every comment is about the code it sits on and stays true while that code is unchanged, so none cites an issue, a PR, an ADR or a decision, tells the history or holds a TODO; the reason for a project decision is its rule's "Because", and work still to do is an issue.
- **`.claude/rules/<area>.md` holds the rules that apply now**, one file per area, which load when a session works on that area's paths.
  Each rule is a statement, one sentence that starts "Because", and links to the issues and PRs behind it.
  A rule is edited in place, and git is its history.
- **An issue is the brief for one piece of work** (`.github/ISSUE_TEMPLATE/brief.md`), and the project board is the order.
- **A decision is written where it applies:** an answer for one issue goes in that issue's Decided section, in words with the date; a lasting rule is an edit to its `.claude/rules` file once the code exists; direction not yet built goes in its epic's Decided section.
- **There are no new ADRs.**
  From 2026-11-19 a new decision is recorded in its issue's Decided section, in words with the date, and in `.claude/rules/<area>.md` once the code it governs exists; it is never an ADR amendment or a new ADR (AJ, 2026-11-19).
  The one exception is the rewrite of ADR 0001 that moves the upstream baseline to toolkit-lib 1.46.1, already under way on that date, which is the ADRs' last amendment.
  The ADRs in `docs/getting-started` still describe what was built before then, until each area's rules move into `.claude/rules`; where a rules file covers an area, it wins.
- **This file** holds what applies everywhere.

## Layout

- `toolkit/`, `cdkerr/`, `cloudassembly/`, `iohost/`, `iohost/console/`, `cfndiff/`, `toolkittest/`: the public packages, laid out as ADR 0001 sets out.
  The engine goes under `internal/`.
- `internal/fixtures/`: the fixture corpus, embedded, with helpers for tests.
  `testdata` is copied from upstream by `./walle upstream fixtures`, and `synth` is synthesized from the Go CDK app in `internal/fixtures/apps` (its own Go module) by `./walle fixtures synth`.
  Both are generated; never edit them by hand.
- `iohost/codes_gen.go` and `internal/iohelper/spans_gen.go`: the message codes and span definitions, generated from upstream's registry by `./walle upstream codes`.
  Never edit them by hand.
- `internal/spec/resources.tsv`: the CloudFormation resource facts the diff reads, generated from `@aws-cdk/aws-service-spec` by `./walle upstream spec`.
  Never edit it by hand.
- `internal/assets/mime_gen.go`: the file extensions' content types, generated from the `mime` package's type lists by `./walle upstream mime`.
  Never edit it by hand.
- `internal/bootstrap/bootstrap-template.yaml`: the CDK CLI's bootstrap template, copied from upstream by `./walle upstream bootstrap`.
  Never edit it by hand.
- `cmd/walle/`: the developer task runner, its own Go module.
  `internal/upstream` holds the upstream pin.
- `docs/getting-started/`: the ADRs (`adr-NNNN-slug.md`), which take no new decisions, and developer documentation.
  All documentation goes here for now.
- `.claude/rules/`: the rules that apply now, one file per area.
- `.github/workflows/`: CI, which runs `./walle check`, and the release workflow.
- `release-please-config.json`, `.release-please-manifest.json` and `CHANGELOG.md`: release-please's configuration, and the files its release pull request writes.
  Never edit the manifest or the changelog by hand; see [releasing](docs/getting-started/releasing.md).

## Standing rules

- **Use walle, not raw go commands, for repository-wide tasks.**
  `./walle check` is the gate CI runs; it must pass before a commit.
  `./walle --help` lists the rest.
  See [development](docs/getting-started/development.md).
- **Go 1.27, no GOEXPERIMENT.**
  `encoding/json/v2` is on by default in 1.27, and the library uses it.
- **Keep the library's `go.mod` lean.**
  Every consumer inherits it.
  Developer tools and their dependencies belong in `cmd/walle/go.mod`, as `tool` directives.
- **Read the package documentation, and the rules files for its paths, before changing a package.**
  Package docs say what the package does, including where it deliberately behaves differently from upstream; the project's reasons are in the area's rules file, or, until the area has one, in the ADRs and the issues.
- **Follow the [Google Go style guide](https://google.github.io/styleguide/go/)** (guide, decisions, best practices).
  Where the TypeScript shape and Go idiom disagree, Go idiom wins; ADR 0001 lists the standing translations.
- **Comments follow the Google Go Style Guide** (https://google.github.io/styleguide/go/guide#clarity, https://go.dev/doc/comment).
  A doc comment says what the package, type or function is and does, for anyone using it: what it returns or does, its special cases, its units, its errors, and whether it is safe for concurrent use.
  A comment in a function body explains why the code does what it does where its names cannot, and never restates what the code already says: why an ignored error is safe, what an empty `switch` clause is for, what a line that looks common but is not does.
  Every comment is about the code it sits on and stays true while that code is unchanged: none cites an ADR, an issue, a PR, a decision or a question, including this repository's item and decision IDs such as `K.3`, `K.3-D9` or `EJ-1`, tells the history, or holds a `TODO`, `FIXME`, `XXX` or `BUG` note, because work still to do is an issue; an external fact the code depends on (for example `golang/go#22682`) may be named, and so may the upstream file a port follows.
  Directives (`//go:build`, `//go:generate`, `//go:embed` and the rest, https://go.dev/wiki/Comments) are code, not comments.
  Comments are written one sentence per line, never wrapped, unlike the style guide's column limit (see below).
  New and changed comments follow this rule now; existing comments are cleaned up one area at a time, after that area's rules file lands, so don't strip citations from code a change doesn't otherwise touch.
- **Attribute what we didn't write.**
  Every Go file starts with the licence header, and a file that ports upstream code adds its derivation line; `./walle headers` adds it, and `./walle check` enforces the header.
  Material copied verbatim carries no header, and a Licence note in a README beside it instead.
  See [ADR 0002](docs/getting-started/adr-0002-licence-and-upstream-attribution.md).
- **Surface decisions, don't make them silently.**
  When a change needs a choice the code, docs, rules or upstream don't settle, raise it with the options, your reasoning and a recommendation, then stop.
  Once the owner agrees, record the answer where it applies (see "Where things are written"), never as an ADR or an ADR amendment.

## Working in a session

- **The issue body is the brief.**
  Read it with `gh issue view N`, with every rules file and upstream file it links to.
  If the brief is not enough to do the work, ask; do not fill the gap yourself.
- **An issue is ready when a session that has never seen the conversation that planned it could do the work from it alone, and everything it builds on has merged.**
  The project board's Ready status marks it, and a session starts only on a Ready issue (AJ, 2026-11-19).
  AJ moves an issue to Ready, and so does the session that manages the project board, for the issues of a session AJ has started or asked for (AJ, 2026-12-01).
  An issue written before the brief template is rewritten as a brief when it comes up to be worked on, with any decision it cites by number written out in words, or replaced by a link to the rules file and heading that now holds it.
- **Scope stays the issue's.**
  Anything found along the way becomes a follow-up issue, its body naming the source issue and PR; do not widen the PR.
- **A change to a rule** is proposed in the PR as an edit to its `.claude/rules` file, and listed in the PR body as a choice for the owner.

## Line length and formatting

- **scut owns the layout of Go and Markdown files.**
  It runs as a Claude Code hook after every edit, so write the content and let it settle the formatting; don't hand-format, and don't undo what it changes.
  To run it yourself, use `scut format go <file>...` or `scut format markdown <file>...`, and add `--check` to verify without writing.
  In CI, the gofmt step of `./walle check` is the backstop for Go.
- **Never soft wrap.**
  Don't break a line to fit a column width, in any file or message: code, comments, Markdown, YAML, shell, commit messages or pull request descriptions.
  A line is as long as its content needs, and breaks go only where the structure calls for them.
  The one hard limit is a commit subject line, at 72 characters.
- **One sentence per line, in comments and Markdown prose.**
  Start every sentence on a new line, and never split a sentence across lines.
  A diff then shows the sentence that changed rather than a whole reflowed paragraph, and a sentence moves as one line.
  The rendered output is unchanged, because Markdown and godoc join consecutive lines into one paragraph.
  The practice goes back to Brian Kernighan; see [Semantic Linefeeds](https://rhodesmill.org/brandon/2012/one-sentence-per-line/).
- **In a Markdown list item, each further sentence goes on its own line, indented to the item's text,** so it stays part of the item.

## Commits and pull requests

Commits follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/), scoped by the area they change: `toolkit`, `cdkerr`, `cloudassembly`, `iohost`, `cfndiff`, `fixtures`, `walle`, `docs`, `ci`.
For example: `feat(cloudassembly): load nested assemblies`.

Work is tracked in the [aws-cdk-toolkit project](https://github.com/orgs/asteroid-computing/projects/2).
Each epic is an issue, and its items are sub-issues.

Pull request titles should follow the same [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/) format as commits.
For example: `feat(cloudassembly): load nested assemblies`.
A squash merge makes the title the commit on `main`, and release-please builds the changelog and the next version from those commits, as [releasing](docs/getting-started/releasing.md) explains.
A pull request body says `Closes #N` only when merging it finishes issue N, because GitHub closes the issue on merge wherever the words appear; otherwise it says `Refs #N`.

A pull request is shipped in one pass: commit, push and open it as a draft, run `/code-review high` on it and fix the real findings, and wait for CI to pass, fixing what fails.
Then mark it ready for review with `gh pr ready N`, each layer of a stack included, so that a draft is a pull request still being worked on and a ready one waits only on AJ (AJ, 2026-12-02).
A pull request that needs another step before it can merge, such as a real-account run, stays a draft until that step passes.
Then ask AJ to confirm the merge, and merge only on that yes, which covers only the pull requests it names: `gh pr merge N --squash`.
A layer of a stack is merged with `gh stack merge N --yes --squash`, since `gh pr merge` can't merge one, and that also merges every unmerged layer below N, so the request names each of them.
