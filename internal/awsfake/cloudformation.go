// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

package awsfake

import (
	"cmp"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation"
	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/internal/cfntemplate"
)

// CloudFormation is a model of CloudFormation's stacks and change sets, for tests that deploy: upstream's FakeCloudFormation (L.1).
//
// # Behaviour
//
// This is upstream's behavioural spec, fake-cloudformation.md, kept true to the code, with the fixes L.1-D5 approved.
//
// The model keeps stacks, each with its change sets and its events, newest first.
// A stack is found by name, ignoring deleted stacks, or by its ID, an ARN, which finds deleted stacks too; recreating a deleted stack makes a new one, and the deleted one keeps its ID.
// IDs count up per model, and ARNs name the region of the call, from its signature, or us-east-1 for stacks set up directly.
//
// Changes are asynchronous: a call makes its synchronous part, such as an *_IN_PROGRESS status and a stack event, and returns; the rest happens after the model's delay, 20 ms by default, on the clock of the goroutine that made the call, so a test in a testing/synctest bubble advances it with time.Sleep.
//
//   - CreateStack: CREATE_IN_PROGRESS; after the delay, each resource in template order gets CREATE_IN_PROGRESS and CREATE_COMPLETE events, stopping at the first that fails with CREATE_IN_PROGRESS and CREATE_FAILED.
//     All succeeding is CREATE_COMPLETE; a failure is CREATE_FAILED with DisableRollback, or else ROLLBACK_IN_PROGRESS, a DELETE_COMPLETE event for each created resource in reverse order, and ROLLBACK_COMPLETE, in the same step.
//     It fails with AlreadyExistsException when a stack of that name exists, other than a deleted one.
//   - UpdateStack: the stack must exist and not be *_IN_PROGRESS, nor CREATE_FAILED or UPDATE_FAILED without DisableRollback, which CloudFormation updates only with rollback disabled; when the template, parameters and tags are unchanged, it fails with ValidationError "No updates are to be performed.", and a template URL, which the model can't read, counts as a change.
//     UPDATE_IN_PROGRESS; after the delay, UPDATE_COMPLETE with the new template, parameters, tags, capabilities and role, or on failure UPDATE_FAILED with DisableRollback, keeping the new template, parameters and tags, or else UPDATE_ROLLBACK_IN_PROGRESS and, after a further delay, UPDATE_ROLLBACK_COMPLETE.
//     It emits stack events only.
//   - DeleteStack: nothing for a stack that doesn't exist or is deleted; ValidationError when termination protection is on; DELETE_IN_PROGRESS, then, after the delay, DELETE_IN_PROGRESS and DELETE_COMPLETE events for each resource the stack holds, in reverse order, and DELETE_COMPLETE (G.8-D7).
//     A resource whose Properties have FailDelete: true fails to delete, with a DELETE_FAILED event whose reason has the handler error code GeneralServiceException; the others are still deleted, and the stack ends DELETE_FAILED, holding the resources that failed, which a later DeleteStack tries again.
//   - RollbackStack: only from CREATE_FAILED or UPDATE_FAILED, else ValidationError; ROLLBACK_IN_PROGRESS, a DELETE_COMPLETE event for each resource the creation made, in reverse order, and ROLLBACK_COMPLETE, or UPDATE_ROLLBACK_IN_PROGRESS and UPDATE_ROLLBACK_COMPLETE, restoring the template, parameters, tags and capabilities from before the update; it returns the stack's ID and the operation's.
//   - ContinueUpdateRollback: only from UPDATE_ROLLBACK_FAILED, else ValidationError; UPDATE_ROLLBACK_IN_PROGRESS, then UPDATE_ROLLBACK_COMPLETE, restoring the stack as RollbackStack does.
//     ResourcesToSkip names resources that failed the last rollback, which then count as rolled back; any other is a ValidationError, except a nested stack's resource, named <stack name>.<logical ID>, which the model has no nested stacks to check.
//     ForceRollback skips every resource that failed the last rollback, as CloudFormation skips those in UPDATE_FAILED, and sending it with ResourcesToSkip is a ValidationError, as the SDK documents.
//     Each resource skipped either way gets an UPDATE_COMPLETE event with the reason "Resource skipped during UpdateRollback", as CloudFormation reports it, and later passes of the rollback leave it alone, until the stack leaves UPDATE_ROLLBACK_*.
//   - A rollback fails, for a resource whose Properties have FailRollback: true: an automatic rollback, RollbackStack and ContinueUpdateRollback alike end UPDATE_ROLLBACK_FAILED, with an UPDATE_FAILED event for the resource, or, for a creation, ROLLBACK_FAILED, with a DELETE_FAILED event; ContinueUpdateRollback fails again unless the resource is skipped (G.7-D8).
//   - UpdateTerminationProtection: sets it at once.
//   - CreateChangeSet: type CREATE makes a REVIEW_IN_PROGRESS stack, or reuses one already in REVIEW_IN_PROGRESS, and fails with AlreadyExistsException for any other existing stack; type UPDATE, the default, needs the stack; type IMPORT makes a REVIEW_IN_PROGRESS stack when there is none.
//     A change set of the same name on the stack, whatever its status, is AlreadyExistsException.
//     The change set starts CREATE_PENDING and UNAVAILABLE; after the delay, its changes are the override set for it, a synthetic Modify of TemplateURLChange when a template URL was given, or else computed: Add, Remove, and Modify (Replacement "False") of resources whose Properties differ, and a synthetic Modify of TemplateChange when only other sections differ.
//     With no changes it is FAILED, "The submitted information didn't contain changes.", UNAVAILABLE, unless the changes weren't overridden and the stack is in a FAILED or ROLLBACK status, or the template, tags or parameters differ: then, as with changes, CREATE_COMPLETE and AVAILABLE.
//   - An IMPORT change set's changes are an Import of each resource it imports; it is FAILED, as CloudFormation refuses the import, when it imports nothing, when its template adds a resource it doesn't import, or when a resource it imports isn't in its template with its type and a DeletionPolicy, or isn't outside any stack: added with [CloudFormation.AddImportable], or retained by a stack, matched by any identifier whose value is its physical ID; or is already in the stack.
//     Its execution is IMPORT_IN_PROGRESS and IMPORT_COMPLETE, the resources' physical IDs the values of their identifiers' first keys, or IMPORT_ROLLBACK_IN_PROGRESS and IMPORT_ROLLBACK_COMPLETE, restoring the stack, whatever DisableRollback says; a resource imported is no longer outside any stack.
//   - A change set records the DeploymentConfig it was created with, and DescribeChangeSet returns it with CloudFormation's defaults: STANDARD, and rollback disabled for EXPRESS and not for STANDARD, as upstream's model does; a stack's DeploymentConfig, which DescribeStacks returns, is only what a test set up, since no operation records it.
//   - DescribeChangeSet, ExecuteChangeSet, DeleteChangeSet and GetTemplate with a change set take its name, with the stack's, or its ARN, with or without the stack's; a missing change set is ChangeSetNotFound.
//   - ExecuteChangeSet: the change set must be AVAILABLE, else InvalidChangeSetStatus; it is removed from the stack at once, other change sets left alone, and its template, its non-empty parameters, tags and capabilities, and its rollback configuration, if it was sent one, are applied.
//     CREATE_IN_PROGRESS or UPDATE_IN_PROGRESS, then as UpdateStack's outcome: *_COMPLETE, *_FAILED with DisableRollback, or a rollback after a further delay, which for an update restores the stack's previous template, parameters, tags and capabilities.
//   - DeleteChangeSet: nothing when the change set doesn't exist, when the stack does or wasn't named; InvalidChangeSetStatus in CREATE_IN_PROGRESS or DELETE_IN_PROGRESS; a REVIEW_IN_PROGRESS stack stays when its last change set goes.
//     A change set created with IncludeNestedStacks takes its hierarchy with it: the change sets its changes name by ChangeSetId, and theirs, which a test sets up, since the model doesn't create nested stacks' change sets.
//   - DescribeStacks: by name or ID, ValidationError "Stack with id X does not exist" otherwise; without a name, every stack but deleted ones, a page at a time.
//   - ListStacks: every stack, deleted ones too, filtered by status, a page at a time.
//   - GetTemplate: the stack's or change set's template as JSON.stringify writes it.
//   - GetTemplateSummary: a template body's or a stack's parameter declarations and distinct resource types, and the ResourceIdentifierSummaries of those types the model knows the import identifiers of: AWS::S3::Bucket, AWS::DynamoDB::Table, AWS::Lambda::Function, AWS::SNS::Topic, and AWS::IAM::RolePolicy, which has two.
//   - ListStackResources: the stack must exist; the resources it holds, as DeleteStack would delete them, each with its type, its physical ID, if it has one, and CREATE_COMPLETE, a page at a time.
//   - DescribeStackEvents: newest first, a page at a time; a page's token names the event it starts at, so pages don't shift as events arrive.
//   - ListChangeSets: the stack's change sets, a page at a time.
//   - DescribeEvents: only with Filters.FailedEvents and either a change set, or a stack and an operation's ID, else ValidationError; the change set's failure events, then its early-validation errors as VALIDATION_ERROR events, or the stack's OperationEvents of the operation, a page at a time.
//   - DetectStackDrift: the stack must exist; it returns a new detection's ID, DETECTION_IN_PROGRESS, and after the delay the detection is DETECTION_COMPLETE, finding the stack's ResourceDrifts, each given the stack's ID and a timestamp when it has none.
//     The stack's drift status is DRIFTED when a record is MODIFIED or DELETED, else UNKNOWN when one is UNKNOWN, else IN_SYNC, and its drifted count the MODIFIED and DELETED records.
//   - DescribeStackDriftDetectionStatus: the detection by its ID, ValidationError for an unknown one; its stack drift status and drifted count once it is complete.
//   - DescribeStackResourceDrifts: the stack must exist; the records the stack's last completed detection found, none before one, filtered by StackResourceDriftStatusFilters, a page of MaxResults, or of the page size, at a time.
//     The member is always sent, empty when there are no records, as CloudFormation's is; a response without it needs [Server.On].
//   - CreateStackRefactor: ValidationError without stack definitions; CREATE_IN_PROGRESS and UNAVAILABLE, then, after the delay, CREATE_COMPLETE and AVAILABLE, or CREATE_FAILED with a reason, as CloudFormation refuses a refactor: when a stack doesn't exist or has an operation in progress, a mapping's source doesn't exist or a mapping's stack has no definition, a stack would have no resources, or a template adds or removes a resource the mappings don't move, or changes one's type.
//     A template URL, which the model can't read, stands for the stack's template with the mappings applied.
//   - ExecuteStackRefactor: ValidationError unless the refactor is AVAILABLE; EXECUTE_IN_PROGRESS, and its stacks UPDATE_IN_PROGRESS; after the delay, EXECUTE_COMPLETE, the stacks with their new templates and the moved resources with the physical IDs they had; after a further delay the stacks are UPDATE_COMPLETE, since CloudFormation's settle after the refactor does.
//     With [CloudFormation.FailNextStackRefactorExecution], it ends in the status given instead, and the stacks UPDATE_ROLLBACK_COMPLETE with what they had.
//   - DescribeStackRefactor: the refactor by its ID, StackRefactorNotFoundException for an unknown one.
//
// A parameter sent with UsePreviousValue, to UpdateStack or CreateChangeSet, takes the stack's value before it is compared or applied, as CloudFormation resolves it (G.2-D6).
// A template's parameter that an operation sending parameters leaves out takes its default, and the stack records it, as DescribeStacks shows CloudFormation's; and parameters compare by key, whatever their order (G.6).
//
// Each resource a stack holds has a physical ID, "<stack name>-<logical ID>-<n>" in lower case, given when it is created, or set up, and kept while the stack holds it; [StackSetup] can give its own.
// A deployment that succeeds, CreateStack, UpdateStack or ExecuteChangeSet, gives each resource it adds a physical ID, and resolves the stack's outputs from its template's Outputs: a string is itself, a Ref to a resource is its physical ID, and to a parameter its value, a Fn::GetAtt of a resource's attribute is "<physical ID>.<attribute>", and anything else is the value's JSON.
// Outputs are left as they are when neither the template nor the one it replaces has Outputs, so that outputs a test set up stay.
// A resource whose DeletionPolicy is Retain isn't deleted: when a deployment that succeeds leaves it out of the template, or DeleteStack deletes its stack, with a DELETE_SKIPPED event, it is kept among the model's retained resources, which [CloudFormation.RetainedResources] returns.
//
// Every operation that changes a stack has an OperationId, recorded on every event it emits.
// A resource fails when its Properties have Fail: true, of any type, when every resource is set to fail, or on the first deploy when that is set to fail.
// Pages hold 5 items by default.
//
// Tests set state with [CloudFormation.CreateStackSync] and [CloudFormation.CreateChangeSetSync], change it with [CloudFormation.EditStack] and [CloudFormation.EditChangeSet], and shape the next change set with the Override methods.
// Responses set with [Server.On] still win over the model, and a handler set with [Server.Handle] can call [CloudFormation.Serve] to wrap the model, such as to fail an operation once.
type CloudFormation struct {
	f *Server

	mu     sync.Mutex
	opts   CloudFormationOptions
	stacks []*FakeStack // in creation order, deleted ones included
	nextID int

	overrideChanges         []types.Change
	hasOverrideChanges      bool
	overrideStatus          *changeSetStatus
	overrideEarlyValidation []EarlyValidationError
	hasOverrideEarly        bool
	overrideFailureEvents   []types.OperationEvent

	driftDetections []*driftDetection
	retained        []RetainedResource
	importable      []importable

	stackRefactors      []*stackRefactor
	nextRefactorFailure *stackRefactorExecution

	schemas map[string]string // the registry schemas DescribeType answers with, by type name; see hotswap.go
}

