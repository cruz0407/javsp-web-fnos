package browserspike

import (
	"math"
	"os"
)

// procSample is one browser process observed for a round's profile dir.
type procSample struct {
	PID      int
	ParentID int
	MemMB    float64
	Zombie   bool
}

// PIDState is a post-close liveness probe for a process observed during a
// round (catches orphans/zombies that no longer carry the profile dir in their
// command line).
type PIDState struct {
	PID    int
	Alive  bool
	Zombie bool
	MemMB  float64
}

// ProfileProcesses returns every browser process (chrome/chromium/msedge)
// belonging to the browser tree rooted at a process whose command line carries
// the round's unique user-data-dir. Child renderer/gpu/network processes do NOT
// repeat --user-data-dir in their argv, so they are included by walking the
// parent-PID tree. That is what makes memory and leftover counting trustworthy:
// each round gets a fresh profile path.
func ProfileProcesses(profileDir string) []procSample {
	if profileDir == "" {
		return nil
	}
	samples := listProfileProcesses(profileDir)
	out := make([]procSample, 0, len(samples))
	for _, s := range samples {
		if s.PID == os.Getpid() {
			continue
		}
		out = append(out, s)
	}
	return out
}

// ProcessStats aggregates count + total RSS (MB) for a profile dir.
func ProcessStats(profileDir string) (count int, memMB float64) {
	samples := ProfileProcesses(profileDir)
	for _, s := range samples {
		memMB += s.MemMB
	}
	return len(samples), roundMB(memMB)
}

func roundMB(v float64) float64 {
	return math.Round(v*10) / 10
}

// KillProfileProcesses force-kills every browser process still bound to the
// profile dir (used only after leftovers were recorded, to keep the host
// clean between rounds). Returns the number of PIDs signalled.
func KillProfileProcesses(profileDir string) int {
	return KillPIDs(procPIDs(ProfileProcesses(profileDir)))
}

// KillPIDs force-kills explicit PIDs (best-effort) and returns how many were
// signalled.
func KillPIDs(pids []int) int {
	killed := 0
	seen := map[int]bool{}
	for _, pid := range pids {
		if pid <= 0 || pid == os.Getpid() || seen[pid] {
			continue
		}
		seen[pid] = true
		if err := killPID(pid); err == nil {
			killed++
		}
	}
	return killed
}

func procPIDs(samples []procSample) []int {
	out := make([]int, 0, len(samples))
	for _, s := range samples {
		out = append(out, s.PID)
	}
	return out
}

// InspectPIDs probes explicit PIDs for liveness/zombie state.
func InspectPIDs(pids []int) []PIDState {
	return inspectPIDs(pids)
}
