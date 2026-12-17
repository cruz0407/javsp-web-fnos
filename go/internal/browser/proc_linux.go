//go:build linux

package browser

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/go-rod/rod/lib/launcher"
	"golang.org/x/sys/unix"
)

// Linux process governance (191 P3b-linux, study §6 "进程/僵尸/内存泄漏"):
//
//   - every Chromium launch runs in its own process group (Setpgid) with
//     Pdeathsig=SIGKILL, so a crashed/killed Go process can never leave a
//     headed browser owning :99;
//   - the creating OS thread is parked for the session lifetime so Pdeathsig
//     fires on *process* death, not on an incidental Go thread exit;
//   - this process becomes a child subreaper (PR_SET_CHILD_SUBREAPER) and a
//     background wait4 loop reaps orphaned Chromium/chromedriver descendants
//     that would otherwise accumulate as zombies under PID 1;
//   - Close waits for the graceful CDP Browser.close exit and then kills the
//     whole process group as a backstop (rodSession.Close).
//
// The reaper never steals children that an exec.Cmd is still waiting for:
// owned pids are registered before Start, and unowned zombies must persist
// across two polls before wait4 reaps them (a live cmd.Wait reaps within
// microseconds, so only true orphans are collected).

var (
	reaperOnce       sync.Once
	reaperStartErr   error
	reaperEnabled    bool
	reaperMu         sync.Mutex
	reaperOwned      = map[int]bool{}
	reaperFirstSeen  = map[int]time.Time{}
	reaperOrphans    int
	reaperLastOrphan int
)

// siginfoKill mirrors the kernel siginfo prefix on 64-bit Linux
// (si_signo/si_errno/si_code/__pad0/si_pid/si_uid). x/sys v0.28.0 exposes
// Siginfo as opaque bytes, so the waitid peek reads si_pid through this
// layout. Production/CI targets are linux/amd64 and linux/arm64; on 32-bit
// the subreaper stays disabled (EnableSubreaper) rather than misreading pids.
type siginfoKill struct {
	Signo int32
	Errno int32
	Code  int32
	Pad   int32
	Pid   int32
	Uid   uint32
	_     [104]byte
}

// Compile-time size parity with unix.Siginfo (128 bytes).
var _ [unsafe.Sizeof(unix.Siginfo{}) - unsafe.Sizeof(siginfoKill{})]byte

// EnableSubreaper marks this process as a child subreaper and starts the
// background orphan reaper. Idempotent; safe to call from any goroutine. The
// Go engine calls it on the first Chromium launch; a container entrypoint may
// call it earlier. On non-Linux it is a no-op.
func EnableSubreaper() error {
	reaperOnce.Do(func() {
		if strconv.IntSize != 64 {
			reaperStartErr = errors.New("child subreaper requires 64-bit linux")
			return
		}
		reaperStartErr = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
		if reaperStartErr != nil {
			return
		}
		reaperEnabled = true
		go reapLoop()
	})
	return reaperStartErr
}

// ReaperStatus reports subreaper state for tests/diagnostics.
type ReaperStatus struct {
	Subreaper     bool
	OrphansReaped int
	LastOrphanPID int
}

// ReaperStats snapshots the reaper counters.
func ReaperStats() ReaperStatus {
	reaperMu.Lock()
	defer reaperMu.Unlock()
	return ReaperStatus{Subreaper: reaperEnabled, OrphansReaped: reaperOrphans, LastOrphanPID: reaperLastOrphan}
}

func reaperRegister(pid int) {
	reaperMu.Lock()
	reaperOwned[pid] = true
	reaperMu.Unlock()
}

func reaperUnregister(pid int) {
	reaperMu.Lock()
	delete(reaperOwned, pid)
	delete(reaperFirstSeen, pid)
	reaperMu.Unlock()
}

