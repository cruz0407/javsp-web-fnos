//go:build windows

package sidecar

import (
	"os/exec"
	"time"
)

// prepareBridgeCommand has no process-group equivalent on Windows.
func prepareBridgeCommand(_ *exec.Cmd) {}

// terminateBridgeCommand stops the bridge child (Windows has no SIGTERM).
func terminateBridgeCommand(cmd *exec.Cmd, exited <-chan struct{}, timeout time.Duration) {
	if cmd == nil || cmd.Process == nil || bridgeChannelClosed(exited) {
		return
	}
	_ = cmd.Process.Kill()
	if bridgeWaitExit(exited, timeout) {
		return
	}
	_ = cmd.Process.Kill()
	bridgeWaitExit(exited, 3*time.Second)
}

func bridgeWaitExit(exited <-chan struct{}, timeout time.Duration) bool {
	if exited == nil || bridgeChannelClosed(exited) {
		return true
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-exited:
		return true
	case <-timer.C:
		return false
	}
}
