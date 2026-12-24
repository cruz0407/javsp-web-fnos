// Package memmon implements the in-process, read-only memory diagnostics
// sampler described in docs/reports/232-memory-monitor.md.
//
// Every sample reads only kernel statistics: cgroup v2/v1 memory files,
// /proc/<pid>/status and /proc/<pid>/smaps_rollup (aggregate numbers), and the
// Go runtime MemStats. It never reads command lines, environment variables or
// media paths, never forces GC and never changes business behaviour. Samples
// are appended as bounded JSONL lines to <dataDir>/memory-monitor.jsonl with
// size/count rotation; an admin-only API exposes the latest snapshot and the
// recent/exported history.
package memmon

import (
	"encoding/json"
	"time"
)

// FileName is the JSONL log file inside the configured data directory.
const FileName = "memory-monitor.jsonl"

// OpsFileName is the bounded structured operation-event log written next to
// the sample log. It shares the same size/count rotation caps.
const OpsFileName = "memory-monitor-ops.jsonl"

// Resource bounds. They keep the log and every single line strictly bounded
// even if a process name or error message is unexpectedly long.
const (
	DefaultInterval = 60 * time.Second
	MinInterval     = 10 * time.Second

	MaxFileBytes = 1 << 20 // 1 MiB per file (current + each backup)
	MaxBackups   = 3       // .1 .2 .3
	MaxLineBytes = 8 << 10 // 8 KiB per JSONL line
	// MaxTotalBytes is the hard storage ceiling for the log family:
	// current + MaxBackups rotated files, each capped at MaxFileBytes.
	MaxTotalBytes = MaxFileBytes * (MaxBackups + 1)

	DefaultHistoryLines = 100
	MaxHistoryLines     = 1000
	MaxExportLines      = 4000
	MaxExportBytes      = MaxTotalBytes

	DefaultTopProcs  = 8
	maxProcsInspect  = 64
	maxCommBytes     = 32
	maxErrorBytes    = 200
	maxCgroupPathLen = 120

	// Automatic burst sampling when adjacent samples show file growth.
	DefaultBurstThresholdBytes = 50 << 20 // 50 MiB
	DefaultBurstInterval       = 5 * time.Second
	MinBurstInterval           = time.Second
	MaxBurstInterval           = 10 * time.Second
	DefaultBurstMaxDuration    = 120 * time.Second
	MinBurstMaxDuration        = 10 * time.Second
	MaxBurstMaxDuration        = 10 * time.Minute
	DefaultBurstStableSamples  = 3
	MaxBurstStableSamples      = 20
	DefaultBurstScanInterval    = time.Second
	MinBurstScanInterval       = time.Second
	MaxBurstScanInterval       = 5 * time.Second
	DefaultShortProcs          = 12
	maxShortProcs              = 24
	maxTrackedProcs            = 128
	maxBurstSamples            = 64

	// Peak-driven burst: memory.peak is monotonic, so any threshold-sized
	// rise is a new high-water event even when the 60s file sample did not
	// grow by the file threshold. The cooldown keeps a fast sequence of new
	// highs from chaining bursts back to back.
	DefaultBurstPeakThresholdBytes = 16 << 20
	DefaultBurstCooldown           = 30 * time.Second
	MinBurstCooldown               = 5 * time.Second
	MaxBurstCooldown               = 10 * time.Minute
)

// Environment variables controlling the sampler and automatic burst mode.
const (
	EnvEnabled          = "JAVSP_MEMORY_MONITOR"
	EnvInterval         = "JAVSP_MEMORY_MONITOR_INTERVAL"
	EnvBurst            = "JAVSP_MEMORY_MONITOR_BURST"
	EnvBurstThresholdMB = "JAVSP_MEMORY_MONITOR_BURST_THRESHOLD_MB"
	EnvBurstInterval    = "JAVSP_MEMORY_MONITOR_BURST_INTERVAL"
	EnvBurstMaxDuration = "JAVSP_MEMORY_MONITOR_BURST_MAX_DURATION"
	EnvBurstStable              = "JAVSP_MEMORY_MONITOR_BURST_STABLE_SAMPLES"
	EnvBurstScan                = "JAVSP_MEMORY_MONITOR_BURST_SCAN_INTERVAL"
	EnvBurstPeakThresholdMB     = "JAVSP_MEMORY_MONITOR_BURST_PEAK_THRESHOLD_MB"
	EnvBurstCooldown            = "JAVSP_MEMORY_MONITOR_BURST_COOLDOWN"
)

