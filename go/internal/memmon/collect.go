package memmon

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Collector reads the kernel statistics for one sample. Every path is
// configurable so the whole pipeline can be exercised with a fake /proc and
// /sys/fs/cgroup tree in unit tests on any platform.
type Collector struct {
	// CgroupRoot defaults to /sys/fs/cgroup.
	CgroupRoot string
	// ProcRoot defaults to /proc.
	ProcRoot string
	// SelfPID defaults to os.Getpid().
	SelfPID int
	// PlatformOS/PlatformArch default to runtime.GOOS/GOARCH.
	PlatformOS   string
	PlatformArch string
	// TopProcs bounds the recorded process list (default DefaultTopProcs).
	TopProcs int
	// InspectProcs bounds how many PIDs have /proc/<pid>/status read.
	InspectProcs int
	// Now defaults to time.Now.
	Now func() time.Time
	// ReadFile defaults to os.ReadFile. Tests can wrap it to assert that only
	// whitelisted paths (never cmdline/environ/media) are ever opened.
	ReadFile func(string) ([]byte, error)
}

// NewCollector returns a Collector with production defaults.
func NewCollector() *Collector {
	return &Collector{}
}

func (c *Collector) readFile() func(string) ([]byte, error) {
	if c.ReadFile != nil {
		return c.ReadFile
	}
	return os.ReadFile
}

func (c *Collector) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Collector) selfPID() int {
	if c.SelfPID > 0 {
		return c.SelfPID
	}
	return os.Getpid()
}

func (c *Collector) platform() (string, string) {
	goos, arch := runtime.GOOS, runtime.GOARCH
	if c.PlatformOS != "" {
		goos = c.PlatformOS
	}
	if c.PlatformArch != "" {
		arch = c.PlatformArch
	}
	return goos, arch
}

// readErrReason maps a read error to a short, path-free reason so no host
// filesystem path ever lands in the log.
func readErrReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, fs.ErrNotExist):
		return "文件不存在"
	case errors.Is(err, fs.ErrPermission):
		return "权限不足"
	default:
		return "读取失败"
	}
}

func appendNote(existing, note string) string {
	note = sanitizeText(note, maxErrorBytes)
	if note == "" {
		return existing
	}
	if existing == "" {
		return note
	}
	if strings.Contains(existing, note) {
		return existing
	}
	return sanitizeText(existing+"; "+note, maxErrorBytes)
}

// Collect builds one Sample. It never returns an error: unreachable kernel
// statistics degrade to an empty section with an explicit error reason.
func (c *Collector) Collect(seq uint64, interval time.Duration) Sample {
	goos, arch := c.platform()
	now := c.now().UTC()
	sample := Sample{
		TS:       now.Format("2006-01-02T15:04:05.000Z"),
		TSUnixMS: now.UnixNano() / int64(time.Millisecond),
		Seq:      seq,
		PID:      c.selfPID(),
		OS:       goos,
		Arch:     arch,
	}
	if interval > 0 {
		sample.IntervalS = interval.Seconds()
	}
	cgroup, base := c.collectCgroup(goos, arch)
	sample.Cgroup = cgroup
	sample.Processes = c.collectProcesses(goos, arch, base, cgroup.Available)
	sample.Go = collectGoStats()
	return sample
}

