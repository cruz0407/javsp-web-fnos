//go:build !linux

package videorepair

import (
	"context"
	"os"
	"os/exec"
	"sync"
)

// PlatformLauncher is the non-Linux implementation. Media replacement is
// disabled on these platforms (files_stub.go); the launcher exists so the
// read-only engine, Go tests and the frontend can run with real tools on a
// development machine. It reports scheduling controls as unsupported instead
// of pretending they are active.
type PlatformLauncher struct {
	mu sync.RWMutex
}

func NewPlatformLauncher() Launcher {
	return &PlatformLauncher{}
}

// RunLauncherHelper is only implemented on Linux.
func RunLauncherHelper(argv []string) (int, bool) {
	return 0, false
}

func (l *PlatformLauncher) Start(ctx context.Context, spec ExecSpec) (*ExecProc, error) {
	if spec.ToolPath == "" {
		return nil, failf(CodeToolUnavailable, "未找到所需工具")
	}
	cmd := exec.Command(spec.ToolPath, spec.Args...)
	if spec.Dir != "" {
		cmd.Dir = spec.Dir
	}
	// The non-Linux launcher is used only for local development/tests; it
	// inherits the environment so ffmpeg can find its runtime. Production
	// media replacement is Linux-only.
	cmd.Env = os.Environ()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, failf(CodeToolUnavailable, "无法创建工具输出管道")
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, failf(CodeToolUnavailable, "无法创建工具错误管道")
	}
	if err := cmd.Start(); err != nil {
		return nil, &Error{Code: CodeToolUnavailable, Detail: "工具启动失败", Err: err}
	}
	proc := &ExecProc{
		Stdout: stdout,
		Stderr: stderr,
		PID:    cmd.Process.Pid,
		Handshake: Handshake{
			NiceState:   CapStateUnsupported,
			IOPrioState: CapStateUnsupported,
		},
	}
	proc.wait = func() error {
		err := cmd.Wait()
		if err == nil {
			return nil
		}
		if exitErr, ok := err.(*exec.ExitError); ok {
			return &exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	proc.terminate = func() { _ = cmd.Process.Kill() }
	proc.kill = func() { _ = cmd.Process.Kill() }
	return proc, nil
}

func (l *PlatformLauncher) Capabilities(policy Policy) ResourceCapabilities {
	return StubCapabilities(policy)
}

func (l *PlatformLauncher) Close() {}
