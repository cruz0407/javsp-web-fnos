//go:build windows

package browserspike

import (
	"os/exec"
	"strconv"
	"strings"
)

type winProc struct {
	sample procSample
	cmd    string
}

// listProfileProcesses walks Win32_Process via CIM, finds roots whose command
// line contains the round's profile dir, and includes all descendant browser
// processes (renderer/gpu/network/crashpad) by ParentProcessId. Children do not
// repeat --user-data-dir in their argv, so tree walking is required for real
// memory/process counts.
func listProfileProcesses(profileDir string) []procSample {
	script := `$ErrorActionPreference='SilentlyContinue'; ` +
		`Get-CimInstance Win32_Process | Where-Object { ` +
		`($_.Name -ieq 'chrome.exe' -or $_.Name -ieq 'msedge.exe' -or $_.Name -ieq 'chromium.exe') } | ` +
		`ForEach-Object { "$($_.ProcessId)` + "`t" + `$($_.ParentProcessId)` + "`t" + `$($_.WorkingSetSize)` + "`t" + `$($_.CommandLine)" }`
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	all := map[int]winProc{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimRight(line, "\r")
		fields := strings.SplitN(line, "\t", 4)
		if len(fields) < 4 {
			continue
		}
		pid, err1 := strconv.Atoi(strings.TrimSpace(fields[0]))
		ppid, err2 := strconv.Atoi(strings.TrimSpace(fields[1]))
		ws, err3 := strconv.ParseFloat(strings.TrimSpace(fields[2]), 64)
		if err1 != nil || err2 != nil || err3 != nil {
			continue
		}
		all[pid] = winProc{
			sample: procSample{PID: pid, ParentID: ppid, MemMB: ws / (1024 * 1024)},
			cmd:    strings.TrimSpace(fields[3]),
		}
	}
	roots := map[int]bool{}
	children := map[int][]int{}
	for pid, p := range all {
		children[p.sample.ParentID] = append(children[p.sample.ParentID], pid)
		if profileDir != "" && strings.Contains(strings.ToLower(p.cmd), strings.ToLower(profileDir)) {
			roots[pid] = true
		}
	}
	keep := map[int]bool{}
	queue := make([]int, 0, len(roots))
	for pid := range roots {
		keep[pid] = true
		queue = append(queue, pid)
	}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, child := range children[pid] {
			if !keep[child] {
				keep[child] = true
				queue = append(queue, child)
			}
		}
	}
	var samples []procSample
	for pid := range keep {
		samples = append(samples, all[pid].sample)
	}
	return samples
}

func inspectPIDs(pids []int) []PIDState {
	out := make([]PIDState, 0, len(pids))
	if len(pids) == 0 {
		return out
	}
	var parts []string
	for _, pid := range pids {
		parts = append(parts, strconv.Itoa(pid))
	}
	script := `$ErrorActionPreference='SilentlyContinue'; ` +
		`Get-Process -Id @(` + strings.Join(parts, ",") + `) | ForEach-Object { "$($_.Id)` + "`t" + `$($_.WorkingSet64)" }`
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	raw, _ := cmd.Output()
	alive := map[int]float64{}
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) != 2 {
			continue
		}
		pid, err1 := strconv.Atoi(fields[0])
		ws, err2 := strconv.ParseFloat(fields[1], 64)
		if err1 == nil && err2 == nil {
			alive[pid] = ws / (1024 * 1024)
		}
	}
	for _, pid := range pids {
		st := PIDState{PID: pid}
		if mem, ok := alive[pid]; ok {
			st.Alive = true
			st.MemMB = mem
		}
		out = append(out, st)
	}
	return out
}

func killPID(pid int) error {
	cmd := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
	return cmd.Run()
}