// importable is a resource outside any stack that an IMPORT change set can bring in.
type importable struct {
	resourceType string
	identifier   map[string]string
}

// AddImportable adds a resource outside any stack, of resourceType, that an IMPORT change set naming it by identifier can import; a resource a stack retained can be imported too, by any identifier whose value is its physical ID.
func (m *CloudFormation) AddImportable(resourceType string, identifier map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.importable = append(m.importable, importable{resourceType, maps.Clone(identifier)})
}

// RetainedResource is a resource a stack no longer holds, which wasn't deleted because its DeletionPolicy is Retain.
type RetainedResource struct {
	StackName  string
	StackID    string
	LogicalID  string
	Type       string
	PhysicalID string
}

// CloudFormationOptions are the model's behaviour: upstream's FakeCloudFormationBehaviorOptions.
type CloudFormationOptions struct {
	// PageSize is how many items a page holds; zero means 5.
	PageSize int

	// Delay is how long an asynchronous step takes; zero means 20 ms.
	Delay time.Duration

	// AlwaysFailResources makes every deploy's resources fail.
	AlwaysFailResources bool

	// FailFirstDeploy makes the next deploy's resources fail, once.
	FailFirstDeploy bool
}

// FakeStack is a stack in the model.
type FakeStack struct {
	Name         string
	ID           string
	Status       string
	StatusReason string

	// Template is the stack's template; LastChangeSetTemplate is the template of the change set last created for it.
	Template              *cfntemplate.Object
	LastChangeSetTemplate *cfntemplate.Object

	Parameters            []types.Parameter
	Tags                  []types.Tag
	Capabilities          []string
	NotificationARNs      []string
	Outputs               []types.Output
	TerminationProtection bool
	RoleARN               string

	// RollbackConfiguration is the stack's rollback triggers and monitoring time; nil means none.
	RollbackConfiguration *types.RollbackConfiguration

	// DeploymentConfig is how CloudFormation ran the stack's last operation, as DescribeStacks returns it; only a test sets it.
	DeploymentConfig *types.DeploymentConfig

	// PhysicalIDs are the physical IDs of the stack's resources, by logical ID.
	PhysicalIDs map[string]string

	CreationTime    time.Time
	LastUpdatedTime *time.Time
	DeletionTime    *time.Time

	ChangeSets []FakeChangeSet

	// Events are the stack's events, newest first.
	Events []types.StackEvent

	// OperationEvents are the events DescribeEvents returns by their operation's ID, such as the validation errors of an operation; only a test sets them.
	OperationEvents []types.OperationEvent

	// ResourceDrifts are the drift records the next drift detection of the stack finds.
	ResourceDrifts []types.StackResourceDrift

	// detectedDrifts are the records the last completed drift detection found.
	detectedDrifts []types.StackResourceDrift

	// rollbackTo is what a stack paused in a failed update, or whose update rollback failed, rolls back to; created are the resources a stack paused in CREATE_FAILED created, or that a DELETE_FAILED stack failed to delete; rollbackFailures are the resources its last rollback failed on; and skipped are the resources a continued rollback skipped, which count as rolled back until the stack leaves UPDATE_ROLLBACK_*.
	rollbackTo       *stackState
	created          []string
	rollbackFailures []string
	skipped          []string
}

// stackState is what a rollback restores.
type stackState struct {
	template     *cfntemplate.Object
	parameters   []types.Parameter
	tags         []types.Tag
	capabilities []string
	rollbackConf *types.RollbackConfiguration
}

func (st *FakeStack) state() *stackState {
	return &stackState{st.Template, st.Parameters, st.Tags, st.Capabilities, st.RollbackConfiguration}
}

// restore puts back what the stack rolls back to, if it knows.
func (st *FakeStack) restore() {
	if s := st.rollbackTo; s != nil {
		st.Template, st.Parameters, st.Tags, st.Capabilities, st.RollbackConfiguration = s.template, s.parameters, s.tags, s.capabilities, s.rollbackConf
	}
	st.rollbackTo, st.rollbackFailures, st.skipped = nil, nil, nil
}

// FakeChangeSet is a change set in the model.
type FakeChangeSet struct {
	Name            string
	ID              string
	StackID         string
	Status          string
	StatusReason    string
	ExecutionStatus string
	Type            string
	Template        *cfntemplate.Object
	TemplateURL     string
	Parameters      []types.Parameter
	Tags            []types.Tag
	Capabilities    []string
	Description     string
	Changes         []types.Change
	CreationTime    time.Time

	// RollbackConfiguration is the configuration the change set was created with, which its execution gives the stack; nil leaves the stack's.
	RollbackConfiguration *types.RollbackConfiguration

	// ResourcesToImport are the resources an IMPORT change set imports.
	ResourcesToImport []types.ResourceToImport

	// DeploymentConfig is the DeploymentConfig the change set was created with; DescribeChangeSet fills in CloudFormation's defaults.
	DeploymentConfig *types.DeploymentConfig

	// IncludeNestedStacks is whether the change set was created with IncludeNestedStacks, so that deleting it deletes its hierarchy.
	IncludeNestedStacks bool

	// FailureEvents and EarlyValidationErrors are what DescribeEvents returns for the change set.
	FailureEvents         []types.OperationEvent
	EarlyValidationErrors []EarlyValidationError
}

// EarlyValidationError is an early-validation failure of a change set, which DescribeEvents returns: upstream's EarlyValidationErrorPrime.
type EarlyValidationError struct {
	LogicalID    string
	ResourceType string
	StatusReason string
	Path         string

	// Name is the validation's name; empty means NAME_CONFLICT_VALIDATION.
	Name string
}

type changeSetStatus struct {
	status, reason, executionStatus string
}

// The operations the model answers.
var cloudFormationOps = []string{
	"CreateStack", "UpdateStack", "DeleteStack", "DescribeStacks", "ListStacks", "DescribeStackEvents",
	"CreateChangeSet", "DescribeChangeSet", "ExecuteChangeSet", "DeleteChangeSet",
	"GetTemplate", "GetTemplateSummary", "ListChangeSets", "DescribeEvents",
	"ContinueUpdateRollback", "RollbackStack", "UpdateTerminationProtection",
	"DetectStackDrift", "DescribeStackDriftDetectionStatus", "DescribeStackResourceDrifts",
	"ListStackResources",
	"CreateStackRefactor", "ExecuteStackRefactor", "DescribeStackRefactor",
	"DescribeType", "ListExports",
}

// NewCloudFormation returns a model with opts, answering f's calls to the operations it covers.
func NewCloudFormation(f *Server, opts CloudFormationOptions) *CloudFormation {
	m := &CloudFormation{f: f}
	m.Reset(opts)
	for _, op := range cloudFormationOps {
		f.Handle(op, m.Serve)
	}
	return m
}