// reapLoop collects orphaned descendants without racing live cmd.Wait calls.
// waitid(WNOWAIT) peeks at an exited child without reaping it; only pids that
// are not owned and stay zombie for >=300ms are wait4'd (a live cmd.Wait
// reaps within microseconds even under -race, so only true orphans are
// collected).
func reapLoop() {
	for {
		var info siginfoKill
		err := unix.Waitid(unix.P_ALL, 0, (*unix.Siginfo)(unsafe.Pointer(&info)), unix.WEXITED|unix.WNOWAIT|unix.WNOHANG, nil)
		if err != nil || info.Signo == 0 || info.Pid <= 0 {
			// ECHILD/EINTR, or WNOHANG success with no exited child
			// (siginfo zeroed): back off and retry.
			time.Sleep(100 * time.Millisecond)
			continue
		}
		pid := int(info.Pid)
		reaperMu.Lock()
		if reaperOwned[pid] {
			delete(reaperFirstSeen, pid)
			reaperMu.Unlock()
			time.Sleep(20 * time.Millisecond)
			continue
		}
		now := time.Now()
		seen, ok := reaperFirstSeen[pid]
		if !ok {
			reaperFirstSeen[pid] = now
			reaperMu.Unlock()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		if now.Sub(seen) < 300*time.Millisecond {
			reaperMu.Unlock()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		delete(reaperFirstSeen, pid)
		reaperMu.Unlock()
		var ws syscall.WaitStatus
		if wpid, err := syscall.Wait4(pid, &ws, syscall.WNOHANG, nil); err == nil && wpid == pid {
			reaperMu.Lock()
			reaperOrphans++
			reaperLastOrphan = pid
			reaperMu.Unlock()
		}
	}
}

// browserProcess is the platform-neutral handle rodSession keeps on the
// launched browser (Linux: own exec with pgid/pdeathsig; others: rod launcher).
type browserProcess interface {
	PID() int
	Kill()
	WaitExit(d time.Duration) bool
	Release()
}

// chromiumProc is a Chromium launched by this package inside its own process
// group. exited is closed after cmd.Wait returns; exitErr is written before.
type chromiumProc struct {
	pid        int
	cmd        *exec.Cmd
	exited     chan struct{}
	exitErr    error
	threadDone chan struct{}
	releaseOne sync.Once
}

func (p *chromiumProc) PID() int { return p.pid }

// Kill signals the whole process group (Setpgid made pgid == pid).
func (p *chromiumProc) Kill() {
	if p.pid > 0 {
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
	}
}

func (p *chromiumProc) WaitExit(d time.Duration) bool {
	select {
	case <-p.exited:
		return true
	case <-time.After(d):
		return false
	}
}

// Release unparks the launcher thread (its only job is keeping Pdeathsig
// semantics tied to process death). Idempotent.
func (p *chromiumProc) Release() {
	p.releaseOne.Do(func() { close(p.threadDone) })
}

// startProcessGroup launches bin in a fresh process group with
// Pdeathsig=SIGKILL. The creating thread stays parked until Release so the
// kernel's parent-death signal tracks the Go process, not a transient thread.
// env nil inherits the current environment.
func startProcessGroup(bin string, args []string, env []string) (*chromiumProc, error) {
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	p := &chromiumProc{cmd: cmd, exited: make(chan struct{}), threadDone: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		if err == nil {
			p.pid = cmd.Process.Pid
			reaperRegister(p.pid)
		}
		started <- err
		if err != nil {
			return
		}
		<-p.threadDone
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	go func() {
		err := cmd.Wait()
		reaperUnregister(p.pid)
		p.exitErr = err
		close(p.exited)
	}()
	return p, nil
}

// startBrowserProcess launches headed Chromium and returns its DevTools URL.
// Linux owns the exec (pgid/pdeathsig/reaper); the rod launcher is only used
// to format the sanitized argument list.
func startBrowserProcess(l *launcher.Launcher, bin string, timeout time.Duration) (browserProcess, string, error) {
	// Best-effort: a container without prctl still runs, just without the
	// orphan reaper (documented in REPORT).
	_ = EnableSubreaper()
	parser := launcher.NewURLParser()
	args := l.FormatArgs()
	cmd := exec.Command(bin, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Stdout = parser
	cmd.Stderr = parser
	p := &chromiumProc{cmd: cmd, exited: make(chan struct{}), threadDone: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		if err == nil {
			p.pid = cmd.Process.Pid
			reaperRegister(p.pid)
		}
		started <- err
		if err != nil {
			return
		}
		<-p.threadDone
	}()
	if err := <-started; err != nil {
		return nil, "", fmt.Errorf("chromium start: %w", err)
	}
	go func() {
		err := cmd.Wait()
		reaperUnregister(p.pid)
		p.exitErr = err
		close(p.exited)
	}()
	select {
	case u := <-parser.URL:
		// The parser yields http://host:port only; ResolveURL queries
		// /json/version for the real ws://.../devtools/browser/<uuid>
		// endpoint (rod Launch parity — without it the ws handshake hits
		// "/" and Chrome answers 404).
		ws, err := launcher.ResolveURL(u)
		if err != nil {
			p.Kill()
			p.WaitExit(5 * time.Second)
			p.Release()
			return nil, "", fmt.Errorf("chromium resolve DevTools URL: %w", err)
		}
		return p, ws, nil
	case <-p.exited:
		p.Release()
		return nil, "", fmt.Errorf("chromium exited before DevTools URL: %v", p.exitErr)
	case <-time.After(timeout):
		p.Kill()
		p.WaitExit(5 * time.Second)
		p.Release()
		return nil, "", fmt.Errorf("chromium DevTools URL not seen within %s", timeout)
	}
}

// ProcInfo is one /proc sample for diagnostics and leak tests.
type ProcInfo struct {
	PID   int
	PPid  int
	PGid  int
	RSSMB float64
	State string // R/S/D/Z/T...
	Cmd   string
}

// ScanProcs samples every readable /proc entry (cmdline, stat, VmRSS).
func ScanProcs() []ProcInfo {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make([]ProcInfo, 0, len(entries))
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		base := "/proc/" + entry.Name()
		stat, err := os.ReadFile(filepath.Join(base, "stat"))
		if err != nil {
			continue
		}
		info := ProcInfo{PID: pid, Cmd: readCmdline(base)}
		// stat fields after the (comm) parenthetical: state ppid pgrp ...
		if i := strings.LastIndexByte(string(stat), ')'); i >= 0 && i+2 < len(stat) {
			fields := strings.Fields(string(stat)[i+2:])
			if len(fields) >= 3 {
				info.State = fields[0]
				info.PPid, _ = strconv.Atoi(fields[1])
				info.PGid, _ = strconv.Atoi(fields[2])
			}
		}
		if status, err := os.ReadFile(filepath.Join(base, "status")); err == nil {
			for _, line := range strings.Split(string(status), "\n") {
				if strings.HasPrefix(line, "VmRSS:") {
					if kb, err := strconv.Atoi(strings.Fields(line)[1]); err == nil {
						info.RSSMB = float64(kb) / 1024.0
					}
					break
				}
			}
		}
		out = append(out, info)
	}
	return out
}

func readCmdline(base string) string {
	raw, err := os.ReadFile(filepath.Join(base, "cmdline"))
	if err != nil || len(raw) == 0 {
		return ""
	}
	return strings.Join(strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00"), " ")
}

// BrowserProcs returns live Chromium/chromedriver processes (any state).
func BrowserProcs() []ProcInfo {
	var out []ProcInfo
	for _, p := range ScanProcs() {
		cmd := strings.ToLower(p.Cmd)
		if cmd == "" {
			continue
		}
		if strings.Contains(cmd, "chrom") || strings.Contains(cmd, "msedge") {
			out = append(out, p)
		}
	}
	return out
}

// ProcsWithProfile returns browser processes whose cmdline carries the given
// --user-data-dir (the per-round attribution key). Zombies keep their cmdline
// until reaped, so this also sees unreaped browser zombies.
func ProcsWithProfile(profileDir string) []ProcInfo {
	if profileDir == "" {
		return nil
	}
	var out []ProcInfo
	for _, p := range ScanProcs() {
		if strings.Contains(p.Cmd, "--user-data-dir="+profileDir) {
			out = append(out, p)
		}
	}
	return out
}

// ZombieProcs returns every zombie on the host (state Z).
func ZombieProcs() []ProcInfo {
	var out []ProcInfo
	for _, p := range ScanProcs() {
		if p.State == "Z" {
			out = append(out, p)
		}
	}
	return out
}
