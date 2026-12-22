// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

// Package cfndiff computes and renders the difference between two CloudFormation templates, as `cdk diff` does.
//
// It holds what upstream's @aws-cdk/cloudformation-diff holds (EJ-1): the model, the diff, and, as their items are built, the change-set overlay (J.3), IAM and security-group changes (J.4), the renderer (J.5) and the table of moved resources (J.8).
// So far it has the model, [FullDiff], [DiffTemplate] and [Equal] (J.2), the change-set overlay and [PropertiesHiddenByChangeSet] (J.3), the IAM and security-group changes (J.4), and the renderer, [Format] and [FormatSecurity] (J.5).
// It imports only internal/spec, for the resource facts, internal/cfntemplate, for template values, and the AWS SDK's CloudFormation types, for the change set, and never iohost, cloudassembly or toolkit, which import it.
// It never calls AWS: creating and describing the change set is the caller's, with internal/diagnose's Describer (EJ-5).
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
// The model encodes as JSON by its exported fields' Go names, as the payloads that carry it do, with nothing derived; [TemplateDiff] says how.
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
// # The change-set overlay
//
// With [Options.ChangeSet], [FullDiff] overlays the stack's change set, as CloudFormation describes it, on the template diff, as upstream's TemplateAndChangeSetDiffMerger does; [DiffTemplate] never does.
// Any non-nil change set is overlaid, even one with no changes, which is what CloudFormation describes when it finds none, so that differences that resolve to the same value at deploy time are hidden; [Options.Import] is then ignored (J.3-D1).
// The overlay is unexported, as upstream's merger isn't exported, and its steps are tested in the package (J.3-D2).
// What it exports is [PropertiesHiddenByChangeSet], as upstream exports propertiesHiddenByChangeSet: the property differences it would hide because the change set doesn't name them, which a caller checks before [FullDiff] to find a change set described with property values that left a change out.
// It mirrors upstream's at the pinned commit:
//
//   - It reads each change's resource type, UNKNOWN_RESOURCE_TYPE when the change doesn't say, and a replacement mode for each property a detail names: Conditionally without RequiresRecreation; for Always, Always with a Static evaluation, Conditionally with a Dynamic one, and Always without one; any other value as it is.
//     A later change for the same logical ID replaces an earlier one's modes, and when several details name one property, the last decides (J.3-D4): CloudFormation does send several, and the same change set reads as a replacement with Dynamic then Static, and as a conditional one the other way round.
//   - It works on the resources the template diff found changed, removals first, then additions, then updates.
//     A changed property the change set names takes its mode's impact: Always replaces, Never updates, Conditionally may replace, and any other mode keeps the template's impact.
//     A changed property it doesn't name, or of a resource it doesn't have, is hidden, not different and with no impact, when either value is resolved at deploy time (a string containing "{{resolve:", or a member named Ref or starting with "Fn::", at any depth), and kept otherwise, since a change set can fail to report a static change.
//     A changed Metadata is hidden, its old and new values kept with Different cleared, whether it was added, changed or removed (J.3-D3).
//     Until toolkit-lib 1.46.0 (aws-cdk-cli#1741), upstream's compared the new value against itself, and failed the whole diff when there was none, which the port fixed first.
//   - It adds each property the change set names that the template diff didn't find changed, forced different, with its mode's impact, unless the mode is none of the three; its values come from the first change for the resource, each side from the last detail for the whole property with a value, parsed as JSON where it parses, else from the change's before or after context, else an empty object (J.3-D5, below).
//   - It adds each resource the change set modifies that the template diff didn't find changed, built from the change's before and after contexts with its type spliced in, or, without both, from its details' values, refined as above, and only if it differs; a property whose details give values only for elements below it is an empty object on each side no whole-property detail gives, forced different (J.3-D5, below).
//   - It marks as an import each changed resource the change set imports.
//   - It skips a resource whose type changed or contains AWS::Serverless, since CloudFormation applies the SAM transform before it creates the change set (J.3-D7).
//     For a resource only the change set knows, the guard reads the change's type, which on a real change set is the transformed one, so a SAM resource unchanged in the template whose function changes shows as an AWS::Lambda::Function difference.
//     Such a resource the change set gives as an AWS::CloudFormation::Stack, as the transform makes of an AWS::Serverless::Application, has a TemplateURL into a Serverless Application Repository change-set bucket compared by its location alone, without the file name and signature the repository makes anew for every change set, so an unchanged application isn't shown as changing (withSARTemplateURLLocation).
//   - It doesn't change the IAM and security-group changes, which upstream computes before it (J.4).
//
// A context that doesn't parse as a JSON object is absent, where upstream's would also take a JSON array (see J.2-D8).
//
// # Upstream defects fixed
//
// Three upstream defects in the diff and the overlay are fixed, each in one small function whose test shows what upstream gets wrong (#72, #73):
//
//   - J.2-D4, equalAsNumbers: [Equal]'s numeric rule applies only between a string and a number, so 10 and "10" are still equal.
//     Upstream applies it whenever either value is a string, so two different strings that read as the same number, such as "1.10" and "1.1", are equal, and a change between them, to an SSM parameter's value for example, is reported as no change, even with a change set that reports it.
//   - J.2-D6, splitGetAtt: the short form of Fn::GetAtt is split at the first dot, so "DB.Endpoint.Address" is the long form ["DB", "Endpoint.Address"].
//     Upstream splits at every dot, so the two forms differ, and a property referring to such an attribute may be reported as replacing its resource.
//   - J.3-D5, detailValues: a change-set detail gives its values only when its Path is absent or is the property's own, /Properties/<Name>, so a property only the change set knows takes the contexts' values, else an empty object, when its details are for elements below it.
//     Upstream takes a detail's values whatever its Path, so a detail for an element gives the element's value as the whole property's: Roles shown as going from "old-role" rather than ["old-role"], and with details for two elements, the last element's value alone.
//     Only the values shown were wrong, not the impact.
//     A resource only the change set knows, built from its details because the change has no contexts, is still added as upstream adds it, but a property whose details give values only for elements below it has an empty object on each side no whole-property detail gives, and is forced different, its impact from its mode (resourcesFromDetails).
//
// # JavaScript artefacts
//
// Upstream's templates are plain JavaScript objects, which inherit Object.prototype's members, and its code reads keys from them: a member named hasOwnProperty in two compared objects makes its diff throw, and a property or section named constructor or toString is misread.
// Mirroring that would mean writing code that fails on those names, so the package does what Go does naturally (J.2-D8, approved on #72): every key is only a key, a value that isn't an object where an object belongs (a section, a resource, Properties) reads as an empty object, a Type that isn't a string reads as no type, and a section that is null on one side and missing on the other makes no difference, where upstream's would throw.
// Only the first of these arises in templates CloudFormation accepts.
//
// # IAM and security-group changes
//
// [TemplateDiff.IAM] and [TemplateDiff.SecurityGroups] hold the IAM statements, managed-policy attachments, IAM Identity Center resources and security-group rules a diff adds and removes, upstream's iamChanges and securityGroupChanges (J.4-D1).
// [TemplateDiff.PermissionsBroadened], [TemplateDiff.PermissionsAnyChanges] and [TemplateDiff.PermissionChange], toolkit-lib's permission-change type, which J.6's diff and J.7's approval read, are computed from them (J.4-D3).
//
//   - [DiffTemplate] reads them once, from the changed resources of its first pass, as upstream's TemplateDiff constructor does: before replacement propagation is copied back, before a change-set overlay, and before anything filters Resources, none of which changes them (J.4-D2).
//   - Only changed resources are read: for each, in the collection's order, every property of its type the specification marks for scrutiny, in internal/spec's order, sorted by name (J.4-D9), then the resource itself if its type is marked; a resource whose type changed counts as the removal of its old type and the addition of its new, and has no property scrutiny.
//   - Every value goes through renderIntrinsics first, which writes Ref, Fn::GetAtt and Fn::Join as text and any other intrinsic as JSON, so an Fn::If around a statement makes it an unparsed statement, whose effect is unknown.
//   - Statements, IAM Identity Center records and conditions compare as fast-deep-equal compares them, without [Equal]'s coercions, but with a null Condition equal to a missing one; rule groups, ports and peers compare with JavaScript's ===, and managed-policy ARNs as JSON text (J.4-D4, J.4-D10).
//   - What is added is what is on the new side and equal to nothing on the old, and what is removed the reverse, in the order found.
//   - The Summarize methods return each table's rows as plain text, a header first, then one row per addition or removal, marked "+" or "-" in the first cell, sorted by the second (J.4-D5); J.5 colours and lays them out.
//   - Where upstream turns a value into text, the language's rules apply, through cfntemplate.ToString: an object inside Fn::Join is "[object Object]", a Ref to a list is "${a,b}", and a rule without ports is "ICMP undefined" (J.4-D10).
//
// Kept as upstream's, as limitations: an inline security-group rule that doesn't render to an object, such as one inside an Fn::If, is dropped, and so is a conditional list of rules, and a conditional policy document yields no statements, since its text has no Statement; each is no change at all (J.4-D7).
// A resource-policy target that isn't a string is held as its text, where upstream holds the value; IpProtocol is upper-cased by Go's simple case mapping, where JavaScript writes "ß" as "SS"; neither arises from a template CloudFormation accepts.
//
// # IAM and security-group defects fixed
//
// Four upstream defects in the extraction are fixed, each in small functions whose tests show what upstream gets wrong (#74):
//
//   - J.4-D6, sortRows: the tables' rows are sorted on their plain text, before anything colours them, so their order is the same with colour on or off: upstream's colour-off order.
//     Upstream sorts its tables after colouring them, so with colour on every removal comes before every addition.
//   - J.4-D7, broadens: a statement whose effect is unknown, such as one inside an Fn::If or one whose Effect is a Ref, broadens permissions whether it is added or removed; otherwise an addition broadens when it isn't negative, and a removal when it is.
//     Upstream reads such a statement as negative unless it has a Not… target, so adding one doesn't broaden permissions and removing one does, and under the CLI's default approval level a deploy that adds one isn't stopped for approval.
//     [Statement.IsNegative] is still upstream's answer.
//   - J.4-D8, identityPolicyPrincipals: an identity policy's principals are its Groups, Users and Roles, then its GroupName, UserName and RoleName, each written "AWS:" and the value, so AWS::IAM::RolePolicy, UserPolicy and GroupPolicy yield statements and can broaden permissions, a Ref to a role reading as AWS:${Role}.
//     Upstream reads only Groups, Users and Roles, the properties of AWS::IAM::Policy, so the three yield no statements, and adding one that grants everything doesn't broaden permissions.
//   - J.4-D10, where upstream's extraction throws a TypeError and fails its whole diff, the value it can't read is read here as holding nothing, so [DiffTemplate] and [FullDiff] never fail: a null policy, statement or inline rule, a statement that is a number or a boolean, a missing or null PolicyDocument of an identity-policy resource, a missing or null policy of a resource-policy resource, a ManagedPolicyArns that renders to neither a string nor a list, Properties that render to null or nothing, and a Groups that is neither a list nor a string each yield no statement, rule, attachment, record or principal, and the values beside them are read as usual (parseStatements, readInlineRules and each reader); Fn::GetAtt and Fn::Join of null are read as of a value without elements, so Fn::GetAtt of null is "${undefined.undefined}" (jsIndex).
//     A managed-policy ARN is compared as JSON text, so a list or an object equals the same ARN on the other side, where upstream compares with ===, so such an ARN is added and removed, broadening, on every diff of its resource (managedPolicyARNsEqual); a null Condition equals a missing one, which fast-deep-equal tells apart (conditionsEqual).
//     The SSO tables write a CustomerManagedPolicyReferences or AccessControlAttributes that isn't a list, as an Fn::If around the list makes it, as its text, and an attribute's Value.Source that isn't a list as its text, "undefined" when it is missing, where upstream's printing of the table throws (summaryList, formatAccessControlAttribute).
//     The language's conversions to text, which the tables show, are still upstream's, as above.
//
// Groups that renders to a string, as a Ref to a list parameter does, string-concatenates with Users and Roles in JavaScript and is read character by character, each a principal; that is mirrored, and is an upstream defect no decision covers yet.
//
// # Rendering
//
// [Format] writes a diff as text, as upstream's formatDifferences does, and [FormatSecurity] only its IAM and security-group tables, as upstream's formatSecurityChanges does; both write to an io.Writer and return its first error, with [FormatOptions] holding the construct paths, the context lines and colour, each zero value upstream's default (J.5-D1).
// Upstream's Formatter class isn't exported; its steps are unexported here.
// [FormatEnvironmentHeader], [FormatTypedMappings] and [FormatAmbiguousMappings] write the tables of a refactor's moved and renamed resources, as upstream's mappings.ts does, always without colour.
// The output is ours, pinned by golden files in testdata/format (EJ-6), but its layout is upstream's: the sections and their order, the glyphs, the trees, the impact words, the move note, the tables and the security note, so the plain text matches upstream's line for line except where the departures below change it (J.5-D2).
// Agreement with upstream is checked by meaning: each golden case was run through upstream's own renderer, and the differences are the ones listed here.
//
//   - Colour is off by default, and on only when the caller asks, never decided from the process; when on, the styles are upstream's, in the codes chalk writes, each line styled on its own, without the reset upstream writes around every line, which only undoes styles the line already closes (J.5-D3).
//     The tables' borders are styled a run at a time, where chalk styles each border character; the text shown is the same.
//   - Two values of which either is a list or an object are written as JSON and compared line by line, by this package's own Myers diff, with jsdiff's hunk headers and context rule and upstream's removal of the indentation a hunk's lines share; where two shortest edit scripts exist, the hunks may in principle differ from jsdiff's, though on 20,000 random pairs checked against jsdiff they never did (J.5-D4).
//   - The tables are as wide as their content, each column as wide as its widest line counted in runes; upstream shrinks them to the terminal's width, which it reads from the process (J.5-D5).
//   - A Fn::ForEach entry is written as upstream's ForEachDiffFormatter writes it, except that a collection of more than five elements shows its first three as JSON, where upstream's join writes a string without quotes and an object as "[object Object]", and that a template fragment, or its Properties, that isn't an object has no members, where upstream reads a string's characters as members and fails on null (J.5-D8).
//
// # Rendering defects fixed
//
// Two upstream defects in the renderer are fixed, and one gap filled, each in small functions whose tests and golden cases show what upstream gets wrong (#75):
//
//   - J.5-D6, walksKeys and formatValue: a change inside a value is walked key by key only when both sides are objects, neither a list nor null; any other pair is written as a removal and an addition, or compared as JSON, line by line, when either side is a list, an object or null; and null is written null, a missing value undefined.
//     Upstream picks how to show a change by the values' JavaScript types, so a property changing between two booleans, at the top or nested, shows its name and no values, null against an object fails the whole render with a TypeError after part of it is written, and an object against a list is shown by the list's indexes; and it writes null as undefined.
//   - J.5-D7, constructPaths: [Format] and [FormatSecurity] show, for each resource [FormatOptions.Paths] has no path for, changed or not, the aws:cdk:path in its Metadata, from its old value, then its new one; Paths wins.
//     Upstream reads the paths of the changed resources only, so a security change that names an unchanged resource shows its logical ID, unless the caller passes its path.
//   - J.5-D9, colorRows and ruleBetween: the security tables' rows are coloured in the order J.4 sorted them on their plain text (see J.4-D6), and a rule goes between two rows whose second cells differ as plain text, so with colour on the tables are the tables with colour off, coloured.
//     Upstream colours the rows before it sorts them, so with colour on every removal comes before every addition, and it compares the cells as it holds them, coloured when colour is on, so a row marked "+" and one marked "-" for the same resource have a rule between them with colour on and not with colour off.
package cfndiff
