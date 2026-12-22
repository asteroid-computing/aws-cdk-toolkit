// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package toolkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/cfndiff"
	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsauth"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfnstack"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/deploy"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/diagnose"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/refactor"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/resourceimport"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DiffOptions are the options for [Toolkit.Diff]: upstream's DiffOptions.
type DiffOptions struct {
	// Stacks selects the stacks to diff; the zero Selector selects every stack, those in nested assemblies included, with no expansion.
	Stacks cloudassembly.Selector

	// Method is how each stack's diff is computed; nil means a change set, falling back to the templates when it can't be created, as upstream's default does (J.6-D1).
	Method DiffMethod

	// Strict shows the AWS::CDK::Metadata resource, the CheckBootstrapVersion rule and changes that are likely mangled characters, which are otherwise hidden.
	Strict bool

	// ContextLines is the number of unchanged lines shown around a change inside a JSON value; zero means 3, as upstream's does.
	ContextLines int

	// IncludeMoves marks each added or removed resource that is one end of a move between the deployed stacks and the selected ones, a rename or a move to another stack, as upstream's refactor command detects them: upstream's includeMoves.
	// The deployed stacks are those with a selected stack's name in its resolved environment, listed and read with that environment's base credentials and no role, so the diff fails for an environment those credentials aren't for, as it does when the moves can't be detected for any other reason.
	// A diff against a local file ignores it.
	IncludeMoves bool

	// MigrateFile, when set, names a resources file `cdk migrate` wrote, as for [DeployOptions.MigrateFile], so that the first selected stack is diffed as the migration would import it, when the file applies to its environment: upstream's migrate.json, which upstream reads from the process's working directory.
	// A diff against a local file ignores it.
	MigrateFile string
}

// DiffMethod is how a stack's diff is computed: [*ChangeSetDiff], [*TemplateOnlyDiff] or [*LocalFileDiff]: upstream's DiffMethod.
type DiffMethod interface {
	diffMethod()
}

// ChangeSetDiff diffs each stack's deployed template against its new one with a change set, which CloudFormation computes and the toolkit deletes again, for the most accurate replacement information: upstream's DiffMethod.ChangeSet.
// The change set is created through the stack's deploy role.
type ChangeSetDiff struct {
	// ProcessedTemplate diffs against the deployed template after CloudFormation processed its transforms, rather than the original: upstream's compareAgainstProcessedTemplate.
	ProcessedTemplate bool

	// NoFallback fails with a [cdkerr.KindToolkit] error with Code "ChangeSetCreationFailed" when the change set can't be created, rather than diffing the templates alone: upstream's fallbackToTemplate false, inverted so that the zero value is upstream's default, as ADR 0001 inverts default-true flags (J.6-D1).
	NoFallback bool

	// Parameters are the change set's parameter values, resolved as a deployment with the same parameters resolves them, so that the diff shows what [Toolkit.Deploy] would do; the zero value keeps every deployed value (J.6-D8).
	Parameters StackParameters

	// ImportExistingResources has CloudFormation import resources that already exist, rather than fail to create them.
	ImportExistingResources bool

	// ChangeSetName is the change set's name; empty means a unique name, cdk-diff-change-set-<uuid>.
	ChangeSetName string
}

// TemplateOnlyDiff diffs each stack's deployed template against its new one without a change set, faster and needing no permission to create one, but less accurate: upstream's DiffMethod.TemplateOnly.
type TemplateOnlyDiff struct {
	// ProcessedTemplate diffs against the deployed template after CloudFormation processed its transforms, rather than the original: upstream's compareAgainstProcessedTemplate.
	ProcessedTemplate bool
}

// LocalFileDiff diffs the one selected stack's new template against a template file, without reaching AWS: upstream's DiffMethod.LocalFile.
type LocalFileDiff struct {
	// Path is the template file, JSON or YAML.
	Path string
}

func (*ChangeSetDiff) diffMethod()    {}
func (*TemplateOnlyDiff) diffMethod() {}
func (*LocalFileDiff) diffMethod()    {}

