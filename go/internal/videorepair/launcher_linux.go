//go:build linux

package videorepair

import (
	"bytes"
	"context"
	"encoding/json"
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
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// The Linux launcher is an internal, fixed-entry helper of the javsp-go
// binary. It applies nice 19 + ioprio idle before exec (single-threaded, via
// runtime.LockOSThread + unix.Exec), optionally joins a deployment-provided
// delegated cgroup v2 leaf, reads back the observed kernel values through a
// private handshake pipe and then execs only a whitelisted tool path.
const (
	ioprioWhoProcess = 1 // Linux IOPRIO_WHO_PROCESS (not PRIO_PROCESS)
	ioprioClassShift = 13
	ioprioClassIdle  = 3
	ioprioIdleValue  = ioprioClassIdle << ioprioClassShift
)

type launchConfig struct {
	ToolPath      string   `json:"tool_path"`
	Args          []string `json:"args"`
	Dir           string   `json:"dir"`
	LowPriority   bool     `json:"low_priority"`
	Priority      string   `json:"priority"`
	DecodeThreads int      `json:"decode_threads"`
	AdaptiveYield bool     `json:"adaptive_yield"`
	CPUPct        int      `json:"cpu_percent"`
	IOMiB         int      `json:"io_mib_s"`
	HandshakeFD   int      `json:"handshake_fd"`
	CgroupDir     string   `json:"cgroup_dir"`
}

// RunLauncherHelper handles the hidden launcher mode. It must be called before
// flag parsing and never accepts web/client input.
func RunLauncherHelper(argv []string) (int, bool) {
	if len(argv) >= 2 && argv[1] == launcherHelperArg() {
		return runLauncherHelper(), true
	}
	return 0, false
}

func ioprioSet(which, who, value int) error {
	_, _, errno := unix.Syscall(unix.SYS_IOPRIO_SET, uintptr(which), uintptr(who), uintptr(value))
	if errno != 0 {
		return errno
	}
	return nil
}

func ioprioGet(which, who int) (int, error) {
	r1, _, errno := unix.Syscall(unix.SYS_IOPRIO_GET, uintptr(which), uintptr(who), 0)
	if errno != 0 {
		return 0, errno
	}
	return int(r1), nil
}

func ioprioLabel(value int) string {
	class := (value >> ioprioClassShift) & 0x7
	data := value & 0x1fff
	switch class {
	case 0:
		return "none"
	case 1:
		return "rt"
	case 2:
		return fmt.Sprintf("be(%d)", data)
	case 3:
		return "idle"
	}
	return fmt.Sprintf("class%d", class)
}

func runLauncherHelper() int {
	runtime.LockOSThread()
	_ = unix.Umask(0o077)
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 256<<10))
	if err != nil {
		fmt.Fprintln(os.Stderr, "repair launcher: read config failed")
		return 126
	}
	var cfg launchConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		fmt.Fprintln(os.Stderr, "repair launcher: invalid config")
		return 126
	}
	if cfg.ToolPath == "" || !filepath.IsAbs(cfg.ToolPath) {
		fmt.Fprintln(os.Stderr, "repair launcher: tool path must be absolute")
		return 126
	}
	switch filepath.Base(cfg.ToolPath) {
	case "ffmpeg", "ffprobe", "mkvmerge":
	default:
		fmt.Fprintln(os.Stderr, "repair launcher: tool not whitelisted")
		return 126
	}
	hs := Handshake{Errors: map[string]string{}}
	hs.NiceState, hs.IOPrioState = CapStateOff, CapStateOff
	if cfg.LowPriority && cfg.Priority != "normal" {
		applyPriorities(&hs)
	}
	if cfg.CgroupDir != "" {
		if err := joinDelegatedCgroup(cfg.CgroupDir, &hs); err != nil {
			hs.Errors["cgroup"] = errnoText(err)
		}
	}
	if f := os.NewFile(uintptr(cfg.HandshakeFD), "handshake"); f != nil {
		payload, _ := json.Marshal(hs)
		_, _ = f.Write(append(payload, '\n'))
		_ = f.Close()
	}
	if devNull, err := os.OpenFile("/dev/null", os.O_RDWR, 0); err == nil {
		_ = unix.Dup2(int(devNull.Fd()), 0)
		_ = devNull.Close()
	}
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"LC_ALL=C",
		"LANG=C",
		"TZ=UTC",
	}
	if cfg.Dir != "" {
		env = append(env, "HOME="+cfg.Dir, "TMPDIR="+cfg.Dir)
	}
	argv := append([]string{cfg.ToolPath}, cfg.Args...)
	if err := unix.Exec(cfg.ToolPath, argv, env); err != nil {
		fmt.Fprintln(os.Stderr, "repair launcher: exec failed")
		return 127
	}
	return 0
}