// Sample is one JSONL line: a self-contained snapshot at a single instant.
// All sizes are bytes unless a field name is documented otherwise.
type Sample struct {
	TS        string    `json:"ts"`
	TSUnixMS  int64     `json:"ts_unix_ms"`
	Seq       uint64    `json:"seq"`
	PID       int       `json:"pid"`
	OS        string    `json:"os"`
	Arch      string    `json:"arch"`
	IntervalS float64   `json:"interval_s,omitempty"`
	Cgroup    Cgroup    `json:"cgroup"`
	Processes Processes `json:"processes"`
	Go        GoStats   `json:"go"`
	// Burst describes automatic denser sampling after a large file-cache
	// jump; ShortLived lists bounded transient process observations collected
	// during the burst window (comm/PID/peak only, never cmdline/paths).
	Burst      *BurstInfo        `json:"burst,omitempty"`
	ShortLived []ShortProcSample `json:"short_lived,omitempty"`
	Truncated  bool              `json:"truncated,omitempty"`
}

// BurstInfo marks one sample taken inside an automatic burst window.
type BurstInfo struct {
	Phase            string  `json:"phase"` // trigger | active | ended
	Trigger          string  `json:"trigger,omitempty"` // file_growth | peak_growth
	TriggerFileBytes uint64  `json:"trigger_file_bytes,omitempty"`
	DeltaBytes       int64   `json:"delta_bytes,omitempty"`
	ThresholdBytes   uint64  `json:"threshold_bytes,omitempty"`
	PeakBeforeBytes  uint64  `json:"peak_before_bytes,omitempty"`
	PeakAfterBytes   uint64  `json:"peak_after_bytes,omitempty"`
	PeakDeltaBytes   int64   `json:"peak_delta_bytes,omitempty"`
	PeakThreshold    uint64  `json:"peak_threshold_bytes,omitempty"`
	LastDeltaBytes   int64   `json:"last_delta_bytes,omitempty"`
	DurationMS       int64   `json:"duration_ms,omitempty"`
	Samples          int     `json:"samples,omitempty"`
	StableSamples    int     `json:"stable_samples,omitempty"`
	EndReason        string  `json:"end_reason,omitempty"`
	Merges           int     `json:"merges,omitempty"`
	ShortLivedCount  int     `json:"short_lived_count,omitempty"`
	ScanIntervalMS   int64   `json:"scan_interval_ms,omitempty"`
	StableThreshold  int64   `json:"stable_threshold_bytes,omitempty"`
	MaxDurationS     float64 `json:"max_duration_s,omitempty"`
}

// ShortProcSample aggregates one short-lived process observed during a burst.
// Only PID, comm and numeric memory/time fields are recorded.
type ShortProcSample struct {
	PID         int     `json:"pid"`
	Comm        string  `json:"comm,omitempty"`
	PeakRSS     *uint64 `json:"peak_rss,omitempty"`
	PeakPSS     *uint64 `json:"peak_pss,omitempty"`
	FirstSeenMS int64   `json:"first_seen_ms"`
	LastSeenMS  int64   `json:"last_seen_ms"`
	DurationMS  int64   `json:"duration_ms,omitempty"`
	Scans       int     `json:"scans,omitempty"`
	Ended       bool    `json:"ended,omitempty"`
}

// Cgroup holds the cgroup memory readings. Available=false with a non-empty
// Error is the honest degradation for non-Linux hosts, unmounted cgroup
// controllers or unreadable containers: every numeric field stays empty.
//
// Field semantics (cgroup v2 memory.stat):
//   - current: memory.current (total charged memory, includes page cache)
//   - file:    file (page cache + tmpfs/shmem; reclaimable, NOT a leak)
//   - anon:    anon (process anonymous memory)
//   - kernel:  kernel (kernel memory charged to the cgroup)
//   - shmem/sock/slab/page_tables/kernel_stack/active_*/inactive_*: verbatim
//
// file is page cache and must not be reported as a leak; RSS values of
// multiple processes double-count shared pages and are not physical usage.
type Cgroup struct {
	Available bool          `json:"available"`
	Version   int           `json:"version"`
	Path      string        `json:"path,omitempty"`
	Current   *uint64       `json:"current,omitempty"`
	Peak      *uint64       `json:"peak,omitempty"`
	Limit     *uint64       `json:"limit,omitempty"`
	Stat      CgroupStat    `json:"stat"`
	Events    *CgroupEvents `json:"events,omitempty"`
	PSI       *CgroupPSI    `json:"psi,omitempty"`
	Error     string        `json:"error,omitempty"`
}

