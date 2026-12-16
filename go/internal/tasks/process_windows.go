//go:build windows

package tasks

import "os"

// terminateProcess on Windows kills the process (Windows has no SIGTERM).
func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Kill()
}

// processAlive reports whether the process handle has not been reaped yet.
// Windows has no signal 0; the caller also compares the process pointer in the
// live table so an exited process is never killed after cleanup.
func processAlive(p *os.Process) bool {
	return p != nil
}
