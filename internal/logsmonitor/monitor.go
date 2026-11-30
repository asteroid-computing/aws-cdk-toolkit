// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package logsmonitor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/smithy-go"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// PollingInterval is how long a [Monitor] waits after reading its log groups before it reads them again.
const PollingInterval = 2 * time.Second

// lastReadLimit is how long [Monitor.Stop]'s last read of a log group may take.
const lastReadLimit = 30 * time.Second

// pageLimit is the most events a [Monitor] reads from a log group at once.
const pageLimit = 100

// truncated is the line a [Monitor] adds after a read that had more events than it reads at once.
const truncated = ">>> `watch` shows only the first 100 log messages - the rest have been truncated..."

// Logs is the part of the CloudWatch Logs API a [Monitor] reads with, which *cloudwatchlogs.Client satisfies.
type Logs interface {
	FilterLogEvents(ctx context.Context, in *cloudwatchlogs.FilterLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error)
}

// Monitor reads the new events of CloudWatch Logs log groups while it runs, and sends each to the host as CDK_TOOLKIT_I5033: upstream's CloudWatchLogEventMonitor.
//
// [Monitor.Start] sends CDK_TOOLKIT_I5032, reads every log group added to it, then reads them again every [PollingInterval] until [Monitor.Stop], which reads them once more, sends CDK_TOOLKIT_I5034 and forgets them.
// A monitor can be started again after it is stopped, with the log groups added since.
// A log group is read from the time the monitor was made with, or, for one added after the monitor was stopped, from when it was stopped; after each read, from just after the newest event read.
//
// Its methods are safe for concurrent use, except that Start must not be called again before Stop.
type Monitor struct {
	io *iohelper.Helper

	mu     sync.Mutex
	start  int64 // when the log groups added from now on are read from, in milliseconds since the epoch
	envs   []*envGroups
	id     string
	cancel context.CancelFunc // cancels the running monitor's reads; nil while the monitor isn't running
	done   chan struct{}

	hostErr error // the first error the host returned to the goroutine; read once it is done
}

// envGroups are the log groups of one environment, in the order they were first added, with the client that reads them.
type envGroups struct {
	key    string
	logs   Logs
	groups []*group
}

type group struct {
	name  string
	start int64 // when the next read starts, in milliseconds since the epoch
}

// New returns a monitor that sends its messages to io and reads its log groups from start, or from now when start is the zero time.
func New(io *iohelper.Helper, start time.Time) *Monitor {
	if start.IsZero() {
		start = time.Now()
	}
	return &Monitor{io: io, start: start.UnixMilli()}
}

// Add adds log groups, in env, read with logs, to those the monitor reads: upstream's addLogGroups.
// Logs replaces the client of the log groups already added in env, whose environment is identified by its account and region.
// A log group already added is read again from the monitor's start time.
func (m *Monitor) Add(env cloudassembly.Environment, logs Logs, groups []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := env.Account + ":" + env.Region
	var e *envGroups
	for _, x := range m.envs {
		if x.key == key {
			e = x
		}
	}
	if e == nil {
		e = &envGroups{key: key}
		m.envs = append(m.envs, e)
	}
	e.logs = logs
next:
	for _, name := range groups {
		g := &group{name: name, start: m.start}
		for i, x := range e.groups {
			if x.name == name {
				e.groups[i] = g
				continue next
			}
		}
		e.groups = append(e.groups, g)
	}
}

// Start sends CDK_TOOLKIT_I5032, reads the log groups once, and then reads them every [PollingInterval] in a goroutine, until ctx is done or [Monitor.Stop] is called: upstream's activate.
// Stop must be called once Start has returned without error.
//
// A log group that doesn't exist yet, as a function's doesn't until it logs, has no events.
// A read that is throttled is a debug message, and the log group is read again next time; any other failure to read a log group is sent as CDK_TOOLKIT_E5035, and the other log groups' events are still sent.
// Start returns an error only when the host does, and the monitor is then not running.
func (m *Monitor) Start(ctx context.Context) error {
	// The monitor is marked running before the first read, so that a Stop during it cancels it and stops the goroutine.
	readCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.mu.Lock()
	m.id = uuid.NewV4().String()
	m.cancel, m.done = cancel, done
	ev := m.controlEvent()
	m.mu.Unlock()
	err := m.io.Notify(ctx, iohost.ToolkitI5032.Msg("Start monitoring log groups", ev))
	if err == nil {
		err = m.read(ctx, readCtx)
	}
	if err != nil {
		m.mu.Lock()
		if m.done == done {
			m.cancel, m.done = nil, nil
		}
		m.mu.Unlock()
		cancel()
		close(done)
		return err
	}
	go m.run(ctx, readCtx, done)
	return nil
}