// DiffResult is what [Toolkit.Diff] found: upstream's map of every stack's and nested stack's diff by name, as a tree (J.6-D2).
type DiffResult struct {
	// Stacks are the diffs of the selected stacks, in the order they were selected, each with its nested stacks' diffs.
	Stacks []iohost.StackDiff
}

// Diff produces the cloud assembly from src and diffs each selected stack's new template against its deployed one, or against a file, with its nested stacks': upstream's diff.
//
// The diffs are a span, CDK_TOOLKIT_I4000 to CDK_TOOLKIT_I4001, which ends with "✨ Number of stacks with differences: <n>" and the totals and diffs in [iohost.DiffResult].
// Each stack's diff is CDK_TOOLKIT_I4002, its text the stack's diff and its nested stacks', and a diff that broadens permissions is preceded by a warning, CDK_TOOLKIT_W4003, and its security diff, CDK_TOOLKIT_I4004.
// The text has no colour, as every toolkit message has none; a host renders the payload's diffs with [cfndiff.Format] for colour (J.6-D11).
// The selected stacks' validation findings aren't checked, and a selection of no stacks gets no message, as upstream's diff has none.
//
// With a change set or template only, each stack's deployed template, and its CDK-managed nested stacks', are read through its lookup role, or, when that fails, after a warning, through its deploy role, as upstream reads them, and the header names the stack's environment, resolved.
// The change set is created as upstream's createDiffChangeSet creates it, after the stack's templates are published as its asset manifests publish them, and the change sets CloudFormation creates for its nested stacks are described and used for theirs.
// When it can't be created, the diff falls back to the templates, with upstream's info line and the reason at debug level, unless NoFallback is set.
// A local file diffs exactly one stack, without nested stacks or an environment; another selection fails with Code "SingleStackRequired", and a missing file with Code "TemplateFileNotFound", upstream's.
//
// It departs from upstream in these places (#76):
//
//   - the result, and the payloads, hold the diffs as a tree of each stack and its nested stacks, in selection order, where upstream's is one map by name, in which names collide (J.6-D2);
//   - each nested stack's diff is computed and shown for itself, where upstream's two undeployed nested stacks with one logical ID under different parents both show the first one's (J.6-D3);
//   - only the CheckBootstrapVersion rule is hidden, where upstream hides every change to Rules beside it (J.6-D4);
//   - the re-diff that hides mangled characters keeps the import marking, and the diffs in the result and the payloads are those shown, where upstream's re-diff drops the import, and its result keeps the unfiltered, unmangled diff (J.6-D5);
//   - the change set is cleaned up as a deployment's is, so that a REVIEW_IN_PROGRESS stack holding change sets someone prepared is kept, where upstream deletes it (J.6-D7);
//   - the nested stacks' change sets are described before the stack's change set is deleted, which deletes them, where upstream deletes it first and its descriptions race the deletion;
//   - the change set gets the parameters a deployment with the same [StackParameters] would send, deployed values kept by default, where upstream's gets the template's defaults, so that a parameter deployed with another value shows as changing back, and one without a default makes the change set fail (J.6-D8);
//   - FormattedDiff.Security is the security diff, empty without security changes, where upstream's is the whole diff (J.6-D10);
//   - with IncludeMoves, an environment-agnostic stack's moves are found, by its resolved environment, where upstream looks them up by the manifest's and finds none;
//   - with IncludeMoves, a resource's location is its stack's CloudFormation name and its logical ID, where upstream's uses the display name, so that a stack in a stage or with its own stack name has its moves marked; the header still shows the display name;
//   - a template too large to pass directly, of a stack without a template asset, is uploaded to the staging bucket before the change set is created, as a deployment's is, where upstream adds it to an asset manifest it discards, so that the change set names an object never uploaded, fails, and the diff falls back to the templates;
//   - the span ends when the diff fails, where upstream leaves it open (K.3-D10).
//
// With opts.MigrateFile, unless the method is a local file, the file is read and checked before any AWS call, failing with a [cdkerr.KindToolkit] error naming it when it is missing or malformed, and is never deleted.
// When it applies to the first selected stack's environment, that stack's new template is a copy without its CDKMetadata resource and its Outputs, as the migration submits it, every changed resource is marked as an import, and the change set is an IMPORT of the resources the file names, without nested stacks.
// Upstream's diff reads migrate.json from the process's working directory, applies it to every selected stack in its environment, though a migration imports into the first alone, and includes nested stacks in the IMPORT change set, which a deployment's import leaves out.
//
// Cancelling ctx stops the action before the next stack, after deleting the change set in progress, without falling back to the templates; a change set CloudFormation is still computing can't be deleted, and is left, with a warning naming it, and the REVIEW_IN_PROGRESS stack it created for a new stack, as the toolkit's Cancellation section says.
// A change set that can't be deleted for another reason is left with the same warning, and the diff goes on.
func (t *Toolkit) Diff(ctx context.Context, src Source, opts DiffOptions) (*DiffResult, error) {
	sv := t.services(iohost.ActionDiff)
	a, err := synthAndMeasure(ctx, sv, src, opts.Stacks)
	if err != nil {
		return nil, err
	}
	defer a.Close()
	return t.diff(ctx, sv, a.Assembly, opts)
}

