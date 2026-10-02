//go:build !unix && !windows

package lock

// processExists reports that every process exists, on platforms where this package cannot tell, so no lock is ever taken for stale.
func processExists(int) bool {
	return true
}
