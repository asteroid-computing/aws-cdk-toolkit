// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package logsmonitor

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/cloudassembly"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/awsfake"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/toolkittest"
)

// The times of upstream's tests, in milliseconds since the epoch.
const (
	t0   = 1597837230504
	t100 = t0 + 100*1000
	t102 = t0 + 102*1000
)

var testEnv = cloudassembly.MakeEnvironment("11111111111", "us-east-1")

// event is a log event in a FilterLogEvents response.
type event struct {
	EventID       string `json:"eventId,omitempty"`
	Message       string `json:"message,omitempty"`
	Timestamp     int64  `json:"timestamp,omitempty"`
	IngestionTime int64  `json:"ingestionTime,omitempty"`
}

// logEvent is upstream's event helper: event nr, with message, at ms.
func logEvent(nr int, message string, ms int64) event {
	return event{EventID: fmt.Sprint(nr), Message: message, Timestamp: ms, IngestionTime: ms}
}

// filtered returns a FilterLogEvents response with events and, unless it is empty, the next token.
func filtered(next string, events ...event) awsfake.Response {
	b, err := json.Marshal(struct {
		Events    []event `json:"events"`
		NextToken string  `json:"nextToken,omitempty"`
	}{events, next})
	if err != nil {
		panic(err)
	}
	return awsfake.Response{Status: http.StatusOK, Body: string(b)}
}

func logsError(code, message string) awsfake.Response {
	return awsfake.Response{Status: http.StatusBadRequest, Body: fmt.Sprintf(`{"__type":%q,"message":%q}`, code, message)}
}

// script answers FilterLogEvents for each log group with its responses in turn, repeating the last.
func script(f *awsfake.Server, byGroup map[string][]awsfake.Response) {
	var mu sync.Mutex
	f.Handle("FilterLogEvents", func(c awsfake.Call) awsfake.Response {
		mu.Lock()
		defer mu.Unlock()
		name := filterInput(c).LogGroupName
		rs := byGroup[name]
		if len(rs) == 0 {
			return logsError("ResourceNotFoundException", "The specified log group does not exist: "+name)
		}
		r := rs[0]
		if len(rs) > 1 {
			byGroup[name] = rs[1:]
		}
		return r
	})
}

// filterInput decodes the parameters of a FilterLogEvents call.
func filterInput(c awsfake.Call) struct {
	LogGroupName string `json:"logGroupName"`
	Limit        int    `json:"limit"`
	StartTime    int64  `json:"startTime"`
} {
	var in struct {
		LogGroupName string `json:"logGroupName"`
		Limit        int    `json:"limit"`
		StartTime    int64  `json:"startTime"`
	}
	if err := json.Unmarshal([]byte(c.Body), &in); err != nil {
		panic(err)
	}
	return in
}

// newLogs returns a fake of CloudWatch Logs and a client of it.
func newLogs(t *testing.T) (*awsfake.Server, Logs) {
	f := awsfake.New(t)
	return f, cloudwatchlogs.NewFromConfig(f.ConfigFor("us-east-1"))
}

// newMonitor returns a monitor reading from t100, as upstream's tests make it, and the recorder of its messages.
func newMonitor() (*Monitor, *toolkittest.Recorder) {
	rec := &toolkittest.Recorder{}
	return New(iohelper.New(rec, iohost.ActionDeploy), time.UnixMilli(t100)), rec
}

// lines returns the texts of the messages with code, or of every message without a code when code is "".
func lines(rec *toolkittest.Recorder, code string) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Code == code {
			out = append(out, m.Text)
		}
	}
	return out
}

// codes returns the codes of the messages, without the CDK_TOOLKIT_ prefix, and the level of each without one.
func codes(rec *toolkittest.Recorder) []string {
	var out []string
	for _, m := range rec.Messages() {
		if m.Code == "" {
			out = append(out, m.Level.String())
			continue
		}
		out = append(out, strings.TrimPrefix(m.Code, "CDK_TOOLKIT_"))
	}
	return out
}

