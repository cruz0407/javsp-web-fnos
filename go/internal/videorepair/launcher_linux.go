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
	ioprioWhoProcess = 0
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
	niceState, ioprioState := CapStateOff, CapStateOff
	currentNice, getErr := unix.Getpriority(unix.PRIO_PROCESS, 0)
	if getErr != nil {
		currentNice = -1
	}
	hs.Nice = currentNice
	if cfg.LowPriority && cfg.Priority != "normal" {
		if err := unix.Setpriority(unix.PRIO_PROCESS, 0, 19); err != nil {
			niceState = CapStateDenied
			hs.Errors["nice"] = errnoText(err)
		} else {
			niceState = CapStateApplied
		}
		if observed, err := unix.Getpriority(unix.PRIO_PROCESS, 0); err == nil {
			hs.Nice = observed
			if niceState == CapStateApplied && observed != 19 {
				niceState = CapStateUnverified
				hs.Errors["nice_readback"] = fmt.Sprintf("nice=%d", observed)
			}
		}
		if err := ioprioSet(ioprioWhoProcess, 0, ioprioIdleValue); err != nil {
			ioprioState = CapStateDenied
			hs.Errors["ioprio"] = errnoText(err)
		} else if observed, err := ioprioGet(ioprioWhoProcess, 0); err != nil {
			ioprioState = CapStateUnverified
		} else {
			hs.IOPrio = observed
			hs.IOPrioState = ioprioLabel(observed)
			if observed == ioprioIdleValue {
				ioprioState = CapStateApplied
			} else {
				ioprioState = CapStateUnverified
				hs.Errors["ioprio_readback"] = ioprioLabel(observed)
			}
		}
	}
	hs.NiceState = niceState
	hs.IOPrioState = ioprioState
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
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return errors.New("cgroup leaf missing")
	}
	procs := filepath.Join(clean, "cgroup.procs")
	if err := os.WriteFile(procs, []byte(strconv.Itoa(os.Getpid())+"\n"), 0o644); err != nil {
		return err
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
		return errno.Error()
	}
	return err.Error()
}

// LinuxLauncher starts the internal helper and monitors the child group for
// PSI-based adaptive yielding and optional soft caps.
type LinuxLauncher struct {
	mu            sync.Mutex
	lastHandshake Handshake
	hasHandshake  bool
	psiAvailable  bool
	psiScope      string
	yielding      bool
	waitReason    string
	softActive    bool
	closed        bool
}

func NewPlatformLauncher() Launcher {
	l := &LinuxLauncher{}
	l.psiAvailable, l.psiScope = detectPSI()
	return l
}

func detectPSI() (bool, string) {
	if cgroupDir := strings.TrimSpace(os.Getenv("JAVSP_REPAIR_CGROUP_DIR")); cgroupDir != "" &&
		filepath.IsAbs(cgroupDir) && !strings.Contains(cgroupDir, "..") {
		if _, err := os.Stat(filepath.Join(cgroupDir, "cpu.pressure")); err == nil {
			if _, err2 := os.Stat(filepath.Join(cgroupDir, "io.pressure")); err2 == nil {
				return true, "delegated-cgroup"
			}
		}
	}
	if _, err := os.Stat("/proc/pressure/cpu"); err == nil {
		if _, err2 := os.Stat("/proc/pressure/io"); err2 == nil {
			return true, "system"
		}
	}
	return false, "unavailable"
}

func readPSIFiles(cpuPath, ioPath string) PressureSample {
	cpu, ok1 := readPSIValue(cpuPath)
	ioValue, ok2 := readPSIValue(ioPath)
	if !ok1 || !ok2 {
		return PressureSample{}
	}
	return PressureSample{CPUAvg10: cpu, IOAvg10: ioValue, Valid: true}
}

func readPSIValue(path string) (float64, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "some ") {
			continue
		}
		for _, field := range strings.Fields(line) {
			if strings.HasPrefix(field, "avg10=") {
				value, perr := strconv.ParseFloat(strings.TrimPrefix(field, "avg10="), 64)
				if perr == nil {
					return value, true
				}
			}
		}
	}
	return 0, false
}