// Reset forgets every stack and pending override, and takes opts.
func (m *CloudFormation) Reset(opts CloudFormationOptions) {
	if opts.PageSize == 0 {
		opts.PageSize = 5
	}
	if opts.Delay == 0 {
		opts.Delay = 20 * time.Millisecond
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.opts, m.stacks, m.nextID = opts, nil, 0
	m.overrideChanges, m.hasOverrideChanges, m.overrideStatus = nil, false, nil
	m.overrideEarlyValidation, m.hasOverrideEarly, m.overrideFailureEvents = nil, false, nil
	m.driftDetections, m.retained, m.importable = nil, nil, nil
	m.stackRefactors, m.nextRefactorFailure = nil, nil
	m.schemas = nil
}

// Serve answers a call to one of the operations the model covers.
func (m *CloudFormation) Serve(c Call) Response {
	m.mu.Lock()
	defer m.mu.Unlock()
	req := cfnRequest{c.Params, regionOf(c)}
	var result any
	var err *cfnError
	switch c.Op {
	case "CreateStack":
		result, err = m.createStack(req)
	case "UpdateStack":
		result, err = m.updateStack(req)
	case "DeleteStack":
		result, err = m.deleteStack(req)
	case "ContinueUpdateRollback":
		result, err = m.continueUpdateRollback(req)
	case "RollbackStack":
		result, err = m.rollbackStack(req)
	case "UpdateTerminationProtection":
		result, err = m.updateTerminationProtection(req)
	case "CreateChangeSet":
		result, err = m.createChangeSet(req)
	case "DescribeChangeSet":
		result, err = m.describeChangeSet(req)
	case "ExecuteChangeSet":
		result, err = m.executeChangeSet(req)
	case "DeleteChangeSet":
		result, err = m.deleteChangeSet(req)
	case "DescribeStacks":
		result, err = m.describeStacks(req)
	case "ListStacks":
		result, err = m.listStacks(req)
	case "GetTemplate":
		result, err = m.getTemplate(req)
	case "GetTemplateSummary":
		result, err = m.getTemplateSummary(req)
	case "DescribeStackEvents":
		result, err = m.describeStackEvents(req)
	case "ListChangeSets":
		result, err = m.listChangeSets(req)
	case "DescribeEvents":
		result, err = m.describeEvents(req)
	case "DetectStackDrift":
		result, err = m.detectStackDrift(req)
	case "DescribeStackDriftDetectionStatus":
		result, err = m.describeStackDriftDetectionStatus(req)
	case "DescribeStackResourceDrifts":
		result, err = m.describeStackResourceDrifts(req)
	case "ListStackResources":
		result, err = m.listStackResources(req)
	case "CreateStackRefactor":
		result, err = m.createStackRefactor(req)
	case "ExecuteStackRefactor":
		result, err = m.executeStackRefactor(req)
	case "DescribeStackRefactor":
		result, err = m.describeStackRefactor(req)
	case "DescribeType", "ListExports":
		result, err = m.serveHotswap(c.Op, req)
	default:
		err = validationError("the CloudFormation model doesn't answer %s", c.Op)
	}
	if err != nil {
		return Response{Status: http.StatusBadRequest, Body: fmt.Sprintf(`<ErrorResponse><Error><Type>Sender</Type><Code>%s</Code><Message>%s</Message></Error><RequestId>1</RequestId></ErrorResponse>`, escape(err.code), escape(err.message))}
	}
	return Response{Status: http.StatusOK, Body: QueryResponse(c.Op, result)}
}

// cfnError is an error as CloudFormation sends it, with the code the SDK maps to its typed errors (L.1-D8).
type cfnError struct {
	code, message string
}

func validationError(format string, args ...any) *cfnError {
	return &cfnError{"ValidationError", fmt.Sprintf(format, args...)}
}

func changeSetNotFound(name string) *cfnError {
	return &cfnError{"ChangeSetNotFound", fmt.Sprintf("ChangeSet [%s] does not exist", name)}
}

var regionRE = regexp.MustCompile(`Credential=[^/]+/[^/]+/([^/]+)/`)

// regionOf returns the region c was signed for, or us-east-1.
func regionOf(c Call) string {
	if m := regionRE.FindStringSubmatch(c.Header.Get("Authorization")); m != nil {
		return m[1]
	}
	return "us-east-1"
}

// ---------------------------------------------------------------------------
// Test setup

// StackSetup is a stack for [CloudFormation.CreateStackSync] to set up, in its final state.
type StackSetup struct {
	Name string

	// ID is the stack's ARN; empty means a new one.
	ID string

	// Status is the stack's status; empty means CREATE_COMPLETE.
	Status       string
	StatusReason string

	// TemplateBody is the stack's template, as JSON or YAML; empty means an empty template.
	TemplateBody string

	Parameters            []types.Parameter
	Tags                  []types.Tag
	Capabilities          []string
	NotificationARNs      []string
	Outputs               []types.Output
	TerminationProtection bool
	RoleARN               string
	RollbackConfiguration *types.RollbackConfiguration
	DeploymentConfig      *types.DeploymentConfig

	// PhysicalIDs are physical IDs for the template's resources, by logical ID; a resource without one is given one.
	PhysicalIDs map[string]string

	// CreationTime is when the stack was created; zero means now.
	CreationTime    time.Time
	LastUpdatedTime *time.Time
	DeletionTime    *time.Time
}

// CreateStackSync sets up a stack in its final state, at once, and returns its ID: upstream's createStackSync.
// Unlike upstream's, it can give the stack outputs (L.1-D5).
// The stack records the defaults of its template's parameters that s.Parameters leaves out, as a deployed stack does.
func (m *CloudFormation) CreateStackSync(s StackSetup) string {
	m.f.t.Helper()
	tpl, err := parseTemplate(s.TemplateBody)
	if err != nil {
		m.f.t.Fatalf("awsfake: CreateStackSync: %s", err.message)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := &FakeStack{
		Name:                  s.Name,
		ID:                    s.ID,
		Status:                cmp.Or(s.Status, "CREATE_COMPLETE"),
		StatusReason:          s.StatusReason,
		Template:              tpl,
		Parameters:            effectiveParameters(tpl, append([]types.Parameter{}, s.Parameters...), nil),
		Tags:                  s.Tags,
		Capabilities:          s.Capabilities,
		NotificationARNs:      s.NotificationARNs,
		Outputs:               s.Outputs,
		TerminationProtection: s.TerminationProtection,
		RoleARN:               s.RoleARN,
		RollbackConfiguration: s.RollbackConfiguration,
		DeploymentConfig:      s.DeploymentConfig,
		PhysicalIDs:           maps.Clone(s.PhysicalIDs),
		CreationTime:          s.CreationTime,
		LastUpdatedTime:       s.LastUpdatedTime,
		DeletionTime:          s.DeletionTime,
	}
	if st.ID == "" {
		st.ID = m.stackARN("us-east-1", s.Name)
	}
	for _, id := range templateResources(tpl).Keys() {
		m.givePhysicalID(st, id)
	}
	if st.CreationTime.IsZero() {
		st.CreationTime = time.Now()
	}
	m.stacks = append(m.stacks, st)
	return st.ID
}

// ChangeSetSetup is a change set for [CloudFormation.CreateChangeSetSync] to set up, in its final state.
type ChangeSetSetup struct {
	StackName string

	// Name is the change set's name; empty means a new one.
	Name string

	// Type is the change set's type; empty means UPDATE.
	Type string

	// TemplateBody is the change set's template; empty means the stack's.
	TemplateBody string

	// Status is the change set's status; empty means CREATE_COMPLETE, or FAILED when Changes is nil and the template has no changes.
	Status       string
	StatusReason string

	// ExecutionStatus is the change set's execution status; empty means AVAILABLE when the status is CREATE_COMPLETE, and UNAVAILABLE otherwise.
	ExecutionStatus string

	// Changes are the change set's changes; nil, with no Status, means they are computed.
	Changes []types.Change

	Parameters   []types.Parameter
	Tags         []types.Tag
	Capabilities []string
	Description  string

	// DeploymentConfig is the DeploymentConfig the change set was created with; nil means none was sent.
	DeploymentConfig *types.DeploymentConfig

	// IncludeNestedStacks marks the change set as created with IncludeNestedStacks, so that deleting it deletes the change sets its Changes name by ChangeSetId.
	IncludeNestedStacks bool
}

// CreateChangeSetSync sets up a change set in its final state, at once, and returns its ID: upstream's createChangeSetSync.
func (m *CloudFormation) CreateChangeSetSync(s ChangeSetSetup) string {
	m.f.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stackByNameOrID(s.StackName)
	if st == nil {
		m.f.t.Fatalf("awsfake: CreateChangeSetSync: no stack %s", s.StackName)
	}
	tpl := st.Template
	if s.TemplateBody != "" {
		var err *cfnError
		if tpl, err = parseTemplate(s.TemplateBody); err != nil {
			m.f.t.Fatalf("awsfake: CreateChangeSetSync: %s", err.message)
		}
	}
	name := s.Name
	if name == "" {
		name = fmt.Sprintf("cs-%d", m.newID())
	}
	status := cmp.Or(s.Status, "CREATE_COMPLETE")
	execution := s.ExecutionStatus
	if execution == "" {
		execution = "UNAVAILABLE"
		if status == "CREATE_COMPLETE" {
			execution = "AVAILABLE"
		}
	}
	changes := s.Changes
	if changes == nil && s.Status == "" {
		changes = computeChanges(st.Template, tpl)
		if len(changes) == 0 {
			status, execution = "FAILED", "UNAVAILABLE"
		}
	}
	cs := FakeChangeSet{
		Name:            name,
		ID:              m.changeSetARN("us-east-1", name),
		StackID:         st.ID,
		Status:          status,
		StatusReason:    s.StatusReason,
		ExecutionStatus: execution,
		Type:            cmp.Or(s.Type, "UPDATE"),
		Template:        tpl,
		Parameters:      s.Parameters,
		Tags:            s.Tags,
		Capabilities:    s.Capabilities,
		Description:     s.Description,
		Changes:         changes,
		CreationTime:    time.Now(),

		DeploymentConfig:    s.DeploymentConfig,
		IncludeNestedStacks: s.IncludeNestedStacks,
	}
	st.ChangeSets = append(st.ChangeSets, cs)
	st.LastChangeSetTemplate = tpl
	return cs.ID
}

// EditStack runs edit on the stack named by name or ID, under the model's lock, for changes the operations can't make, such as adding events.
func (m *CloudFormation) EditStack(name string, edit func(*FakeStack)) {
	m.f.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stackByNameOrID(name)
	if st == nil {
		m.f.t.Fatalf("awsfake: EditStack: no stack %s", name)
	}
	edit(st)
}

// EditChangeSet runs edit on the named change set of the named stack, under the model's lock.
func (m *CloudFormation) EditChangeSet(stackName, changeSet string, edit func(*FakeChangeSet)) {
	m.f.t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stackByNameOrID(stackName)
	if st == nil {
		m.f.t.Fatalf("awsfake: EditChangeSet: no stack %s", stackName)
	}
	i := slices.IndexFunc(st.ChangeSets, func(cs FakeChangeSet) bool { return cs.Name == changeSet || cs.ID == changeSet })
	if i < 0 {
		m.f.t.Fatalf("awsfake: EditChangeSet: no change set %s in stack %s", changeSet, stackName)
	}
	edit(&st.ChangeSets[i])
}

// Stack returns a copy of the stack named by name or ID, and false when there is none.
func (m *CloudFormation) Stack(name string) (FakeStack, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.stackByNameOrID(name)
	if st == nil {
		return FakeStack{}, false
	}
	return st.copy(), true
}

// Stacks returns copies of every stack, in the order they were created, deleted ones included.
func (m *CloudFormation) Stacks() []FakeStack {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []FakeStack
	for _, st := range m.stacks {
		out = append(out, st.copy())
	}
	return out
}

func (st *FakeStack) copy() FakeStack {
	c := *st
	c.ChangeSets = slices.Clone(st.ChangeSets)
	c.Events = slices.Clone(st.Events)
	c.OperationEvents = slices.Clone(st.OperationEvents)
	c.ResourceDrifts = slices.Clone(st.ResourceDrifts)
	c.detectedDrifts = slices.Clone(st.detectedDrifts)
	c.PhysicalIDs = maps.Clone(st.PhysicalIDs)
	return c
}

// RetainedResources returns the resources that stacks no longer hold and weren't deleted, because their DeletionPolicy is Retain, in the order they were left.
func (m *CloudFormation) RetainedResources() []RetainedResource {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.retained)
}

// OverrideNextChangeSetChanges makes the next change set created have changes, computed no further; an empty list makes it fail for having none.
func (m *CloudFormation) OverrideNextChangeSetChanges(changes []types.Change) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrideChanges, m.hasOverrideChanges = changes, true
}

// OverrideNextChangeSetStatus makes the next change set created end with status, reason and executionStatus, and nothing else.
func (m *CloudFormation) OverrideNextChangeSetStatus(status, reason, executionStatus string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrideStatus = &changeSetStatus{status, reason, executionStatus}
}

// OverrideNextEarlyValidationErrors makes the next change set created fail early validation with errs, which DescribeEvents returns.
func (m *CloudFormation) OverrideNextEarlyValidationErrors(errs ...EarlyValidationError) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrideEarlyValidation, m.hasOverrideEarly = errs, true
}

// OverrideNextChangeSetFailureEvents makes the next change set created fail with events, which DescribeEvents returns.
// Upstream's override sets the failure but then lets the computed status replace it; this one keeps it (L.1-D5).
func (m *CloudFormation) OverrideNextChangeSetFailureEvents(events ...types.OperationEvent) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.overrideFailureEvents = events
}

// PendingOverrides reports whether an Override method's setting waits for the next change set.
func (m *CloudFormation) PendingOverrides() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasOverrideChanges || m.overrideStatus != nil || m.hasOverrideEarly || m.overrideFailureEvents != nil
}

// ---------------------------------------------------------------------------
// Stack operations

func (m *CloudFormation) createStack(r cfnRequest) (any, *cfnError) {
	name := r.Get("StackName")
	if st := m.stackByName(name); st != nil {
		return nil, &cfnError{"AlreadyExistsException", fmt.Sprintf("Stack [%s] already exists", name)}
	}
	tpl, err := parseTemplate(r.Get("TemplateBody"))
	if err != nil {
		return nil, err
	}
	op := m.operationID()
	st := &FakeStack{
		Name:                  name,
		ID:                    m.stackARN(r.region, name),
		Status:                "CREATE_IN_PROGRESS",
		Template:              tpl,
		Parameters:            effectiveParameters(tpl, r.parameters("Parameters"), nil),
		Tags:                  r.tags("Tags"),
		Capabilities:          r.list("Capabilities"),
		TerminationProtection: r.Get("EnableTerminationProtection") == "true",
		RoleARN:               r.Get("RoleARN"),
		RollbackConfiguration: r.rollbackConfiguration(),
		CreationTime:          time.Now(),
	}
	m.stacks = append(m.stacks, st)
	m.addEvent(st, "CREATE_IN_PROGRESS", "User Initiated", op)
	disableRollback := r.Get("DisableRollback") == "true"
	m.after(func() {
		created, failed := m.createResources(st, tpl, op)
		switch {
		case !failed:
			m.completeDeployment(st, &cfntemplate.Object{}, tpl)
			m.transition(st, "CREATE_COMPLETE", "", op)
		case disableRollback:
			st.created = created
			m.transition(st, "CREATE_FAILED", "Resource creation failed", op)
		default:
			m.transition(st, "ROLLBACK_IN_PROGRESS", "Resource creation failed", op)
			m.rollBackCreation(st, tpl, created, op)
		}
	})
	return &cloudformation.CreateStackOutput{StackId: aws.String(st.ID)}, nil
}

