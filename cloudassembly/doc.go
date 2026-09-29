// Package cloudassembly reads cloud assemblies, the cdk.out directories a CDK app synthesizes: the manifest and artifact types, loading, and stack selection.
//
// The package is being built.
// It tracks the cloud assembly schema version pinned in docs/getting-started/upstream-baseline.md, [SchemaVersion].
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
