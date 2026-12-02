# The example app

A hand-written cloud assembly of two stacks, `Network` and `Service`, which depends on it, for the runnable examples in the `toolkit` package.

- `cdk.out` is the assembly, as a CDK app's synthesis would write it, without the files the examples don't read.
- `deployed/Network.template.json` is the template the `Network` stack had before its bucket was versioned, for the example of a diff against a local file.

The account in the stacks' environment is the placeholder AWS documents for examples.
