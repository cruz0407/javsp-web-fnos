package videorepair

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ToolPaths holds the fixed absolute executables. Nothing here is accepted
// from the web client: deployment env may override for local tests only.
type ToolPaths struct {
	FFmpeg   string
	FFprobe  string
	Mkvmerge string
}

// ResolveToolPaths reads JAVSP_FFMPEG / JAVSP_FFPROBE / JAVSP_MKVMERGE (test
// overrides) or the fixed container paths.
func ResolveToolPaths() ToolPaths {
	pick := func(envName string, candidates ...string) string {
		if value := strings.TrimSpace(os.Getenv(envName)); value != "" {
			return value
		}
		for _, candidate := range candidates {
			if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
				return candidate
			}
		}
		if len(candidates) > 0 {
			return candidates[0]
		}
		return ""
	}
	return ToolPaths{
		FFmpeg:   pick("JAVSP_FFMPEG", "/usr/bin/ffmpeg", "/usr/local/bin/ffmpeg"),
		FFprobe:  pick("JAVSP_FFPROBE", "/usr/bin/ffprobe", "/usr/local/bin/ffprobe"),
		Mkvmerge: pick("JAVSP_MKVMERGE", "/usr/local/bin/mkvmerge", "/usr/bin/mkvmerge"),
	}
}

// ToolVersions is the short safe version banner of each required tool.
type ToolVersions struct {
	FFmpeg   string `json:"ffmpeg"`
	FFprobe  string `json:"ffprobe"`
	Mkvmerge string `json:"mkvmerge"`
}

// ToolFailureKind is a safe, stable classification of why the runtime tool
// check failed. It never carries a path, raw environment value or tool output.
type ToolFailureKind string

const (
	ToolFailureMissing ToolFailureKind = "missing"
	ToolFailureStart   ToolFailureKind = "start_failed"
	ToolFailureTimeout ToolFailureKind = "timeout"
	ToolFailureExit    ToolFailureKind = "exit_error"
	ToolFailureVersion ToolFailureKind = "version_invalid"
	ToolFailureOutput  ToolFailureKind = "output_invalid"
)

