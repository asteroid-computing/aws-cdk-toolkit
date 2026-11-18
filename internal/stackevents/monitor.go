// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package stackevents

import (
	"context"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// DefaultPollingInterval is how long a [Monitor] waits between polls when its options don't say.
// Upstream's stabilization waits 5 s between reads of a stack's status by default; a single polling option sets both (G.4-D3).
const DefaultPollingInterval = 2 * time.Second

// MonitorOptions are the options for [NewMonitor].
type MonitorOptions struct {
	// Stack is the stack's cloud assembly artifact, whose metadata gives each event's construct; it may be nil.
	Stack *cloudassembly.Stack

	// StackARN names the stack being monitored, by ARN or name.
	StackARN string

	// ResourcesTotal is the number of resources the operation will touch, for its progress, or 0 when that isn't known.
	ResourcesTotal int

	// Since is when the operation started, such as its change set's creation time; the monitor reports the events from then on.
	// The zero time means now; a time CloudFormation reported avoids skew between the local clock and CloudFormation's.
	Since time.Time

	// FromStart reports every event of the stack, ignoring Since: for a stack the operation creates, whose events are all the operation's, it needs no clock (G.2-D5).
	FromStart bool

	// PollingInterval is how long to wait between polls; zero means DefaultPollingInterval.
	PollingInterval time.Duration

	// IsStackUpdate reports whether the operation updates an existing stack rather than creating one.
	IsStackUpdate bool
}

// Monitor reports a stack's events to the host while an operation runs on it: upstream's StackActivityMonitor.
// [Monitor.Start] sends CDK_TOOLKIT_I5501 and starts polling, each event goes to the host as CDK_TOOLKIT_I5502, and [Monitor.Stop] reads the last events, sends CDK_TOOLKIT_I5503, and returns what the events showed.
type Monitor struct {
	cfn      CloudFormation
	io       *iohelper.Helper
	opts     MonitorOptions
	name     string
	poller   *Poller
	progress *progress
	id       string

	stop    chan struct{}
	done    chan struct{}
	hostErr error // the first error the host returned to the goroutine; read once it is done
}

// Result is what a monitored stack's events showed.
type Result struct {
	// Errors are the resource failures.
	Errors *ResourceErrors

	// DeleteFailures are the resources, other than nested stacks, that failed to delete.
	// During an update CloudFormation skips them and completes anyway.
	DeleteFailures []DeleteFailure

	// StabilizingResources are the resources that Express Mode reported complete while they were still settling.
	StabilizingResources []StabilizingResource

	// SkippedResources are the resources CloudFormation skipped while continuing an update rollback.
	SkippedResources []SkippedResource
}

// NewMonitor returns a monitor of opts.StackARN, read with cfn, which reports to io.
func NewMonitor(cfn CloudFormation, io *iohelper.Helper, opts MonitorOptions) *Monitor {
	if opts.PollingInterval == 0 {
		opts.PollingInterval = DefaultPollingInterval
	}
	since := opts.Since
	if since.IsZero() {
		since = time.Now()
	}
	initial := SinceTime(since)
	if opts.FromStart {
		initial = ConsumeAll()
	}
	return &Monitor{
		cfn:      cfn,
		io:       io,
		opts:     opts,
		name:     stackName(opts.StackARN),
		poller:   NewPoller(cfn, opts.StackARN, initial),
		progress: newProgress(opts.ResourcesTotal),
		stop:     make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// Start sends CDK_TOOLKIT_I5501 and starts polling in a goroutine, which waits the polling interval after each poll.
// A poll that fails is reported as CDK_TOOLKIT_E5500, and polling carries on.
// Polling stops when ctx is done or [Monitor.Stop] is called; Stop must be called once Start has returned without error.
func (m *Monitor) Start(ctx context.Context) error {
	m.id = uuid.NewV4().String()
	msg := iohost.ToolkitI5501.Msg("Deploying "+m.name, m.controlEvent())
	if err := m.io.Notify(ctx, msg); err != nil {
		return err
	}
	go m.run(ctx)
	return nil
}

func (m *Monitor) run(ctx context.Context) {
	defer close(m.done)
	for {
		t := time.NewTimer(m.opts.PollingInterval)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-m.stop:
			t.Stop()
			return
		case <-t.C:
		}
		err := m.read(ctx)
		if err == nil || ctx.Err() != nil {
			continue
		}
		msg := iohost.ToolkitE5500.Msg("Error occurred while monitoring stack: "+errorString(err), iohost.ErrorPayload{Err: err})
		if err := m.io.Notify(ctx, msg); err != nil && m.hostErr == nil {
			m.hostErr = err
		}
	}
}

// Stop stops polling, waiting for a poll in flight to finish, then polls once more, sends CDK_TOOLKIT_I5503, and returns what the events showed.
//
// The last poll runs under [context.WithoutCancel], so that the events that explain a failure are read even when ctx is cancelled.
// When it fails, Stop warns, with CDK_TOOLKIT_W5500, that the reported events may be incomplete, rather than fail: they can't change whether the operation succeeded.
// Stop returns an error only when the host does.
func (m *Monitor) Stop(ctx context.Context) (Result, error) {
	close(m.stop)
	<-m.done
	ctx = context.WithoutCancel(ctx)

	if err := m.read(ctx); err != nil {
		msg := iohost.ToolkitW5500.Msg(fmt.Sprintf("Could not read the final stack events, the event log may be incomplete (%s). Run again with -v to see the full error.", errorName(err)), iohost.ErrorPayload{Err: err})
		if err := m.io.Notify(ctx, msg); err != nil {
			return Result{}, err
		}
		if err := m.io.Debugf(ctx, "Error occurred during final stack event poll: %s", errorString(err)); err != nil {
			return Result{}, err
		}
	}
	if err := m.io.Notify(ctx, iohost.ToolkitI5503.Msg("Completed "+m.name, m.controlEvent())); err != nil {
		return Result{}, err
	}
	return Result{Errors: m.poller.Errors(), DeleteFailures: m.poller.DeleteFailures(), StabilizingResources: m.poller.StabilizingResources(), SkippedResources: m.poller.SkippedResources()}, m.hostErr
}

func (m *Monitor) controlEvent() iohost.StackMonitoringControlEvent {
	return iohost.StackMonitoringControlEvent{Deployment: m.id, Stack: m.opts.Stack, StackName: m.name, ResourcesTotal: m.progress.total, IsStackUpdate: m.opts.IsStackUpdate}
}

// read polls, and sends the new events to the host, oldest first, with the failure details of the hooks that failed.
// When the poll fails part way, the events read before the failure are sent too.
func (m *Monitor) read(ctx context.Context) error {
	events, pollErr := m.poller.Poll(ctx)
	for _, e := range events {
		m.progress.process(e)
		ev := e.Event
		if id := aws.ToString(ev.HookInvocationId); id != "" && IsFailedHookStatus(ev.HookStatus) {
			d, ok, err := HookResultDetails(ctx, m.cfn, m.io, id)
			if err != nil {
				return err
			}
			if ok {
				ev.HookStatusReason = aws.String(d)
			}
		}
		a := iohost.StackActivity{Deployment: m.id, Event: ev, Metadata: m.metadata(aws.ToString(ev.LogicalResourceId)), Progress: m.progress.report()}
		if err := m.io.Notify(ctx, iohost.ToolkitI5502.Msg(formatActivity(a), a)); err != nil {
			return err
		}
	}
	return pollErr
}

func (m *Monitor) metadata(logicalID string) *cloudassembly.ResourceMetadata {
	if logicalID == "" || m.opts.Stack == nil {
		return nil
	}
	md, ok := m.opts.Stack.ResourceMetadata(logicalID)
	if !ok {
		return nil
	}
	return &md
}

// formatActivity writes a stack event as a line of text, as upstream's formatActivity does, but with the time as 15:04:05 in local time, where upstream's depends on the machine's locale (G.4-D7).
func formatActivity(a iohost.StackActivity) string {
	ev := a.Event
	logicalID := aws.ToString(ev.LogicalResourceId)
	name := logicalID
	if a.Metadata != nil {
		name = a.Metadata.ConstructPath
	}
	idPart := ""
	if name != logicalID {
		idPart = "(" + logicalID + ") "
	}
	var at string
	if ev.Timestamp != nil {
		at = ev.Timestamp.Local().Format("15:04:05")
	}
	trace := ""
	if a.Metadata != nil && len(a.Metadata.Entry.Trace) > 0 {
		trace = "\n\t" + strings.Join(a.Metadata.Entry.Trace, "\n\t\\_ ")
	}
	return fmt.Sprintf("%s | %s | %s | %s | %s | %s %s%s%s", aws.ToString(ev.StackName), a.Progress.Formatted, at, ev.ResourceStatus, aws.ToString(ev.ResourceType), name, idPart, aws.ToString(ev.ResourceStatusReason), trace)
}
