//go:build !unix && !windows

package assets

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// command returns the command for argv.
func command(ctx context.Context, argv []string) *exec.Cmd {
	return exec.CommandContext(ctx, argv[0], argv[1:]...)
}

// signalName describes how a process ended.
func signalName(s *os.ProcessState) string {
	return s.String()
}

// isEPERM reports whether err is the error Node calls EPERM.
func isEPERM(err error) bool {
	return errors.Is(err, syscall.EPERM)
}