// ToolsStatus is the runtime capability gate (plan §2.4).
type ToolsStatus struct {
	Available  bool            `json:"available"`
	ReasonCode Code            `json:"reason_code,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	ReasonKind ToolFailureKind `json:"reason_kind,omitempty"`
	FailedTool string          `json:"failed_tool,omitempty"`
	Versions   ToolVersions    `json:"versions"`
}

// ExecSpec is one fixed-argv external tool invocation.
type ExecSpec struct {
	Tool        string // ffmpeg | ffprobe | mkvmerge
	ToolPath    string
	Args        []string
	Dir         string
	ExtraFiles  []*os.File // read-only source fd(s), exposed as /proc/self/fd/3..
	LowPriority bool
	Policy      Policy
}

// Handshake is the launcher's observed state for one child process.
type Handshake struct {
	Nice        int               `json:"nice,omitempty"`
	IOPrio      int               `json:"ioprio,omitempty"`
	NiceState   string            `json:"nice_state,omitempty"`
	IOPrioState string            `json:"ioprio_state,omitempty"`
	Cgroup      string            `json:"cgroup,omitempty"`
	CPUWeight   string            `json:"cpu_weight,omitempty"`
	IOWeight    string            `json:"io_weight,omitempty"`
	Errors      map[string]string `json:"errors,omitempty"`
}

// ExecProc is a started child process (possibly a process group leader).
type ExecProc struct {
	Stdout    io.ReadCloser
	Stderr    io.ReadCloser
	PID       int
	Handshake Handshake
	wait      func() error
	terminate func()
	kill      func()
}

func (p *ExecProc) Wait() error {
	if p.wait != nil {
		return p.wait()
	}
	return errors.New("process not started")
}

func (p *ExecProc) Terminate() {
	if p.terminate != nil {
		p.terminate()
	}
}

func (p *ExecProc) Kill() {
	if p.kill != nil {
		p.kill()
	}
}

// Launcher starts low-priority child processes and reports what the kernel
// actually accepted.
type Launcher interface {
	Start(ctx context.Context, spec ExecSpec) (*ExecProc, error)
	Capabilities(policy Policy) ResourceCapabilities
	Close()
}

// Runner executes fixed-argv tools through a Launcher, parses progress and
// enforces stalls/cancellation. It never builds shell command strings.
type Runner struct {
	Paths    ToolPaths
	Launcher Launcher
	mu       sync.RWMutex
	policy   Policy
	versions ToolVersions
	toolsOK  bool
	hwMu     sync.Mutex
	hwCaps   *HWCaps

	// checkMu serializes direct runtime capability checks so concurrent
	// callers never spawn duplicate version probes.
	checkMu sync.Mutex

	// Bounded tool-check policy (overridable in tests within this package).
	toolAttemptTimeout time.Duration
	toolCheckBudget    time.Duration
	toolRetryDelay     time.Duration
	toolTerminateGrace time.Duration
}

func NewRunner(paths ToolPaths, launcher Launcher) *Runner {
	if launcher == nil {
		launcher = NewPlatformLauncher()
	}
	return &Runner{
		Paths: paths, Launcher: launcher, policy: DefaultPolicy(),
		toolAttemptTimeout: toolCheckAttemptTimeout,
		toolCheckBudget:    toolCheckTotalBudget,
		toolRetryDelay:     toolCheckRetryDelay,
		toolTerminateGrace: toolCheckTerminateGrace,
	}
}

func (r *Runner) SetPolicy(policy Policy) {
	r.mu.Lock()
	r.policy = policy
	r.mu.Unlock()
}

func (r *Runner) Policy() Policy {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.policy
}

func (r *Runner) Capabilities() ResourceCapabilities {
	return r.Launcher.Capabilities(r.Policy())
}

// CachedVersions returns the last successful CheckTools banners (safe, no
// paths) for plan/checks metadata.
func (r *Runner) CachedVersions() ToolVersions {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.versions
}

func (r *Runner) Close() {
	if r.Launcher != nil {
		r.Launcher.Close()
	}
}

func (r *Runner) pathFor(tool string) string {
	switch tool {
	case "ffmpeg":
		return r.Paths.FFmpeg
	case "ffprobe":
		return r.Paths.FFprobe
	case "mkvmerge":
		return r.Paths.Mkvmerge
	}
	return ""
}

// Progress is a normalized, monotone progress event for the queue.
type Progress struct {
	Stage   string `json:"stage"`
	Done    int64  `json:"done"`
	Total   int64  `json:"total"`
	Unit    string `json:"unit"`
	Percent int    `json:"percent"` // -1 unknown
}

// RunSpec describes one tool run. Callers build fixed argv arrays only.
type RunSpec struct {
	Tool           string
	Args           []string
	Dir            string
	ExtraFiles     []*os.File
	Stage          string
	ProgressKind   string // "ffmpeg" | "mkvmerge" | ""
	TotalFrames    int64
	Stagnation     time.Duration
	Capture        bool
	MaxCapture     int64
	MaxStderr      int
	TerminateGrace time.Duration // wait before SIGKILL after cancellation; 0 => 6s
	OnProgress     func(Progress)
	OnLine         func(line []byte) error
}

// RunResult is the bounded outcome of a tool invocation.
type RunResult struct {
	ExitCode  int
	Stdout    []byte
	Stderr    []byte
	Handshake Handshake
	Duration  time.Duration
}

// ErrCancelled marks a run interrupted by context cancellation.
var ErrCancelled = &Error{Code: CodeRecoveryRequired, Detail: "已取消", Retryable: true}

// Run executes the tool to completion, streaming stdout to the configured
// parser and bounding captured output.
func (r *Runner) Run(ctx context.Context, spec RunSpec) (RunResult, error) {
	result := RunResult{ExitCode: -1}
	start := time.Now()
	stagnation := spec.Stagnation
	if stagnation <= 0 {
		stagnation = 180 * time.Second
	}
	maxStderr := spec.MaxStderr
	if maxStderr <= 0 {
		maxStderr = 32 << 10
	}
	maxCapture := spec.MaxCapture
	if maxCapture <= 0 {
		maxCapture = 4 << 20
	}
	terminateGrace := spec.TerminateGrace
	if terminateGrace <= 0 {
		terminateGrace = 6 * time.Second
	}
	policy := r.Policy()
	low := policy.Priority == "low"
	proc, err := r.Launcher.Start(ctx, ExecSpec{
		Tool:        spec.Tool,
		ToolPath:    r.pathFor(spec.Tool),
		Args:        spec.Args,
		Dir:         spec.Dir,
		ExtraFiles:  spec.ExtraFiles,
		LowPriority: low,
		Policy:      policy,
	})
	if err != nil {
		return result, err
	}
	defer func() {
		if proc.Stdout != nil {
			_ = proc.Stdout.Close()
		}
		if proc.Stderr != nil {
			_ = proc.Stderr.Close()
		}
	}()
	result.Handshake = proc.Handshake
	PIDDiagnosticRegister(proc)

	var capture bytes.Buffer
	var stderrTail []byte
	var lastActivity atomic.Int64
	lastActivity.Store(time.Now().UnixNano())

	stdoutDone := make(chan struct{})
	go func() {
		defer close(stdoutDone)
		if proc.Stdout == nil {
			return
		}
		if spec.ProgressKind == "ffmpeg" {
			r.pumpFFmpeg(proc.Stdout, spec, &capture, maxCapture, &lastActivity)
		} else if spec.ProgressKind == "mkvmerge" {
			r.pumpMkvmerge(proc.Stdout, spec, &capture, maxCapture, &lastActivity)
		} else if spec.OnLine != nil {
			scanner := bufio.NewReaderSize(proc.Stdout, 64<<10)
			for {
				line, err := scanner.ReadBytes('\n')
				if len(line) > 0 {
					lastActivity.Store(time.Now().UnixNano())
					trimmed := bytes.TrimRight(line, "\r\n")
					if len(trimmed) > 64<<10 {
						continue
					}
					if cbErr := spec.OnLine(trimmed); cbErr != nil {
						_ = proc.Stdout.Close()
						break
					}
				}
				if err != nil {
					break
				}
			}
		} else {
			scanner := bufio.NewReaderSize(proc.Stdout, 64<<10)
			for {
				chunk, err := scanner.ReadBytes('\n')
				lastActivity.Store(time.Now().UnixNano())
				if spec.Capture && int64(capture.Len()) < maxCapture {
					room := maxCapture - int64(capture.Len())
					if int64(len(chunk)) > room {
						chunk = chunk[:room]
					}
					capture.Write(chunk)
				}
				if err != nil {
					break
				}
			}
		}
	}()
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		if proc.Stderr == nil {
			return
		}
		reader := bufio.NewReaderSize(proc.Stderr, 64<<10)
		for {
			chunk, err := reader.ReadBytes('\n')
			if len(chunk) > 0 {
				lastActivity.Store(time.Now().UnixNano())
				stderrTail = append(stderrTail, chunk...)
				if len(stderrTail) > maxStderr {
					stderrTail = stderrTail[len(stderrTail)-maxStderr:]
				}
			}
			if err != nil {
				break
			}
		}
	}()

	waitCh := make(chan error, 1)
	// Cmd.Wait closes StdoutPipe/StderrPipe. Drain both first so short-lived
	// tools cannot lose probe JSON, final progress=end or decoder errors.
	go func() {
		<-stdoutDone
		<-stderrDone
		waitCh <- proc.Wait()
	}()
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	var waitErr error
	finished := false
	for !finished {
		select {
		case waitErr = <-waitCh:
			finished = true
		case <-ctx.Done():
			proc.Terminate()
			select {
			case <-waitCh:
			case <-time.After(terminateGrace):
				proc.Kill()
				<-waitCh
			}
			result.Duration = time.Since(start)
			return result, &Error{Code: CodeRecoveryRequired, Detail: "任务已取消", Retryable: true, Err: ctx.Err()}
		case <-ticker.C:
			if time.Since(time.Unix(0, lastActivity.Load())) > stagnation {
				proc.Terminate()
				select {
				case <-waitCh:
				case <-time.After(terminateGrace):
					proc.Kill()
					<-waitCh
				}
				result.Duration = time.Since(start)
				return result, failf(CodeStalled, "工具长时间无进展（%s）", stagnation)
			}
		}
	}
	result.Duration = time.Since(start)
	result.Stderr = stderrTail
	if spec.Capture {
		result.Stdout = capture.Bytes()
	}
	if waitErr != nil {
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			result.ExitCode = exitErr.ExitCode()
			return result, nil
		}
		if pidExit, ok := waitErr.(*exitCodeError); ok {
			result.ExitCode = pidExit.code
			return result, nil
		}
		return result, waitErr
	}
	result.ExitCode = 0
	return result, nil
}

type exitCodeError struct{ code int }

func (e *exitCodeError) Error() string { return fmt.Sprintf("exit %d", e.code) }

// ExitCodeFromWait normalizes launcher wait errors into an exit code.
func ExitCodeFromWait(err error) (int, bool) {
	if err == nil {
		return 0, true
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), true
	}
	var codeErr *exitCodeError
	if errors.As(err, &codeErr) {
		return codeErr.code, true
	}
	return -1, false
}

// parseMkvmergeProgressLine parses a mkvmerge progress line without depending
// on the UI language. The container's CLI-only build has no translations and
// prints "Progress: 42%"; localized developer binaries may print e.g.
// "进度: 42%". Both are "<localized label>: <n>%".
func parseMkvmergeProgressLine(line string) (int, bool) {
	text := strings.TrimSpace(line)
	if !strings.HasSuffix(text, "%") {
		return 0, false
	}
	idx := strings.LastIndex(text, ":")
	if idx < 0 {
		return 0, false
	}
	value := strings.TrimSpace(text[idx+1 : len(text)-1])
	if value == "" || len(value) > 3 {
		return 0, false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	pct, err := strconv.Atoi(value)
	if err != nil || pct < 0 || pct > 100 {
		return 0, false
	}
	return pct, true
}

func (r *Runner) pumpFFmpeg(reader io.Reader, spec RunSpec, capture *bytes.Buffer, maxCapture int64, last *atomic.Int64) {
	scanner := bufio.NewReaderSize(reader, 64<<10)
	var frame, totalSize int64
	totalFrames := spec.TotalFrames
	emit := func() {
		done := frame
		unit := "frame"
		total := totalFrames
		if totalFrames <= 0 {
			done = totalSize
			unit = "bytes"
			total = 0
		}
		percent := -1
		if total > 0 {
			pct := int(done * 100 / total)
			if pct > 100 {
				pct = 100
			}
			if pct < 0 {
				pct = 0
			}
			percent = pct
		}
		if spec.OnProgress != nil {
			spec.OnProgress(Progress{Stage: spec.Stage, Done: done, Total: total, Unit: unit, Percent: percent})
		}
	}
	for {
		line, err := scanner.ReadBytes('\n')
		if len(line) > 0 {
			last.Store(time.Now().UnixNano())
			text := strings.TrimSpace(string(bytes.TrimRight(line, "\r\n")))
			if key, value, ok := strings.Cut(text, "="); ok {
				switch key {
				case "frame":
					if parsed, perr := strconv.ParseInt(strings.TrimSpace(value), 10, 64); perr == nil {
						frame = parsed
					}
				case "total_size":
					if parsed, perr := strconv.ParseInt(strings.TrimSpace(value), 10, 64); perr == nil {
						totalSize = parsed
					}
				case "progress":
					emit()
				}
			}
		}
		if err != nil {
			break
		}
	}
}

func (r *Runner) pumpMkvmerge(reader io.Reader, spec RunSpec, capture *bytes.Buffer, maxCapture int64, last *atomic.Int64) {
	buf := make([]byte, 4096)
	var pending []byte
	lastPct := -1
	emitPct := func(pct int) {
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		if pct == lastPct {
			return
		}
		lastPct = pct
		if spec.OnProgress != nil {
			spec.OnProgress(Progress{Stage: spec.Stage, Done: int64(pct), Total: 100, Unit: "percent", Percent: pct})
		}
	}
	for {
		n, err := reader.Read(buf)
		if n > 0 {
			last.Store(time.Now().UnixNano())
			chunk := buf[:n]
			if int64(capture.Len()) < maxCapture {
				room := maxCapture - int64(capture.Len())
				if int64(len(chunk)) > room {
					chunk = chunk[:room]
				}
				capture.Write(chunk)
			}
			pending = append(pending, buf[:n]...)
			if len(pending) > 128<<10 {
				pending = pending[len(pending)-64<<10:]
			}
			for {
				idx := bytes.IndexAny(pending, "\r\n")
				if idx < 0 {
					break
				}
				line := string(pending[:idx])
				pending = pending[idx+1:]
				if pct, ok := parseMkvmergeProgressLine(line); ok {
					emitPct(pct)
				}
			}
			if pct, ok := parseMkvmergeProgressLine(string(pending)); ok {
				emitPct(pct)
			}
		}
		if err != nil {
			break
		}
	}
}

// Bounded runtime tool-check policy. Each tool gets its own attempt timeout
// and one finite retry for transient failures (timeout/nonzero exit/start
// failure), so one unresponsive binary cannot consume the whole budget or
// starve the remaining tools. Missing binaries and version mismatches fail
// fast without retrying.
const (
	toolCheckAttemptTimeout = 2 * time.Second
	toolCheckTotalBudget    = 8 * time.Second
	toolCheckRetryDelay     = 150 * time.Millisecond
	toolCheckTerminateGrace = 500 * time.Millisecond
	toolCheckMaxAttempts    = 2
)

type toolCheckFailure struct {
	tool   string
	reason string
	kind   ToolFailureKind
}

func (f *toolCheckFailure) status(versions ToolVersions) ToolsStatus {
	return ToolsStatus{
		Available: false, ReasonCode: CodeToolUnavailable, Reason: f.reason,
		ReasonKind: f.kind, FailedTool: f.tool, Versions: versions,
	}
}

func firstNonEmptyLine(raw []byte) string {
	for _, line := range strings.Split(string(raw), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func waitToolRetry(ctx context.Context, delay time.Duration) bool {
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func (r *Runner) hasHardwareCaps() bool {
	r.hwMu.Lock()
	defer r.hwMu.Unlock()
	return r.hwCaps != nil
}

// classifyToolStartError maps a launcher/start error to a safe category. It
// intentionally inspects only sentinel errors, never raw error strings.
func classifyToolStartError(tool string, err error) (*toolCheckFailure, bool) {
	switch {
	case errors.Is(err, os.ErrNotExist), errors.Is(err, exec.ErrNotFound):
		return &toolCheckFailure{tool: tool, reason: "缺少修复工具：" + tool, kind: ToolFailureMissing}, false
	case errors.Is(err, os.ErrPermission):
		return &toolCheckFailure{tool: tool, reason: "修复工具无法启动：" + tool + "（权限不足或不可执行）", kind: ToolFailureStart}, false
	default:
		return &toolCheckFailure{tool: tool, reason: "修复工具启动失败：" + tool, kind: ToolFailureStart}, true
	}
}

// classifyToolExit maps a nonzero version-probe exit to a safe category.
func (r *Runner) classifyToolExit(tool, path string, code int) (*toolCheckFailure, bool) {
	switch code {
	case 126:
		// Internal launcher refused the fixed config/path (deterministic).
		return &toolCheckFailure{tool: tool, reason: "修复工具无法启动：" + tool + "（启动配置失败）", kind: ToolFailureStart}, false
	case 127:
		// Linux launcher helper exec failed: distinguish a missing file from
		// a present-but-not-executable binary so the user gets the right hint.
		if path != "" {
			if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
				return &toolCheckFailure{tool: tool, reason: "缺少修复工具：" + tool, kind: ToolFailureMissing}, false
			} else if err != nil && errors.Is(err, os.ErrPermission) {
				return &toolCheckFailure{tool: tool, reason: "修复工具无法启动：" + tool + "（权限不足或不可执行）", kind: ToolFailureStart}, false
			} else if err == nil {
				return &toolCheckFailure{tool: tool, reason: "修复工具启动失败：" + tool + "（执行失败）", kind: ToolFailureStart}, true
			}
		}
		return &toolCheckFailure{tool: tool, reason: "缺少修复工具：" + tool, kind: ToolFailureMissing}, false
	default:
		return &toolCheckFailure{tool: tool, reason: fmt.Sprintf("修复工具退出异常：%s（退出码 %d）", tool, code), kind: ToolFailureExit}, true
	}
}

// checkToolVersion runs one tool version probe with an independent attempt
// timeout and at most one retry for transient failures.
func (r *Runner) checkToolVersion(ctx context.Context, tool string, args []string) (string, *toolCheckFailure) {
	attemptTimeout := r.toolAttemptTimeout
	if attemptTimeout <= 0 {
		attemptTimeout = toolCheckAttemptTimeout
	}
	retryDelay := r.toolRetryDelay
	if retryDelay < 0 {
		retryDelay = 0
	}
	grace := r.toolTerminateGrace
	if grace <= 0 {
		grace = toolCheckTerminateGrace
	}
	path := r.pathFor(tool)
	var last *toolCheckFailure
	for attempt := 0; attempt < toolCheckMaxAttempts; attempt++ {
		if attempt > 0 {
			if !waitToolRetry(ctx, retryDelay) {
				return "", &toolCheckFailure{tool: tool, reason: "修复工具检查超时：" + tool, kind: ToolFailureTimeout}
			}
		}
		attemptCtx, cancel := context.WithTimeout(ctx, attemptTimeout)
		res, err := r.Run(attemptCtx, RunSpec{
			Tool: tool, Args: args, Capture: true, MaxCapture: 64 << 10,
			Stagnation: attemptTimeout, MaxStderr: 4 << 10, TerminateGrace: grace,
		})
		attemptDeadline := errors.Is(attemptCtx.Err(), context.DeadlineExceeded)
		attemptCanceled := errors.Is(attemptCtx.Err(), context.Canceled)
		cancel()
		if err == nil {
			if res.ExitCode == 0 {
				first := firstNonEmptyLine(res.Stdout)
				if first == "" {
					return "", &toolCheckFailure{tool: tool, reason: "修复工具版本读取失败：" + tool, kind: ToolFailureOutput}
				}
				return first, nil
			}
			fail, retry := r.classifyToolExit(tool, path, res.ExitCode)
			last = fail
			if !retry {
				return "", fail
			}
			if ctx.Err() != nil {
				return "", &toolCheckFailure{tool: tool, reason: "修复工具检查超时：" + tool, kind: ToolFailureTimeout}
			}
			continue
		}
		// err != nil
		if attemptDeadline || errors.Is(err, context.DeadlineExceeded) {
			last = &toolCheckFailure{tool: tool, reason: "修复工具检查超时：" + tool, kind: ToolFailureTimeout}
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "", last
			}
			continue
		}
		if attemptCanceled || errors.Is(err, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
			return "", &toolCheckFailure{tool: tool, reason: "修复工具检查已取消：" + tool, kind: ToolFailureTimeout}
		}
		fail, retry := classifyToolStartError(tool, err)
		last = fail
		if !retry {
			return "", fail
		}
		if ctx.Err() != nil {
			return "", &toolCheckFailure{tool: tool, reason: "修复工具检查超时：" + tool, kind: ToolFailureTimeout}
		}
	}
	if last == nil {
		last = &toolCheckFailure{tool: tool, reason: "修复工具启动失败：" + tool, kind: ToolFailureStart}
	}
	return "", last
}

func validateToolVersion(tool, first string) *toolCheckFailure {
	switch tool {
	case "ffmpeg":
		if !strings.Contains(strings.ToLower(first), "ffmpeg version") {
			return &toolCheckFailure{tool: tool, reason: "ffmpeg 版本输出异常", kind: ToolFailureVersion}
		}
	case "ffprobe":
		if !strings.Contains(strings.ToLower(first), "ffprobe version") {
			return &toolCheckFailure{tool: tool, reason: "ffprobe 版本输出异常", kind: ToolFailureVersion}
		}
	case "mkvmerge":
		if !strings.Contains(first, "mkvmerge v104.0") {
			return &toolCheckFailure{tool: tool, reason: "mkvmerge 版本不是锁定的 v104.0", kind: ToolFailureVersion}
		}
	}
	return nil
}

// CheckTools runs the bounded runtime capability gate. It requires the pinned
// mkvmerge v104.0 and working ffmpeg/ffprobe; missing tools disable new jobs
// but never panic or silently install anything. Every tool is checked
// independently with its own attempt timeout and one finite retry, so a
// transient startup failure is reported as a retryable category rather than a
// permanent state.
func (r *Runner) CheckTools(ctx context.Context) ToolsStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	r.checkMu.Lock()
	defer r.checkMu.Unlock()

	budget := r.toolCheckBudget
	if budget <= 0 {
		budget = toolCheckTotalBudget
	}
	checkCtx, cancel := context.WithTimeout(ctx, budget)
	defer cancel()

	checks := []struct {
		tool string
		args []string
	}{
		{"ffmpeg", []string{"-version"}},
		{"ffprobe", []string{"-version"}},
		{"mkvmerge", []string{"--version"}},
	}
	status := ToolsStatus{}
	var firstFailure *toolCheckFailure
	for _, item := range checks {
		path := r.pathFor(item.tool)
		if path == "" {
			if firstFailure == nil {
				firstFailure = &toolCheckFailure{tool: item.tool, reason: "缺少修复工具：" + item.tool, kind: ToolFailureMissing}
			}
			continue
		}
		first, fail := r.checkToolVersion(checkCtx, item.tool, item.args)
		if fail == nil {
			fail = validateToolVersion(item.tool, first)
		}
		if fail != nil {
			if firstFailure == nil {
				firstFailure = fail
			}
			continue
		}
		switch item.tool {
		case "ffmpeg":
			status.Versions.FFmpeg = first
		case "ffprobe":
			status.Versions.FFprobe = first
		case "mkvmerge":
			status.Versions.Mkvmerge = first
		}
	}
	if firstFailure != nil {
		r.mu.Lock()
		r.toolsOK = false
		r.mu.Unlock()
		return firstFailure.status(status.Versions)
	}
	status.Available = true
	r.mu.Lock()
	wasOK := r.toolsOK
	r.versions = status.Versions
	r.toolsOK = true
	r.mu.Unlock()
	// Re-probe hardware on first success or recovery, not on every healthy
	// runtime cache refresh, to avoid extra ffmpeg/vainfo forks while healthy.
	if !wasOK || !r.hasHardwareCaps() {
		r.RefreshHardware(checkCtx)
	}
	return status
}

// ProcessStartPlan describes the platform helper argv for tests.
func launcherHelperArg() string { return "--javsp-repair-launch-helper" }

// selfExecutable returns the current binary path for the internal launcher.
func selfExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if resolved, err2 := filepath.EvalSymlinks(exe); err2 == nil {
		return resolved, nil
	}
	return exe, nil
}

// PIDDiagnosticRegister is a no-op hook used by Linux integration tests to
// observe child PIDs without exposing them to the API.
var pidObserverMu sync.Mutex

func PIDDiagnosticRegister(proc *ExecProc) {
	pidObserverMu.Lock()
	if pidObserver != nil && proc != nil {
		pidObserver(proc.PID)
	}
	pidObserverMu.Unlock()
}

var pidObserver func(pid int)

// SetPIDObserver installs a test-only observer callback.
func SetPIDObserver(fn func(pid int)) {
	pidObserverMu.Lock()
	pidObserver = fn
	pidObserverMu.Unlock()
}

// platformName is used in capability reasons.
func platformName() string { return runtime.GOOS }