func (m *CloudFormation) updateStack(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	if err := requireStable(st); err != nil {
		return nil, err
	}
	disableRollback := r.Get("DisableRollback") == "true"
	if (st.Status == "CREATE_FAILED" || st.Status == "UPDATE_FAILED") && !disableRollback {
		return nil, validationError("Stack [%s] is in %s state and can not be updated", st.Name, st.Status)
	}
	tpl := st.Template
	if body := r.Get("TemplateBody"); body != "" {
		if tpl, err = parseTemplate(body); err != nil {
			return nil, err
		}
	}
	params, tags, rollbackConf := effectiveParameters(tpl, r.parameters("Parameters"), st.Parameters), r.tags("Tags"), r.rollbackConfiguration()
	byURL := r.Get("TemplateURL") != ""
	if !byURL && templateJSON(tpl) == templateJSON(st.Template) && parametersEqual(orCurrent(params, st.Parameters), st.Parameters) && tagsEqual(orCurrent(tags, st.Tags), st.Tags) && !rollbackConfigurationChanged(st.RollbackConfiguration, rollbackConf) {
		return nil, validationError("No updates are to be performed.")
	}
	op := m.operationID()
	st.Status = "UPDATE_IN_PROGRESS"
	st.LastUpdatedTime = new(time.Now())
	m.addEvent(st, "UPDATE_IN_PROGRESS", "User Initiated", op)
	caps, role := r.list("Capabilities"), r.Get("RoleARN")
	before := st.state()
	m.after(func() {
		switch {
		case !m.shouldFail(tpl):
			st.Template = tpl
			if params != nil {
				st.Parameters = params
			}
			if tags != nil {
				st.Tags = tags
			}
			if caps != nil {
				st.Capabilities = caps
			}
			if role != "" {
				st.RoleARN = role
			}
			if rollbackConf != nil {
				st.RollbackConfiguration = rollbackConf
			}
			m.completeDeployment(st, before.template, tpl)
			m.transition(st, "UPDATE_COMPLETE", "", op)
		case disableRollback:
			// The failed update's template stays, as ExecuteChangeSet's does, for a rollback to restore what was before.
			st.rollbackTo = before
			st.Template = tpl
			if params != nil {
				st.Parameters = params
			}
			if tags != nil {
				st.Tags = tags
			}
			m.transition(st, "UPDATE_FAILED", "Resource update failed", op)
		default:
			st.rollbackTo = before
			m.transition(st, "UPDATE_ROLLBACK_IN_PROGRESS", "Resource update failed", op)
			m.after(func() { m.rollBackUpdate(st, tpl, nil, op) })
		}
	})
	return &cloudformation.UpdateStackOutput{StackId: aws.String(st.ID)}, nil
}

func (m *CloudFormation) deleteStack(r cfnRequest) (any, *cfnError) {
	st := m.stackByNameOrID(r.Get("StackName"))
	if st == nil || st.Status == "DELETE_COMPLETE" {
		return nil, nil
	}
	if st.TerminationProtection {
		return nil, validationError("Stack [%s] cannot be deleted while TerminationProtection is enabled", st.Name)
	}
	op := m.operationID()
	held, tpl := heldResources(st), st.Template
	st.Status = "DELETE_IN_PROGRESS"
	m.addEvent(st, "DELETE_IN_PROGRESS", "User Initiated", op)
	m.after(func() {
		resources := templateResources(tpl)
		var failures []string
		for _, id := range slices.Backward(held) {
			t := resourceType(resources, id)
			if retained(field(resources, id)) {
				m.addResourceEvent(st, id, t, "DELETE_SKIPPED", op)
				m.retain(st, resources, id)
				continue
			}
			m.addResourceEvent(st, id, t, "DELETE_IN_PROGRESS", op)
			if deleteFails(field(resources, id)) {
				m.addResourceEvent(st, id, t, "DELETE_FAILED", op)
				st.Events[0].ResourceStatusReason = aws.String("Resource handler returned message: \"" + id + " can't be deleted\" (HandlerErrorCode: GeneralServiceException)")
				failures = slices.Insert(failures, 0, id)
				continue
			}
			m.addResourceEvent(st, id, t, "DELETE_COMPLETE", op)
		}
		if len(failures) > 0 {
			st.created = failures
			m.transition(st, "DELETE_FAILED", "The following resource(s) failed to delete: ["+strings.Join(failures, ", ")+"].", op)
			return
		}
		st.DeletionTime = new(time.Now())
		m.transition(st, "DELETE_COMPLETE", "", op)
	})
	return nil, nil
}

// heldResources returns the logical IDs of the resources the stack holds, in the order they were created.
func heldResources(st *FakeStack) []string {
	switch st.Status {
	case "REVIEW_IN_PROGRESS", "ROLLBACK_COMPLETE":
		return nil
	case "CREATE_FAILED", "ROLLBACK_FAILED", "DELETE_FAILED":
		return st.created
	}
	return templateResources(st.Template).Keys()
}

func (m *CloudFormation) continueUpdateRollback(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	if st.Status != "UPDATE_ROLLBACK_FAILED" {
		return nil, validationError("Stack [%s] is in %s state and can not be continued", st.Name, st.Status)
	}
	skip := r.list("ResourcesToSkip")
	if r.Get("ForceRollback") == "true" {
		if len(skip) > 0 {
			return nil, validationError("ForceRollback and ResourcesToSkip are mutually exclusive")
		}
		skip = slices.Clone(st.rollbackFailures)
	}
	for _, id := range skip {
		if !strings.Contains(id, ".") && !slices.Contains(st.rollbackFailures, id) {
			return nil, validationError("Resource [%s] can not be skipped: it is not one the last rollback of stack [%s] failed on", id, st.Name)
		}
	}
	op := m.operationID()
	tpl := st.Template
	st.Status = "UPDATE_ROLLBACK_IN_PROGRESS"
	m.addEvent(st, "UPDATE_ROLLBACK_IN_PROGRESS", "", op)
	m.after(func() { m.rollBackUpdate(st, tpl, skip, op) })
	return nil, nil
}

func (m *CloudFormation) rollbackStack(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	op := m.operationID()
	switch st.Status {
	case "CREATE_FAILED":
		tpl, created := st.Template, st.created
		m.transition(st, "ROLLBACK_IN_PROGRESS", "", op)
		m.after(func() { m.rollBackCreation(st, tpl, created, op) })
	case "UPDATE_FAILED":
		tpl := st.Template
		m.transition(st, "UPDATE_ROLLBACK_IN_PROGRESS", "", op)
		m.after(func() { m.rollBackUpdate(st, tpl, nil, op) })
	default:
		return nil, validationError("Stack [%s] is in %s state and can not be rolled back", st.Name, st.Status)
	}
	return &cloudformation.RollbackStackOutput{StackId: aws.String(st.ID), OperationId: aws.String(op)}, nil
}

// rollBackCreation deletes, in reverse order, the resources of tpl that a failed creation created, ending ROLLBACK_COMPLETE, or ROLLBACK_FAILED at the first whose rollback fails.
func (m *CloudFormation) rollBackCreation(st *FakeStack, tpl *cfntemplate.Object, created []string, op string) {
	resources := templateResources(tpl)
	for i, id := range slices.Backward(created) {
		if rollbackFails(field(resources, id)) {
			m.addResourceEvent(st, id, resourceType(resources, id), "DELETE_FAILED", op)
			st.created, st.rollbackFailures = created[:i+1], []string{id}
			m.transition(st, "ROLLBACK_FAILED", "The following resource(s) failed to delete: ["+id+"].", op)
			return
		}
		m.addResourceEvent(st, id, resourceType(resources, id), "DELETE_COMPLETE", op)
	}
	st.created, st.rollbackFailures = nil, nil
	m.transition(st, "ROLLBACK_COMPLETE", "", op)
}

// skippedDuringUpdateRollback is the reason of the event CloudFormation reports for a resource a continued rollback skipped.
const skippedDuringUpdateRollback = "Resource skipped during UpdateRollback"

// rollBackUpdate rolls back a failed update from tpl, ending UPDATE_ROLLBACK_COMPLETE with the stack restored, or UPDATE_ROLLBACK_FAILED when a resource of tpl whose rollback fails isn't among skip.
// A resource of tpl among skip gets an UPDATE_COMPLETE event saying it was skipped, as CloudFormation reports it, and stays skipped, so that a later pass of the same rollback leaves it alone.
func (m *CloudFormation) rollBackUpdate(st *FakeStack, tpl *cfntemplate.Object, skip []string, op string) {
	resources := templateResources(tpl)
	var failures []string
	for _, id := range resources.Keys() {
		switch {
		case slices.Contains(st.skipped, id):
		case slices.Contains(skip, id):
			m.addResourceEvent(st, id, resourceType(resources, id), "UPDATE_COMPLETE", op)
			st.Events[0].ResourceStatusReason = aws.String(skippedDuringUpdateRollback)
			st.skipped = append(st.skipped, id)
		case rollbackFails(field(resources, id)):
			failures = append(failures, id)
		}
	}
	if len(failures) > 0 {
		for _, id := range failures {
			m.addResourceEvent(st, id, resourceType(resources, id), "UPDATE_FAILED", op)
		}
		st.rollbackFailures = failures
		m.transition(st, "UPDATE_ROLLBACK_FAILED", "The following resource(s) failed to update: ["+strings.Join(failures, ", ")+"].", op)
		return
	}
	st.restore()
	m.transition(st, "UPDATE_ROLLBACK_COMPLETE", "", op)
}

func (m *CloudFormation) updateTerminationProtection(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	st.TerminationProtection = r.Get("EnableTerminationProtection") == "true"
	return &cloudformation.UpdateTerminationProtectionOutput{StackId: aws.String(st.ID)}, nil
}

// ---------------------------------------------------------------------------
// Change set operations

func (m *CloudFormation) createChangeSet(r cfnRequest) (any, *cfnError) {
	stackName, name := r.Get("StackName"), r.Get("ChangeSetName")
	csType := cmp.Or(r.Get("ChangeSetType"), "UPDATE")
	tpl, err := parseTemplate(r.Get("TemplateBody"))
	if err != nil {
		return nil, err
	}
	var st *FakeStack
	if csType == "IMPORT" && m.stackByName(stackName) == nil {
		// An import into a stack that doesn't exist creates it, as a CREATE change set does.
		st = &FakeStack{
			Name:         stackName,
			ID:           m.stackARN(r.region, stackName),
			Status:       "REVIEW_IN_PROGRESS",
			Template:     &cfntemplate.Object{},
			Capabilities: r.list("Capabilities"),
			RoleARN:      r.Get("RoleARN"),
			CreationTime: time.Now(),
		}
		m.stacks = append(m.stacks, st)
	} else if csType == "CREATE" {
		switch existing := m.stackByName(stackName); {
		case existing != nil && existing.Status == "REVIEW_IN_PROGRESS":
			st = existing
		case existing != nil:
			return nil, &cfnError{"AlreadyExistsException", fmt.Sprintf("Stack [%s] already exists", stackName)}
		default:
			st = &FakeStack{
				Name:         stackName,
				ID:           m.stackARN(r.region, stackName),
				Status:       "REVIEW_IN_PROGRESS",
				Template:     &cfntemplate.Object{},
				Parameters:   r.parameters("Parameters"),
				Tags:         r.tags("Tags"),
				Capabilities: r.list("Capabilities"),
				RoleARN:      r.Get("RoleARN"),
				CreationTime: time.Now(),
			}
			m.stacks = append(m.stacks, st)
		}
	} else if st, err = m.requireStack(stackName); err != nil {
		return nil, err
	}
	if slices.ContainsFunc(st.ChangeSets, func(cs FakeChangeSet) bool { return cs.Name == name }) {
		return nil, &cfnError{"AlreadyExistsException", fmt.Sprintf("ChangeSet [%s] already exists", name)}
	}
	cs := FakeChangeSet{
		Name:            name,
		ID:              m.changeSetARN(r.region, name),
		StackID:         st.ID,
		Status:          "CREATE_PENDING",
		ExecutionStatus: "UNAVAILABLE",
		Type:            csType,
		Template:        tpl,
		TemplateURL:     r.Get("TemplateURL"),
		Parameters:      effectiveParameters(tpl, r.parameters("Parameters"), st.Parameters),
		Tags:            r.tags("Tags"),
		Capabilities:    r.list("Capabilities"),
		Description:     r.Get("Description"),
		CreationTime:    time.Now(),

		RollbackConfiguration: r.rollbackConfiguration(),
		ResourcesToImport:     r.resourcesToImport(),
		DeploymentConfig:      r.deploymentConfig(),
		IncludeNestedStacks:   r.Get("IncludeNestedStacks") == "true",
	}
	st.ChangeSets = append(st.ChangeSets, cs)
	st.LastChangeSetTemplate = tpl
	m.after(func() {
		if i := slices.IndexFunc(st.ChangeSets, func(c FakeChangeSet) bool { return c.ID == cs.ID }); i >= 0 {
			m.finishChangeSet(st, &st.ChangeSets[i])
		}
	})
	return &cloudformation.CreateChangeSetOutput{Id: aws.String(cs.ID), StackId: aws.String(st.ID)}, nil
}