func clock(ms int64) string {
	return time.UnixMilli(ms).Local().Format("15:04:05")
}

func TestMonitorProcessEvents(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{"loggroup": {filtered("", logEvent(102, "message", t102)), filtered("")}})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()

		want := []string{"[loggroup] " + clock(t102) + " message"}
		if got := lines(rec, iohost.ToolkitI5033.ID); !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want %q", got, want)
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMonitorTruncatedEvents(t *testing.T) {
	f, logs := newLogs(t)
	var events []event
	for i := range 100 {
		events = append(events, logEvent(102+i, fmt.Sprint("message", i), t102))
	}
	script(f, map[string][]awsfake.Response{"loggroup": {filtered("some-token", events...), filtered("")}})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()

		got := lines(rec, iohost.ToolkitI5033.ID)
		if len(got) != 101 {
			t.Fatalf("sent %d I5033, want 101", len(got))
		}
		if want := "[loggroup] " + clock(t102) + " message0"; got[0] != want {
			t.Errorf("first I5033 = %q, want %q", got[0], want)
		}
		if want := "[loggroup] " + clock(t102) + " >>> `watch` shows only the first 100 log messages - the rest have been truncated..."; got[100] != want {
			t.Errorf("last I5033 = %q, want %q", got[100], want)
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMonitorThrottledGroup(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{
		"group-a": {filtered("", logEvent(102, "message-a", t102)), filtered("")},
		"group-b": {logsError("ThrottlingException", "Rate exceeded"), filtered("", logEvent(103, "message-b", t102)), filtered("")},
	})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"group-a", "group-b"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2500 * time.Millisecond)
		synctest.Wait()

		// A throttled log group doesn't discard the others' events, and is read again from where it was.
		want := []string{"[group-a] " + clock(t102) + " message-a", "[group-b] " + clock(t102) + " message-b"}
		if got := lines(rec, iohost.ToolkitI5033.ID); !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want %q", got, want)
		}
		if got, want := lines(rec, ""), []string{"Throttled while monitoring logs, will retry: ThrottlingException: Rate exceeded"}; !slices.Equal(got, want) {
			t.Errorf("messages without a code = %q, want %q", got, want)
		}
		if got := lines(rec, iohost.ToolkitE5035.ID); len(got) != 0 {
			t.Errorf("E5035 = %q, want none for throttling", got)
		}
		var starts []int64
		for _, c := range f.CallsTo("FilterLogEvents") {
			if in := filterInput(c); in.LogGroupName == "group-b" {
				starts = append(starts, in.StartTime)
			}
		}
		if len(starts) < 2 || starts[0] != t100 || starts[1] != t100 {
			t.Errorf("group-b read from %v, want t100 twice", starts)
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMonitorOtherErrors(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{
		"group-a": {filtered("", logEvent(102, "message-a", t102)), filtered("")},
		"group-b": {logsError("AccessDeniedException", "Access denied"), filtered("")},
	})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"group-a", "group-b"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(500 * time.Millisecond)
		synctest.Wait()

		if got, want := codes(rec), []string{"I5032", "I5033", "E5035"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		if got, want := lines(rec, iohost.ToolkitE5035.ID), []string{"Error occurred while monitoring logs: AccessDeniedException: Access denied"}; !slices.Equal(got, want) {
			t.Errorf("E5035 = %q, want %q", got, want)
		}
		for _, msg := range rec.Messages() {
			if p, ok := iohost.ToolkitE5035.Data(msg); ok && errorCode(p.Err) != "AccessDeniedException" {
				t.Errorf("E5035's error = %v, want the AWS error", p.Err)
			}
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestMonitorStopReadsOnceMore(t *testing.T) {
	f, logs := newLogs(t)
	// The second read is Stop's, after the tick at 2 s has read nothing.
	script(f, map[string][]awsfake.Response{"loggroup": {filtered(""), filtered(""), filtered("", logEvent(1, "last words", t102))}})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		ctx, cancel := context.WithCancel(t.Context())
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PollingInterval)
		synctest.Wait()
		// The last read is made even when the context is cancelled.
		cancel()
		if err := m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if got, want := codes(rec), []string{"I5032", "I5033", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		if got, want := lines(rec, iohost.ToolkitI5033.ID), []string{"[loggroup] " + clock(t102) + " last words"}; !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want %q", got, want)
		}
		calls := len(f.CallsTo("FilterLogEvents"))
		time.Sleep(10 * PollingInterval)
		synctest.Wait()
		if got := len(f.CallsTo("FilterLogEvents")); got != calls || calls != 3 {
			t.Errorf("FilterLogEvents called %d times by Stop and %d after, want 3 and none after", calls, got-calls)
		}
	})
}