func joinDelegatedCgroup(dir string, hs *Handshake) error {
	clean := filepath.Clean(dir)
	if !filepath.IsAbs(clean) || strings.Contains(clean, "..") {
		return errors.New("cgroup path not absolute")
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil || resolved != clean || clean == "/sys/fs/cgroup" {
		return errors.New("需要独立的非符号链接委派叶组")
	}
	var fs unix.Statfs_t
	if err := unix.Statfs(clean, &fs); err != nil || fs.Type != unix.CGROUP2_SUPER_MAGIC {
		return errors.New("委派目录不是 cgroup v2")
	}
	entries, err := os.ReadDir(clean)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() {
			return errors.New("委派目录不是叶组")
		}
	}
	procs := filepath.Join(clean, "cgroup.procs")
	before, err := os.ReadFile(procs)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(before))) != 0 {
		return errors.New("委派叶组非空，不加入共享组")
	}
	f, err := os.OpenFile(procs, os.O_WRONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	pid := strconv.Itoa(os.Getpid())
	_, err = f.WriteString(pid + "\n")
	_ = f.Close()
	if err != nil {
		return err
	}
	after, err := os.ReadFile(procs)
	if err != nil || strings.TrimSpace(string(after)) != pid {
		return errors.New("无法核实独立叶组内的工具 PID")
	}
	if raw, err := os.ReadFile(filepath.Join(clean, "cpu.weight")); err == nil {
		hs.CPUWeight = strings.TrimSpace(string(raw))
	}
	if raw, err := os.ReadFile(filepath.Join(clean, "io.weight")); err == nil {
		hs.IOWeight = strings.TrimSpace(string(raw))
	}
	hs.Cgroup = clean
	return nil
}

func errnoText(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("%s (%d: %s)", unix.ErrnoName(errno), errno, errno.Error())
	}
	return err.Error()
}

// LinuxLauncher starts the internal helper and monitors the child group for
// PSI-based adaptive yielding and optional soft caps.
type LinuxLauncher struct {
	mu              sync.Mutex
	lastHandshake   Handshake
	hasHandshake    bool
	psiAvailable    bool
	psiScope        string
	yielding        bool
	waitReason      string
	yieldReport     *YieldReport
	softActive      bool
	softCPU, softIO int
	rssKiB          int64
	closed          bool
}

func NewPlatformLauncher() Launcher {
	l := &LinuxLauncher{}
	sample, scope := samplePSI("")
	l.psiAvailable = sample.Valid()
	l.psiScope = scope
	return l
}

// samplePSI reads the system-wide PSI files and, when a delegated cgroup leaf
// was verified joined, the leaf's own PSI files. Self is filled only for a
// joined leaf, because only then does its reading cover just this repair tool.
func samplePSI(joined string) (PressureSample, string) {
	return samplePSIFrom(joined, "/proc/pressure/cpu", "/proc/pressure/io")
}

// samplePSIFrom is samplePSI with explicit system pressure file paths so the
// self-attribution wiring is testable without a real cgroup leaf.
func samplePSIFrom(joined, systemCPUPath, systemIOPath string) (PressureSample, string) {
	system := readPSIFiles(systemCPUPath, systemIOPath)
	if !system.Valid {
		return PressureSample{}, "unavailable"
	}
	sample := PressureSample{System: system, OtherCPUUtilPct: -1}
	scope := "system"
	if joined != "" {
		if self := readPSIFiles(filepath.Join(joined, "cpu.pressure"), filepath.Join(joined, "io.pressure")); self.Valid {
			sample.Self = self
			scope = "delegated-cgroup"
		}
	}
	return sample, scope
}