func (c *Collector) collectCgroup(goos, arch string) (Cgroup, string) {
	read := c.readFile()
	procRoot := c.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	cgroupRoot := c.CgroupRoot
	if cgroupRoot == "" {
		cgroupRoot = "/sys/fs/cgroup"
	}

	var selfText, mountText string
	if data, err := read(filepath.Join(procRoot, "self", "cgroup")); err == nil {
		selfText = string(data)
	}
	if data, err := read(filepath.Join(procRoot, "self", "mountinfo")); err == nil {
		mountText = string(data)
	}
	v2Rel, v2OK, v1Rel, v1OK := parseSelfCgroup(selfText)
	mount2Root, mount2Point, haveMount2 := parseMountinfoCgroup2(mountText)
	mount1Root, mount1Point, haveMount1 := parseMountinfoCgroup1Memory(mountText)

	permissionDenied := false

	// cgroup v2 first.
	for _, candidate := range cgroupV2Candidates(cgroupRoot, v2Rel, mount2Root, mount2Point, haveMount2, v2OK) {
		statData, err := read(filepath.Join(candidate, "memory.stat"))
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				permissionDenied = true
			}
			continue
		}
		kv := parseKVUint(string(statData))
		cgroup := Cgroup{
			Available: true,
			Version:   2,
			Path:      cgroupPathLabel(v2Rel),
			Stat:      cgroupStatV2(kv),
		}
		if statFieldCount(cgroup.Stat) == 0 {
			cgroup.Error = appendNote(cgroup.Error, "memory.stat 无可识别字段")
		}
		if data, err := read(filepath.Join(candidate, "memory.current")); err != nil {
			cgroup.Error = appendNote(cgroup.Error, "memory.current "+readErrReason(err))
		} else if value, ok := parseUint64(string(data)); ok {
			cgroup.Current = &value
		} else {
			cgroup.Error = appendNote(cgroup.Error, "memory.current 格式异常")
		}
		if data, err := read(filepath.Join(candidate, "memory.peak")); err == nil {
			if value, ok := parseUint64(string(data)); ok {
				cgroup.Peak = &value
			}
		}
		if data, err := read(filepath.Join(candidate, "memory.max")); err == nil {
			if value, ok := parseUint64(string(data)); ok {
				cgroup.Limit = &value
			}
		}
		if data, err := read(filepath.Join(candidate, "memory.events")); err == nil {
			cgroup.Events = parseCgroupEvents(string(data))
		}
		if data, err := read(filepath.Join(candidate, "memory.pressure")); err == nil {
			cgroup.PSI = parsePSI(string(data))
		}
		return cgroup, candidate
	}

	// cgroup v1 fallback.
	for _, candidate := range cgroupV1Candidates(cgroupRoot, v1Rel, mount1Root, mount1Point, haveMount1, v1OK) {
		statData, err := read(filepath.Join(candidate, "memory.stat"))
		if err != nil {
			if errors.Is(err, fs.ErrPermission) {
				permissionDenied = true
			}
			continue
		}
		kv := parseKVUint(string(statData))
		cgroup := Cgroup{
			Available: true,
			Version:   1,
			Path:      cgroupPathLabel(v1Rel),
			Stat:      cgroupStatV1(kv),
		}
		if statFieldCount(cgroup.Stat) == 0 {
			cgroup.Error = appendNote(cgroup.Error, "memory.stat 无可识别字段")
		}
		if data, err := read(filepath.Join(candidate, "memory.usage_in_bytes")); err != nil {
			cgroup.Error = appendNote(cgroup.Error, "memory.usage_in_bytes "+readErrReason(err))
		} else if value, ok := parseUint64(string(data)); ok {
			cgroup.Current = &value
		} else {
			cgroup.Error = appendNote(cgroup.Error, "memory.usage_in_bytes 格式异常")
		}
		if data, err := read(filepath.Join(candidate, "memory.max_usage_in_bytes")); err == nil {
			if value, ok := parseUint64(string(data)); ok {
				cgroup.Peak = &value
			}
		}
		if data, err := read(filepath.Join(candidate, "memory.limit_in_bytes")); err == nil {
			if value, ok := parseUint64(string(data)); ok && value < 1<<60 {
				// v1 reports an enormous sentinel for "unlimited".
				cgroup.Limit = &value
			}
		}
		if data, err := read(filepath.Join(candidate, "memory.pressure")); err == nil {
			cgroup.PSI = parsePSI(string(data))
		}
		return cgroup, candidate
	}

	// Unavailable: empty statistics plus an explicit reason.
	reason := "未找到可读的 cgroup v2/v1 memory 统计（容器未暴露 /sys/fs/cgroup 或未挂载 memory 控制器）"
	if goos != "linux" {
		reason = "cgroup 内存统计仅支持 Linux（当前平台 " + goos + "/" + arch + "）"
	} else if permissionDenied {
		reason = "cgroup 内存统计不可读：权限不足（/sys/fs/cgroup）"
	}
	return Cgroup{Available: false, Version: 0, Error: sanitizeText(reason, maxErrorBytes)}, ""
}

func cgroupPathLabel(rel string) string {
	if rel == "" {
		return "/"
	}
	return sanitizeText(rel, maxCgroupPathLen)
}

