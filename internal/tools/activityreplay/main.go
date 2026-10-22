// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0

// Command activityreplay plays a recorded deployment through the console host with the progress bar on, so the live view can be checked by eye in a real terminal without deploying anything.
//
// Run it from the repository root, in the terminal to check:
//
//	go run ./internal/tools/activityreplay
//	go run ./internal/tools/activityreplay -delay 1s iohost/console/testdata/history/hook-failure.json
//
// It prints a warning part-way through, to check that other output lands above the live view rather than inside it.
// When stderr is not a terminal, or CI is set, the host falls back to a line per event, which is also worth seeing.
package main

import (
	"context"
	"encoding/json/v2"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/asteroid-computing/aws-cdk-toolkit/iohost"
	"github.com/asteroid-computing/aws-cdk-toolkit/iohost/console"
)

// sequence is a recorded deployment, in the format of iohost/console/testdata/history.
type sequence struct {
	Start      iohost.StackMonitoringControlEvent
	Activities []iohost.StackActivity
}

func main() {
	delay := flag.Duration("delay", 600*time.Millisecond, "pause between events")
	flag.Parse()
	path := "iohost/console/testdata/history/rollback.json"
	if flag.NArg() > 0 {
		path = flag.Arg(0)
	}
	if err := run(path, *delay); err != nil {
		fmt.Fprintln(os.Stderr, "activityreplay:", err)
		os.Exit(1)
	}
}

func run(path string, delay time.Duration) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var s sequence
	if err := json.Unmarshal(data, &s); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	h := console.Default()
	h.Bar = true
	ctx := context.Background()
	if err := h.Notify(ctx, iohost.ToolkitI5501.Msg("", s.Start)); err != nil {
		return err
	}
	for i, a := range s.Activities {
		time.Sleep(delay)
		if err := h.Notify(ctx, iohost.ToolkitI5502.Msg("", a)); err != nil {
			return err
		}
		if i == len(s.Activities)/2 {
			if err := h.Notify(ctx, iohost.Message{Level: iohost.LevelWarn, Text: "a warning printed while the deployment is live"}); err != nil {
				return err
			}
		}
	}
	time.Sleep(delay)
	return h.Notify(ctx, iohost.ToolkitI5503.Msg("", s.Start))
}