// diff diffs the selected stacks of a: the body of upstream's diff.
func (t *Toolkit) diff(ctx context.Context, sv services, a *cloudassembly.Assembly, opts DiffOptions) (*DiffResult, error) {
	selection, err := selectStacks(a, opts.Stacks)
	if err != nil {
		return nil, err
	}
	span, err := iohelper.Begin(ctx, sv.io, iohelper.SpanDiffStack, iohost.StackSelectionDetails{Stacks: defaultSelector(opts.Stacks)})
	if err != nil {
		return nil, err
	}
	sio := span.Helper()
	end := iohost.DiffResult{Stacks: []iohost.StackDiff{}}
	endText := func() string {
		return fmt.Sprintf("✨ Number of stacks with differences: %d", end.NumStacksWithChanges)
	}
	// fail ends the span with the totals so far, under WithoutCancel, since it is cleanup, and returns err, which fixes an upstream defect (K.3-D10, #82): upstream ends the span only on success, so a host timing the diff waits for an end that never comes.
	fail := func(err error) (*DiffResult, error) {
		_, _ = span.EndText(context.WithoutCancel(ctx), endText(), end)
		return nil, err
	}
	formatters, err := t.diffInputs(ctx, sv, sio, selection.Stacks, opts)
	if err != nil {
		return fail(err)
	}
	for i, f := range formatters {
		d, err := diffStack(ctx, sio, selection.Stacks[i], f, opts)
		if err != nil {
			return fail(err)
		}
		end.NumStacksWithChanges += d.NumStacksWithChanges
		end.NumStacksWithSecurityChanges += d.NumStacksWithSecurityChanges
		end.Stacks = append(end.Stacks, d)
	}
	if _, err := span.EndText(ctx, endText(), end); err != nil {
		return nil, err
	}
	return &DiffResult{Stacks: end.Stacks}, nil
}

// diffStack formats one stack's diff and sends it: the body of upstream's loop.
func diffStack(ctx context.Context, io *iohelper.Helper, s *cloudassembly.Stack, f *diffFormatter, opts DiffOptions) (iohost.StackDiff, error) {
	stack, err := f.formatStackDiff(diffFormatOptions{strict: opts.Strict, contextLines: cmp.Or(opts.ContextLines, 3)})
	if err != nil {
		return iohost.StackDiff{}, err
	}
	security, err := f.formatSecurityDiff(false)
	if err != nil {
		return iohost.StackDiff{}, err
	}
	d := iohost.StackDiff{
		StackDiffs:                   stack.diffs,
		Stack:                        s,
		NumStacksWithChanges:         stack.numStacksWithChanges,
		NumStacksWithSecurityChanges: security.numStacksWithChanges,
		PermissionChanges:            security.permissionChange,
		FormattedDiff:                iohost.FormattedDiff{Diff: stack.text},
		DestructiveChanges:           stack.destructiveChanges,
	}
	if security.permissionChange != cfndiff.PermissionChangeNone {
		// J.6-D10: the security diff, where upstream's is the stack diff.
		d.FormattedDiff.Security = security.text
	}
	// Only a change that broadens permissions is warned about.
	if security.permissionChange == cfndiff.PermissionChangeBroadening {
		if err := io.Notify(ctx, iohost.ToolkitW4003.Msg("This deployment will make potentially sensitive changes according to your current security approval level.\nPlease confirm you intend to make the following modifications:\n", nil)); err != nil {
			return iohost.StackDiff{}, err
		}
		if err := io.Notify(ctx, iohost.ToolkitI4004.Msg(security.text, nil)); err != nil {
			return iohost.StackDiff{}, err
		}
	}
	if err := io.Notify(ctx, iohost.ToolkitI4002.Msg(stack.text, d)); err != nil {
		return iohost.StackDiff{}, err
	}
	return d, nil
}