// finishImport gives an IMPORT change set its changes, an Import of each resource it imports, and its final status.
// It fails, as CloudFormation refuses such an import, when the change set has no resources to import, when its template adds a resource it doesn't import, or when a resource it imports isn't in its template with the type it names and a DeletionPolicy, or isn't a resource outside any stack, one added with [CloudFormation.AddImportable] or retained by a stack.
func (m *CloudFormation) finishImport(st *FakeStack, cs *FakeChangeSet) {
	fail := func(format string, args ...any) {
		cs.Status, cs.StatusReason, cs.ExecutionStatus = "FAILED", fmt.Sprintf(format, args...), "UNAVAILABLE"
	}
	if len(cs.ResourcesToImport) == 0 {
		fail("ResourcesToImport must be specified for an IMPORT change set")
		return
	}
	imported := map[string]types.ResourceToImport{}
	for _, r := range cs.ResourcesToImport {
		imported[aws.ToString(r.LogicalResourceId)] = r
	}
	resources, current := templateResources(cs.Template), templateResources(st.Template)
	for _, id := range resources.Keys() {
		if _, ok := current.Get(id); !ok {
			if _, ok := imported[id]; !ok {
				fail("Resource %s is not imported; an import can't create new resources", id)
				return
			}
		}
	}
	cs.Changes = nil
	for _, r := range cs.ResourcesToImport {
		id, typ := aws.ToString(r.LogicalResourceId), aws.ToString(r.ResourceType)
		def, ok := field(resources, id).(*cfntemplate.Object)
		_, held := current.Get(id)
		switch {
		case !ok:
			fail("Resource %s to import is not in the template", id)
			return
		case held:
			fail("Resource %s to import is already in the stack", id)
			return
		case field(def, "Type") != typ:
			fail("Resource %s to import is of type %s in the template, not %s", id, field(def, "Type"), typ)
			return
		case field(def, "DeletionPolicy") == nil:
			fail("Resource %s to import must have a DeletionPolicy", id)
			return
		case !m.isImportable(typ, r.ResourceIdentifier):
			fail("Resource of type '%s' with identifier '%v' does not exist", typ, r.ResourceIdentifier)
			return
		}
		cs.Changes = append(cs.Changes, types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionImport, LogicalResourceId: aws.String(id), ResourceType: aws.String(typ), PhysicalResourceId: aws.String(firstIdentifier(r.ResourceIdentifier))}})
	}
	cs.Status, cs.ExecutionStatus = "CREATE_COMPLETE", "AVAILABLE"
}

// isImportable reports whether a resource of the type, with the identifier, is outside any stack.
func (m *CloudFormation) isImportable(resourceType string, identifier map[string]string) bool {
	for _, r := range m.importable {
		if r.resourceType == resourceType && maps.Equal(r.identifier, identifier) {
			return true
		}
	}
	for _, r := range m.retained {
		if r.Type == resourceType && slices.Contains(slices.Collect(maps.Values(identifier)), r.PhysicalID) {
			return true
		}
	}
	return false
}

// taken removes an imported resource from those outside any stack, so that it can't be imported again.
func (m *CloudFormation) taken(resourceType string, identifier map[string]string) {
	m.importable = slices.DeleteFunc(m.importable, func(r importable) bool {
		return r.resourceType == resourceType && maps.Equal(r.identifier, identifier)
	})
	m.retained = slices.DeleteFunc(m.retained, func(r RetainedResource) bool {
		return r.Type == resourceType && slices.Contains(slices.Collect(maps.Values(identifier)), r.PhysicalID)
	})
}

// firstIdentifier returns the value of an import's identifier with the first key, which the model takes as the resource's physical ID.
func firstIdentifier(identifier map[string]string) string {
	keys := slices.Sorted(maps.Keys(identifier))
	if len(keys) == 0 {
		return ""
	}
	return identifier[keys[0]]
}

// finishChangeSet gives a change set its changes and final status: upstream's finalizeCreateChangeSet.
func (m *CloudFormation) finishChangeSet(st *FakeStack, cs *FakeChangeSet) {
	cs.Status = "CREATE_IN_PROGRESS"
	if o := m.overrideStatus; o != nil {
		cs.Status, cs.StatusReason, cs.ExecutionStatus = o.status, o.reason, o.executionStatus
		m.overrideStatus = nil
		return
	}
	if m.hasOverrideEarly {
		cs.Status, cs.StatusReason, cs.ExecutionStatus = "FAILED", "AWS::EarlyValidation failed", "UNAVAILABLE"
		cs.EarlyValidationErrors = m.overrideEarlyValidation
		m.overrideEarlyValidation, m.hasOverrideEarly = nil, false
		return
	}
	if m.overrideFailureEvents != nil {
		cs.Status, cs.StatusReason, cs.ExecutionStatus = "FAILED", "Change set creation failed due to prepared errors", "UNAVAILABLE"
		cs.FailureEvents = m.overrideFailureEvents
		m.overrideFailureEvents = nil
		return // upstream carries on, and the computed status replaces the failure (L.1-D5)
	}

	if cs.Type == "IMPORT" {
		m.finishImport(st, cs)
		return
	}
	overridden := m.hasOverrideChanges
	switch {
	case overridden:
		cs.Changes = m.overrideChanges
		m.overrideChanges, m.hasOverrideChanges = nil, false
	case cs.TemplateURL != "":
		// The model can't read a template from a URL, so it assumes there are changes.
		cs.Changes = []types.Change{{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: types.ChangeActionModify, LogicalResourceId: aws.String("TemplateURLChange"), ResourceType: aws.String(stackType)}}}
	default:
		cs.Changes = computeChanges(st.Template, cs.Template)
	}

	// Retrying a failed stack, or changing its template, tags or parameters, is a change even without resource changes, unless the changes were overridden.
	failedStack := strings.Contains(st.Status, "FAILED") || strings.Contains(st.Status, "ROLLBACK")
	otherChanges := !overridden && len(cs.Changes) == 0 && (failedStack || templateJSON(st.Template) != templateJSON(cs.Template) || !tagsEqual(st.Tags, cs.Tags) || !parametersEqual(st.Parameters, cs.Parameters) || rollbackConfigurationChanged(st.RollbackConfiguration, cs.RollbackConfiguration))
	if len(cs.Changes) == 0 && !otherChanges {
		cs.Status, cs.StatusReason, cs.ExecutionStatus = "FAILED", "The submitted information didn't contain changes.", "UNAVAILABLE"
		return
	}
	cs.Status, cs.ExecutionStatus = "CREATE_COMPLETE", "AVAILABLE"
}