func (l *LinuxLauncher) Start(ctx context.Context, spec ExecSpec) (*ExecProc, error) {
	if spec.ToolPath == "" {
		return nil, failf(CodeToolUnavailable, "未找到所需工具")
	}
	exe, err := selfExecutable()
	if err != nil {
		return nil, failf(CodeToolUnavailable, "无法定位内部启动器")
	}
	cgroupDir := strings.TrimSpace(os.Getenv("JAVSP_REPAIR_CGROUP_DIR"))
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		return nil, failf(CodeToolUnavailable, "无法创建握手管道")
	}
	handshakeFD := 3 + len(spec.ExtraFiles)
	cfg := launchConfig{
		ToolPath:      spec.ToolPath,
		Args:          spec.Args,
		Dir:           spec.Dir,
		LowPriority:   spec.LowPriority,
		Priority:      spec.Policy.Priority,
		DecodeThreads: spec.Policy.DecodeThreads,
		AdaptiveYield: spec.Policy.AdaptiveYield,
		CPUPct:        spec.Policy.CPUPercent,
		IOMiB:         spec.Policy.IOMiBS,
		HandshakeFD:   handshakeFD,
		CgroupDir:     cgroupDir,
	}
	configBytes, _ := json.Marshal(cfg)
	cmd := exec.Command(exe, launcherHelperArg())
	cmd.Dir = spec.Dir
	if cmd.Dir == "" {
		cmd.Dir = os.TempDir()
	}
	cmd.Stdin = bytes.NewReader(configBytes)
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
	extra := append([]*os.File{}, spec.ExtraFiles...)
	extra = append(extra, writeEnd)
	cmd.ExtraFiles = extra
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return nil, failf(CodeToolUnavailable, "无法创建工具输出管道")
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return nil, failf(CodeToolUnavailable, "无法创建工具错误管道")
	}
	if err := cmd.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return nil, &Error{Code: CodeToolUnavailable, Detail: "启动器启动失败", Err: err}
	}
	_ = writeEnd.Close()
	handshakeCh := make(chan Handshake, 1)
	go func() {
		raw, _ := io.ReadAll(io.LimitReader(readEnd, 64<<10))
		_ = readEnd.Close()
		var hs Handshake
		if err := json.Unmarshal(bytes.TrimSpace(raw), &hs); err != nil {
			hs = Handshake{Errors: map[string]string{"handshake": "invalid"}}
		}
		handshakeCh <- hs
	}()
	var handshake Handshake
	select {
	case handshake = <-handshakeCh:
	case <-time.After(5 * time.Second):
		handshake = Handshake{Errors: map[string]string{"handshake": "timeout"}}
	case <-ctx.Done():
	}
	pid := cmd.Process.Pid
	l.mu.Lock()
	l.lastHandshake = handshake
	l.hasHandshake = true
	l.softActive = false
	l.softCPU, l.softIO = spec.Policy.CPUPercent, spec.Policy.IOMiBS
	l.mu.Unlock()

	stopMonitor := make(chan struct{})
	monitorDone := make(chan struct{})
	go l.monitor(pid, spec.Policy, handshake.Cgroup, stopMonitor, monitorDone)
	cont := func() { _ = syscall.Kill(-pid, syscall.SIGCONT) }
	proc := &ExecProc{
		Stdout:    stdout,
		Stderr:    stderr,
		PID:       pid,
		Handshake: handshake,
	}
	proc.wait = func() error {
		err := cmd.Wait()
		close(stopMonitor)
		<-monitorDone
		cont()
		l.mu.Lock()
		l.yielding = false
		l.waitReason = ""
		l.yieldReport = nil
		l.mu.Unlock()
		if err == nil {
			return nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return &exitCodeError{code: exitErr.ExitCode()}
		}
		return err
	}
	proc.terminate = func() {
		cont()
		_ = syscall.Kill(-pid, syscall.SIGTERM)
	}
	proc.kill = func() {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	return proc, nil
}