// diffInputs returns a formatter of each stack, with its templates, change set and environment, as opts.Method says: upstream's prepareDiff.
func (t *Toolkit) diffInputs(ctx context.Context, sv services, io *iohelper.Helper, stacks []*cloudassembly.Stack, opts DiffOptions) ([]*diffFormatter, error) {
	var processed bool
	var changeSet *ChangeSetDiff
	switch m := opts.Method.(type) {
	case *LocalFileDiff:
		return localFileDiff(stacks, m.Path)
	case *TemplateOnlyDiff:
		processed = m.ProcessedTemplate
	case *ChangeSetDiff:
		processed, changeSet = m.ProcessedTemplate, m
	default:
		changeSet = &ChangeSetDiff{}
	}
	var migrateFile *resourceimport.MigrateFile
	if opts.MigrateFile != "" {
		var err error
		if migrateFile, err = resourceimport.ReadMigrateFile(opts.MigrateFile); err != nil {
			return nil, err
		}
	}
	p, err := sv.aws(ctx)
	if err != nil {
		return nil, err
	}
	var moves []refactor.EnvMappings
	if opts.IncludeMoves {
		if moves, err = detectMoves(ctx, p, stacks); err != nil {
			return nil, err
		}
	}
	prep := newChangeSetPrep(io, p, t)
	var out []*diffFormatter
	for i, s := range stacks {
		// Nothing new starts once ctx is done.
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// A migration imports into the first selected stack alone.
		mf := migrateFile
		if i > 0 {
			mf = nil
		}
		f, err := cloudFormationDiff(ctx, io, prep, s, processed, changeSet, moves, mf)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, nil
}

// localFileDiff returns the formatter of the one stack in stacks against the template file at path: upstream's localFileDiff.
func localFileDiff(stacks []*cloudassembly.Stack, path string) ([]*diffFormatter, error) {
	if len(stacks) != 1 {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "SingleStackRequired", Msg: "Can only select one stack when comparing to fixed template. Use --exclusively to avoid selecting multiple stacks."}
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "TemplateFileNotFound", Msg: "There is no file at " + path}
	}
	if err != nil {
		return nil, err
	}
	v, err := cfntemplate.ParseYAML(b)
	if err != nil {
		return nil, err
	}
	old, _ := v.(*cfntemplate.Object)
	if old == nil {
		old = &cfntemplate.Object{}
	}
	root, err := rootNode(stacks[0], old)
	if err != nil {
		return nil, err
	}
	return []*diffFormatter{{root: root}}, nil
}

// rootNode returns the node of stack s, whose deployed template is old.
func rootNode(s *cloudassembly.Stack, old *cfntemplate.Object) (*diffNode, error) {
	template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
	if err != nil {
		return nil, err
	}
	return &diffNode{name: cmp.Or(s.DisplayName, s.StackName), stackName: s.StackName, old: old, new: template, paths: logicalIDPaths(s, template)}, nil
}