func (m *CloudFormation) describeChangeSet(r cfnRequest) (any, *cfnError) {
	st, cs, err := m.resolveChangeSet(r.Get("ChangeSetName"), r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	changes, next := pageOf(cs.Changes, r.Get("NextToken"), m.opts.PageSize)
	return &cloudformation.DescribeChangeSetOutput{
		ChangeSetId:      aws.String(cs.ID),
		ChangeSetName:    aws.String(cs.Name),
		StackId:          aws.String(cs.StackID),
		StackName:        aws.String(st.Name),
		Status:           types.ChangeSetStatus(cs.Status),
		StatusReason:     optional(cs.StatusReason),
		ExecutionStatus:  types.ExecutionStatus(cs.ExecutionStatus),
		Changes:          changes,
		Parameters:       cs.Parameters,
		Tags:             cs.Tags,
		Capabilities:     capabilities(cs.Capabilities),
		Description:      optional(cs.Description),
		CreationTime:     new(cs.CreationTime),
		DeploymentConfig: changeSetDeploymentConfig(cs.DeploymentConfig),
		NextToken:        optional(next),
	}, nil
}

func (m *CloudFormation) executeChangeSet(r cfnRequest) (any, *cfnError) {
	st, cs, err := m.resolveChangeSet(r.Get("ChangeSetName"), r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	if cs.ExecutionStatus != "AVAILABLE" {
		return nil, &cfnError{"InvalidChangeSetStatus", fmt.Sprintf("ChangeSet [%s] is in %s state and cannot be executed", cs.Name, cs.ExecutionStatus)}
	}
	// Real CloudFormation deletes the stack's other change sets too; the model leaves them, so that tests' concurrent operations don't interfere.
	exec := *cs
	st.ChangeSets = slices.DeleteFunc(st.ChangeSets, func(c FakeChangeSet) bool { return c.ID == exec.ID })

	previous := *st
	st.Template = exec.Template
	if len(exec.Parameters) > 0 {
		st.Parameters = exec.Parameters
	}
	if len(exec.Tags) > 0 {
		st.Tags = exec.Tags
	}
	if len(exec.Capabilities) > 0 {
		st.Capabilities = exec.Capabilities
	}
	if exec.RollbackConfiguration != nil {
		st.RollbackConfiguration = exec.RollbackConfiguration
	}
	create := exec.Type == "CREATE"
	inProgress, complete, failed, rollback, rolledBack := "UPDATE_IN_PROGRESS", "UPDATE_COMPLETE", "UPDATE_FAILED", "UPDATE_ROLLBACK_IN_PROGRESS", "UPDATE_ROLLBACK_COMPLETE"
	switch {
	case create:
		inProgress, complete, failed, rollback, rolledBack = "CREATE_IN_PROGRESS", "CREATE_COMPLETE", "CREATE_FAILED", "ROLLBACK_IN_PROGRESS", "ROLLBACK_COMPLETE"
	case exec.Type == "IMPORT":
		// The model rolls back a failed import whatever DisableRollback says.
		inProgress, complete, failed, rollback, rolledBack = "IMPORT_IN_PROGRESS", "IMPORT_COMPLETE", "IMPORT_ROLLBACK_IN_PROGRESS", "IMPORT_ROLLBACK_IN_PROGRESS", "IMPORT_ROLLBACK_COMPLETE"
		// A copy, so that previous keeps the physical IDs a rollback restores.
		st.PhysicalIDs = maps.Clone(st.PhysicalIDs)
		if st.PhysicalIDs == nil {
			st.PhysicalIDs = map[string]string{}
		}
		for _, r := range exec.ResourcesToImport {
			st.PhysicalIDs[aws.ToString(r.LogicalResourceId)] = firstIdentifier(r.ResourceIdentifier)
		}
	}
	op := m.operationID()
	st.Status = inProgress
	st.LastUpdatedTime = new(time.Now())
	m.addEvent(st, inProgress, "User Initiated", op)
	disableRollback := r.Get("DisableRollback") == "true" && exec.Type != "IMPORT"
	m.after(func() {
		switch {
		case !m.shouldFail(exec.Template):
			for _, r := range exec.ResourcesToImport {
				m.taken(aws.ToString(r.ResourceType), r.ResourceIdentifier)
			}
			m.completeDeployment(st, previous.Template, exec.Template)
			m.transition(st, complete, "", op)
		case disableRollback:
			if !create {
				st.rollbackTo = previous.state()
			}
			m.transition(st, failed, "Resource operation failed", op)
		default:
			m.transition(st, rollback, "Resource operation failed", op)
			m.after(func() {
				if create {
					m.transition(st, rolledBack, "", op)
					return
				}
				if exec.Type == "IMPORT" {
					st.Template, st.Parameters, st.Tags, st.Capabilities, st.PhysicalIDs = previous.Template, previous.Parameters, previous.Tags, previous.Capabilities, previous.PhysicalIDs
					m.transition(st, rolledBack, "", op)
					return
				}
				// A rolled-back update leaves the stack as it was, where upstream keeps the failed template (L.1-D5).
				st.rollbackTo = previous.state()
				m.rollBackUpdate(st, exec.Template, nil, op)
			})
		}
	})
	return nil, nil
}

func (m *CloudFormation) deleteChangeSet(r cfnRequest) (any, *cfnError) {
	stackName := r.Get("StackName")
	st, cs, err := m.resolveChangeSet(r.Get("ChangeSetName"), stackName)
	if err != nil {
		if err.code != "ChangeSetNotFound" {
			return nil, err
		}
		// Deleting succeeds as long as the stack exists, even if the change set doesn't.
		if stackName != "" {
			if _, err := m.requireStack(stackName); err != nil {
				return nil, err
			}
		}
		return nil, nil
	}
	if cs.Status == "CREATE_IN_PROGRESS" || cs.Status == "DELETE_IN_PROGRESS" {
		return nil, &cfnError{"InvalidChangeSetStatus", fmt.Sprintf("ChangeSet [%s] is in %s state and cannot be deleted", cs.Name, cs.Status)}
	}
	deleted := *cs
	st.ChangeSets = slices.DeleteFunc(st.ChangeSets, func(c FakeChangeSet) bool { return c.ID == deleted.ID })
	m.deleteNestedChangeSets(deleted)
	return nil, nil
}

// ---------------------------------------------------------------------------
// Queries

func (m *CloudFormation) describeStacks(r cfnRequest) (any, *cfnError) {
	if name := r.Get("StackName"); name != "" {
		st, err := m.requireStack(name)
		if err != nil {
			return nil, err
		}
		return &cloudformation.DescribeStacksOutput{Stacks: []types.Stack{st.description()}}, nil
	}
	var live []*FakeStack
	for _, st := range m.stacks {
		if st.Status != "DELETE_COMPLETE" {
			live = append(live, st)
		}
	}
	page, next := pageOf(live, r.Get("NextToken"), m.opts.PageSize)
	out := &cloudformation.DescribeStacksOutput{NextToken: optional(next)}
	for _, st := range page {
		out.Stacks = append(out.Stacks, st.description())
	}
	return out, nil
}

func (st *FakeStack) description() types.Stack {
	return types.Stack{
		StackName:                   aws.String(st.Name),
		StackId:                     aws.String(st.ID),
		StackStatus:                 types.StackStatus(st.Status),
		StackStatusReason:           optional(st.StatusReason),
		CreationTime:                new(st.CreationTime),
		LastUpdatedTime:             st.LastUpdatedTime,
		DeletionTime:                st.DeletionTime,
		Parameters:                  st.Parameters,
		Tags:                        st.Tags,
		Capabilities:                capabilities(st.Capabilities),
		Outputs:                     st.Outputs,
		NotificationARNs:            st.NotificationARNs,
		EnableTerminationProtection: aws.Bool(st.TerminationProtection),
		RoleARN:                     optional(st.RoleARN),
		RollbackConfiguration:       st.RollbackConfiguration,
		DeploymentConfig:            st.DeploymentConfig,
	}
}

// changeSetDeploymentConfig is the DeploymentConfig DescribeChangeSet returns for a change set created with config: the mode, STANDARD by default, and whether rollback is disabled, which an express change set is by default and a standard one never records.
func changeSetDeploymentConfig(config *types.DeploymentConfig) *types.DeploymentConfig {
	mode := types.DeploymentConfigModeStandard
	var disable *bool
	if config != nil {
		mode, disable = cmp.Or(config.Mode, mode), config.DisableRollback
	}
	if disable == nil {
		disable = aws.Bool(mode == types.DeploymentConfigModeExpress)
	}
	return &types.DeploymentConfig{Mode: mode, DisableRollback: disable}
}

func (m *CloudFormation) listStacks(r cfnRequest) (any, *cfnError) {
	filter := r.list("StackStatusFilter")
	var matching []*FakeStack
	for _, st := range m.stacks {
		if len(filter) == 0 || slices.Contains(filter, st.Status) {
			matching = append(matching, st)
		}
	}
	page, next := pageOf(matching, r.Get("NextToken"), m.opts.PageSize)
	out := &cloudformation.ListStacksOutput{NextToken: optional(next)}
	for _, st := range page {
		out.StackSummaries = append(out.StackSummaries, types.StackSummary{
			StackName:       aws.String(st.Name),
			StackId:         aws.String(st.ID),
			StackStatus:     types.StackStatus(st.Status),
			CreationTime:    new(st.CreationTime),
			LastUpdatedTime: st.LastUpdatedTime,
			DeletionTime:    st.DeletionTime,
		})
	}
	return out, nil
}

func (m *CloudFormation) getTemplate(r cfnRequest) (any, *cfnError) {
	var tpl *cfntemplate.Object
	if name := r.Get("ChangeSetName"); name != "" {
		_, cs, err := m.resolveChangeSet(name, r.Get("StackName"))
		if err != nil {
			return nil, err
		}
		tpl = cs.Template
	} else {
		st, err := m.requireStack(r.Get("StackName"))
		if err != nil {
			return nil, err
		}
		tpl = st.Template
	}
	return &cloudformation.GetTemplateOutput{TemplateBody: aws.String(templateJSON(tpl))}, nil
}

func (m *CloudFormation) getTemplateSummary(r cfnRequest) (any, *cfnError) {
	tpl := &cfntemplate.Object{}
	switch {
	case r.Get("TemplateBody") != "":
		var err *cfnError
		if tpl, err = parseTemplate(r.Get("TemplateBody")); err != nil {
			return nil, err
		}
	case r.Get("StackName") != "":
		st, err := m.requireStack(r.Get("StackName"))
		if err != nil {
			return nil, err
		}
		tpl = st.Template
	}
	out := &cloudformation.GetTemplateSummaryOutput{}
	if params, ok := field(tpl, "Parameters").(*cfntemplate.Object); ok {
		for _, key := range params.Keys() {
			p, _ := field(params, key).(*cfntemplate.Object)
			d := types.ParameterDeclaration{ParameterKey: aws.String(key), ParameterType: aws.String("String")}
			if t, ok := field(p, "Type").(string); ok {
				d.ParameterType = aws.String(t)
			}
			if v := field(p, "Default"); v != nil {
				d.DefaultValue = aws.String(jsonText(v))
			}
			if s, ok := field(p, "Description").(string); ok {
				d.Description = aws.String(s)
			}
			out.Parameters = append(out.Parameters, d)
		}
	}
	resources := templateResources(tpl)
	for _, id := range resources.Keys() {
		if t := resourceType(resources, id); !slices.Contains(out.ResourceTypes, t) {
			out.ResourceTypes = append(out.ResourceTypes, t)
		}
	}
	for _, t := range out.ResourceTypes {
		identifiers, ok := importIdentifiers[t]
		if !ok {
			continue
		}
		s := types.ResourceIdentifierSummary{ResourceType: aws.String(t), ResourceIdentifiers: identifiers}
		for _, id := range resources.Keys() {
			if resourceType(resources, id) == t {
				s.LogicalResourceIds = append(s.LogicalResourceIds, id)
			}
		}
		out.ResourceIdentifierSummaries = append(out.ResourceIdentifierSummaries, s)
	}
	return out, nil
}

// importIdentifiers are the import identifiers of the resource types the model knows them for.
var importIdentifiers = map[string][]string{
	"AWS::S3::Bucket":       {"BucketName"},
	"AWS::DynamoDB::Table":  {"TableName"},
	"AWS::Lambda::Function": {"FunctionName"},
	"AWS::SNS::Topic":       {"TopicArn"},
	"AWS::IAM::RolePolicy":  {"PolicyName", "RoleName"},
}

func (m *CloudFormation) listStackResources(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	resources := templateResources(st.Template)
	page, next := pageOf(heldResources(st), r.Get("NextToken"), m.opts.PageSize)
	out := &cloudformation.ListStackResourcesOutput{NextToken: optional(next)}
	for _, id := range page {
		out.StackResourceSummaries = append(out.StackResourceSummaries, types.StackResourceSummary{
			LogicalResourceId:    aws.String(id),
			PhysicalResourceId:   optional(st.PhysicalIDs[id]),
			ResourceType:         aws.String(resourceType(resources, id)),
			ResourceStatus:       types.ResourceStatusCreateComplete,
			LastUpdatedTimestamp: new(time.Now()),
		})
	}
	return out, nil
}

func (m *CloudFormation) describeStackEvents(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	// The token names the event the page starts at, so pages don't shift as new events arrive at the front (L.1-D5).
	start := 0
	if token := r.Get("NextToken"); token != "" {
		start = max(0, slices.IndexFunc(st.Events, func(e types.StackEvent) bool { return aws.ToString(e.EventId) == token }))
	}
	end := min(start+m.opts.PageSize, len(st.Events))
	out := &cloudformation.DescribeStackEventsOutput{StackEvents: st.Events[start:end]}
	if end < len(st.Events) {
		out.NextToken = st.Events[end].EventId
	}
	return out, nil
}

func (m *CloudFormation) listChangeSets(r cfnRequest) (any, *cfnError) {
	st, err := m.requireStack(r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	page, next := pageOf(st.ChangeSets, r.Get("NextToken"), m.opts.PageSize)
	out := &cloudformation.ListChangeSetsOutput{NextToken: optional(next)}
	for _, cs := range page {
		out.Summaries = append(out.Summaries, types.ChangeSetSummary{
			ChangeSetId:     aws.String(cs.ID),
			ChangeSetName:   aws.String(cs.Name),
			StackId:         aws.String(cs.StackID),
			StackName:       aws.String(st.Name),
			Status:          types.ChangeSetStatus(cs.Status),
			StatusReason:    optional(cs.StatusReason),
			ExecutionStatus: types.ExecutionStatus(cs.ExecutionStatus),
			CreationTime:    new(cs.CreationTime),
		})
	}
	return out, nil
}

func (m *CloudFormation) describeEvents(r cfnRequest) (any, *cfnError) {
	name := r.Get("ChangeSetName")
	operation := r.Get("OperationId")
	if r.Get("Filters.FailedEvents") != "true" || name == "" && (r.Get("StackName") == "" || operation == "") {
		return nil, validationError("FakeCloudFormation: describeEvents only supports (ChangeSetName | StackName + OperationId) + Filters.FailedEvents=true")
	}
	if name == "" {
		st, err := m.requireStack(r.Get("StackName"))
		if err != nil {
			return nil, err
		}
		events := slices.DeleteFunc(slices.Clone(st.OperationEvents), func(e types.OperationEvent) bool { return aws.ToString(e.OperationId) != operation })
		page, next := pageOf(events, r.Get("NextToken"), m.opts.PageSize)
		return &cloudformation.DescribeEventsOutput{OperationEvents: page, NextToken: optional(next)}, nil
	}
	_, cs, err := m.resolveChangeSet(name, r.Get("StackName"))
	if err != nil {
		return nil, err
	}
	events := slices.Clone(cs.FailureEvents)
	for _, e := range cs.EarlyValidationErrors {
		events = append(events, types.OperationEvent{
			EventId:                aws.String(fmt.Sprint(m.newID())),
			StackId:                aws.String(cs.StackID),
			EventType:              types.EventTypeValidationError,
			LogicalResourceId:      aws.String(e.LogicalID),
			ResourceType:           optional(e.ResourceType),
			ValidationStatusReason: aws.String(e.StatusReason),
			ValidationPath:         aws.String(e.Path),
			ValidationName:         aws.String(cmp.Or(e.Name, "NAME_CONFLICT_VALIDATION")),
			Timestamp:              new(time.Now()),
		})
	}
	return &cloudformation.DescribeEventsOutput{OperationEvents: events}, nil
}

// ---------------------------------------------------------------------------
// Helpers

// after runs fn under the model's lock once its delay has passed, on the clock of the calling goroutine's bubble, if any.
func (m *CloudFormation) after(fn func()) {
	time.AfterFunc(m.opts.Delay, func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		fn()
	})
}

func (m *CloudFormation) newID() int {
	m.nextID++
	return m.nextID
}

func (m *CloudFormation) operationID() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", m.newID())
}

func (m *CloudFormation) stackARN(region, name string) string {
	return fmt.Sprintf("arn:aws:cloudformation:%s:123456789012:stack/%s/00000000-0000-4000-8000-%012d", region, name, m.newID())
}

func (m *CloudFormation) changeSetARN(region, name string) string {
	return fmt.Sprintf("arn:aws:cloudformation:%s:123456789012:changeSet/%s/00000000-0000-4000-8000-%012d", region, name, m.newID())
}

// stackByName returns the newest stack named name, ignoring deleted ones.
func (m *CloudFormation) stackByName(name string) *FakeStack {
	for _, st := range slices.Backward(m.stacks) {
		if st.Name == name && st.Status != "DELETE_COMPLETE" {
			return st
		}
	}
	return nil
}

// stackByNameOrID returns the stack named nameOrID, or else whose ID it is, deleted or not.
func (m *CloudFormation) stackByNameOrID(nameOrID string) *FakeStack {
	if st := m.stackByName(nameOrID); st != nil {
		return st
	}
	for _, st := range m.stacks {
		if st.ID == nameOrID {
			return st
		}
	}
	return nil
}

func (m *CloudFormation) requireStack(nameOrID string) (*FakeStack, *cfnError) {
	if st := m.stackByNameOrID(nameOrID); st != nil {
		return st, nil
	}
	return nil, validationError("Stack with id %s does not exist", nameOrID)
}

func requireStable(st *FakeStack) *cfnError {
	if strings.HasSuffix(st.Status, "_IN_PROGRESS") {
		return validationError("Stack [%s] is in %s state and can not be updated", st.Name, st.Status)
	}
	return nil
}

// resolveChangeSet finds a change set by name or ARN, in the named stack, or, when stackName is empty, in whichever stack has it.
func (m *CloudFormation) resolveChangeSet(nameOrARN, stackName string) (*FakeStack, *FakeChangeSet, *cfnError) {
	candidates := m.stacks
	if stackName != "" {
		st, err := m.requireStack(stackName)
		if err != nil {
			return nil, nil, err
		}
		candidates = []*FakeStack{st}
	}
	for _, st := range candidates {
		if i := slices.IndexFunc(st.ChangeSets, func(cs FakeChangeSet) bool { return cs.Name == nameOrARN || cs.ID == nameOrARN }); i >= 0 {
			return st, &st.ChangeSets[i], nil
		}
	}
	return nil, nil, changeSetNotFound(nameOrARN)
}

// shouldFail reports whether a deploy of tpl fails: a resource has Fail: true, or the model is set to fail it.
func (m *CloudFormation) shouldFail(tpl *cfntemplate.Object) bool {
	if m.forceFail() {
		return true
	}
	resources := templateResources(tpl)
	return slices.ContainsFunc(resources.Keys(), func(id string) bool { return failing(field(resources, id)) })
}

// forceFail reports whether every resource fails, using up FailFirstDeploy.
func (m *CloudFormation) forceFail() bool {
	if m.opts.AlwaysFailResources {
		return true
	}
	if m.opts.FailFirstDeploy {
		m.opts.FailFirstDeploy = false
		return true
	}
	return false
}

// rollbackFails reports whether a resource's Properties have FailRollback: true, which fails every rollback of it.
func rollbackFails(resource any) bool {
	r, _ := resource.(*cfntemplate.Object)
	if r == nil {
		return false
	}
	props, _ := field(r, "Properties").(*cfntemplate.Object)
	return props != nil && field(props, "FailRollback") == true
}

// deleteFails reports whether a resource's Properties have FailDelete: true, which fails every deletion of it.
func deleteFails(resource any) bool {
	r, _ := resource.(*cfntemplate.Object)
	if r == nil {
		return false
	}
	props, _ := field(r, "Properties").(*cfntemplate.Object)
	return props != nil && field(props, "FailDelete") == true
}

func failing(resource any) bool {
	r, _ := resource.(*cfntemplate.Object)
	if r == nil {
		return false
	}
	props, _ := field(r, "Properties").(*cfntemplate.Object)
	return props != nil && field(props, "Fail") == true
}

// createResources emits the creation events of tpl's resources, in order, stopping at the first that fails, and returns those created.
func (m *CloudFormation) createResources(st *FakeStack, tpl *cfntemplate.Object, op string) (created []string, failed bool) {
	forceFail := m.forceFail()
	resources := templateResources(tpl)
	for _, id := range resources.Keys() {
		t := resourceType(resources, id)
		m.addResourceEvent(st, id, t, "CREATE_IN_PROGRESS", op)
		if forceFail || failing(field(resources, id)) {
			m.addResourceEvent(st, id, t, "CREATE_FAILED", op)
			return created, true
		}
		m.addResourceEvent(st, id, t, "CREATE_COMPLETE", op)
		m.givePhysicalID(st, id)
		created = append(created, id)
	}
	return created, false
}

// givePhysicalID gives the stack's resource id a physical ID, unless it has one.
func (m *CloudFormation) givePhysicalID(st *FakeStack, id string) {
	if _, ok := st.PhysicalIDs[id]; ok {
		return
	}
	if st.PhysicalIDs == nil {
		st.PhysicalIDs = map[string]string{}
	}
	st.PhysicalIDs[id] = strings.ToLower(fmt.Sprintf("%s-%s-%d", st.Name, id, m.newID()))
}

// completeDeployment does what a deployment of tpl that succeeds does to the stack besides its status, where from is the template it replaces: it gives each resource of tpl a physical ID, retains the resources from has with DeletionPolicy Retain that tpl leaves out, and deletes the others, and resolves the outputs.
func (m *CloudFormation) completeDeployment(st *FakeStack, from, tpl *cfntemplate.Object) {
	before, after := templateResources(from), templateResources(tpl)
	for _, id := range after.Keys() {
		m.givePhysicalID(st, id)
	}
	for _, id := range before.Keys() {
		if _, ok := after.Get(id); ok {
			continue
		}
		if retained(field(before, id)) {
			m.retain(st, before, id)
		}
		delete(st.PhysicalIDs, id)
	}
	declared, ok := field(tpl, "Outputs").(*cfntemplate.Object)
	if !ok {
		if field(from, "Outputs") == nil {
			return
		}
		declared = &cfntemplate.Object{}
	}
	st.Outputs = nil
	for _, key := range declared.Keys() {
		o, _ := field(declared, key).(*cfntemplate.Object)
		out := types.Output{OutputKey: aws.String(key), OutputValue: aws.String(resolveValue(st, field(o, "Value")))}
		if d, ok := field(o, "Description").(string); ok {
			out.Description = aws.String(d)
		}
		st.Outputs = append(st.Outputs, out)
	}
}

// resolveValue returns an output's value as the model resolves it: a string as it is, a Ref to a resource its physical ID, and to a parameter its value, a Fn::GetAtt "<physical ID>.<attribute>", and anything else its JSON.
func resolveValue(st *FakeStack, v any) string {
	o, ok := v.(*cfntemplate.Object)
	if !ok || o.Len() != 1 {
		return jsonText(v)
	}
	if ref, ok := field(o, "Ref").(string); ok {
		if id, ok := st.PhysicalIDs[ref]; ok {
			return id
		}
		if i := slices.IndexFunc(st.Parameters, func(p types.Parameter) bool { return aws.ToString(p.ParameterKey) == ref }); i >= 0 {
			return aws.ToString(st.Parameters[i].ParameterValue)
		}
	}
	if att, ok := field(o, "Fn::GetAtt").([]any); ok && len(att) == 2 {
		id, _ := att[0].(string)
		attr, _ := att[1].(string)
		if physical, ok := st.PhysicalIDs[id]; ok && attr != "" {
			return physical + "." + attr
		}
	}
	return jsonText(v)
}

// retained reports whether a resource's DeletionPolicy is Retain.
func retained(resource any) bool {
	r, _ := resource.(*cfntemplate.Object)
	return field(r, "DeletionPolicy") == "Retain"
}

// retain keeps the stack's resource id, of resources, among the retained resources.
func (m *CloudFormation) retain(st *FakeStack, resources *cfntemplate.Object, id string) {
	m.retained = append(m.retained, RetainedResource{StackName: st.Name, StackID: st.ID, LogicalID: id, Type: resourceType(resources, id), PhysicalID: st.PhysicalIDs[id]})
}

func (m *CloudFormation) transition(st *FakeStack, status, reason, op string) {
	st.Status, st.StatusReason = status, reason
	m.addEvent(st, status, reason, op)
}

func (m *CloudFormation) addEvent(st *FakeStack, status, reason, op string) {
	e := types.StackEvent{
		StackId:            aws.String(st.ID),
		StackName:          aws.String(st.Name),
		EventId:            aws.String(fmt.Sprint(m.newID())),
		LogicalResourceId:  aws.String(st.Name),
		PhysicalResourceId: aws.String(st.ID),
		ResourceType:       aws.String(stackType),
		ResourceStatus:     types.ResourceStatus(status),
		OperationId:        aws.String(op),
		Timestamp:          new(time.Now()),
	}
	if reason != "" {
		e.ResourceStatusReason = aws.String(reason)
	}
	st.Events = slices.Insert(st.Events, 0, e)
}

func (m *CloudFormation) addResourceEvent(st *FakeStack, logicalID, resourceType, status, op string) {
	st.Events = slices.Insert(st.Events, 0, types.StackEvent{
		StackId:            aws.String(st.ID),
		StackName:          aws.String(st.Name),
		EventId:            aws.String(fmt.Sprint(m.newID())),
		LogicalResourceId:  aws.String(logicalID),
		PhysicalResourceId: aws.String(fmt.Sprintf("fake-%s-%d", logicalID, m.newID())),
		ResourceType:       aws.String(resourceType),
		ResourceStatus:     types.ResourceStatus(status),
		OperationId:        aws.String(op),
		Timestamp:          new(time.Now()),
	})
}

// computeChanges returns the changes from one template to another: added, removed, and modified resources, and a synthetic change when only other sections differ.
func computeChanges(from, to *cfntemplate.Object) []types.Change {
	before, after := templateResources(from), templateResources(to)
	var changes []types.Change
	change := func(action types.ChangeAction, id, resourceType string, replacement types.Replacement) {
		changes = append(changes, types.Change{Type: types.ChangeTypeResource, ResourceChange: &types.ResourceChange{Action: action, LogicalResourceId: aws.String(id), ResourceType: aws.String(resourceType), Replacement: replacement}})
	}
	for _, id := range after.Keys() {
		if _, ok := before.Get(id); !ok {
			change(types.ChangeActionAdd, id, resourceType(after, id), "")
		}
	}
	for _, id := range before.Keys() {
		if _, ok := after.Get(id); !ok {
			change(types.ChangeActionRemove, id, resourceType(before, id), "")
		}
	}
	for _, id := range after.Keys() {
		if _, ok := before.Get(id); ok && propertiesJSON(before, id) != propertiesJSON(after, id) {
			change(types.ChangeActionModify, id, resourceType(after, id), types.ReplacementFalse)
		}
	}
	if len(changes) == 0 && templateJSON(from) != templateJSON(to) {
		change(types.ChangeActionModify, "TemplateChange", stackType, "")
	}
	return changes
}

const stackType = "AWS::CloudFormation::Stack"

// parseTemplate reads a template body, JSON or YAML, as upstream's yaml.parse does; an empty body is an empty template.
func parseTemplate(body string) (*cfntemplate.Object, *cfnError) {
	if strings.TrimSpace(body) == "" {
		return &cfntemplate.Object{}, nil
	}
	v, err := cfntemplate.ParseYAML([]byte(body))
	if strings.HasPrefix(strings.TrimSpace(body), "{") {
		v, err = cfntemplate.ParseJSON([]byte(body))
	}
	o, ok := v.(*cfntemplate.Object)
	if err != nil || !ok {
		return nil, validationError("Error parsing template: %s", body)
	}
	return o, nil
}

// templateJSON returns v as JSON.stringify writes it, which is how upstream compares templates and serves them.
func templateJSON(v any) string {
	b, err := cfntemplate.FormatJSON(v, "")
	if err != nil {
		panic(err) // the model's templates are parsed template values
	}
	return string(b)
}

// jsonText returns a string as it is, and any other value as JSON.
func jsonText(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return templateJSON(v)
}

func templateResources(tpl *cfntemplate.Object) *cfntemplate.Object {
	if r, ok := field(tpl, "Resources").(*cfntemplate.Object); ok {
		return r
	}
	return &cfntemplate.Object{}
}

func resourceType(resources *cfntemplate.Object, id string) string {
	r, _ := field(resources, id).(*cfntemplate.Object)
	t, _ := field(r, "Type").(string)
	return t
}

func propertiesJSON(resources *cfntemplate.Object, id string) string {
	r, _ := field(resources, id).(*cfntemplate.Object)
	if p, ok := field(r, "Properties").(*cfntemplate.Object); ok {
		return templateJSON(p)
	}
	return "{}"
}

// field returns o's value for key, or nil when o is nil or has none.
func field(o *cfntemplate.Object, key string) any {
	if o == nil {
		return nil
	}
	v, _ := o.Get(key)
	return v
}

// parametersEqual reports whether a and b hold the same parameters, by key, whatever their order, as CloudFormation compares them.
func parametersEqual(a, b []types.Parameter) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.ContainsFunc(b, func(y types.Parameter) bool {
			return aws.ToString(x.ParameterKey) == aws.ToString(y.ParameterKey) && aws.ToString(x.ParameterValue) == aws.ToString(y.ParameterValue) && aws.ToBool(x.UsePreviousValue) == aws.ToBool(y.UsePreviousValue)
		}) {
			return false
		}
	}
	return true
}

