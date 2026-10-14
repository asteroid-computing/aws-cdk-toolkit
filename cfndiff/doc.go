// Package cfndiff computes and renders the difference between two CloudFormation templates, as `cdk diff` does.
//
// It holds what upstream's @aws-cdk/cloudformation-diff holds (EJ-1): the model, the diff, and, as their items are built, the change-set overlay (J.3), IAM and security-group changes (J.4), the renderer (J.5) and the table of moved resources (J.8).
// So far it has the model, [FullDiff] without a change set, [DiffTemplate] and [Equal] (J.2).
// It imports only internal/spec, for the resource facts, and internal/cfntemplate, for template values, and never iohost, cloudassembly or toolkit, which import it.
//
// # Template values
//
// Every template value is internal/cfntemplate's: nil, a bool, a float64, a string, a []any or an [*Object], whose members keep JavaScript's order (EJ-2).
// [Object] is an alias of cfntemplate.Object, so callers can type-switch on *cfndiff.Object and use its methods, and it encodes as JSON in its members' order.
// Templates are read through cfntemplate, never through encoding/json into a map, which would lose the key order that orders the model's collections.
//
// CloudFormation's rules, which upstream's diff defines, are here: [Equal]'s coercions and its DependsOn rule, normalization, and replacement propagation.
// JavaScript's rules, which upstream gets from the language, are cfntemplate's: Number(string) as cfntemplate.StringToNumber, the default sort's order as cfntemplate.CompareStrings, and JSON.stringify as cfntemplate.FormatJSON (EJ-4).
//
// # The model
//
// The model is plain data with exported fields, since code outside the package annotates, filters and builds differences, as toolkit-lib, hotswap and drift do upstream (EJ-3).
// One [Difference] type serves every section, and a property's difference is one with its Impact set, as upstream's PropertyDifference is one with a changeImpact (J.2-D2).
// A missing value and a null one stay distinct, through HasOld and HasNew.
// A [Collection] keeps every entry, changed or not, in JavaScript's key order, so the diff can find an unchanged resource to copy a propagated replacement into, as upstream's does.
// Upstream's ResourceDifference.resourceType, which throws when the type changed, isn't ported: OldType, NewType and TypeChanged say the same.
//
// # What mirrors upstream
//
// The diff mirrors upstream's at the pinned commit, apart from the upstream defects it fixes and what Go can't sensibly reproduce (J.2-D8), both below:
//
//   - [FullDiff] normalizes copies of its templates, then diffs them as [DiffTemplate] does; neither changes its arguments.
//   - Sections are diffed in the order JavaScript sorts their names; a section whose two values are equal makes no difference, and a section the diff doesn't know goes into Unknown.
//     AWSTemplateFormatVersion, Description and Transform are string differences, any value that isn't a string written as JSON.stringify writes it, and null read as missing.
//   - A collection holds a difference for each name of the old value's, then each of the new value's that the old lacks.
//   - A resource's properties and other keys are compared only when it has the same type on both sides; a Fn::ForEach entry has the type "Fn::ForEach" and a single difference, Value.
//   - A property's impact comes from the resource specification's causesReplacement: yes replaces, maybe may replace, and anything else updates.
//     A changed property the specification doesn't know, which includes every property of a custom resource, has the impact [NoChange], which nothing renders differently from [WillUpdate]; see [ResourceDifference.ChangeImpact] (J.2-D5).
//   - A replacement is followed through references to a fixed point, but only through a Ref or Fn::GetAtt that isn't inside another intrinsic function, so a reference in Fn::Join or Fn::Sub doesn't carry it, and only from a resource that will certainly be replaced; see [DiffTemplate] (J.2-D7).
//   - A resource's impact is the worst of its properties', with upstream's ranking, ties going to the later.
//
// # Upstream defects fixed
//
// Two upstream defects in the diff are fixed, each in one small function whose test shows what upstream gets wrong (#72):
//
//   - J.2-D4, equalAsNumbers: [Equal]'s numeric rule applies only between a string and a number, so 10 and "10" are still equal.
//     Upstream applies it whenever either value is a string, so two different strings that read as the same number, such as "1.10" and "1.1", are equal, and a change between them, to an SSM parameter's value for example, is reported as no change, even with a change set that reports it.
//   - J.2-D6, splitGetAtt: the short form of Fn::GetAtt is split at the first dot, so "DB.Endpoint.Address" is the long form ["DB", "Endpoint.Address"].
//     Upstream splits at every dot, so the two forms differ, and a property referring to such an attribute may be reported as replacing its resource.
//
// # JavaScript artefacts
//
// Upstream's templates are plain JavaScript objects, which inherit Object.prototype's members, and its code reads keys from them: a member named hasOwnProperty in two compared objects makes its diff throw, and a property or section named constructor or toString is misread.
// Mirroring that would mean writing code that fails on those names, so the package does what Go does naturally (J.2-D8, approved on #72): every key is only a key, a value that isn't an object where an object belongs (a section, a resource, Properties) reads as an empty object, a Type that isn't a string reads as no type, and a section that is null on one side and missing on the other makes no difference, where upstream's would throw.
// Only the first of these arises in templates CloudFormation accepts.
package cfndiff
