// Copyright 2026 Asteroid Computing
// SPDX-License-Identifier: Apache-2.0
//
// Portions derived from the AWS CDK (github.com/aws/aws-cdk-cli), Copyright Amazon.com, Inc. or its affiliates, licensed under the Apache License 2.0, and modified; see NOTICE.

//go:build unix

package assets

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// command returns the command for argv, in a process group of its own, so that cancelling ctx kills everything it started, not only the process itself, even a process forked as the kill goes out.
func command(ctx context.Context, argv []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return killGroup(cmd.Process.Pid)
	}
	return cmd
}

// killGroup kills the process group pgid with SIGKILL, and again until the group is empty (G.10).
// One kill can miss a process that a member is forking as the signal goes out, as it does on macOS: the child survives, and holds the command's output open until it exits.
// The kill repeats until it fails: with ESRCH once the group has no processes left, Wait, running alongside, having reaped the leader, or with EPERM if a member can't be signalled, which repeating won't change.
// Each round kills what the forks in flight during the one before created; a fork takes well under a millisecond, so the rounds start 1ms apart, and the gap doubles to at most 50ms while the group takes longer to drain.
// After a second the loop gives up: what is left then is not a fork in flight but a process SIGKILL can't end yet, such as one in uninterruptible sleep or a zombie its parent hasn't reaped, which another signal won't help, and the command's WaitDelay bounds the wait for its output.
// Wait returns only once the cancellation has, so the loop delays it, and the start of WaitDelay, by up to that second.
// A process group's ID isn't reused while the group exists, so every kill before ESRCH reaches this group.
// It returns the first kill's error, as a single kill would.
// internal/synth has a copy: neither package imports the other, and sharing it would take a package of its own for one function, as the Windows Cancel functions are copies too.
func killGroup(pgid int) error {
	if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
		return err
	}
	gap := time.Millisecond
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); gap = min(2*gap, 50*time.Millisecond) {
		time.Sleep(gap)
		if err := syscall.Kill(-pgid, syscall.SIGKILL); err != nil {
			return nil
		}
	}
	return nil
}

// signalName returns the name of the signal that ended a process, such as SIGKILL, as Node names it.
func signalName(s *os.ProcessState) string {
	if ws, ok := s.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return unix.SignalName(ws.Signal())
	}
	return s.String()
}

// isEPERM reports whether err is the error Node calls EPERM.
func isEPERM(err error) bool {
	return errors.Is(err, syscall.EPERM)
}
