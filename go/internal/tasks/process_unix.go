//go:build !windows

package tasks

import (
	"os"
	"syscall"
)

// processAlive uses signal 0 to test liveness without delivering a signal.
func processAlive(p *os.Process) bool {
	if p == nil {
		return false
	}
	err := p.Signal(syscall.Signal(0))
	return err == nil
}

// terminateProcess sends SIGTERM, mirroring Popen.terminate().
func terminateProcess(p *os.Process) error {
	if p == nil {
		return nil
	}
	return p.Signal(syscall.SIGTERM)
}