func (l *LinuxLauncher) monitor(pid int, policy Policy, joined string, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	yield := NewYieldController(DefaultYieldConfig())
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	softTick := time.NewTicker(250 * time.Millisecond)
	defer softTick.Stop()
	psiTick := time.NewTicker(2 * time.Second)
	defer psiTick.Stop()
	cycle := 0
	stopped := false
	var lastCPU uint64
	var lastIO int64
	lastSample := time.Now()
	// Attribution inputs for the 2s PSI tick: the previous /proc/stat
	// aggregate and the tool's own CPU/IO counters over the same window.
	type attrState struct {
		prevSys    sysCPUStat
		hasSys     bool
		prevOwnCPU uint64
		prevOwnIO  int64
		hasOwn     bool
		prevAt     time.Time
	}
	attr := &attrState{}
	fillAttribution := func(sample *PressureSample, now time.Time) {
		var ownDelta uint64
		var ownIODelta int64
		var ownOK bool
		if ownCPU, ownIO, ok := readProcUsage(pid); ok {
			if attr.hasOwn && ownCPU >= attr.prevOwnCPU && ownIO >= attr.prevOwnIO {
				ownDelta = ownCPU - attr.prevOwnCPU
				ownIODelta = ownIO - attr.prevOwnIO
				ownOK = true
			}
			attr.prevOwnCPU, attr.prevOwnIO, attr.hasOwn = ownCPU, ownIO, true
		} else {
			attr.hasOwn = false
		}
		if sysCPU, ok := readSysCPUStat("/proc/stat"); ok {
			if attr.hasSys {
				sample.OtherCPUUtilPct = otherCPUUtilPct(attr.prevSys, sysCPU, ownDelta)
			}
			attr.prevSys, attr.hasSys = sysCPU, true
		}
		if ownOK && !attr.prevAt.IsZero() {
			if elapsed := now.Sub(attr.prevAt).Seconds(); elapsed > 0.2 && elapsed < 30 {
				sample.OwnIOMiBps = float64(ownIODelta) / elapsed / (1 << 20)
			}
		}
		attr.prevAt = now
	}
	setYield := func(value bool, reason string, report *YieldReport) {
		l.mu.Lock()
		l.yielding, l.waitReason, l.yieldReport = value, reason, report
		l.mu.Unlock()
	}
	stopGroup := func() {
		if !stopped {
			_ = syscall.Kill(-pid, syscall.SIGSTOP)
			stopped = true
		}
	}
	contGroup := func() {
		if stopped {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
			stopped = false
		}
	}
	// Resume from this monitor only; no delayed signals after a PID is reaped.
	var softUntil time.Time
	softPulse := func() {
		softUntil = time.Now().Add(150 * time.Millisecond)
		stopGroup()
	}
	for {
		select {
		case <-stop:
			contGroup()
			closeGroupCont(pid)
			return
		case now := <-psiTick.C:
			if policy.Priority != "low" || !policy.AdaptiveYield {
				yield = NewYieldController(DefaultYieldConfig())
				setYield(false, "", yieldOffReport(YieldReasonDisabled, "disabled"))
				continue
			}
			sample, scope := samplePSI(joined)
			l.mu.Lock()
			l.psiAvailable, l.psiScope = sample.Valid(), scope
			l.mu.Unlock()
			if !sample.Valid() {
				yield = NewYieldController(DefaultYieldConfig())
				setYield(false, "压力信号不可用，已关闭自适应让步", yieldOffReport(YieldReasonUnavailable, "unavailable"))
				continue
			}
			fillAttribution(&sample, now)
			yield.Observe(now, sample)
			report := BuildYieldReport(sample, yield.Decision(), scope, yield.Yielding(), yield.Reason())
			if yield.Yielding() {
				setYield(true, report.Summary, &report)
			} else {
				setYield(false, "", &report)
			}
		case <-softTick.C:
			rss := readRSSKiB(pid)
			l.mu.Lock()
			l.rssKiB = rss
			l.mu.Unlock()
			if policy.Priority != "low" || (policy.CPUPercent == 0 && policy.IOMiBS == 0) {
				continue
			}
			now := time.Now()
			elapsed := now.Sub(lastSample).Seconds()
			lastSample = now
			if elapsed <= 0 || elapsed > 5 {
				continue
			}
			cpuTicks, ioBytes, ok := readProcUsage(pid)
			l.mu.Lock()
			l.softActive = ok
			l.mu.Unlock()
			if ok {
				deltaCPU := float64(cpuTicks - lastCPU)
				deltaIO := ioBytes - lastIO
				lastCPU = cpuTicks
				lastIO = ioBytes
				if !yield.Yielding() {
					if policy.CPUPercent > 0 {
						allowed := float64(policy.CPUPercent) / 100.0 * elapsed * 100.0
						if deltaCPU > allowed {
							softPulse()
						}
					}
					if policy.IOMiBS > 0 {
						allowed := float64(policy.IOMiBS) * (1 << 20) * elapsed
						if float64(deltaIO) > allowed {
							softPulse()
						}
					}
				}
			}
		case <-tick.C:
			if yield.Yielding() && policy.AdaptiveYield {
				// 3 of 4 ticks stopped (75% yield), 1 tick runnable; at least
				// 250 ms of runnable time per second (anti-starvation).
				if cycle%4 < 3 {
					stopGroup()
				} else {
					contGroup()
				}
				cycle++
			} else if stopped && !time.Now().Before(softUntil) {
				contGroup()
				cycle = 0
			}
		}
	}
}

func closeGroupCont(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGCONT)
}