func (l *LinuxLauncher) Start(ctx context.Context, spec ExecSpec) (*ExecProc, error) {
	if spec.ToolPath == "" {
		return nil, failf(CodeToolUnavailable, "未找到所需工具")
	}
	exe, err := selfExecutable()
	if err != nil {
		return nil, failf(CodeToolUnavailable, "无法定位内部启动器")
	}
	cgroupDir := ""
	if value := strings.TrimSpace(os.Getenv("JAVSP_REPAIR_CGROUP_DIR")); value != "" &&
		filepath.IsAbs(value) && !strings.Contains(value, "..") {
		cgroupDir = value
	}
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
			hs = Handshake{NiceState: CapStateUnverified, IOPrioState: CapStateUnverified}
		}
		handshakeCh <- hs
	}()
	var handshake Handshake
	select {
	case handshake = <-handshakeCh:
	case <-time.After(5 * time.Second):
		handshake = Handshake{NiceState: CapStateUnverified, IOPrioState: CapStateUnverified}
	case <-ctx.Done():
	}
	pid := cmd.Process.Pid
	l.mu.Lock()
	l.lastHandshake = handshake
	l.hasHandshake = true
	l.mu.Unlock()

	stopMonitor := make(chan struct{})
	monitorDone := make(chan struct{})
	if spec.LowPriority && spec.Policy.Priority != "normal" {
		go l.monitor(pid, spec.Policy, stopMonitor, monitorDone)
	} else {
		close(monitorDone)
	}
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

func (l *LinuxLauncher) cgroupPressurePaths() (string, string) {
	dir := strings.TrimSpace(os.Getenv("JAVSP_REPAIR_CGROUP_DIR"))
	if dir != "" && filepath.IsAbs(dir) && !strings.Contains(dir, "..") {
		cpu := filepath.Join(dir, "cpu.pressure")
		ioPath := filepath.Join(dir, "io.pressure")
		if _, err := os.Stat(cpu); err == nil {
			return cpu, ioPath
		}
	}
	return "/proc/pressure/cpu", "/proc/pressure/io"
}

