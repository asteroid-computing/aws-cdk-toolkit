// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"strings"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// inProgressDelay is how long the history printer waits without printing before it reports the resources still in progress.
const inProgressDelay = 30 * time.Second

// historyPrinter prints one line per stack event, suitable for CI logs: a port of upstream's HistoryActivityPrinter.
//
// Upstream overwrites each failed event's status reason to append the reason a hook gave; this printer only prints the combined reason and never changes the payload.
type historyPrinter struct {
	tracker
	color bool
	now   func() time.Time
	loc   *time.Location // time zone for event times

	lastPrint    time.Time
	quiet        bool   // the in-progress report has been printed since the last event line, as upstream's "lastPrintTime = +Infinity"
	lastProgress string // the progress of the last event printed
}

func newHistoryPrinter(color bool, now func() time.Time, loc *time.Location) *historyPrinter {
	return &historyPrinter{color: color, now: now, loc: loc, lastPrint: now()}
}

// notify handles the three stack-activity messages and returns the text to write; it ignores every other message.
func (p *historyPrinter) notify(msg iohost.Message) string {
	var b strings.Builder
	if evt, ok := iohost.ToolkitI5501.Data(msg); ok {
		p.start(evt)
	} else if a, ok := iohost.ToolkitI5502.Data(msg); ok {
		p.add(a)
		p.printOne(&b, a, true)
		p.lastProgress = a.Progress.Formatted
		p.printInProgress(&b)
	} else if iohost.ToolkitI5503.Is(msg) {
		p.stop(&b)
	}
	return b.String()
}

func (p *historyPrinter) stop(b *strings.Builder) {
	p.printInProgress(b)
	var real []iohost.StackActivity
	for _, f := range p.failures {
		if !isActivityForTheStack(f) && !p.isProvisionalFailure(f) {
			real = append(real, f)
		}
	}
	if len(real) > 0 {
		b.WriteString("\nFailed resources:\n")
		for _, f := range real {
			p.printOne(b, f, false)
		}
	}
	b.WriteString(p.skippedDeletesWarning(p.color))
}

// printOne writes one event line; withProgress adds the progress column, which the failure recap leaves out.
func (p *historyPrinter) printOne(b *strings.Builder, a iohost.StackActivity, withProgress bool) {
	e := a.Event
	status := string(e.ResourceStatus)
	provisional := p.isProvisionalFailure(a)
	st := statusStyle(status)
	if provisional {
		st = yellow
	}

	reason := deref(e.ResourceStatusReason)
	reasonStyle, trace := cyan, ""
	if !provisional && strings.Contains(status, "FAILED") {
		if reason != "" {
			reason = p.failureReason(a)
		}
		if a.Metadata != nil && len(a.Metadata.Entry.Trace) > 0 {
			trace = "\n\t" + strings.Join(a.Metadata.Entry.Trace, "\n\t\\_ ")
		}
		reasonStyle = red
	}

	logicalID := deref(e.LogicalResourceId)
	name := logicalID
	if a.Metadata != nil {
		name = a.Metadata.ConstructPath
	}
	idText := ""
	if name != logicalID {
		idText = "(" + logicalID + ") "
	}
	statusText := status[:min(len(status), statusWidth)]
	if provisional {
		statusText += " (skipped)"
	}

	b.WriteString(deref(e.StackName))
	b.WriteString(" | ")
	if withProgress {
		b.WriteString(a.Progress.Formatted + " | ")
	}
	b.WriteString(p.eventTime(e.Timestamp))
	b.WriteString(" | ")
	b.WriteString(paint(p.color, st, padRight(statusWidth, statusText)))
	b.WriteString(" | ")
	b.WriteString(padRight(p.typeWidth, deref(e.ResourceType)))
	b.WriteString(" | ")
	b.WriteString(paint(p.color, st, paint(p.color, bold, name)))
	b.WriteString(" ")
	b.WriteString(idText)
	if provisional {
		b.WriteString("(this will take a few minutes to recover)")
	} else {
		b.WriteString(paint(p.color, reasonStyle, paint(p.color, bold, reason)))
		b.WriteString(paint(p.color, reasonStyle, trace))
	}
	b.WriteString("\n")
	p.lastPrint = p.now()
	p.quiet = false
}

// printInProgress reports the resources still in progress when nothing has been printed for inProgressDelay, once per quiet period.
// As upstream calls it only straight after printing an event, or at stop, in practice it can only report at stop.
func (p *historyPrinter) printInProgress(b *strings.Builder) {
	if p.lastProgress == "" || p.quiet || p.now().Before(p.lastPrint.Add(inProgressDelay)) {
		return
	}
	if len(p.inProgressKeys) > 0 {
		b.WriteString(p.lastProgress + " Currently in progress: " + paint(p.color, bold, strings.Join(p.inProgressKeys, ", ")) + "\n")
	}
	p.quiet = true
}

func (p *historyPrinter) eventTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.In(p.loc).Format("15:04:05")
}

// statusStyle colours a status as upstream's history printer does: failures red, rollbacks yellow, completions green.
func statusStyle(status string) style {
	switch {
	case strings.Contains(status, "FAILED"):
		return red
	case strings.Contains(status, "ROLLBACK"):
		return yellow
	case strings.Contains(status, "COMPLETE"):
		return green
	}
	return plain
}