// CgroupStat carries the whitelisted memory.stat counters (nil = absent or
// malformed in the kernel file; zero stays zero when present).
type CgroupStat struct {
	File              *uint64 `json:"file,omitempty"`
	Anon              *uint64 `json:"anon,omitempty"`
	Kernel            *uint64 `json:"kernel,omitempty"`
	Slab              *uint64 `json:"slab,omitempty"`
	SlabReclaimable   *uint64 `json:"slab_reclaimable,omitempty"`
	SlabUnreclaimable *uint64 `json:"slab_unreclaimable,omitempty"`
	Shmem             *uint64 `json:"shmem,omitempty"`
	ActiveFile        *uint64 `json:"active_file,omitempty"`
	InactiveFile      *uint64 `json:"inactive_file,omitempty"`
	ActiveAnon        *uint64 `json:"active_anon,omitempty"`
	InactiveAnon      *uint64 `json:"inactive_anon,omitempty"`
	Sock              *uint64 `json:"sock,omitempty"`
	PageTables        *uint64 `json:"page_tables,omitempty"`
	KernelStack       *uint64 `json:"kernel_stack,omitempty"`
	FileMapped        *uint64 `json:"file_mapped,omitempty"`
	FileDirty         *uint64 `json:"file_dirty,omitempty"`
	FileWriteback     *uint64 `json:"file_writeback,omitempty"`
	PGFAULT           *uint64 `json:"pgfault,omitempty"`
	PGMAJFAULT        *uint64 `json:"pgmajfault,omitempty"`
}

// CgroupEvents mirrors memory.events (v2).
type CgroupEvents struct {
	Low          uint64 `json:"low"`
	High         uint64 `json:"high"`
	Max          uint64 `json:"max"`
	OOM          uint64 `json:"oom"`
	OOMKill      uint64 `json:"oom_kill"`
	OOMGroupKill uint64 `json:"oom_group_kill,omitempty"`
}

// CgroupPSI mirrors memory.pressure (v2 PSI). Total is microseconds.
type CgroupPSI struct {
	Some *PSILine `json:"some,omitempty"`
	Full *PSILine `json:"full,omitempty"`
}

// PSILine is one "some"/"full" line of memory.pressure.
type PSILine struct {
	Avg10  float64 `json:"avg10"`
	Avg60  float64 `json:"avg60"`
	Avg300 float64 `json:"avg300"`
	Total  uint64  `json:"total"`
}

// Processes reports the cgroup's processes ranked by VmRSS (top N only).
// Only PID, comm and numeric fields are recorded; cmdline/environ/cwd are
// never read. RSS values overlap through shared pages and must not be summed
// as physical usage; PSS (when readable) apportions shared pages.
type Processes struct {
	Source    string       `json:"source,omitempty"`
	Listed    int          `json:"listed,omitempty"`
	Inspected int          `json:"inspected,omitempty"`
	Truncated bool         `json:"truncated,omitempty"`
	Error     string       `json:"error,omitempty"`
	Top       []ProcSample `json:"top,omitempty"`
}

// ProcSample is one process row. All byte fields are optional because a
// process can exit between reading cgroup.procs and /proc/<pid>/status.
type ProcSample struct {
	PID     int     `json:"pid"`
	Comm    string  `json:"comm,omitempty"`
	RSS     *uint64 `json:"rss,omitempty"`
	HWM     *uint64 `json:"hwm,omitempty"`
	PSS     *uint64 `json:"pss,omitempty"`
	RSSAnon *uint64 `json:"rss_anon,omitempty"`
	RSSFile *uint64 `json:"rss_file,omitempty"`
	Threads *uint64 `json:"threads,omitempty"`
}

