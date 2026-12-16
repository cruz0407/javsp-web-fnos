//go:build !windows

package sidecar

import (
	"os"
	"syscall"
	"time"
)

func terminateProcess(p *os.Process) error {
	return p.Signal(syscall.SIGTERM)
}

func killProcess(p *os.Process) error {
	return p.Kill()
}

func prepareCommand(cmd *execCmd) {
	// Put the child in its own process group so cancellation reaches the whole
	// scraper tree (python + browser/probe helpers).
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 5 * time.Second
}