func tagsEqual(a, b []types.Tag) bool {
	return slices.EqualFunc(a, b, func(x, y types.Tag) bool {
		return aws.ToString(x.Key) == aws.ToString(y.Key) && aws.ToString(x.Value) == aws.ToString(y.Value)
	})
}

// pageOf returns the page of items that token, an index, starts, and the next page's token.
func pageOf[T any](items []T, token string, size int) ([]T, string) {
	start := 0
	fmt.Sscan(token, &start)
	start = min(max(start, 0), len(items))
	end := min(start+size, len(items))
	next := ""
	if end < len(items) {
		next = fmt.Sprint(end)
	}
	return items[start:end], next
}

// orCurrent returns s, or current when s is nil: upstream's input ?? current.
// effectiveParameters returns the parameters a stack has after an operation that sends sent with the template tpl: sent, with UsePreviousValue resolved against current, then each other parameter tpl declares with a default, given its default, as CloudFormation records them.
// It is nil when nothing was sent, which the model takes as leaving the stack's parameters as they are.
func effectiveParameters(tpl *cfntemplate.Object, sent, current []types.Parameter) []types.Parameter {
	if sent == nil {
		return nil
	}
	out := resolvePrevious(sent, current)
	declared, _ := field(tpl, "Parameters").(*cfntemplate.Object)
	if declared == nil {
		return out
	}
	for _, name := range declared.Keys() {
		if slices.ContainsFunc(out, func(p types.Parameter) bool { return aws.ToString(p.ParameterKey) == name }) {
			continue
		}
		decl, _ := declared.Get(name)
		d, ok := decl.(*cfntemplate.Object)
		if !ok {
			continue
		}
		def, ok := d.Get("Default")
		if !ok {
			continue
		}
		out = append(out, types.Parameter{ParameterKey: aws.String(name), ParameterValue: aws.String(jsonText(def))})
	}
	return out
}

