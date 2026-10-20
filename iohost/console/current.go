// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package console

import (
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudformation/types"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

const (
	// stabilizingDisplay is how long a resource that completed but is still stabilizing (CloudFormation Express Mode) stays in the view.
	stabilizingDisplay = 2 * time.Second

	maxBarWidth    = 60
	minBarWidth    = 10
	barExtraSpace  = 2 + 2 + 4 + 6 // leading spaces, brackets, the count's decoration, and two counts up to 999
	timestampWidth = 12
)

// partialBlocks are the eighth-block characters that draw the fractional end of the progress bar.
var partialBlocks = []string{"", "▏", "▎", "▍", "▌", "▋", "▊", "▉"}

var white = style{"\x1b[37m", "\x1b[39m"}

// currentPrinter shows a deployment as a live view redrawn in place: a progress bar, then the resources in progress, the failures, and briefly the resources still stabilizing.
// It is a port of upstream's CurrentActivityPrinter, for one deployment at a time on a terminal.
//
// Where upstream wraps long lines, it cuts them to the terminal width (see [block]); failure reasons appear in full in the recap at the end.
type currentPrinter struct {
	tracker
	block *block
	color bool
	now   func() time.Time
	loc   *time.Location

	// stabilizing holds resources that completed but are still stabilizing, keyed by logical ID in upstream's object order.
	stabilizing     map[string]stabilizing
	stabilizingKeys []string
}

type stabilizing struct {
	activity    iohost.StackActivity
	disappearAt time.Time
}

func newCurrentPrinter(w io.Writer, size func() (int, int), color bool, now func() time.Time, loc *time.Location) *currentPrinter {
	return &currentPrinter{
		block:       &block{w: w, size: size},
		color:       color,
		now:         now,
		loc:         loc,
		stabilizing: map[string]stabilizing{},
	}
}

// notify handles the three stack-activity messages, redrawing the view for each event; it ignores every other message.
func (p *currentPrinter) notify(msg iohost.Message) error {
	if evt, ok := iohost.ToolkitI5501.Data(msg); ok {
		p.start(evt)
		return nil
	}
	if a, ok := iohost.ToolkitI5502.Data(msg); ok {
		p.add(a)
		if p.showsStabilization(a) {
			id := *a.Event.LogicalResourceId
			if _, ok := p.stabilizing[id]; !ok {
				p.stabilizingKeys = append(p.stabilizingKeys, id)
			}
			p.stabilizing[id] = stabilizing{a, p.now().Add(stabilizingDisplay)}
		}
		width, _ := p.block.size()
		return p.block.display(p.view(width))
	}
	if iohost.ToolkitI5503.Is(msg) {
		return p.stop()
	}
	return nil
}

// showsStabilization reports a CREATE or UPDATE that CloudFormation Express Mode completed while the resource is still stabilizing, which upstream shows briefly with its reason.
func (p *currentPrinter) showsStabilization(a iohost.StackActivity) bool {
	e := a.Event
	return strings.HasSuffix(string(e.ResourceStatus), "_COMPLETE") &&
		e.ResourceStatus != types.ResourceStatusDeleteComplete &&
		deref(e.ResourceType) != "AWS::CloudFormation::Stack" &&
		deref(e.ResourceType) != "AWS::CDK::Metadata" &&
		e.ResourceStatusReason != nil &&
		e.LogicalResourceId != nil
}

// view returns the lines of the live view for a terminal width columns wide (0 when unknown).
func (p *currentPrinter) view(width int) []string {
	var lines []string
	if width == 0 {
		width = 80
	}
	if bar := p.progressBar(max(min(width-barExtraSpace-1, maxBarWidth), minBarWidth)); bar != "" {
		lines = append(lines, "  "+bar, "")
	}

	now := p.now()
	p.stabilizingKeys = slices.DeleteFunc(p.stabilizingKeys, func(id string) bool {
		if now.After(p.stabilizing[id].disappearAt) {
			delete(p.stabilizing, id)
			return true
		}
		return false
	})

	show := slices.Clone(p.failures)
	for _, id := range p.inProgressKeys {
		show = append(show, p.inProgress[id])
	}
	for _, id := range p.stabilizingKeys {
		show = append(show, p.stabilizing[id].activity)
	}
	slices.SortStableFunc(show, func(a, b iohost.StackActivity) int {
		return timestamp(a).Compare(timestamp(b))
	})

	for _, a := range show {
		e := a.Event
		status := string(e.ResourceStatus)
		provisional := p.isProvisionalFailure(a)
		st := activityStyle(status)
		statusText := status[:min(len(status), statusWidth)]
		suffix := p.reason(a)
		if provisional {
			st = yellow
			statusText += " (skipped)"
			suffix = " (this will take a few minutes to recover)"
		}
		name := deref(e.LogicalResourceId)
		if a.Metadata != nil {
			name = a.Metadata.ConstructPath
		}
		lines = append(lines, fmt.Sprintf("%s | %s | %s | %s%s",
			padLeft(timestampWidth, p.eventTime(e.Timestamp)),
			paint(p.color, st, padRight(statusWidth, statusText)),
			padRight(p.typeWidth, deref(e.ResourceType)),
			paint(p.color, st, paint(p.color, bold, shorten(40, name))),
			suffix,
		))
	}
	return lines
}

// reason is what follows a resource's line: the failure reason on a line of its own for a failure, or the stabilization reason inline.
func (p *currentPrinter) reason(a iohost.StackActivity) string {
	if isErrorEvent(a.Event) {
		return p.failureReasonOnNextLine(a)
	}
	if p.showsStabilization(a) {
		return " | " + paint(p.color, white, deref(a.Event.ResourceStatusReason))
	}
	return ""
}

func (p *currentPrinter) failureReasonOnNextLine(a iohost.StackActivity) string {
	if !isErrorEvent(a.Event) {
		return ""
	}
	return "\n" + strings.Repeat(" ", timestampWidth+statusWidth+6) + paint(p.color, red, p.failureReason(a))
}

// progressBar draws the bar width characters wide, with the count after it, or returns "" before the deployment reports a total.
func (p *currentPrinter) progressBar(width int) string {
	if p.progress == nil || p.progress.Total == 0 {
		return ""
	}
	fraction := math.Min(float64(p.progress.Completed)/float64(p.progress.Total), 1)
	inner := max(1, width-2)
	// The explicit conversion rounds the product, so the compiler can't fuse it into the subtraction below (a fused multiply-add can leave a tiny negative remainder).
	chars := float64(float64(inner) * fraction)
	full := int(math.Floor(chars))
	partial := partialBlocks[int(math.Floor((chars-float64(full))*float64(len(partialBlocks))))]
	filler := inner - full
	if partial != "" {
		filler--
	}
	st := green
	if p.rollingBack {
		st = yellow
	}
	return "[" + paint(p.color, st, strings.Repeat("█", full)+partial) + strings.Repeat("·", filler) + fmt.Sprintf("] (%d/%d)", p.progress.Completed, p.progress.Total)
}

// stop clears the live view and prints the failure recap and the skipped-deletes warning as ordinary lines.
// Upstream draws the recap into the view's space instead; the text is the same, without the blank lines that leaves between entries.
func (p *currentPrinter) stop() error {
	var out strings.Builder
	for _, f := range p.failures {
		if isActivityForTheStack(f) || p.isProvisionalFailure(f) {
			continue
		}
		e := f.Event
		status := string(e.ResourceStatus)
		out.WriteString(paint(p.color, red, fmt.Sprintf("%s | %s | %s | %s%s",
			padLeft(timestampWidth, p.eventTime(e.Timestamp)),
			padRight(statusWidth, status[:min(len(status), statusWidth)]),
			padRight(p.typeWidth, deref(e.ResourceType)),
			shorten(40, deref(e.LogicalResourceId)),
			p.failureReasonOnNextLine(f),
		)) + "\n")
		if f.Metadata != nil && len(f.Metadata.Entry.Trace) > 0 {
			out.WriteString(paint(p.color, red, "\t"+strings.Join(f.Metadata.Entry.Trace, "\n\t\\_ ")) + "\n")
		}
	}
	out.WriteString(p.skippedDeletesWarning(p.color))
	if err := p.block.clear(); err != nil {
		return err
	}
	_, err := io.WriteString(p.block.w, out.String())
	return err
}

func (p *currentPrinter) eventTime(t *time.Time) string {
	if t == nil {
		return ""
	}
	return t.In(p.loc).Format("15:04:05")
}

func timestamp(a iohost.StackActivity) time.Time {
	if a.Event.Timestamp == nil {
		return time.Time{}
	}
	return *a.Event.Timestamp
}

// activityStyle colours a status as upstream's bar printer does, which differs from the history printer: creates, updates and imports green, rollbacks and deletes yellow, failures red.
func activityStyle(status string) style {
	switch {
	case status == "":
		return plain
	case strings.HasSuffix(status, "_FAILED"):
		return red
	case strings.HasPrefix(status, "CREATE_"), strings.HasPrefix(status, "UPDATE_"), strings.HasPrefix(status, "IMPORT_"):
		return green
	case strings.Contains(status, "ROLLBACK_"), strings.HasPrefix(status, "DELETE_"):
		return yellow
	}
	return plain
}

// shorten cuts s to n characters by replacing its middle with "...", as upstream does for long construct paths.
func shorten(n int, s string) string {
	if len(s) <= n {
		return s
	}
	half := (n - 3) / 2
	return s[:half] + "..." + s[len(s)-half:]
}

// padLeft pads s with spaces on the left to width, and leaves a longer s as it is.
func padLeft(width int, s string) string {
	if n := width - len(s); n > 0 {
		return strings.Repeat(" ", n) + s
	}
	return s
}
