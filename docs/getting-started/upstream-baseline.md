# Upstream baseline

The Go port is translated from one fixed commit of the TypeScript library, not from whatever `main` happens to be. Every behaviour question is settled by reading the code at this commit.

|                       |                                                                                                                                                   |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- |
| Repository            | [aws/aws-cdk-cli](https://github.com/aws/aws-cdk-cli)                                                                                             |
| Commit                | [`00fb6f633ebd6f4693afd4bc2e1519d6b53e0091`](https://github.com/aws/aws-cdk-cli/tree/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091)                    |
| Package               | [`@aws-cdk/toolkit-lib`](https://github.com/aws/aws-cdk-cli/tree/00fb6f633ebd6f4693afd4bc2e1519d6b53e0091/packages/%40aws-cdk/toolkit-lib) 1.42.0 |
| Cloud assembly schema | v54                                                                                                                                               |
| Bootstrap template    | v32                                                                                                                                               |
| IO message codes      | 119                                                                                                                                               |
| Owner                 | AJ Beck                                                                                                                                           |

The commit is two commits past the `@aws-cdk/toolkit-lib@v1.42.0` release tag. Neither of those commits touches `packages/@aws-cdk/toolkit-lib`, so the package source is exactly the 1.42.0 release.

The same commit is pinned in code as `upstream.Commit` in [`cmd/walle/internal/upstream`](../../cmd/walle/internal/upstream/upstream.go). A change to one must change the other.

## Reading the source at the baseline

```bash
git clone https://github.com/aws/aws-cdk-cli.git
```

```bash
git -C aws-cdk-cli checkout 00fb6f633ebd6f4693afd4bc2e1519d6b53e0091
```

## Fixtures

`internal/fixtures/testdata` holds toolkit-lib's test fixtures at the baseline. [Its README](../../internal/fixtures/README.md) says what is included and what is left out. Refresh it with:

```bash
./walle upstream fixtures
```

## Moving the baseline

Moving the baseline is a deliberate change, made in one pull request:

1. Update `Commit` and `ToolkitLibVersion` in `cmd/walle/internal/upstream/upstream.go`, and the table above.
2. Run `./walle upstream fixtures` and review the fixture diff.
3. Review the upstream changes between the old and new commits in areas already ported, and record what was carried over or deliberately not.

A weekly job that reports upstream changes against the baseline is planned, but not built yet.
