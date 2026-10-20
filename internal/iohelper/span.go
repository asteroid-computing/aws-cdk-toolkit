// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

package iohelper

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"math"
	"strconv"
	"sync"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
)

// SpanDef defines a kind of span: the codes of its start and end messages, with their payload types S and E.
type SpanDef[S, E any] struct {
	// Name is upstream's name for the operation, used in the default message texts.
	Name  string
	Start iohost.Code[S]
	End   iohost.Code[E]
}

// endPayload is satisfied by a pointer to an end payload type: one that embeds [iohost.SpanEnd], so the span can fill in its duration and counters.
type endPayload[E any] interface {
	*E
	SetSpanEnd(iohost.SpanEnd)
}

// Span is one running operation.
// Every message sent through it carries its span ID.
// It is safe for concurrent use.
type Span[E any, P endPayload[E]] struct {
	name    string
	end     iohost.Code[E]
	helper  *Helper
	started time.Time

	mu       sync.Mutex
	counters map[string]int
	timers   map[*timer]struct{} // open timers
}

type timer struct {
	name    string
	started time.Time
}

// Begin starts a span of kind def, sending its start message with upstream's default text ("Starting <Name> ...") and the given payload.
func Begin[S, E any, P endPayload[E]](ctx context.Context, h *Helper, def SpanDef[S, E], start S) (*Span[E, P], error) {
	return BeginText[S, E, P](ctx, h, def, "Starting "+def.Name+" ...", start)
}

// BeginText is [Begin] with the start message's text given.
func BeginText[S, E any, P endPayload[E]](ctx context.Context, h *Helper, def SpanDef[S, E], text string, start S) (*Span[E, P], error) {
	s := &Span[E, P]{
		name:     def.Name,
		end:      def.End,
		helper:   &Helper{host: h.host, action: h.action, spanID: rand.Text()},
		started:  time.Now(),
		counters: map[string]int{},
		timers:   map[*timer]struct{}{},
	}
	if err := s.helper.Notify(ctx, def.Start.Msg(text, start)); err != nil {
		return nil, err
	}
	return s, nil
}

// Helper returns a Helper whose messages belong to the span.
func (s *Span[E, P]) Helper() *Helper {
	return s.helper
}

// Notify sends msg as part of the span.
func (s *Span[E, P]) Notify(ctx context.Context, msg iohost.Message) error {
	return s.helper.Notify(ctx, msg)
}

// Elapsed returns how long the span has been running.
func (s *Span[E, P]) Elapsed() time.Duration {
	return time.Since(s.started)
}

// IncCounter adds delta to the named counter, which the end message reports.
func (s *Span[E, P]) IncCounter(name string, delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counters[name] += delta
}

// AddTimer records one timing of d under name, as upstream does: it adds d, in whole milliseconds, to the counter <name>_ms, and one to <name>_cnt.
func (s *Span[E, P]) AddTimer(name string, d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.counters[name+"_ms"] += int(d.Milliseconds())
	s.counters[name+"_cnt"]++
}

// StartTimer starts timing something under name and returns the function that stops it, which records the timing with [Span.AddTimer].
// Stopping twice records it once, and ending the span stops every timer still running.
func (s *Span[E, P]) StartTimer(name string) (stop func()) {
	t := &timer{name: name, started: time.Now()}
	s.mu.Lock()
	s.timers[t] = struct{}{}
	s.mu.Unlock()
	return func() { s.stopTimer(t) }
}

func (s *Span[E, P]) stopTimer(t *timer) {
	s.mu.Lock()
	_, open := s.timers[t]
	delete(s.timers, t)
	s.mu.Unlock()
	if open {
		s.AddTimer(t.name, time.Since(t.started))
	}
}

// Timing sends a message with code reporting how long the span has been running so far, with upstream's default text when text is empty, and returns the elapsed time.
func (s *Span[E, P]) Timing(ctx context.Context, code iohost.Code[iohost.SpanEnd], text string) (time.Duration, error) {
	elapsed := s.Elapsed()
	if text == "" {
		text = timingText(s.name, elapsed)
	}
	return elapsed, s.helper.Notify(ctx, code.Msg(text, iohost.SpanEnd{Duration: elapsed}))
}

// End ends the span, sending its end message with upstream's default text ("✨  <Name> time: <seconds>s") and the given payload, and returns how long the span ran.
// It stops any timers still running, then fills in the payload's duration and counters.
func (s *Span[E, P]) End(ctx context.Context, end E) (time.Duration, error) {
	return s.EndText(ctx, "", end)
}

// EndText is [Span.End] with the end message's text given; an empty text means the default.
func (s *Span[E, P]) EndText(ctx context.Context, text string, end E) (time.Duration, error) {
	s.mu.Lock()
	open := make([]*timer, 0, len(s.timers))
	for t := range s.timers {
		open = append(open, t)
	}
	s.mu.Unlock()
	for _, t := range open {
		s.stopTimer(t)
	}

	elapsed := s.Elapsed()
	s.mu.Lock()
	var counters map[string]int
	if len(s.counters) > 0 {
		counters = maps.Clone(s.counters)
	}
	s.mu.Unlock()
	P(&end).SetSpanEnd(iohost.SpanEnd{Duration: elapsed, Counters: counters})

	if text == "" {
		text = timingText(s.name, elapsed)
	}
	return elapsed, s.helper.Notify(ctx, s.end.Msg(text, end))
}

// timingText is upstream's default text for a timing or end message: the seconds are rounded to two decimal places and printed without trailing zeros.
func timingText(name string, elapsed time.Duration) string {
	seconds := math.Round(float64(elapsed.Milliseconds())/1000*100) / 100
	return fmt.Sprintf("\n✨  %s time: %ss\n", name, strconv.FormatFloat(seconds, 'f', -1, 64))
}