// blockingLogs answers each FilterLogEvents call with one event, "read <n>" for the nth call, and holds the call numbered block until release is closed, or, as a stalled connection does, fails it with the context's error once the context is done.
type blockingLogs struct {
	block   int
	release chan struct{}

	mu    sync.Mutex
	calls int
}

func (l *blockingLogs) FilterLogEvents(ctx context.Context, in *cloudwatchlogs.FilterLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.FilterLogEventsOutput, error) {
	l.mu.Lock()
	l.calls++
	n := l.calls
	l.mu.Unlock()
	if n == l.block {
		select {
		case <-l.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return &cloudwatchlogs.FilterLogEventsOutput{Events: []types.FilteredLogEvent{{Message: aws.String(fmt.Sprint("read ", n)), Timestamp: aws.Int64(t102 + int64(n))}}}, nil
}

func (l *blockingLogs) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls
}

// holdingHost records the messages it is sent, but holds the nth with code until release is closed, then fails it with err, or records it when err is nil; a held message whose context is done fails with the context's error.
type holdingHost struct {
	toolkittest.Recorder
	code    string
	n       int
	release chan struct{}
	err     error

	mu   sync.Mutex
	seen int
}

func (h *holdingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Code == h.code {
		h.mu.Lock()
		h.seen++
		held := h.seen == h.n
		h.mu.Unlock()
		if held {
			select {
			case <-h.release:
			case <-ctx.Done():
				return ctx.Err()
			}
			if h.err != nil {
				return h.err
			}
		}
	}
	return h.Recorder.Notify(ctx, msg)
}

// stopWhileHeld calls Stop while host holds a message, checks that Stop waits for it, then releases it and returns Stop's error.
func stopWhileHeld(t *testing.T, m *Monitor, host *holdingHost) error {
	t.Helper()
	stopped := make(chan error)
	go func() { stopped <- m.Stop(t.Context()) }()
	synctest.Wait()
	if slices.Contains(codes(&host.Recorder), "I5034") {
		t.Errorf("messages = %q before the held message was sent, want Stop to wait for it", codes(&host.Recorder))
	}
	close(host.release)
	return <-stopped
}

func TestMonitorStopWaitsForTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The tick's event, the second I5033, is held.
		host := &holdingHost{code: iohost.ToolkitI5033.ID, n: 2, release: make(chan struct{})}
		m := New(iohelper.New(host, iohost.ActionDeploy), time.UnixMilli(t100))
		m.Add(testEnv, &blockingLogs{}, []string{"loggroup"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PollingInterval)
		synctest.Wait()
		if err := stopWhileHeld(t, m, host); err != nil {
			t.Fatal(err)
		}
		if got, want := codes(&host.Recorder), []string{"I5032", "I5033", "I5033", "I5033", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		want := []string{"[loggroup] " + clock(t102+1) + " read 1", "[loggroup] " + clock(t102+2) + " read 2", "[loggroup] " + clock(t102+3) + " read 3"}
		if got := lines(&host.Recorder, iohost.ToolkitI5033.ID); !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want the tick's events before the last read's, %q", got, want)
		}
	})
}

func TestMonitorStopCancelsTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The tick's read, the second, never answers.
		logs := &blockingLogs{block: 2}
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PollingInterval)
		synctest.Wait()
		began := time.Now()
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := time.Since(began); got != 0 {
			t.Errorf("Stop took %v, want it to cancel the read in flight at once", got)
		}
		// The cancelled read is no failure, and the last read reads the log group in its place.
		if got, want := codes(rec), []string{"I5032", "I5033", "I5033", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		want := []string{"[loggroup] " + clock(t102+1) + " read 1", "[loggroup] " + clock(t102+3) + " read 3"}
		if got := lines(rec, iohost.ToolkitI5033.ID); !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want %q", got, want)
		}
	})
}

func TestMonitorStopDuringStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start's read, the first, never answers.
		logs := &blockingLogs{block: 1}
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		started := make(chan error)
		go func() { started <- m.Start(t.Context()) }()
		synctest.Wait()
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		if got, want := codes(rec), []string{"I5032", "I5033", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		if got, want := lines(rec, iohost.ToolkitI5033.ID), []string{"[loggroup] " + clock(t102+2) + " read 2"}; !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want the last read's event, %q", got, want)
		}
		// A log group added once the monitor is stopped isn't read until it is started again.
		m.Add(testEnv, logs, []string{"later"})
		time.Sleep(10 * PollingInterval)
		synctest.Wait()
		if got := logs.callCount(); got != 2 {
			t.Errorf("FilterLogEvents called %d times, want 2, Start's and Stop's, and none after", got)
		}
	})
}

func TestMonitorStopGivesUpOnLastRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The second read, Stop's, never answers.
		logs := &blockingLogs{block: 2, release: make(chan struct{})}
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		ctx, cancel := context.WithCancel(t.Context())
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		began := time.Now()
		if err := m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		if got := time.Since(began); got != lastReadLimit {
			t.Errorf("Stop took %v, want %v", got, lastReadLimit)
		}
		if got, want := codes(rec), []string{"I5032", "I5033", "E5035", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		if got, want := lines(rec, iohost.ToolkitE5035.ID), []string{"Error occurred while monitoring logs: " + context.DeadlineExceeded.Error()}; !slices.Equal(got, want) {
			t.Errorf("E5035 = %q, want %q", got, want)
		}
	})
}

func TestMonitorStartFails(t *testing.T) {
	logs := &blockingLogs{}
	host := &failingHost{code: iohost.ToolkitI5032.ID}
	m := New(iohelper.New(host, iohost.ActionDeploy), time.UnixMilli(t100))
	m.Add(testEnv, logs, []string{"loggroup"})
	if err := m.Start(t.Context()); !errors.Is(err, errHost) {
		t.Fatalf("Start = %v, want the host's error", err)
	}
	// A monitor that failed to start isn't running, so Stop doesn't read it.
	if err := m.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := logs.callCount(); got != 0 {
		t.Errorf("FilterLogEvents called %d times, want none", got)
	}
}

func TestMonitorStopDuringFailingStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The event of Start's read, the first I5033, is held, then failed.
		host := &holdingHost{code: iohost.ToolkitI5033.ID, n: 1, release: make(chan struct{}), err: errHost}
		m := New(iohelper.New(host, iohost.ActionDeploy), time.UnixMilli(t100))
		m.Add(testEnv, &blockingLogs{}, []string{"loggroup"})
		started := make(chan error)
		go func() { started <- m.Start(t.Context()) }()
		synctest.Wait()
		// Stop waits for the first read's event, and doesn't hang when Start gives up.
		if err := stopWhileHeld(t, m, host); err != nil {
			t.Errorf("Stop = %v, want nil", err)
		}
		if err := <-started; !errors.Is(err, errHost) {
			t.Errorf("Start = %v, want the host's error", err)
		}
		if got, want := codes(&host.Recorder), []string{"I5032", "I5033", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
		if got, want := lines(&host.Recorder, iohost.ToolkitI5033.ID), []string{"[loggroup] " + clock(t102+2) + " read 2"}; !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want the last read's event, %q", got, want)
		}
	})
}

