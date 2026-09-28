//go:build !windows

package console

import "os"

// enableVT reports whether f's terminal processes ANSI escapes, which terminals outside Windows always do.
func enableVT(*os.File) bool {
	return true
}