// detectMoves returns the moves of stacks between their deployed stacks and their synthesized ones, by the environment each stack resolves to: upstream's mappingsByEnvironment, with modifications ignored.
func detectMoves(ctx context.Context, p *awsauth.Provider, stacks []*cloudassembly.Stack) ([]refactor.EnvMappings, error) {
	local := make([]*refactor.Stack, len(stacks))
	for i, s := range stacks {
		template, err := cfntemplate.ReadTemplateFile(s.TemplatePath())
		if err != nil {
			return nil, err
		}
		local[i] = &refactor.Stack{Env: s.Environment, Name: s.StackName, Template: template}
	}
	return refactor.MappingsByEnvironment(ctx, p, local, true)
}

// movesIn returns the moves found in env, a stack's resolved environment, or nil when there are none.
func movesIn(moves []refactor.EnvMappings, env cloudassembly.Environment) map[string]string {
	for _, m := range moves {
		if m.Env == env {
			return m.Mappings
		}
	}
	return nil
}

// cloudFormationDiff returns the formatter of stack s against its deployed template and its nested stacks', with its change set when changeSet is set, and the moves found in its environment marked: the body of upstream's cfnDiff loop.
// When migrateFile, if not nil, applies to s's environment, s is diffed as its migration imports it.
func cloudFormationDiff(ctx context.Context, io *iohelper.Helper, prep *changeSetPrep, s *cloudassembly.Stack, processed bool, changeSet *ChangeSetDiff, moves []refactor.EnvMappings, migrateFile *resourceimport.MigrateFile) (*diffFormatter, error) {
	target, err := prep.access.ForLookupBestEffort(ctx, s)
	if err != nil {
		return nil, err
	}
	deployed, nested, err := cfnstack.LoadWithNestedStacks(ctx, cloudformation.NewFromConfig(target.Config, awsauth.CloudFormationOptions), s, processed)
	if err != nil {
		return nil, err
	}
	env, err := prep.access.ResolveStackEnvironment(ctx, s)
	if err != nil {
		return nil, err
	}
	root, err := rootNode(s, deployed)
	if err != nil {
		return nil, err
	}
	var resources []types.ResourceToImport
	if migrateFile != nil {
		resources = migrateFile.ResourcesFor(env)
	}
	if resources != nil {
		root.new = resourceimport.StripForImport(root.new)
	}
	root.nested = newNestedNodes(root.new, nested)
	if changeSet != nil {
		cs, err := diffChangeSet(ctx, io, prep, s, root.old, root.new, changeSet, resources)
		if err != nil {
			return nil, err
		}
		if cs != nil {
			root.changeSet = cs.Description()
			// The nested stacks' change sets are described before the root's is deleted, since deleting it deletes them, where upstream deletes it first (#76).
			err := attachNestedChangeSets(ctx, io, prep, s, root.changeSet, root.nested)
			// A cleanup that fails is a warning naming what is left, as a deployment's is, rather than an error the fallback would hide.
			if werr := cs.CleanupOrWarn(ctx); werr != nil {
				err = errors.Join(err, werr)
			}
			if err != nil {
				return nil, err
			}
		}
	}
	return &diffFormatter{root: root, environment: "aws://" + env.Account + "/" + env.Region, mappings: movesIn(moves, env), isImport: resources != nil}, nil
}

// diffChangeSet creates and describes the change set of stack s, whose deployed template, which the diff compares against, is deployed, and whose new template is template, and returns it for the caller to clean up, or nil when it couldn't be created and m allows falling back to the templates: upstream's createDiffChangeSet.
// With resources, the change set is an IMPORT of them, whose body is template.
// A done ctx returns its error rather than falling back, since nothing new starts once it is done.
func diffChangeSet(ctx context.Context, io *iohelper.Helper, prep *changeSetPrep, s *cloudassembly.Stack, deployed, template *cfntemplate.Object, m *ChangeSetDiff, resources []types.ResourceToImport) (*deploy.ChangeSet, error) {
	cs, err := createDiffChangeSet(ctx, prep, s, deployed, template, m, resources)
	if err == nil {
		return cs, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	if m.NoFallback {
		return nil, &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "ChangeSetCreationFailed", Msg: "Could not create a change set, and '--method=change-set' was specified. Please check your permissions or use '--method=auto' to allow falling back to a template diff.", Err: err}
	}
	if err := io.Debugf(ctx, "%s", err); err != nil {
		return nil, err
	}
	return nil, io.Infof(ctx, "%s", "Could not create a change set, will base the diff on template differences (run again with -v to see the reason)\n")
}