// GoStats is the Go runtime view sampled at the same instant.
type GoStats struct {
	HeapAlloc    uint64 `json:"heap_alloc"`
	HeapSys      uint64 `json:"heap_sys"`
	HeapInuse    uint64 `json:"heap_inuse"`
	HeapIdle     uint64 `json:"heap_idle"`
	HeapReleased uint64 `json:"heap_released"`
	StackInuse   uint64 `json:"stack_inuse"`
	Sys          uint64 `json:"sys"`
	NextGC       uint64 `json:"next_gc,omitempty"`
	NumGC        uint32 `json:"num_gc"`
	Goroutines   int    `json:"goroutines"`
}

// HistoryStats describes the on-disk log family (no absolute paths).
type HistoryStats struct {
	File         string `json:"file"`
	FileExists   bool   `json:"file_exists"`
	CurrentBytes int64  `json:"current_bytes"`
	BackupFiles  int    `json:"backup_files"`
	TotalBytes   int64  `json:"total_bytes"`
}

// BurstConfigStatus exposes the effective automatic burst configuration.
type BurstConfigStatus struct {
	Enabled              bool    `json:"enabled"`
	ThresholdBytes       uint64  `json:"threshold_bytes"`
	PeakThresholdBytes   uint64  `json:"peak_threshold_bytes"`
	CooldownSeconds      float64 `json:"cooldown_seconds"`
	IntervalSeconds      float64 `json:"interval_seconds"`
	MaxDurationSeconds   float64 `json:"max_duration_seconds"`
	StableSamples        int     `json:"stable_samples"`
	ScanIntervalSeconds  float64 `json:"scan_interval_seconds"`
	ShortLivedLimit      int     `json:"short_lived_limit"`
}

// Status is the admin API body for GET /api/memory-monitor and the response of
// the manual sample trigger.
type Status struct {
	Enabled         bool              `json:"enabled"`
	ReadOnly        bool              `json:"read_only"`
	IntervalSeconds float64           `json:"interval_seconds"`
	MinIntervalSecs float64           `json:"min_interval_seconds"`
	File            string            `json:"file"`
	MaxFileBytes    int               `json:"max_file_bytes"`
	MaxBackups      int               `json:"max_backups"`
	MaxTotalBytes   int               `json:"max_total_bytes"`
	MaxLineBytes    int               `json:"max_line_bytes"`
	SamplesWritten  uint64            `json:"samples_written"`
	LastSampleAt    string            `json:"last_sample_at,omitempty"`
	LastWriteError  string            `json:"last_write_error,omitempty"`
	LogWritable     *bool             `json:"log_writable"`
	History         HistoryStats      `json:"history"`
	OpsFile         string            `json:"ops_file"`
	OpsHistory      HistoryStats      `json:"ops_history"`
	BurstConfig     BurstConfigStatus `json:"burst_config"`
	LastSample      json.RawMessage   `json:"last_sample"`
}

// ClearScopeResult reports what one clear scope removed. Only fixed monitor
// log files are ever touched.
type ClearScopeResult struct {
	Scope        string `json:"scope"`
	RemovedFiles int    `json:"removed_files"`
	RemovedBytes int64  `json:"removed_bytes"`
	RemovedLines int    `json:"removed_lines"`
	Error        string `json:"error,omitempty"`
}

// ClearResult is the admin API body for POST /api/memory-monitor/clear.
type ClearResult struct {
	Scope        string             `json:"scope"`
	RemovedFiles int                `json:"removed_files"`
	RemovedBytes int64              `json:"removed_bytes"`
	RemovedLines int                `json:"removed_lines"`
	Details      []ClearScopeResult `json:"details"`
	StatusKept   bool               `json:"status_kept"`
	History      HistoryStats       `json:"history"`
	OpsHistory   HistoryStats       `json:"ops_history"`
}

// HistoryResponse is the JSON body of GET /api/memory-monitor/history (the
// export=1 variant streams raw JSONL instead).
type HistoryResponse struct {
	Count          int               `json:"count"`
	Limit          int               `json:"limit"`
	Truncated      bool              `json:"truncated"`
	SkippedInvalid int               `json:"skipped_invalid,omitempty"`
	File           string            `json:"file"`
	MaxLines       int               `json:"max_lines"`
	MaxExportBytes int               `json:"max_export_bytes"`
	ReadError      string            `json:"read_error,omitempty"`
	Lines          []json.RawMessage `json:"lines"`
}
