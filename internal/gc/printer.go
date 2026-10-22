// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package gc

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/cdkerr"
	"github.com/asteroid-computing/aws-cdk-toolkit/internal/iohelper"
)

// printInterval is how often a pass reports its progress, as upstream's passes ask.
const printInterval = time.Second

// printer reports a pass's progress every second, and once more when it stops: upstream's ProgressPrinter, without colour.
// It is safe for concurrent use.
type printer struct {
	io     *iohelper.Helper
	action Action
	total  int

	mu                    sync.Mutex
	scanned               int
	tagged, deleted       int
	taggedMiB, deletedMiB float64
	eligible              int
	eligibleMiB           float64
	started               bool
	stopping              chan struct{}
	done                  chan struct{}
	err                   error // the first error from the host
}

func newPrinter(io *iohelper.Helper, total int, action Action) *printer {
	return &printer{io: io, total: total, action: action}
}

// totalSize returns the size of assets in bytes, summed as upstream sums them.
func totalSize[A interface{ bytes() int64 }](assets []A) float64 {
	var sum float64
	for _, a := range assets {
		sum += float64(a.bytes())
	}
	return sum
}

func (p *printer) reportScanned(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.scanned += n
}

// reportEligible reports assets that print found isolated.
func (p *printer) reportEligible(n int, bytes float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.eligible += n
	p.eligibleMiB += bytes / 1_048_576
}

func (p *printer) reportTagged(n int, bytes float64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tagged += n
	p.taggedMiB += bytes / 1_048_576
}

// start starts reporting every second, until stop.
// It fails with Code "PrinterAlreadyRunning" when the printer was started before, stopped or not, as upstream's does.
func (p *printer) start(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.started {
		return &cdkerr.Error{Kind: cdkerr.KindToolkit, Code: "PrinterAlreadyRunning", Msg: "ProgressPrinter is already running. Stop it first using the stop() method before starting it again."}
	}
	p.started = true
	stopping, done := make(chan struct{}), make(chan struct{})
	p.stopping, p.done = stopping, done
	go func() {
		defer close(done)
		ticker := time.NewTicker(printInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stopping:
				return
			case <-ticker.C:
				p.print(ctx)
			}
		}
	}()
	return nil
}

// stop stops reporting, reports once more, and returns the first error the host returned for a report.
func (p *printer) stop(ctx context.Context) error {
	p.mu.Lock()
	stopping, done := p.stopping, p.done
	p.stopping = nil
	p.mu.Unlock()
	if stopping != nil {
		close(stopping)
		<-done
	}
	p.print(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.err
}

// print reports the progress so far, in upstream's words.
func (p *printer) print(ctx context.Context) {
	p.mu.Lock()
	percentage := "100.00"
	if p.total > 0 {
		percentage = toFixed2(float64(p.scanned) / float64(p.total) * 100)
	}
	var text string
	switch {
	case p.action == ActionPrint && p.eligibleMiB >= 1000:
		text = fmt.Sprintf("[%s%%] %d files scanned: %d assets (%s GiB) eligible for deletion.", percentage, p.scanned, p.eligible, toFixed2(p.eligibleMiB/1000))
	case p.action == ActionPrint:
		text = fmt.Sprintf("[%s%%] %d files scanned: %d assets (%s MiB) eligible for deletion.", percentage, p.scanned, p.eligible, toFixed2(p.eligibleMiB))
	case max(p.taggedMiB, p.deletedMiB) >= 1000:
		text = fmt.Sprintf("[%s%%] %d files scanned: %d assets (%s GiB) tagged, %d assets (%s GiB) deleted.", percentage, p.scanned, p.tagged, toFixed2(p.taggedMiB/1000), p.deleted, toFixed2(p.deletedMiB/1000))
	default:
		text = fmt.Sprintf("[%s%%] %d files scanned: %d assets (%s MiB) tagged, %d assets (%s MiB) deleted.", percentage, p.scanned, p.tagged, toFixed2(p.taggedMiB), p.deleted, toFixed2(p.deletedMiB))
	}
	p.mu.Unlock()
	if err := p.io.Infof(ctx, "%s", text); err != nil {
		p.mu.Lock()
		if p.err == nil {
			p.err = err
		}
		p.mu.Unlock()
	}
}
