package videorepair

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Manager runtime tool recheck (355)
// ---------------------------------------------------------------------------

type toolsTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newToolsTestClock() *toolsTestClock {
	return &toolsTestClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (c *toolsTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *toolsTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func toolsOKStatus() ToolsStatus {
	return ToolsStatus{Available: true, Versions: ToolVersions{
		FFmpeg: "ffmpeg version 8.0", FFprobe: "ffprobe version 8.0", Mkvmerge: "mkvmerge v104.0",
	}}
}

func toolsFailStatus(reason string, kind ToolFailureKind, tool string) ToolsStatus {
	return ToolsStatus{Available: false, ReasonCode: CodeToolUnavailable, Reason: reason,
		ReasonKind: kind, FailedTool: tool}
}

func newToolsRecheckManager(t *testing.T, clock *toolsTestClock, check func(context.Context) ToolsStatus) *Manager {
	t.Helper()
	t.Setenv("JAVSP_REPAIR_TEST_SANDBOX", "1")
	root := filepath.Join(t.TempDir(), "media")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	m := NewManager(Deps{
		DataDir: t.TempDir(), Root: root, DeployGate: DeployGateAuto,
		Clock: clock.Now, CheckTools: check,
	})
	t.Cleanup(m.Close)
	return m
}

func TestToolsRuntimeRecheckRecoversAfterStartupTransientFailure(t *testing.T) {
	clock := newToolsTestClock()
	var calls atomic.Int64
	failure := toolsFailStatus("修复工具检查超时：ffmpeg", ToolFailureTimeout, "ffmpeg")
	m := newToolsRecheckManager(t, clock, func(ctx context.Context) ToolsStatus {
		if calls.Add(1) == 1 {
			return failure
		}
		return toolsOKStatus()
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	if got := calls.Load(); got != 1 {
		t.Fatalf("startup CheckTools calls = %d, want 1", got)
	}
	// Startup failure is reported immediately but not frozen.
	if available, code, reason := m.Availability(); available || code != CodeToolUnavailable || !strings.Contains(reason, "超时") {
		t.Fatalf("startup availability = %v %s %s", available, code, reason)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("availability inside failure backoff rechecked: calls=%d", got)
	}
	clock.Advance(toolsFailureBackoff - time.Second)
	if available, _, _ := m.Availability(); available || calls.Load() != 1 {
		t.Fatalf("inside backoff should stay unavailable without recheck, calls=%d", calls.Load())
	}
	// Once the backoff elapses, a status/availability read re-probes and recovers
	// without restarting the process.
	clock.Advance(time.Second)
	if available, code, reason := m.Availability(); !available || code != "" || reason != "" {
		t.Fatalf("runtime recheck did not recover: %v %s %s", available, code, reason)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("runtime recheck calls = %d, want 2", got)
	}
	snap, err := m.Snapshot(context.Background(), "admin", "", "", "", 10)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if snap["available"] != true || snap["reason_code"] != "" || snap["reason_kind"] != "" || snap["failed_tool"] != "" {
		t.Fatalf("snapshot after recovery = %v", snap)
	}
}

func TestToolsRuntimeRecheckPersistentFailureBacksOff(t *testing.T) {
	clock := newToolsTestClock()
	var calls atomic.Int64
	failure := toolsFailStatus("修复工具启动失败：ffmpeg", ToolFailureStart, "ffmpeg")
	m := newToolsRecheckManager(t, clock, func(ctx context.Context) ToolsStatus {
		calls.Add(1)
		return failure
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	if calls.Load() != 1 {
		t.Fatalf("startup calls = %d, want 1", calls.Load())
	}
	for i := 0; i < 5; i++ {
		if available, code, _ := m.Availability(); available || code != CodeToolUnavailable {
			t.Fatalf("persistent failure availability = %v %s", available, code)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("repeat reads inside backoff re-probed: calls=%d", calls.Load())
	}
	clock.Advance(toolsFailureBackoff - time.Millisecond)
	_, _, _ = m.Availability()
	if calls.Load() != 1 {
		t.Fatalf("just before backoff re-probed: calls=%d", calls.Load())
	}
	clock.Advance(time.Millisecond)
	_, _, _ = m.Availability()
	if calls.Load() != 2 {
		t.Fatalf("backoff elapsed calls=%d, want 2", calls.Load())
	}
	_, _, _ = m.Availability()
	_, _, _ = m.Availability()
	if calls.Load() != 2 {
		t.Fatalf("reads after failed recheck re-probed: calls=%d", calls.Load())
	}
	clock.Advance(toolsFailureBackoff)
	_, _, _ = m.Availability()
	if calls.Load() != 3 {
		t.Fatalf("next backoff window calls=%d, want 3", calls.Load())
	}
}

func TestToolsRuntimeRecheckConcurrentSingleFlight(t *testing.T) {
	clock := newToolsTestClock()
	var calls atomic.Int64
	entered := make(chan struct{}, 8)
	release := make(chan struct{})
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	failure := toolsFailStatus("修复工具检查超时：ffmpeg", ToolFailureTimeout, "ffmpeg")
	m := newToolsRecheckManager(t, clock, func(ctx context.Context) ToolsStatus {
		if calls.Add(1) == 1 {
			return failure
		}
		entered <- struct{}{}
		<-release
		return toolsOKStatus()
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	if calls.Load() != 1 {
		t.Fatalf("startup calls = %d, want 1", calls.Load())
	}
	clock.Advance(toolsFailureBackoff)
	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan string, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			available, _, reason := m.Availability()
			if !available {
				errs <- reason
			}
		}()
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("single-flight recheck did not start")
	}
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 2 {
		t.Fatalf("concurrent availability spawned %d checks, want 2 total (startup + one recheck)", got)
	}
	close(release)
	released = true
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent caller saw unavailable: %s", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("final check calls = %d, want 2", got)
	}
}

func TestToolsRuntimeRecheckSuccessTTLAndDegrade(t *testing.T) {
	clock := newToolsTestClock()
	var calls atomic.Int64
	var healthy atomic.Bool
	healthy.Store(true)
	failure := toolsFailStatus("修复工具退出异常：ffmpeg（退出码 1）", ToolFailureExit, "ffmpeg")
	m := newToolsRecheckManager(t, clock, func(ctx context.Context) ToolsStatus {
		calls.Add(1)
		if healthy.Load() {
			return toolsOKStatus()
		}
		return failure
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	if available, code, reason := m.Availability(); !available || code != "" || reason != "" {
		t.Fatalf("startup availability = %v %s %s", available, code, reason)
	}
	if calls.Load() != 1 {
		t.Fatalf("startup calls = %d", calls.Load())
	}
	clock.Advance(toolsSuccessTTL - time.Second)
	if available, _, _ := m.Availability(); !available || calls.Load() != 1 {
		t.Fatalf("inside success TTL re-probed: available=%v calls=%d", available, calls.Load())
	}
	clock.Advance(time.Second)
	if available, _, _ := m.Availability(); !available || calls.Load() != 2 {
		t.Fatalf("success TTL refresh: available=%v calls=%d", available, calls.Load())
	}
	// A healthy cached state can still degrade when tools break later.
	healthy.Store(false)
	clock.Advance(toolsSuccessTTL)
	available, code, reason := m.Availability()
	if available || code != CodeToolUnavailable || !strings.Contains(reason, "退出码 1") {
		t.Fatalf("degraded availability = %v %s %s", available, code, reason)
	}
	if calls.Load() != 3 {
		t.Fatalf("degrade calls = %d, want 3", calls.Load())
	}
	_, _, _ = m.Availability()
	if calls.Load() != 3 {
		t.Fatalf("reads inside new failure backoff re-probed: calls=%d", calls.Load())
	}
}

func TestToolsRuntimeRecheckBeforePreflight(t *testing.T) {
	clock := newToolsTestClock()
	var calls atomic.Int64
	failure := toolsFailStatus("修复工具检查超时：ffmpeg", ToolFailureTimeout, "ffmpeg")
	m := newToolsRecheckManager(t, clock, func(ctx context.Context) ToolsStatus {
		if calls.Add(1) == 1 {
			return failure
		}
		return toolsOKStatus()
	})
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	clock.Advance(toolsFailureBackoff)
	_, err := m.Preview(context.Background(), "admin", PreviewRequest{FilmIDs: []string{"film-1"}, Order: "selected"})
	if calls.Load() != 2 {
		t.Fatalf("preflight did not trigger runtime recheck: calls=%d", calls.Load())
	}
	if CodeOf(err) == CodeToolUnavailable {
		t.Fatalf("preflight returned stale TOOLS_UNAVAILABLE after recovery: %v", err)
	}
}

func TestToolsRuntimeRecheckSkippedWhenDeploymentDisabled(t *testing.T) {
	clock := newToolsTestClock()
	var calls atomic.Int64
	m := NewManager(Deps{
		DataDir: t.TempDir(), Root: t.TempDir(), DeployGate: DeployGateForceOff,
		Clock: clock.Now,
		CheckTools: func(ctx context.Context) ToolsStatus {
			calls.Add(1)
			return toolsOKStatus()
		},
	})
	t.Cleanup(m.Close)
	m.Start(context.Background())
	waitStartupRecovery(t, m)
	clock.Advance(toolsSuccessTTL * 2)
	if available, code, _ := m.Availability(); available || code != CodeDeploymentDisabled {
		t.Fatalf("kill switch availability = %v %s", available, code)
	}
	if calls.Load() != 0 {
		t.Fatalf("kill switch must never probe tools, calls=%d", calls.Load())
	}
}

// ---------------------------------------------------------------------------
// Runner CheckTools robustness
// ---------------------------------------------------------------------------

type scriptedToolResult struct {
	stdout   string
	stderr   string
	exitCode int
	err      error
	hang     bool
}

type scriptedToolLauncher struct {
	mu     sync.Mutex
	calls  map[string]int
	script func(tool string, attempt int) scriptedToolResult
}

func (l *scriptedToolLauncher) Start(ctx context.Context, spec ExecSpec) (*ExecProc, error) {
	l.mu.Lock()
	if l.calls == nil {
		l.calls = map[string]int{}
	}
	l.calls[spec.Tool]++
	attempt := l.calls[spec.Tool]
	fn := l.script
	l.mu.Unlock()
	res := fn(spec.Tool, attempt)
	if res.err != nil {
		return nil, res.err
	}
	if res.hang {
		done := make(chan struct{})
		var once sync.Once
		stop := func() { once.Do(func() { close(done) }) }
		return &ExecProc{
			Stdout:    io.NopCloser(strings.NewReader("")),
			Stderr:    io.NopCloser(strings.NewReader("")),
			PID:       4242,
			wait:      func() error { <-done; return &exitCodeError{code: -1} },
			terminate: stop,
			kill:      stop,
		}, nil
	}
	code := res.exitCode
	return &ExecProc{
		Stdout: io.NopCloser(strings.NewReader(res.stdout)),
		Stderr: io.NopCloser(strings.NewReader(res.stderr)),
		PID:    4243,
		wait: func() error {
			if code != 0 {
				return &exitCodeError{code: code}
			}
			return nil
		},
	}, nil
}

func (l *scriptedToolLauncher) Capabilities(policy Policy) ResourceCapabilities {
	return StubCapabilities(policy)
}

func (l *scriptedToolLauncher) Close() {}

func (l *scriptedToolLauncher) count(tool string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.calls[tool]
}

func newScriptedRunner(launcher *scriptedToolLauncher) *Runner {
	paths := ToolPaths{FFmpeg: "/fake/ffmpeg", FFprobe: "/fake/ffprobe", Mkvmerge: "/fake/mkvmerge"}
	r := NewRunner(paths, launcher)
	r.toolAttemptTimeout = 40 * time.Millisecond
	r.toolCheckBudget = 500 * time.Millisecond
	r.toolRetryDelay = time.Millisecond
	r.toolTerminateGrace = 20 * time.Millisecond
	// Avoid a real VAAPI probe in these scripted tool tests.
	r.setHardwareCapsForTest(HWCaps{})
	r.mu.Lock()
	r.toolsOK = true
	r.mu.Unlock()
	return r
}

func goodToolResult(tool string) scriptedToolResult {
	switch tool {
	case "ffmpeg":
		return scriptedToolResult{stdout: "ffmpeg version 8.0 Copyright\n"}
	case "ffprobe":
		return scriptedToolResult{stdout: "ffprobe version 8.0 Copyright\n"}
	default:
		return scriptedToolResult{stdout: "mkvmerge v104.0 ('test') 64-bit\n"}
	}
}

func TestCheckToolsSuccessOneProbePerTool(t *testing.T) {
	launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
		return goodToolResult(tool)
	}}
	status := newScriptedRunner(launcher).CheckTools(context.Background())
	if !status.Available || status.ReasonCode != "" || status.ReasonKind != "" || status.FailedTool != "" {
		t.Fatalf("healthy CheckTools = %+v", status)
	}
	if status.Versions.FFmpeg != "ffmpeg version 8.0 Copyright" ||
		status.Versions.FFprobe != "ffprobe version 8.0 Copyright" ||
		!strings.Contains(status.Versions.Mkvmerge, "mkvmerge v104.0") {
		t.Fatalf("versions = %+v", status.Versions)
	}
	for _, tool := range []string{"ffmpeg", "ffprobe", "mkvmerge"} {
		if got := launcher.count(tool); got != 1 {
			t.Fatalf("%s probes = %d, want 1", tool, got)
		}
	}
}

func TestCheckToolsRetriesTransientTimeoutOnce(t *testing.T) {
	launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
		if tool == "ffmpeg" && attempt == 1 {
			return scriptedToolResult{hang: true}
		}
		return goodToolResult(tool)
	}}
	status := newScriptedRunner(launcher).CheckTools(context.Background())
	if !status.Available {
		t.Fatalf("transient timeout should recover after retry: %+v", status)
	}
	if got := launcher.count("ffmpeg"); got != 2 {
		t.Fatalf("ffmpeg probes = %d, want 2 (one retry)", got)
	}
	if got := launcher.count("ffprobe"); got != 1 {
		t.Fatalf("ffprobe probes = %d, want 1", got)
	}
}

func TestCheckToolsRetriesTransientExitOnce(t *testing.T) {
	launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
		if tool == "ffmpeg" && attempt == 1 {
			return scriptedToolResult{exitCode: 1, stderr: "ffmpeg: transient startup error"}
		}
		return goodToolResult(tool)
	}}
	status := newScriptedRunner(launcher).CheckTools(context.Background())
	if !status.Available {
		t.Fatalf("transient exit should recover after retry: %+v", status)
	}
	if got := launcher.count("ffmpeg"); got != 2 {
		t.Fatalf("ffmpeg probes = %d, want 2", got)
	}
}

func TestCheckToolsDistinguishesPersistentTimeoutFromExit(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			if tool == "ffmpeg" {
				return scriptedToolResult{hang: true}
			}
			return goodToolResult(tool)
		}}
		status := newScriptedRunner(launcher).CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureTimeout || status.FailedTool != "ffmpeg" ||
			!strings.Contains(status.Reason, "超时") {
			t.Fatalf("persistent timeout status = %+v", status)
		}
		if got := launcher.count("ffmpeg"); got != 2 {
			t.Fatalf("timeout probes = %d, want 2 bounded attempts", got)
		}
		// Remaining tools still get their independent chance.
		if launcher.count("ffprobe") != 1 || launcher.count("mkvmerge") != 1 {
			t.Fatalf("later tools starved: ffprobe=%d mkvmerge=%d", launcher.count("ffprobe"), launcher.count("mkvmerge"))
		}
	})
	t.Run("exit", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			if tool == "ffmpeg" {
				return scriptedToolResult{exitCode: 1}
			}
			return goodToolResult(tool)
		}}
		status := newScriptedRunner(launcher).CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureExit || status.FailedTool != "ffmpeg" ||
			!strings.Contains(status.Reason, "退出码 1") {
			t.Fatalf("persistent exit status = %+v", status)
		}
		if got := launcher.count("ffmpeg"); got != 2 {
			t.Fatalf("exit probes = %d, want 2 bounded attempts", got)
		}
	})
}

