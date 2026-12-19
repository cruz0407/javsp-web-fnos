//go:build !windows

package sidecar

import (
	"os/exec"
	"syscall"
	"time"
)

// prepareBridgeCommand puts the bridge child in its own process group so
// termination reaches Chromium/reaper helpers started from the bridge.
func prepareBridgeCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// terminateBridgeCommand stops the bridge process group gracefully (SIGTERM),
// then forcibly (SIGKILL to the whole group).
func terminateBridgeCommand(cmd *exec.Cmd, exited <-chan struct{}, timeout time.Duration) {
	if cmd == nil || cmd.Process == nil || bridgeChannelClosed(exited) {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	if bridgeWaitExit(exited, timeout) {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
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