func (c *Collector) collectProcesses(goos, arch, cgroupBase string, cgroupAvailable bool) Processes {
	topN := c.TopProcs
	if topN <= 0 {
		topN = DefaultTopProcs
	}
	inspectN := c.InspectProcs
	if inspectN <= 0 {
		inspectN = maxProcsInspect
	}
	read := c.readFile()
	procRoot := c.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}

	var pids []int
	source := "self"
	var note string
	if cgroupAvailable && cgroupBase != "" {
		data, err := read(filepath.Join(cgroupBase, "cgroup.procs"))
		if err != nil {
			note = appendNote(note, "cgroup.procs "+readErrReason(err))
		} else {
			pids = parseCgroupProcs(string(data))
			source = "cgroup.procs"
		}
	}
	if len(pids) == 0 {
		pids = []int{c.selfPID()}
	}

	result := Processes{Source: source, Listed: len(pids), Truncated: len(pids) > inspectN}
	if len(pids) > inspectN {
		pids = pids[:inspectN]
	}
	rows := make([]ProcSample, 0, len(pids))
	for _, pid := range pids {
		statusData, err := read(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
		if err != nil {
			if len(pids) == 1 {
				if goos != "linux" {
					note = appendNote(note, "过程统计仅支持 Linux（当前平台 "+goos+"/"+arch+"）")
				} else {
					note = appendNote(note, "status "+readErrReason(err))
				}
			}
			continue
		}
		row, ok := parseProcStatus(string(statusData))
		if !ok {
			continue
		}
		row.PID = pid
		if pssData, pssErr := read(filepath.Join(procRoot, strconv.Itoa(pid), "smaps_rollup")); pssErr == nil {
			pss, _, _ := parseSmapsRollup(string(pssData))
			if pss != nil {
				row.PSS = pss
			}
		}
		rows = append(rows, row)
	}
	result.Inspected = len(rows)
	sort.SliceStable(rows, func(i, j int) bool {
		left, right := uint64(0), uint64(0)
		if rows[i].RSS != nil {
			left = *rows[i].RSS
		}
		if rows[j].RSS != nil {
			right = *rows[j].RSS
		}
		if left != right {
			return left > right
		}
		return rows[i].PID < rows[j].PID
	})
	if len(rows) > topN {
		rows = rows[:topN]
	}
	if len(rows) > 0 {
		result.Top = rows
	} else if note == "" && goos != "linux" {
		note = appendNote(note, "过程统计仅支持 Linux（当前平台 "+goos+"/"+arch+"）")
	}
	result.Error = note
	return result
}

func collectGoStats() GoStats {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return GoStats{
		HeapAlloc:    stats.HeapAlloc,
		HeapSys:      stats.HeapSys,
		HeapInuse:    stats.HeapInuse,
		HeapIdle:     stats.HeapIdle,
		HeapReleased: stats.HeapReleased,
		StackInuse:   stats.StackInuse,
		Sys:          stats.Sys,
		NextGC:       stats.NextGC,
		NumGC:        stats.NumGC,
		Goroutines:   runtime.NumGoroutine(),
	}
}

// ProcessScan is one lightweight process snapshot used by burst scanning.
// It never carries cmdline/environ/media paths.
type ProcessScan struct {
	Source    string       `json:"source,omitempty"`
	Listed    int          `json:"listed,omitempty"`
	Inspected int          `json:"inspected,omitempty"`
	Error     string       `json:"error,omitempty"`
	Rows      []ProcSample `json:"rows,omitempty"`
}

// ScanProcesses reads the cgroup's current PIDs and their status/smaps_rollup
// numbers. It is called on the short burst cadence (default 1s) and bounded to
// limit PIDs; unreadable/exited processes are skipped silently.
func (c *Collector) ScanProcesses(limit int) ProcessScan {
	goos, arch := c.platform()
	if limit <= 0 {
		limit = maxProcsInspect
	}
	read := c.readFile()
	procRoot := c.ProcRoot
	if procRoot == "" {
		procRoot = "/proc"
	}
	result := ProcessScan{Source: "self"}
	var pids []int
	if goos == "linux" || c.CgroupRoot != "" {
		cg, base := c.collectCgroup(goos, arch)
		if cg.Available && base != "" {
			if data, err := read(filepath.Join(base, "cgroup.procs")); err == nil {
				pids = parseCgroupProcs(string(data))
				result.Source = "cgroup.procs"
			} else {
				result.Error = appendNote(result.Error, "cgroup.procs "+readErrReason(err))
			}
		}
	}
	if len(pids) == 0 {
		pids = []int{c.selfPID()}
	}
	result.Listed = len(pids)
	if len(pids) > limit {
		pids = pids[:limit]
	}
	rows := make([]ProcSample, 0, len(pids))
	for _, pid := range pids {
		statusData, err := read(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
		if err != nil {
			continue
		}
		row, ok := parseProcStatus(string(statusData))
		if !ok {
			continue
		}
		row.PID = pid
		if pssData, pssErr := read(filepath.Join(procRoot, strconv.Itoa(pid), "smaps_rollup")); pssErr == nil {
			pss, _, _ := parseSmapsRollup(string(pssData))
			if pss != nil {
				row.PSS = pss
			}
		}
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].PID < rows[j].PID })
	result.Inspected = len(rows)
	if len(rows) > 0 {
		result.Rows = rows
	} else if result.Error == "" && goos != "linux" && c.CgroupRoot == "" {
		result.Error = "过程统计仅支持 Linux（当前平台 " + goos + "/" + arch + "）"
	}
	return result
}