func TestCheckToolsMissingAndVersionMismatchStayUnavailable(t *testing.T) {
	t.Run("launcher-missing", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			if tool == "ffmpeg" {
				return scriptedToolResult{err: &Error{Code: CodeToolUnavailable, Detail: "工具启动失败", Err: os.ErrNotExist}}
			}
			return goodToolResult(tool)
		}}
		status := newScriptedRunner(launcher).CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureMissing || status.FailedTool != "ffmpeg" ||
			!strings.Contains(status.Reason, "缺少修复工具") {
			t.Fatalf("missing tool status = %+v", status)
		}
		if got := launcher.count("ffmpeg"); got != 1 {
			t.Fatalf("missing tool retried: probes=%d, want 1", got)
		}
	})
	t.Run("empty-path", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			return goodToolResult(tool)
		}}
		r := newScriptedRunner(launcher)
		r.Paths.FFmpeg = ""
		status := r.CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureMissing || status.FailedTool != "ffmpeg" {
			t.Fatalf("empty path status = %+v", status)
		}
		if launcher.count("ffmpeg") != 0 {
			t.Fatalf("empty path should not launch a process")
		}
	})
	t.Run("not-executable", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			if tool == "ffmpeg" {
				return scriptedToolResult{err: &Error{Code: CodeToolUnavailable, Detail: "工具启动失败", Err: os.ErrPermission}}
			}
			return goodToolResult(tool)
		}}
		status := newScriptedRunner(launcher).CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureStart || status.FailedTool != "ffmpeg" ||
			!strings.Contains(status.Reason, "无法启动") {
			t.Fatalf("not executable status = %+v", status)
		}
		if got := launcher.count("ffmpeg"); got != 1 {
			t.Fatalf("permission failure should not retry: probes=%d", got)
		}
	})
	t.Run("version-mismatch", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			if tool == "mkvmerge" {
				return scriptedToolResult{stdout: "mkvmerge v105.0 ('other') 64-bit\n"}
			}
			return goodToolResult(tool)
		}}
		status := newScriptedRunner(launcher).CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureVersion || status.FailedTool != "mkvmerge" ||
			!strings.Contains(status.Reason, "v104.0") {
			t.Fatalf("version mismatch status = %+v", status)
		}
		if got := launcher.count("mkvmerge"); got != 1 {
			t.Fatalf("version mismatch retried: probes=%d, want 1", got)
		}
	})
	t.Run("output-invalid", func(t *testing.T) {
		launcher := &scriptedToolLauncher{script: func(tool string, attempt int) scriptedToolResult {
			if tool == "ffprobe" {
				return scriptedToolResult{stdout: "\n \n"}
			}
			return goodToolResult(tool)
		}}
		status := newScriptedRunner(launcher).CheckTools(context.Background())
		if status.Available || status.ReasonKind != ToolFailureOutput || status.FailedTool != "ffprobe" {
			t.Fatalf("empty output status = %+v", status)
		}
	})
}