// resolvePrevious returns params with each one sent with UsePreviousValue given the value of the same key in current, as CloudFormation resolves it; one with no current value keeps the flag.
func resolvePrevious(params, current []types.Parameter) []types.Parameter {
	if params == nil {
		return nil
	}
	out := make([]types.Parameter, len(params))
	for i, p := range params {
		out[i] = p
		if !aws.ToBool(p.UsePreviousValue) {
			continue
		}
		if j := slices.IndexFunc(current, func(c types.Parameter) bool { return aws.ToString(c.ParameterKey) == aws.ToString(p.ParameterKey) }); j >= 0 {
			out[i] = types.Parameter{ParameterKey: p.ParameterKey, ParameterValue: current[j].ParameterValue}
		}
	}
	return out
}

func orCurrent[T any](s, current []T) []T {
	if s == nil {
		return current
	}
	return s
}

// optional returns s, or nil when it is empty.
func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func capabilities(caps []string) []types.Capability {
	if caps == nil {
		return nil
	}
	out := make([]types.Capability, len(caps))
	for i, c := range caps {
		out[i] = types.Capability(c)
	}
	return out
}

// cfnRequest is a call's parameters, with the region it was signed for.
type cfnRequest struct {
	url.Values
	region string
}

// list decodes a list parameter; a list sent empty, as the SDK sends an empty non-nil slice, is empty but not nil.
func (r cfnRequest) list(name string) []string {
	if out := list(r.Values, name); out != nil || !r.Has(name) {
		return out
	}
	return []string{}
}

// parameters decodes a list of stack parameters.
func (r cfnRequest) parameters(name string) []types.Parameter {
	var out []types.Parameter
	if r.Has(name) {
		out = []types.Parameter{}
	}
	for i := 1; ; i++ {
		prefix := fmt.Sprintf("%s.member.%d.", name, i)
		if !r.Has(prefix+"ParameterKey") && !r.Has(prefix+"ParameterValue") && !r.Has(prefix+"UsePreviousValue") {
			return out
		}
		p := types.Parameter{ParameterKey: r.optional(prefix + "ParameterKey"), ParameterValue: r.optional(prefix + "ParameterValue")}
		if r.Has(prefix + "UsePreviousValue") {
			p.UsePreviousValue = aws.Bool(r.Get(prefix+"UsePreviousValue") == "true")
		}
		out = append(out, p)
	}
}

// tags decodes a list of tags.
func (r cfnRequest) tags(name string) []types.Tag {
	var out []types.Tag
	if r.Has(name) {
		out = []types.Tag{}
	}
	for i := 1; r.Has(fmt.Sprintf("%s.member.%d.Key", name, i)); i++ {
		prefix := fmt.Sprintf("%s.member.%d.", name, i)
		out = append(out, types.Tag{Key: aws.String(r.Get(prefix + "Key")), Value: aws.String(r.Get(prefix + "Value"))})
	}
	return out
}

// resourcesToImport decodes the ResourcesToImport parameter, or nil when it wasn't sent.
func (r cfnRequest) resourcesToImport() []types.ResourceToImport {
	var out []types.ResourceToImport
	for i := 1; r.Has(fmt.Sprintf("ResourcesToImport.member.%d.LogicalResourceId", i)); i++ {
		p := fmt.Sprintf("ResourcesToImport.member.%d.", i)
		ids := map[string]string{}
		for j := 1; r.Has(fmt.Sprintf("%sResourceIdentifier.entry.%d.key", p, j)); j++ {
			e := fmt.Sprintf("%sResourceIdentifier.entry.%d.", p, j)
			ids[r.Get(e+"key")] = r.Get(e + "value")
		}
		out = append(out, types.ResourceToImport{LogicalResourceId: aws.String(r.Get(p + "LogicalResourceId")), ResourceType: aws.String(r.Get(p + "ResourceType")), ResourceIdentifier: ids})
	}
	return out
}

// rollbackConfiguration decodes the RollbackConfiguration parameter, or nil when it wasn't sent; a configuration sent with an empty list of triggers has none, not nil.
func (r cfnRequest) rollbackConfiguration() *types.RollbackConfiguration {
	const prefix = "RollbackConfiguration."
	sent := false
	for k := range r.Values {
		sent = sent || strings.HasPrefix(k, prefix)
	}
	if !sent {
		return nil
	}
	rc := &types.RollbackConfiguration{RollbackTriggers: []types.RollbackTrigger{}}
	for i := 1; r.Has(fmt.Sprintf("%sRollbackTriggers.member.%d.Arn", prefix, i)); i++ {
		p := fmt.Sprintf("%sRollbackTriggers.member.%d.", prefix, i)
		rc.RollbackTriggers = append(rc.RollbackTriggers, types.RollbackTrigger{Arn: aws.String(r.Get(p + "Arn")), Type: r.optional(p + "Type")})
	}
	if v := r.Get(prefix + "MonitoringTimeInMinutes"); v != "" {
		n, _ := strconv.ParseInt(v, 10, 32)
		rc.MonitoringTimeInMinutes = aws.Int32(int32(n))
	}
	return rc
}

// rollbackConfigurationChanged reports whether sent, a configuration a request sent, nil when it sent none, changes the stack's, current: the same triggers in the same order and the same monitoring time are no change.
func rollbackConfigurationChanged(current, sent *types.RollbackConfiguration) bool {
	if sent == nil {
		return false
	}
	if current == nil {
		current = &types.RollbackConfiguration{}
	}
	if aws.ToInt32(current.MonitoringTimeInMinutes) != aws.ToInt32(sent.MonitoringTimeInMinutes) {
		return true
	}
	return !slices.EqualFunc(current.RollbackTriggers, sent.RollbackTriggers, func(a, b types.RollbackTrigger) bool {
		return aws.ToString(a.Arn) == aws.ToString(b.Arn) && aws.ToString(a.Type) == aws.ToString(b.Type)
	})
}

// deploymentConfig decodes the DeploymentConfig parameter, or nil when it wasn't sent.
func (r cfnRequest) deploymentConfig() *types.DeploymentConfig {
	if !r.Has("DeploymentConfig.Mode") && !r.Has("DeploymentConfig.DisableRollback") {
		return nil
	}
	dc := &types.DeploymentConfig{Mode: types.DeploymentConfigMode(r.Get("DeploymentConfig.Mode"))}
	if r.Has("DeploymentConfig.DisableRollback") {
		dc.DisableRollback = aws.Bool(r.Get("DeploymentConfig.DisableRollback") == "true")
	}
	return dc
}

// optional returns the parameter's value, or nil when it wasn't sent.
func (r cfnRequest) optional(name string) *string {
	if !r.Has(name) {
		return nil
	}
	return aws.String(r.Get(name))
}

// QueryResponse encodes out, a pointer to an SDK operation's output, or nil, as the query protocol's response to op, for a response set with [Server.On] or returned by a handler.
// Encoding the SDK's own types keeps the responses true to the shapes the SDK decodes.
func QueryResponse(op string, out any) string {
	var b strings.Builder
	fmt.Fprintf(&b, "<%sResponse><%sResult>", op, op)
	if out != nil {
		encodeFields(&b, reflect.ValueOf(out).Elem())
	}
	fmt.Fprintf(&b, "</%sResult><ResponseMetadata><RequestId>1</RequestId></ResponseMetadata></%sResponse>", op, op)
	return b.String()
}

// encodeFields encodes a struct's exported fields as elements, leaving out the SDK's result metadata.
func encodeFields(b *strings.Builder, v reflect.Value) {
	for i := range v.NumField() {
		if f := v.Type().Field(i); f.IsExported() && f.Name != "ResultMetadata" {
			encodeValue(b, f.Name, v.Field(i))
		}
	}
}

// encodeValue encodes v as the element name, leaving out nil pointers and slices and empty enums, as the SDK leaves out unset members.
// Lists are wrapped in member elements and maps in entry elements, as the query protocol has them.
func encodeValue(b *strings.Builder, name string, v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			encodeElement(b, name, v.Elem())
		}
	case reflect.Slice:
		if v.IsNil() {
			return
		}
		fmt.Fprintf(b, "<%s>", name)
		for i := range v.Len() {
			encodeElement(b, "member", v.Index(i))
		}
		fmt.Fprintf(b, "</%s>", name)
	case reflect.Map:
		if v.IsNil() {
			return
		}
		fmt.Fprintf(b, "<%s>", name)
		keys := v.MapKeys()
		slices.SortFunc(keys, func(x, y reflect.Value) int { return strings.Compare(x.String(), y.String()) })
		for _, k := range keys {
			fmt.Fprintf(b, "<entry><key>%s</key>", escape(k.String()))
			encodeElement(b, "value", v.MapIndex(k))
			b.WriteString("</entry>")
		}
		fmt.Fprintf(b, "</%s>", name)
	case reflect.String:
		if v.Len() > 0 {
			encodeElement(b, name, v)
		}
	default:
		encodeElement(b, name, v)
	}
}

// encodeElement encodes v as the element name, whatever its value.
func encodeElement(b *strings.Builder, name string, v reflect.Value) {
	fmt.Fprintf(b, "<%s>", name)
	switch {
	case v.Type() == reflect.TypeFor[time.Time]():
		b.WriteString(v.Interface().(time.Time).UTC().Format(time.RFC3339Nano))
	case v.Kind() == reflect.Struct:
		encodeFields(b, v)
	case v.Kind() == reflect.String:
		b.WriteString(escape(v.String()))
	default:
		fmt.Fprint(b, v.Interface())
	}
	fmt.Fprintf(b, "</%s>", name)
}
