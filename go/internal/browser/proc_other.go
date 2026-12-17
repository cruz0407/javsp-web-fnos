//go:build !linux

package browser

import (
	"sync"
	"time"

	"github.com/go-rod/rod/lib/launcher"
)

// Non-Linux fallback: the rod launcher owns the browser process (Windows sets
// CREATE_NEW_PROCESS_GROUP). Setpgid/Pdeathsig/subreaper are Linux-only; the
// Manager semantics stay identical so Windows dev hosts run the same tests.

// EnableSubreaper is a no-op on non-Linux.
func EnableSubreaper() error { return nil }

// ReaperStatus mirrors the Linux shape (always zero here).
type ReaperStatus struct {
	Subreaper     bool
	OrphansReaped int
	LastOrphanPID int
}

// ReaperStats is a no-op snapshot on non-Linux.
func ReaperStats() ReaperStatus { return ReaperStatus{} }

// browserProcess is the platform-neutral handle rodSession keeps.
type browserProcess interface {
	PID() int
	Kill()
	WaitExit(d time.Duration) bool
	Release()
}

type rodLauncherProc struct {
	l           *launcher.Launcher
	cleanupOnce sync.Once
	cleaned     chan struct{}
}

func (p *rodLauncherProc) PID() int { return p.l.PID() }
func (p *rodLauncherProc) Kill()    { p.l.Kill() }

func (p *rodLauncherProc) WaitExit(d time.Duration) bool {
	p.cleanupOnce.Do(func() {
		go func() {
			p.l.Cleanup() // waits for exit; removes the profile dir (Close also removes it)
			close(p.cleaned)
		}()
	})
	select {
	case <-p.cleaned:
		return true
	case <-time.After(d):
		return false
	}
}

func (p *rodLauncherProc) Release() {}

func startBrowserProcess(l *launcher.Launcher, bin string, timeout time.Duration) (browserProcess, string, error) {
	u, err := l.Launch()
	if err != nil {
		return nil, "", err
	}
	return &rodLauncherProc{l: l, cleaned: make(chan struct{})}, u, nil
}

// ProcInfo mirrors the Linux shape for cross-platform diagnostics code.
type ProcInfo struct {
	PID   int
	PPid  int
	PGid  int
	RSSMB float64
	State string
	Cmd   string
}

// ScanProcs is unsupported on non-Linux (no /proc).
func ScanProcs() []ProcInfo { return nil }

// BrowserProcs is unsupported on non-Linux.
func BrowserProcs() []ProcInfo { return nil }

// ProcsWithProfile is unsupported on non-Linux.
func ProcsWithProfile(profileDir string) []ProcInfo { return nil }

// ZombieProcs is unsupported on non-Linux (no POSIX zombie state).
func ZombieProcs() []ProcInfo { return nil }