func (l *LinuxLauncher) monitor(pid int, policy Policy, stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	psiCPU, psiIO := l.cgroupPressurePaths()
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
	setYield := func(value bool, reason string) {
		l.mu.Lock()
		if l.yielding != value || l.waitReason != reason {
			l.yielding = value
			l.waitReason = reason
		}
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
	softPulse := func() {
		if stopped {
			return
		}
		stopGroup()
		time.AfterFunc(150*time.Millisecond, func() {
			_ = syscall.Kill(-pid, syscall.SIGCONT)
		})
	}
	for {
		select {
		case <-stop:
			contGroup()
			closeGroupCont(pid)
			return
		case now := <-psiTick.C:
			if !policy.AdaptiveYield {
				setYield(false, "")
				continue
			}
			sample := readPSIFiles(psiCPU, psiIO)
			if !sample.Valid {
				setYield(false, "压力信号不可用，已关闭自适应让步")
				continue
			}
			yield.Observe(now, sample)
			if yield.Yielding() {
				setYield(true, "正为其他应用让出资源")
			} else {
				setYield(false, "")
			}
		case <-softTick.C:
			now := time.Now()
			elapsed := now.Sub(lastSample).Seconds()
			lastSample = now
			if elapsed <= 0 || elapsed > 5 {
				continue
			}
			cpuTicks, ioBytes, ok := readProcUsage(pid)
			if ok {
				deltaCPU := float64(cpuTicks - lastCPU)
				deltaIO := ioBytes - lastIO
				lastCPU = cpuTicks
				lastIO = ioBytes
				l.mu.Lock()
				l.softActive = policy.CPUPercent > 0 || policy.IOMiBS > 0
				l.mu.Unlock()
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
			} else if stopped {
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
	softActive := l.softActive
	l.mu.Unlock()

	caps := ResourceCapabilities{Yielding: yielding, WaitReason: waitReason}
	lowRequested := policy.Priority == "low"
	if lowRequested {
		caps.Priority = CapabilityItem{Requested: "low（nice 19 / ionice idle）", State: CapStateUnverified, Observed: "尚未运行后台任务"}
		if hasHS {
			if hs.NiceState == CapStateApplied {
				caps.Priority = CapabilityItem{Requested: "low（nice 19 / ionice idle）", Observed: fmt.Sprintf("nice=%d ioprio=%s", hs.Nice, ioprioLabel(hs.IOPrio)), State: CapStateApplied}
			} else {
				caps.Priority = CapabilityItem{Requested: "low（nice 19 / ionice idle）", Observed: fmt.Sprintf("nice=%d ioprio=%s", hs.Nice, ioprioLabel(hs.IOPrio)), State: capOrDefault(hs.NiceState, CapStateDenied), Reason: "调度优先级未能完全设置，详见 nice/io 项"}
			}
		}
		caps.Nice = capFromHandshake(hs.NiceState, "19", fmt.Sprintf("%d", hs.Nice), "setpriority 被拒绝或不可用")
		caps.IOPriority = capFromHandshake(hs.IOPrioState, "idle (class 3)", ioprioLabel(hs.IOPrio), "ioprio_set 被拒绝或内核不支持")
	} else {
		caps.Priority = CapabilityItem{Requested: "normal", Observed: "默认优先级", State: CapStateOff, Reason: "管理员选择 normal，不主动降权"}
		caps.Nice = CapabilityItem{Requested: "off", Observed: fmt.Sprintf("%d", hs.Nice), State: CapStateOff}
		caps.IOPriority = CapabilityItem{Requested: "off", Observed: "unchanged", State: CapStateOff}
	}
	if hs.Cgroup != "" {
		caps.Cgroup = CapabilityItem{Requested: "delegated cgroup v2 leaf", Observed: fmt.Sprintf("cpu.weight=%s io.weight=%s", hs.CPUWeight, hs.IOWeight), State: CapStateApplied}
	} else if strings.TrimSpace(os.Getenv("JAVSP_REPAIR_CGROUP_DIR")) != "" {
		caps.Cgroup = CapabilityItem{Requested: "delegated cgroup v2 leaf", Observed: "none", State: CapStateDenied, Reason: hs.Errors["cgroup"]}
	} else {
		caps.Cgroup = CapabilityItem{Requested: "off", Observed: "none", State: CapStateOff, Reason: "部署端未提供委派叶组；不改动容器级 cgroup"}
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
		caps.CPU = capOff("off", "默认不固定 CPU 封顶（依赖 nice 让出）")
	} else {
		state := CapStateUnverified
		if softActive {
			state = CapStateApplied
		}
		caps.CPU = CapabilityItem{Requested: fmt.Sprintf("%d%%", policy.CPUPercent), Observed: "proc CPU ticks/250ms", State: state, Reason: "软目标，按 /proc 采样短时 STOP/CONT；不是硬限"}
	}
	if policy.IOMiBS == 0 {
		caps.IO = capOff("off", "默认不固定 I/O 封顶（依赖 ionice idle 与系统空闲）")
	} else {
		state := CapStateUnverified
		if softActive {
			state = CapStateApplied
		}
		caps.IO = CapabilityItem{Requested: fmt.Sprintf("%d MiB/s", policy.IOMiBS), Observed: "proc rchar+wchar/250ms", State: state, Reason: "逻辑读写软目标，缓存/回写/网络存储不服从；不是物理盘硬限"}
	}
	caps.RSS = CapabilityItem{Requested: fmt.Sprintf("%d MiB", policy.RSSMiB), Observed: "monitor-only", State: CapStateUnverified, Reason: "仅采样监控，不是防 OOM 硬限"}
	switch {
	case lowRequested && hasHS && hs.NiceState == CapStateApplied && hs.IOPrioState == CapStateApplied:
		caps.Summary = "低优先级 · 全天可运行，系统忙时自动让出"
		if caps.AdaptiveYield.State == CapStateApplied {
			caps.Summary += "（PSI 让步已启用）"
		}
	case lowRequested && hasHS:
		caps.Summary = "低优先级部分降级：nice/ionice 未能全部生效，详见各项"
	default:
		caps.Summary = "低优先级 · 全天可运行"
	}
	if yielding {
		caps.WaitReason = "正为其他应用让出资源"
	}
	return caps
}

func capOrDefault(state, fallback string) string {
	if state == "" {
		return fallback
	}
	return state
}

func capFromHandshake(state, requested, observed, reason string) CapabilityItem {
	if state == "" {
		state = CapStateUnverified
	}
	item := CapabilityItem{Requested: requested, Observed: observed, State: state}
	if state != CapStateApplied {
		item.Reason = reason
	}
	return item
}

func (l *LinuxLauncher) Close() {
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
}
