---
name: Brief
about: One piece of work, written so a session can do it from this issue alone
---
## Outcome

What is true when this is done, in one or two sentences.

## Context

Links only: the `.claude/rules` files and headings it touches, the upstream files it ports at the pinned commit (`https://github.com/aws/aws-cdk-cli/blob/<commit>/packages/...`), and the issues and PRs it builds on.

## Scope

In: the files, packages or behaviour this changes.
Out: what it does not touch, with the issue that has it.

## Acceptance criteria

- [ ] Each one observable by a reviewer: a test, a command's output, a message code and payload, a `./walle compare` run.

## Decided

- What AJ decided for this issue, in words, with the date (AJ, YYYY-MM-DD).

## Open for AJ

- Each choice the issue leaves open, for the session to present with a recommendation.

## Ships as

`type(scope): subject`
