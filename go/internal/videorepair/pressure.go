package videorepair

import (
	"os"
	"strconv"
	"strings"
)

// PSIMetrics is one parsed PSI reading: the avg10 percentages (0–100) of the
// "some" and "full" lines of cpu.pressure / io.pressure.
//
// some = share of time at least one task was stalled on the resource.
// full = share of time every non-idle task was stalled on the resource. Older
// kernels have no "full" line for CPU; CPUFull then stays 0.
type PSIMetrics struct {
	CPUSome float64
	CPUFull float64
	IOSome  float64
	IOFull  float64
	Valid   bool
}

// readPSIFiles parses a cpu.pressure/io.pressure pair. Both files must be
// readable and carry a "some" line; otherwise the reading is invalid (the
// caller must then drop adaptive yielding instead of guessing).
func readPSIFiles(cpuPath, ioPath string) PSIMetrics {
	cpuSome, cpuFull, ok1 := readPSIFile(cpuPath)
	ioSome, ioFull, ok2 := readPSIFile(ioPath)
	if !ok1 || !ok2 {
		return PSIMetrics{}
	}
	return PSIMetrics{CPUSome: cpuSome, CPUFull: cpuFull, IOSome: ioSome, IOFull: ioFull, Valid: true}
}

func readPSIFile(path string) (some, full float64, ok bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, false
	}
	return parsePSIFile(string(raw))
}

// parsePSIFile extracts avg10 from the "some" and "full" lines of a PSI file.
func parsePSIFile(text string) (some, full float64, ok bool) {
	for _, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		value, hasAvg := avg10Value(fields[1:])
		if !hasAvg {
			continue
		}
		switch fields[0] {
		case "some":
			some, ok = value, true
		case "full":
			full = value
		}
	}
	return some, full, ok
}

func avg10Value(fields []string) (float64, bool) {
	for _, field := range fields {
		if !strings.HasPrefix(field, "avg10=") {
			continue
		}
		value, err := strconv.ParseFloat(strings.TrimPrefix(field, "avg10="), 64)
		if err != nil {
			return 0, false
		}
		return value, true
	}
	return 0, false
}

// sysCPUStat is the aggregate "cpu" line of /proc/stat in jiffies (USER_HZ,
// the same unit as /proc/<pid>/stat utime+stime and PSI-free CPU accounting).
type sysCPUStat struct {
	Total uint64
	Busy  uint64
}

// readSysCPUStat reads and parses the aggregate CPU line of a /proc/stat file.
func readSysCPUStat(path string) (sysCPUStat, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return sysCPUStat{}, false
	}
	return parseSysCPUStat(string(raw))
}

// parseSysCPUStat parses the aggregate "cpu " line. idle and iowait count as
// not-CPU-busy; guest/guest_nice are already included in user/nice and are not
// summed again.
func parseSysCPUStat(text string) (sysCPUStat, bool) {
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(line, "cpu ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 5 {
			return sysCPUStat{}, false
		}
		values := fields[1:]
		if len(values) > 8 {
			values = values[:8]
		}
		var total, idle uint64
		for i, field := range values {
			value, err := strconv.ParseUint(field, 10, 64)
			if err != nil {
				return sysCPUStat{}, false
			}
			total += value
			if i == 3 || i == 4 { // idle, iowait
				idle += value
			}
		}
		if total <= idle {
			return sysCPUStat{Total: total}, true
		}
		return sysCPUStat{Total: total, Busy: total - idle}, true
	}
	return sysCPUStat{}, false
}

// otherCPUUtilPct returns the share of total CPU capacity used by processes
// other than the repair tool over one window. prev/cur are consecutive
// /proc/stat snapshots; ownDelta is the tool's utime+stime delta over the same
// window and uses the same jiffies unit, so no clock-tick or core-count
// assumption is needed. It returns -1 when the window is unusable.
func otherCPUUtilPct(prev, cur sysCPUStat, ownDelta uint64) float64 {
	if cur.Total <= prev.Total {
		return -1
	}
	deltaTotal := cur.Total - prev.Total
	var deltaBusy uint64
	if cur.Busy > prev.Busy {
		deltaBusy = cur.Busy - prev.Busy
	}
	if ownDelta >= deltaBusy {
		return 0
	}
	return float64(deltaBusy-ownDelta) / float64(deltaTotal) * 100
}
