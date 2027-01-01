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

// ToolsStatus is the runtime capability gate (plan §2.4).
type ToolsStatus struct {
	Available  bool         `json:"available"`
	ReasonCode Code         `json:"reason_code,omitempty"`
	Reason     string       `json:"reason,omitempty"`
	Versions   ToolVersions `json:"versions"`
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
	Nice       int               `json:"nice,omitempty"`
	IOPrio     int               `json:"ioprio,omitempty"`
	NiceState  string            `json:"nice_state,omitempty"`
	IOPrioState string           `json:"ioprio_state,omitempty"`
	Cgroup     string            `json:"cgroup,omitempty"`
	CPUWeight  string            `json:"cpu_weight,omitempty"`
	IOWeight   string            `json:"io_weight,omitempty"`
	Errors     map[string]string `json:"errors,omitempty"`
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
	hwMu     sync.Mutex
	hwCaps   *HWCaps
}

func NewRunner(paths ToolPaths, launcher Launcher) *Runner {
	if launcher == nil {
		launcher = NewPlatformLauncher()
	}
	return &Runner{Paths: paths, Launcher: launcher, policy: DefaultPolicy()}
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
	Tool         string
	Args         []string
	Dir          string
	ExtraFiles   []*os.File
	Stage        string
	ProgressKind string // "ffmpeg" | "mkvmerge" | ""
	TotalFrames  int64
	Stagnation   time.Duration
	Capture      bool
	MaxCapture   int64
	MaxStderr    int
	OnProgress   func(Progress)
	OnLine       func(line []byte) error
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
			case <-time.After(6 * time.Second):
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
				case <-time.After(6 * time.Second):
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

// CheckTools runs the short-timeout runtime capability gate. It requires the
// pinned mkvmerge v104.0 and working ffmpeg/ffprobe; missing tools disable new
// jobs but never panic or silently install anything.
func (r *Runner) CheckTools(ctx context.Context) ToolsStatus {
	status := ToolsStatus{}
	checkCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	type check struct {
		tool string
		args []string
		key  string
	}
	checks := []check{
		{"ffmpeg", []string{"-version"}, "ffmpeg"},
		{"ffprobe", []string{"-version"}, "ffprobe"},
		{"mkvmerge", []string{"--version"}, "mkvmerge"},
	}
	for _, item := range checks {
		path := r.pathFor(item.tool)
		if path == "" {
			status.ReasonCode = CodeToolUnavailable
			status.Reason = "缺少修复工具：" + item.tool
			return status
		}
		res, err := r.Run(checkCtx, RunSpec{
			Tool: item.tool, Args: item.args, Capture: true, MaxCapture: 64 << 10,
			Stagnation: 5 * time.Second, MaxStderr: 4 << 10,
		})
		if err != nil || res.ExitCode != 0 {
			status.ReasonCode = CodeToolUnavailable
			status.Reason = "修复工具启动失败：" + item.tool
			return status
		}
		first := ""
		for _, line := range strings.Split(string(res.Stdout), "\n") {
			if strings.TrimSpace(line) != "" {
				first = strings.TrimSpace(line)
				break
			}
		}
		if first == "" {
			status.ReasonCode = CodeToolUnavailable
			status.Reason = "修复工具版本读取失败：" + item.tool
			return status
		}
		switch item.key {
		case "ffmpeg":
			status.Versions.FFmpeg = first
			if !strings.Contains(strings.ToLower(first), "ffmpeg version") {
				status.ReasonCode = CodeToolUnavailable
				status.Reason = "ffmpeg 版本输出异常"
				return status
			}
		case "ffprobe":
			status.Versions.FFprobe = first
			if !strings.Contains(strings.ToLower(first), "ffprobe version") {
				status.ReasonCode = CodeToolUnavailable
				status.Reason = "ffprobe 版本输出异常"
				return status
			}
		case "mkvmerge":
			status.Versions.Mkvmerge = first
			if !strings.Contains(first, "mkvmerge v104.0") {
				status.ReasonCode = CodeToolUnavailable
				status.Reason = "mkvmerge 版本不是锁定的 v104.0"
				return status
			}
		}
	}
	status.Available = true
	r.mu.Lock()
	r.versions = status.Versions
	r.mu.Unlock()
	r.RefreshHardware(checkCtx)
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
