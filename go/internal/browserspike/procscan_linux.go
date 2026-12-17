//go:build linux || darwin

package browserspike

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type linuxProc struct {
	sample procSample
	cmd    string
}

// listProfileProcesses scans /proc for the browser process tree whose root
// cmdline contains the round's profile dir, reading VmRSS (kB) and state.
func listProfileProcesses(profileDir string) []procSample {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	all := map[int]linuxProc{}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		base := "/proc/" + entry.Name()
		exe, err := os.Readlink(filepath.Join(base, "exe"))
		if err != nil {
			continue
		}
		lower := strings.ToLower(exe)
		if !strings.Contains(lower, "chrom") && !strings.Contains(lower, "msedge") {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(base, "stat"))
		if err != nil {
			continue
		}
		state, ppid := parseProcStat(string(stat))
		cmdline, _ := os.ReadFile(filepath.Join(base, "cmdline"))
		memMB := 0.0
		if status, err := os.ReadFile(filepath.Join(base, "status")); err == nil {
			for _, line := range strings.Split(string(status), "\n") {
				if strings.HasPrefix(line, "VmRSS:") {
					fields := strings.Fields(line)
					if len(fields) >= 2 {
						if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
							memMB = kb / 1024
						}
					}
					break
				}
			}
		}
		all[pid] = linuxProc{
			sample: procSample{PID: pid, ParentID: ppid, MemMB: memMB, Zombie: state == 'Z'},
			cmd:    string(cmdline),
		}
	}
	roots := map[int]bool{}
	children := map[int][]int{}
	for pid, p := range all {
		children[p.sample.ParentID] = append(children[p.sample.ParentID], pid)
		if strings.Contains(p.cmd, profileDir) {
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

// parseProcStat returns state and ppid from /proc/<pid>/stat: the comm field
// may contain spaces/parens, so parsing starts after the last ')'.
func parseProcStat(stat string) (byte, int) {
	idx := strings.LastIndex(stat, ")")
	if idx < 0 || idx+2 >= len(stat) {
		return '?', 0
	}
	fields := strings.Fields(stat[idx+2:])
	if len(fields) < 2 {
		return '?', 0
	}
	state := byte('?')
	if len(fields[0]) > 0 {
		state = fields[0][0]
	}
	ppid, _ := strconv.Atoi(fields[1])
	return state, ppid
}

func inspectPIDs(pids []int) []PIDState {
	out := make([]PIDState, 0, len(pids))
	for _, pid := range pids {
		st := PIDState{PID: pid}
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		if err != nil {
			out = append(out, st)
			continue
		}
		state, _ := parseProcStat(string(stat))
		if state == 'Z' {
			st.Alive = true
			st.Zombie = true
		} else if state != 0 && state != '?' {
			st.Alive = true
			if status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status"); err == nil {
				for _, line := range strings.Split(string(status), "\n") {
					if strings.HasPrefix(line, "VmRSS:") {
						fields := strings.Fields(line)
						if len(fields) >= 2 {
							if kb, err := strconv.ParseFloat(fields[1], 64); err == nil {
								st.MemMB = kb / 1024
							}
						}
						break
					}
				}
			}
		}
		out = append(out, st)
	}
	return out
}

func killPID(pid int) error {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}