// createDiffChangeSet prepares the stack's environment and creates its diff change set, with the parameters a deployment with m.Parameters would send (J.6-D8), its description checked against deployed, the template the diff compares against, as upstream's is since aws-cdk-cli#2042.
func createDiffChangeSet(ctx context.Context, prep *changeSetPrep, s *cloudassembly.Stack, deployed, template *cfntemplate.Object, m *ChangeSetDiff, resources []types.ResourceToImport) (*deploy.ChangeSet, error) {
	var override *cfntemplate.Object
	if resources != nil {
		override = template
	}
	env, err := prep.prepare(ctx, s, override)
	if err != nil {
		return nil, err
	}
	params, err := deploy.StackParameters{Values: m.Parameters.Values, ReplaceExisting: m.Parameters.ReplaceExisting}.Resolve(deploy.NewTemplateParameters(template), s.StackName, nil, env.target.Deployed.Parameters())
	if err != nil {
		return nil, err
	}
	return deploy.DiffChangeSet(ctx, deploy.DiffChangeSetOptions{
		Target:                  env.target,
		StackInputs:             deploy.StackInputs{Template: env.template, Parameters: params.API, Tags: deploy.StackTags(nil, s.Tags), RoleARN: env.role},
		Name:                    m.ChangeSetName,
		ImportExistingResources: m.ImportExistingResources,
		ResourcesToImport:       resources,
		Templates:               diagnose.Templates{Deployed: deployed, Generated: template},
	})
}

// attachNestedChangeSets describes the change set CloudFormation created for each nested stack the change set cs of stack s changes, through s's deploy role, for reading, and gives it to the nested stack's node, at every depth: upstream's attachNestedChangeSetData.
func attachNestedChangeSets(ctx context.Context, io *iohelper.Helper, prep *changeSetPrep, s *cloudassembly.Stack, cs *cloudformation.DescribeChangeSetOutput, nodes []*diffNode) error {
	read, err := prep.access.ForStack(ctx, s, awsauth.ForReading)
	if err != nil {
		return err
	}
	return attachNested(ctx, io, cloudformation.NewFromConfig(read.Config, awsauth.CloudFormationOptions), cs, nodes)
}

// attachNested is attachNestedChangeSets' walk, with the client.
func attachNested(ctx context.Context, io *iohelper.Helper, cfn cloudformation.DescribeChangeSetAPIClient, cs *cloudformation.DescribeChangeSetOutput, nodes []*diffNode) error {
	for _, c := range cs.Changes {
		rc := c.ResourceChange
		if rc == nil || aws.ToString(rc.ResourceType) != "AWS::CloudFormation::Stack" || aws.ToString(rc.ChangeSetId) == "" || aws.ToString(rc.LogicalResourceId) == "" {
			continue
		}
		var n *diffNode
		for _, candidate := range nodes {
			if candidate.logicalID == aws.ToString(rc.LogicalResourceId) {
				n = candidate
			}
		}
		if n == nil {
			continue
		}
		stack := aws.ToString(rc.LogicalResourceId)
		if rc.PhysicalResourceId != nil {
			stack = *rc.PhysicalResourceId
		}
		// Its description is checked against the nested stack's templates, as upstream's is since aws-cdk-cli#2045.
		described, err := diagnose.NewDescriber(cfn, io, stack, aws.ToString(rc.ChangeSetId), diagnose.Templates{Deployed: n.old, Generated: n.new}).WaitForSettled(ctx)
		if err != nil {
			return err
		}
		n.changeSet = described
		if len(n.nested) > 0 {
			if err := attachNested(ctx, io, cfn, described, n.nested); err != nil {
				return err
			}
		}
	}
	return nil
}