func TestMonitorStartTimes(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{
		"loggroup": {filtered("", logEvent(1, "one", t102), event{EventID: "2", Timestamp: t102 + 5}), filtered("")},
		"missing":  nil,
	})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup", "missing"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PollingInterval)
		synctest.Wait()
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}

		got := map[string][]int64{}
		for _, c := range f.CallsTo("FilterLogEvents") {
			in := filterInput(c)
			if in.Limit != 100 {
				t.Errorf("limit = %d, want 100", in.Limit)
			}
			got[in.LogGroupName] = append(got[in.LogGroupName], in.StartTime)
		}
		// Each read starts just after the newest event read, which an event without a message doesn't count as, or after where the last read started; a log group that doesn't exist is read from its start again.
		if want := []int64{t100, t102 + 1, t102 + 2}; !slices.Equal(got["loggroup"], want) {
			t.Errorf("loggroup read from %v, want %v", got["loggroup"], want)
		}
		if want := []int64{t100, t100, t100}; !slices.Equal(got["missing"], want) {
			t.Errorf("missing read from %v, want %v", got["missing"], want)
		}
		if got, want := codes(rec), []string{"I5032", "I5033", "I5034"}; !slices.Equal(got, want) {
			t.Errorf("messages = %q, want %q", got, want)
		}
	})
}

func TestMonitorEvents(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{"loggroup": {filtered("", event{EventID: "1", Message: "  padded\n", Timestamp: t102}, event{EventID: "2", Message: "no time"}), filtered("")}})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		started := time.Now()
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		var got []iohost.CloudWatchLogEvent
		for _, msg := range rec.Messages() {
			if e, ok := iohost.ToolkitI5033.Data(msg); ok {
				got = append(got, e)
			}
		}
		// The text is trimmed, the payload's message isn't, and an event without a time is given the time it was read.
		want := []iohost.CloudWatchLogEvent{{Message: "  padded\n", LogGroupName: "loggroup", Timestamp: time.UnixMilli(t102)}, {Message: "no time", LogGroupName: "loggroup", Timestamp: started}}
		if !slices.EqualFunc(got, want, func(a, b iohost.CloudWatchLogEvent) bool {
			return a.Message == b.Message && a.LogGroupName == b.LogGroupName && a.Timestamp.Equal(b.Timestamp)
		}) {
			t.Errorf("I5033 payloads = %+v, want %+v", got, want)
		}
		if got, want := lines(rec, iohost.ToolkitI5033.ID), []string{"[loggroup] " + clock(t102) + " padded", "[loggroup] " + started.Local().Format("15:04:05") + " no time"}; !slices.Equal(got, want) {
			t.Errorf("I5033 = %q, want %q", got, want)
		}
	})
}

func TestMonitorControlEvents(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{"a": {filtered("")}, "b": {filtered("")}, "c": {filtered("")}})
	other := cloudassembly.MakeEnvironment("22222222222", "eu-west-1")
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"a", "b"})
		m.Add(other, logs, []string{"c"})
		// Adding a log group again keeps its place.
		m.Add(testEnv, logs, []string{"a"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		var events []iohost.CloudWatchLogMonitorControlEvent
		for _, msg := range rec.Messages() {
			if e, ok := iohost.ToolkitI5032.Data(msg); ok {
				events = append(events, e)
			}
			if e, ok := iohost.ToolkitI5034.Data(msg); ok {
				events = append(events, e)
			}
		}
		if len(events) != 2 {
			t.Fatalf("control events = %+v, want I5032 and I5034", events)
		}
		for _, e := range events {
			if e.Monitor == "" || e.Monitor != events[0].Monitor || !slices.Equal(e.LogGroupNames, []string{"a", "b", "c"}) {
				t.Errorf("control event = %+v, want the monitor's ID, the same in both, and a, b and c", e)
			}
		}
		if got, want := lines(rec, iohost.ToolkitI5032.ID), []string{"Start monitoring log groups"}; !slices.Equal(got, want) {
			t.Errorf("I5032 = %q, want %q", got, want)
		}
		if got, want := lines(rec, iohost.ToolkitI5034.ID), []string{"Stopped monitoring log groups"}; !slices.Equal(got, want) {
			t.Errorf("I5034 = %q, want %q", got, want)
		}
	})
}