// run reads the log groups with readCtx every [PollingInterval], and sends their events with ctx, until readCtx is done.
func (m *Monitor) run(ctx, readCtx context.Context, done chan struct{}) {
	defer close(done)
	for {
		t := time.NewTimer(PollingInterval)
		select {
		case <-readCtx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if err := m.read(ctx, readCtx); err != nil && m.hostErr == nil {
			m.hostErr = err
		}
	}
}

// Stop stops reading, cancelling a read in flight, Start's first read included, and waiting for the events it had read to be sent, then reads the log groups once more, sends CDK_TOOLKIT_I5034, and forgets the log groups: upstream's deactivate.
// A log group whose read was cancelled is read by the last read from where that read began, so that its events are still sent.
// Log groups added from then on are read from the time Stop returns.
//
// The last read runs under [context.WithoutCancel], so that the events logged since the previous read are sent even when ctx is cancelled.
// It gives up on a log group not read within 30 seconds, whose failure is then sent as CDK_TOOLKIT_E5035, so that a stalled connection can't hold it.
// A monitor that isn't running isn't read, but still sends CDK_TOOLKIT_I5034 and forgets its log groups.
// Stop returns an error only when the host does.
func (m *Monitor) Stop(ctx context.Context) error {
	ctx = context.WithoutCancel(ctx)
	m.mu.Lock()
	cancel, done := m.cancel, m.done
	m.cancel, m.done = nil, nil
	m.mu.Unlock()
	var err error
	if cancel != nil {
		cancel()
		<-done
		err, m.hostErr = m.hostErr, nil
		readCtx, cancelRead := context.WithTimeout(ctx, lastReadLimit)
		if rerr := m.read(ctx, readCtx); rerr != nil && err == nil {
			err = rerr
		}
		cancelRead()
	}
	m.mu.Lock()
	ev := m.controlEvent()
	m.id = ""
	m.start = time.Now().UnixMilli()
	m.envs = nil
	m.mu.Unlock()
	if nerr := m.io.Notify(ctx, iohost.ToolkitI5034.Msg("Stopped monitoring log groups", ev)); nerr != nil && err == nil {
		err = nerr
	}
	return err
}

// controlEvent returns the payload of I5032 and I5034; m.mu must be held.
func (m *Monitor) controlEvent() iohost.CloudWatchLogMonitorControlEvent {
	var names []string
	for _, e := range m.envs {
		for _, g := range e.groups {
			names = append(names, g.name)
		}
	}
	return iohost.CloudWatchLogMonitorControlEvent{Monitor: m.id, LogGroupNames: names}
}

// result is what one read of a log group gave.
type result struct {
	group  *group
	events []iohost.CloudWatchLogEvent
	next   int64
	err    error
}

// read reads every log group at once with readCtx, and sends their events, and their failures, with ctx, in the order the log groups were added: upstream's tick.
// A log group whose read fails once ctx is done or readCtx is cancelled is skipped, and read from the same time next; one whose read fails because readCtx's deadline passed is a failure like any other.
// It returns an error only when the host does.
func (m *Monitor) read(ctx, readCtx context.Context) error {
	m.mu.Lock()
	var results []*result
	var reads []func()
	for _, e := range m.envs {
		for _, g := range e.groups {
			r := &result{group: g}
			results = append(results, r)
			logs, name, start := e.logs, g.name, g.start
			reads = append(reads, func() { r.events, r.next, r.err = readGroup(readCtx, logs, name, start) })
		}
	}
	m.mu.Unlock()

	var wg sync.WaitGroup
	for _, f := range reads {
		wg.Go(f)
	}
	wg.Wait()

	m.mu.Lock()
	for _, r := range results {
		if r.err == nil {
			r.group.start = r.next
		}
	}
	m.mu.Unlock()

	for _, r := range results {
		if r.err != nil {
			// A read cut short by cancellation, of the action or by Stop, says nothing about the log group.
			if ctx.Err() != nil || errors.Is(readCtx.Err(), context.Canceled) {
				continue
			}
			if err := m.reportError(ctx, r.err); err != nil {
				return err
			}
			continue
		}
		for _, ev := range r.events {
			text := fmt.Sprintf("[%s] %s %s", ev.LogGroupName, ev.Timestamp.Local().Format("15:04:05"), strings.TrimSpace(ev.Message))
			if err := m.io.Notify(ctx, iohost.ToolkitI5033.Msg(text, ev)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *Monitor) reportError(ctx context.Context, err error) error {
	if errorCode(err) == "ThrottlingException" {
		return m.io.Debugf(ctx, "Throttled while monitoring logs, will retry: %s", errorString(err))
	}
	return m.io.Notify(ctx, iohost.ToolkitE5035.Msg("Error occurred while monitoring logs: "+errorString(err), iohost.ErrorPayload{Err: err}))
}

// readGroup reads the events of the log group name from start, and returns them with the time to read from next: upstream's readEventsFromLogGroup.
// A log group that doesn't exist has no events, and is read from start again next time.
func readGroup(ctx context.Context, logs Logs, name string, start int64) ([]iohost.CloudWatchLogEvent, int64, error) {
	out, err := logs.FilterLogEvents(ctx, &cloudwatchlogs.FilterLogEventsInput{LogGroupName: aws.String(name), Limit: aws.Int32(pageLimit), StartTime: aws.Int64(start)})
	if errorCode(err) == "ResourceNotFoundException" {
		return nil, start, nil
	}
	if err != nil {
		return nil, start, err
	}
	end := start
	var events []iohost.CloudWatchLogEvent
	for _, e := range out.Events {
		if aws.ToString(e.Message) == "" {
			continue
		}
		at := time.Now()
		if ts := aws.ToInt64(e.Timestamp); ts != 0 {
			at = time.UnixMilli(ts)
			end = max(end, ts)
		}
		events = append(events, iohost.CloudWatchLogEvent{Message: aws.ToString(e.Message), LogGroupName: name, Timestamp: at})
	}
	// CloudWatch Logs gives a next token whenever the log group has events, even if they are all before the start time, so only a full page means events were left unread.
	if len(out.Events) == pageLimit && aws.ToString(out.NextToken) != "" {
		events = append(events, iohost.CloudWatchLogEvent{Message: truncated, LogGroupName: name, Timestamp: time.UnixMilli(end)})
	}
	return events, end + 1, nil
}

// errorCode returns err's AWS error code, or "" when it isn't an AWS error.
func errorCode(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode()
	}
	return ""
}

// errorString returns err as JavaScript writes an error: an AWS error's code, a colon and its message, or else err's text.
func errorString(err error) string {
	if e, ok := errors.AsType[smithy.APIError](err); ok {
		return e.ErrorCode() + ": " + e.ErrorMessage()
	}
	return err.Error()
}
