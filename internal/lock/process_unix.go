//go:build unix

package lock

import (
	"errors"
	"syscall"
)

// processExists reports whether a process with the given PID exists.
// Signal 0 checks without signalling: ESRCH means there is no such process, and EPERM means there is one we may not signal, such as another user's.
func processExists(pid int) bool {
	err := syscall.Kill(pid, 0)
	return !errors.Is(err, syscall.ESRCH)
}