func TestMonitorStopWithoutStart(t *testing.T) {
	f, logs := newLogs(t)
	m, rec := newMonitor()
	m.Add(testEnv, logs, []string{"loggroup"})
	if err := m.Stop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := f.Calls(); len(got) != 0 {
		t.Errorf("calls = %+v, want none from a monitor that isn't running", got)
	}
	msgs := rec.Messages()
	if len(msgs) != 1 {
		t.Fatalf("messages = %+v, want I5034", msgs)
	}
	if e, ok := iohost.ToolkitI5034.Data(msgs[0]); !ok || e.Monitor != "" || !slices.Equal(e.LogGroupNames, []string{"loggroup"}) {
		t.Errorf("I5034 = %+v, want no monitor ID and the log group", msgs[0])
	}
}

func TestMonitorRestart(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{"first": {filtered("")}, "second": {filtered("")}})
	synctest.Test(t, func(t *testing.T) {
		m, rec := newMonitor()
		m.Add(testEnv, logs, []string{"first"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}
		stopped := time.Now()
		time.Sleep(time.Minute)
		// As watch does, the log groups of the next deployment are added while the monitor is stopped, and read from when it stopped.
		m.Add(testEnv, logs, []string{"second"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PollingInterval)
		synctest.Wait()
		if err := m.Stop(t.Context()); err != nil {
			t.Fatal(err)
		}

		var reads []string
		for _, c := range f.CallsTo("FilterLogEvents") {
			in := filterInput(c)
			reads = append(reads, fmt.Sprint(in.LogGroupName, "@", in.StartTime))
		}
		at := stopped.UnixMilli()
		if want := []string{fmt.Sprint("first@", t100), fmt.Sprint("first@", t100+1), fmt.Sprint("second@", at), fmt.Sprint("second@", at+1), fmt.Sprint("second@", at+2)}; !slices.Equal(reads, want) {
			t.Errorf("reads = %q, want %q", reads, want)
		}
		var ids []string
		for _, msg := range rec.Messages() {
			if e, ok := iohost.ToolkitI5032.Data(msg); ok {
				ids = append(ids, e.Monitor)
			}
		}
		if len(ids) != 2 || ids[0] == ids[1] {
			t.Errorf("I5032 monitor IDs = %q, want a new one each start", ids)
		}
	})
}

func TestMonitorCancelled(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{"loggroup": {filtered("")}})
	synctest.Test(t, func(t *testing.T) {
		m, _ := newMonitor()
		m.Add(testEnv, logs, []string{"loggroup"})
		ctx, cancel := context.WithCancel(t.Context())
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		cancel()
		synctest.Wait()
		time.Sleep(10 * PollingInterval)
		synctest.Wait()
		if got := len(f.CallsTo("FilterLogEvents")); got != 1 {
			t.Errorf("FilterLogEvents called %d times, want once, before the context was cancelled", got)
		}
		if err := m.Stop(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

// failingHost fails every message with code.
type failingHost struct {
	toolkittest.Recorder
	code string
}

var errHost = errors.New("host failed")

func (h *failingHost) Notify(ctx context.Context, msg iohost.Message) error {
	if msg.Code == h.code {
		return errHost
	}
	return h.Recorder.Notify(ctx, msg)
}

func TestMonitorHostError(t *testing.T) {
	f, logs := newLogs(t)
	script(f, map[string][]awsfake.Response{"loggroup": {filtered(""), filtered("", logEvent(1, "message", t102)), filtered("")}})
	synctest.Test(t, func(t *testing.T) {
		h := &failingHost{code: iohost.ToolkitI5033.ID}
		m := New(iohelper.New(h, iohost.ActionDeploy), time.UnixMilli(t100))
		m.Add(testEnv, logs, []string{"loggroup"})
		if err := m.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(PollingInterval)
		synctest.Wait()
		if err := m.Stop(t.Context()); !errors.Is(err, errHost) {
			t.Errorf("Stop = %v, want the host's error", err)
		}
	})
}