func readProcUsage(pid int) (cpuTicks uint64, ioBytes int64, ok bool) {
	statRaw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	text := string(statRaw)
	end := strings.LastIndex(text, ")")
	if end < 0 || end+2 >= len(text) {
		return 0, 0, false
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 13 {
		return 0, 0, false
	}
	utime, _ := strconv.ParseUint(fields[11], 10, 64)
	stime, _ := strconv.ParseUint(fields[12], 10, 64)
	cpuTicks = utime + stime
	ioRaw, ierr := os.ReadFile(fmt.Sprintf("/proc/%d/io", pid))
	if ierr != nil {
		return cpuTicks, 0, false
	}
	for _, line := range strings.Split(string(ioRaw), "\n") {
		if strings.HasPrefix(line, "rchar:") || strings.HasPrefix(line, "wchar:") {
			parts := strings.Fields(line)
			if len(parts) == 2 {
				if value, perr := strconv.ParseInt(parts[1], 10, 64); perr == nil {
					ioBytes += value
				}
			}
		}
	}
	return cpuTicks, ioBytes, true
}

func (l *LinuxLauncher) Capabilities(policy Policy) ResourceCapabilities {
	l.mu.Lock()
	hs := l.lastHandshake
	hasHS := l.hasHandshake
	psiOK := l.psiAvailable
	psiScope := l.psiScope
	yielding := l.yielding
	waitReason := l.waitReason
	var lastReport *YieldReport
	if l.yieldReport != nil {
		copy := *l.yieldReport
		lastReport = &copy
	}
	softActive := l.softActive && policy.Priority == "low" && l.softCPU == policy.CPUPercent && l.softIO == policy.IOMiBS
	rss := l.rssKiB
	l.mu.Unlock()

	caps := ResourceCapabilities{Yielding: yielding, WaitReason: waitReason}
	lowRequested := policy.Priority == "low"
	reportPriorities(&caps, hs, lowRequested, hasHS)
	caps.Cgroup = reportCgroup(hs, hasHS)
	switch {
	case !policy.AdaptiveYield:
		caps.Yield = yieldOffReport(YieldReasonDisabled, "disabled")
	case !lowRequested:
		caps.Yield = yieldOffReport(YieldReasonDisabled, "disabled")
	case !psiOK:
		caps.Yield = yieldOffReport(YieldReasonUnavailable, "unavailable")
	case lastReport != nil:
		caps.Yield = lastReport
	default:
		caps.Yield = yieldOffReport(YieldReasonPending, psiScope)
	}
	if !policy.AdaptiveYield {
		caps.AdaptiveYield = CapabilityItem{Requested: "off", Observed: "off", State: CapStateOff, Reason: "管理员关闭主动让步"}
	} else if !psiOK {
		caps.AdaptiveYield = CapabilityItem{Requested: "on", Observed: "unavailable", State: CapStateUnsupported, Reason: "PSI 压力文件不可用"}
	} else if !lowRequested {
		caps.AdaptiveYield = CapabilityItem{Requested: "on", Observed: psiScope, State: CapStateOff, Reason: "normal 优先级下不做主动让步"}
	} else {
		caps.AdaptiveYield = CapabilityItem{Requested: "on", Observed: psiScope, State: CapStateApplied}
	}
	if policy.CPUPercent == 0 {
		caps.CPU = capOff("off", "未设 CPU 上限；低优先级下按可用的 nice 与 PSI 让步")
	} else {
		state := CapStateUnverified
		if softActive {
			state = CapStateApplied
		}
		caps.CPU = CapabilityItem{Requested: fmt.Sprintf("%d%%", policy.CPUPercent), Observed: "proc CPU ticks/250ms", State: state, Reason: "软目标，按 /proc 采样短时 STOP/CONT；不是硬限"}
	}
	if policy.IOMiBS == 0 {
		caps.IO = capOff("off", "未设 I/O 上限；低优先级下按可用的 ionice 与 PSI 让步")
	} else {
		state := CapStateUnverified
		if softActive {
			state = CapStateApplied
		}
		caps.IO = CapabilityItem{Requested: fmt.Sprintf("%d MiB/s", policy.IOMiBS), Observed: "proc rchar+wchar/250ms", State: state, Reason: "逻辑读写软目标，缓存/回写/网络存储不服从；不是物理盘硬限"}
	}
	for _, item := range []*CapabilityItem{&caps.CPU, &caps.IO} {
		if item.State == CapStateUnverified {
			item.Observed = "尚无有效 /proc 样本"
			if !lowRequested {
				item.State = CapStateOff
				item.Observed = "off"
				item.Reason = "normal 优先级下不执行软限速"
			}
		}
	}
	caps.RSS = reportRSS(policy.RSSMiB, rss)
	if caps.AdaptiveYield.State == CapStateApplied {
		caps.Summary += "（PSI 让步已启用）"
	}
	if yielding {
		if caps.Yield != nil && caps.Yield.Summary != "" {
			caps.WaitReason = caps.Yield.Summary
		} else {
			caps.WaitReason = yieldSummaryText(YieldReasonCPUIO, 0, 0)
		}
	}
	return caps
}

func (l *LinuxLauncher) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
}
