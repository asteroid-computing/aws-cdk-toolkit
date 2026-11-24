// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package cloudassembly reads cloud assemblies, the cdk.out directories a CDK app synthesizes: the manifest and artifact types, loading, stack selection, and the construct tree.
//
// The package is being built.
// It tracks the cloud assembly schema version pinned in docs/getting-started/upstream-baseline.md, [SchemaVersion].
//
// # Loading
//
// [Load] reads an assembly and every assembly nested in it into an [Assembly], which holds the [Artifact] of each manifest entry: stacks, asset manifests, the construct tree and nested assemblies.
// It mirrors upstream's CloudAssembly, as toolkit-lib loads it, with these differences:
//
//   - Nested assemblies load with their parent, not on first use, so every accessor is free of errors and a broken nested assembly fails [Load].
//     So does a second construct tree, which upstream reports only when asked for the tree.
//   - The version check's message leaves out upstream's "You need at least CLI version X", which names a version of the TypeScript CLI.
//   - There is no option to skip enum checks: upstream's only applies to schema validation, which it never runs in production.
//
// Artifacts keep the order toolkit-lib sees them in, which is not sorted by dependency: the manifest's order, except that IDs that are JavaScript array indexes come first.
// Loading sends no IO messages; the toolkit reports what it loads.
//
// # Stack selection
//
// [Assembly.SelectStacks] chooses the stacks an action works on, as upstream's stack selection does: by strategy, by patterns matched against each stack's hierarchical ID, and with the stacks they depend on or that depend on them.
// It sends no IO messages: [Selection.Added] lists the stacks the expansion added, for the toolkit to report.
//
// Patterns are matched with the standard library's [path.Match], one "/"-separated segment at a time, and a "**" segment matches any number of segments.
// Upstream matches them with picomatch, and the two agree on "*", "**", "?", classes such as "[a-z]" and "[^a]", escapes, and leading "!"s.
// A class written "[!a]" is not a negation in either: picomatch compiles it to a regular expression class that includes "!", and path.Match reads it the same way, so "[!A-Z]*" matches IDs that start with a capital or a "!".
// They differ where picomatch has syntax path.Match lacks:
//
//   - A brace expansion, such as "{Dev,Prod}/*", or an extglob, such as "!(Canary)", is an error.
//     Matched literally, it would match nothing, and as an exclusion it would exclude nothing.
//   - A POSIX class, such as "[[:alpha:]]", is not one.
//   - "*" and "?" match a leading ".", which picomatch's do not; a stack's ID does not start with one.
//
// Upstream's StackCollection is a plain []*Stack.
//
// # The construct tree
//
// [Assembly.ReadTree] reads the construct tree, upstream's tree.json, on demand rather than at load, because it can be large and only some actions use it.
// It returns its error, where upstream logs at trace level and carries on without a tree; a caller that only uses the tree to improve its messages should do the same.
// [ConstructLibraryVersion] finds the version of aws-cdk-lib an app was built with.
//
// [Stack.ResourceMetadata] finds the construct that defines a resource, from the stack's metadata rather than the tree, as upstream does.
//
// # Placeholders
//
// A stack's role ARNs and an asset's destinations can hold ${AWS::Region}, ${AWS::AccountId} and ${AWS::Partition}, which only the deployment knows.
// [ResolvePlaceholders] replaces them, looking up only the values a string needs.
// It fixes an upstream defect: upstream misses a placeholder at the start of a string, or one character in, and writes "WONTHAPPEN" in its place.
// [FileDestination.Resolve] and [DockerImageDestination.Resolve] resolve an asset destination, whose own region, when it has one, stands for ${AWS::Region}.
//
// # Asset entries
//
// [AssetManifest.Entries] expands an asset manifest into one [AssetEntry] per asset and destination, as upstream's cdk-assets AssetManifest.entries does: the unit the toolkit builds, publishes and reports on (EH-1).
// Upstream's select, DestinationPattern and list, which only the cdk-assets command line uses, are not ported (H.1-D5).
//
// # Wire types
//
// [Manifest] and [AssetManifest], and the types they contain, are the manifests exactly as they are on disk: upstream's cloud-assembly-schema interfaces.
// They decode and encode with encoding/json/v2.
//
//   - An optional field is the Go zero value when upstream leaves it out, and is left out again when encoding.
//     Upstream treats an absent field and its zero value alike, with one exception: a stack's notification ARNs, where absent and empty differ, and so do a nil and an empty Go slice.
//   - Where the schema lets a field take one of several shapes, told apart only by a sibling field, the field keeps its raw JSON ([jsontext.Value]).
//     Accessors decode it on demand: [ArtifactManifest.StackProperties] and the like for an artifact's properties, and [MetadataEntry.Message] and the like for a metadata entry's data.
//     A context provider's query stays raw for the provider to decode.
//     Values of a type this package does not know, such as metadata a construct library invented, survive a decode and encode untouched.
//   - Objects whose member order upstream depends on, such as the artifacts, are an [OrderedMap].
//
// The types are written by hand, following upstream's.
// A test checks them against upstream's JSON Schemas, copied into testdata/schema by `./walle upstream schema`: every property of every schema definition must have a Go field, and every Go field a property.
package cloudassembly
