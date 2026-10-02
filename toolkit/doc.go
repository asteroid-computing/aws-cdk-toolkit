// Package toolkit synthesizes, diffs, deploys and destroys AWS CDK apps: a Go port of @aws-cdk/toolkit-lib.
//
// The package is being built.
// Its design, and how it maps upstream's TypeScript API into Go, are recorded in docs/getting-started/adr-0001-port-toolkit-lib-to-go.md.
//
// # Context
//
// A [ContextStore] holds the context an app is synthesized with, including the values context lookups find.
// [AppContext] keeps it as the CLI does, in an app directory's cdk.json and cdk.context.json, and writes cdk.context.json byte for byte as the TypeScript CLI writes it, so the two can take turns on one app without needless changes to the file.
// It differs from upstream's CdkAppMultiContext in one way: it reads the user's ~/.cdk.json only when the caller names the file, because the library never reads process globals such as the home directory.
// [FileContext] writes a final newline, which upstream's does not, so that every file this package writes has the same form.
package toolkit
