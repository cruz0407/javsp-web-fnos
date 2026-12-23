package memmon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Sentinel errors for the manual sample trigger.
var (
	ErrDisabled     = errors.New("memory monitor disabled")
	ErrClosed       = errors.New("memory monitor closed")
	ErrInvalidScope = errors.New("invalid clear scope")
)

// Config controls the sampler. LoadConfig reads the environment; tests can
// construct Config directly with a short Interval.
type Config struct {
	DataDir   string
	Enabled   bool
	Interval  time.Duration
	Collector *Collector
	Writer    *Writer
	OpsWriter *Writer
	Now       func() time.Time
	Logf      func(format string, args ...any)

	DisableBurst        bool
	BurstThresholdBytes uint64
	BurstInterval       time.Duration
	BurstMaxDuration    time.Duration
	BurstStableSamples  int
	BurstScanInterval   time.Duration
}

// ParseEnabled interprets JAVSP_MEMORY_MONITOR: blank or anything not
// explicitly disabling keeps the sampler on (default enabled).
func ParseEnabled(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "0", "false", "off", "no", "disabled", "disable":
		return false
	default:
		return true
	}
}

// ParseInterval interprets JAVSP_MEMORY_MONITOR_INTERVAL as a Go duration
// ("45s", "2m") or plain seconds ("60"). Blank/invalid values fall back to
// DefaultInterval and values below MinInterval are clamped to MinInterval.
func ParseInterval(raw string) time.Duration {
	value := strings.TrimSpace(raw)
	if value == "" {
		return DefaultInterval
	}
	var duration time.Duration
	if parsed, err := time.ParseDuration(value); err == nil {
		duration = parsed
	} else if seconds, err := strconv.ParseFloat(value, 64); err == nil &&
		seconds > 0 && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) &&
		seconds <= float64(math.MaxInt64)/float64(time.Second) {
		duration = time.Duration(seconds * float64(time.Second))
	} else {
		return DefaultInterval
	}
	if duration <= 0 {
		return DefaultInterval
	}
	if duration < MinInterval {
		return MinInterval
	}
	return duration
}

// parseDurationClamped interprets a duration/seconds value with the given
// default, minimum and maximum. Blank/invalid input falls back to def.
func parseDurationClamped(raw string, def, min, max time.Duration) time.Duration {
	value := strings.TrimSpace(raw)
	if value == "" {
		return def
	}
	var duration time.Duration
	if parsed, err := time.ParseDuration(value); err == nil {
		duration = parsed
	} else if seconds, err := strconv.ParseFloat(value, 64); err == nil &&
		seconds > 0 && !math.IsNaN(seconds) && !math.IsInf(seconds, 0) &&
		seconds <= float64(math.MaxInt64)/float64(time.Second) {
		duration = time.Duration(seconds * float64(time.Second))
	} else {
		return def
	}
	if duration <= 0 {
		return def
	}
	if duration < min {
		duration = min
	}
	if max > 0 && duration > max {
		duration = max
	}
	return duration
}

// parseThresholdMiB interprets JAVSP_MEMORY_MONITOR_BURST_THRESHOLD_MB
// (default 50 MiB). Zero/negative/invalid values keep the default.
func parseThresholdMiB(raw string) uint64 {
	value := strings.TrimSpace(raw)
	if value == "" {
		return DefaultBurstThresholdBytes
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || parsed <= 0 || math.IsNaN(parsed) || math.IsInf(parsed, 0) {
		return DefaultBurstThresholdBytes
	}
	bytes := parsed * 1024 * 1024
	if bytes >= float64(math.MaxUint64) {
		return DefaultBurstThresholdBytes
	}
	return uint64(bytes)
}

func parsePositiveInt(raw string, def, max int) int {
	value := strings.TrimSpace(raw)
	if value == "" {
		return def
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return def
	}
	if max > 0 && parsed > max {
		return max
	}
	return parsed
}

// LoadConfig builds the production configuration from the environment:
// default enabled, interval 60s (minimum 10s), burst mode enabled with a
// 50 MiB file-growth trigger, 5s burst cadence, 120s cap and 3 stable samples.
func LoadConfig(dataDir string) Config {
	cfg := Config{
		DataDir:             dataDir,
		Enabled:             ParseEnabled(os.Getenv(EnvEnabled)),
		Interval:            ParseInterval(os.Getenv(EnvInterval)),
		DisableBurst:        !ParseEnabled(os.Getenv(EnvBurst)),
		BurstThresholdBytes: parseThresholdMiB(os.Getenv(EnvBurstThresholdMB)),
		BurstInterval:       parseDurationClamped(os.Getenv(EnvBurstInterval), DefaultBurstInterval, MinBurstInterval, MaxBurstInterval),
		BurstMaxDuration:    parseDurationClamped(os.Getenv(EnvBurstMaxDuration), DefaultBurstMaxDuration, MinBurstMaxDuration, MaxBurstMaxDuration),
		BurstStableSamples:  parsePositiveInt(os.Getenv(EnvBurstStable), DefaultBurstStableSamples, MaxBurstStableSamples),
		BurstScanInterval:   parseDurationClamped(os.Getenv(EnvBurstScan), DefaultBurstScanInterval, MinBurstScanInterval, MaxBurstScanInterval),
	}
	if cfg.BurstThresholdBytes == 0 {
		cfg.BurstThresholdBytes = DefaultBurstThresholdBytes
	}
	return cfg
}

// Monitor owns the in-process sampler. It samples asynchronously after Start,
// stops on Close, and exposes the latest snapshot plus the bounded on-disk
// history. It never triggers GC, clears caches, limits memory or changes
// business behaviour.
type Monitor struct {
	cfg       Config
	writer    *Writer
	collector *Collector
	now       func() time.Time
	logf      func(format string, args ...any)

	sampleMu sync.Mutex
	opMu     sync.Mutex
	ops      *Writer

	mu             sync.Mutex
	started        bool
	closed         bool
	cancel         context.CancelFunc
	done           chan struct{}
	closeOnce      sync.Once
	seq            uint64
	lastSample     []byte
	lastSampleAt   time.Time
	samplesWritten uint64
	lastWriteError string
	logWritable    *bool
	loggedError    string
	opWriteError   string
	opLoggedError  string

	lastFileBytes uint64
	haveLastFile  bool
	burst         *burstState
}

// New builds a Monitor. It does not start the sampler; call Start.
func New(cfg Config) *Monitor {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	if cfg.BurstThresholdBytes == 0 {
		cfg.BurstThresholdBytes = DefaultBurstThresholdBytes
	}
	if cfg.BurstInterval <= 0 {
		cfg.BurstInterval = DefaultBurstInterval
	}
	if cfg.BurstMaxDuration <= 0 {
		cfg.BurstMaxDuration = DefaultBurstMaxDuration
	}
	if cfg.BurstStableSamples <= 0 {
		cfg.BurstStableSamples = DefaultBurstStableSamples
	}
	if cfg.BurstScanInterval <= 0 {
		cfg.BurstScanInterval = DefaultBurstScanInterval
	}
	collector := cfg.Collector
	if collector == nil {
		collector = NewCollector()
	}
	writer := cfg.Writer
	if writer == nil {
		if cfg.DataDir == "" {
			writer = NewWriter(WriterConfig{Path: FileName})
		} else {
			writer = NewWriter(WriterConfig{Path: filepath.Join(cfg.DataDir, FileName)})
		}
	}
	ops := cfg.OpsWriter
	if ops == nil && cfg.DataDir != "" {
		ops = NewWriter(WriterConfig{Path: filepath.Join(cfg.DataDir, OpsFileName)})
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logf := cfg.Logf
	if logf == nil {
		logf = log.Printf
	}
	return &Monitor{cfg: cfg, writer: writer, ops: ops, collector: collector, now: nowFn, logf: logf}
}

// Enabled reports whether automatic sampling is enabled.
func (m *Monitor) Enabled() bool { return m != nil && m.cfg.Enabled }

// Interval returns the effective sampling interval.
func (m *Monitor) Interval() time.Duration { return m.cfg.Interval }

// Start launches the background sampler. It returns immediately (sampling is
// asynchronous and never blocks startup). Calling Start twice or after Close
// is a no-op; a disabled monitor starts nothing.
func (m *Monitor) Start(ctx context.Context) {
	if m == nil || !m.cfg.Enabled {
		return
	}
	m.mu.Lock()
	if m.started || m.closed {
		m.mu.Unlock()
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	child, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	m.started = true
	m.cancel = cancel
	m.done = done
	m.mu.Unlock()
	go func() {
		defer close(done)
		m.loop(child)
	}()
}

// burstState tracks one bounded denser-sampling window.
type shortProcState struct {
	pid      int
	comm     string
	peakRSS  uint64
	peakPSS  uint64
	firstMS  int64
	lastMS   int64
	scans    int
	lastScan int
	ended    bool
}

type burstState struct {
	started      time.Time
	startedMS    int64
	triggerFile  uint64
	threshold    uint64
	interval     time.Duration
	maxDuration  time.Duration
	stableNeeded int
	stable       int
	samples      int
	lastFile     uint64
	procs        map[int]*shortProcState
	scanSeq      int
	scanInterval time.Duration
}

func (m *Monitor) loop(ctx context.Context) {
	// Take one sample right away so a fresh process has a startup baseline,
	// then follow the configured interval. During a burst the sample timer and
	// a lightweight process scanner run at the burst cadence; both stop when
	// the burst ends or the context is cancelled.
	m.sample()
	timer := time.NewTimer(m.cfg.Interval)
	defer timer.Stop()
	var scanTicker *time.Ticker
	var scanC <-chan time.Time
	stopScan := func() {
		if scanTicker != nil {
			scanTicker.Stop()
			scanTicker = nil
			scanC = nil
		}
	}
	defer stopScan()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			m.sample()
			if m.burstActive() {
				if scanTicker == nil {
					scanTicker = time.NewTicker(m.cfg.BurstScanInterval)
					scanC = scanTicker.C
				}
			} else {
				stopScan()
			}
			next := m.cfg.Interval
			if m.burstActive() {
				next = m.cfg.BurstInterval
			}
			timer.Reset(next)
		case <-scanC:
			m.scanShortProcesses()
		}
	}
}

func (m *Monitor) burstActive() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.burst != nil
}

// scanShortProcesses samples the cgroup's process list at the burst cadence
// and accumulates bounded first/last/peak observations. It degrades silently
// when /proc or cgroup.procs is unreadable.
func (m *Monitor) scanShortProcesses() {
	m.mu.Lock()
	if m.burst == nil || m.closed {
		m.mu.Unlock()
		return
	}
	collector := m.collector
	m.mu.Unlock()
	if collector == nil {
		return
	}
	scan := collector.ScanProcesses(maxTrackedProcs)
	nowMS := m.now().UTC().UnixNano() / int64(time.Millisecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.burst == nil {
		return
	}
	state := m.burst
	state.scanSeq++
	for _, row := range scan.Rows {
		proc := state.procs[row.PID]
		if proc == nil {
			if len(state.procs) >= maxTrackedProcs {
				continue
			}
			proc = &shortProcState{pid: row.PID, firstMS: nowMS}
			state.procs[row.PID] = proc
		}
		if row.Comm != "" {
			proc.comm = sanitizeComm(row.Comm)
		}
		if row.RSS != nil && *row.RSS > proc.peakRSS {
			proc.peakRSS = *row.RSS
		}
		if row.PSS != nil && *row.PSS > proc.peakPSS {
			proc.peakPSS = *row.PSS
		}
		proc.lastMS = nowMS
		proc.scans++
		proc.lastScan = state.scanSeq
		proc.ended = false
	}
	for _, proc := range state.procs {
		if proc.lastScan != state.scanSeq {
			proc.ended = true
		}
	}
}

func (m *Monitor) shortProcSnapshotLocked(state *burstState) []ShortProcSample {
	if state == nil || len(state.procs) == 0 {
		return nil
	}
	items := make([]ShortProcSample, 0, len(state.procs))
	for _, proc := range state.procs {
		item := ShortProcSample{
			PID: proc.pid, Comm: proc.comm,
			FirstSeenMS: proc.firstMS, LastSeenMS: proc.lastMS,
			Scans: proc.scans, Ended: proc.ended,
		}
		if proc.lastMS >= proc.firstMS {
			item.DurationMS = proc.lastMS - proc.firstMS
		}
		if proc.peakRSS > 0 {
			value := proc.peakRSS
			item.PeakRSS = &value
		}
		if proc.peakPSS > 0 {
			value := proc.peakPSS
			item.PeakPSS = &value
		}
		items = append(items, item)
	}
	sort.SliceStable(items, func(i, j int) bool {
		left, right := uint64(0), uint64(0)
		if items[i].PeakRSS != nil {
			left = *items[i].PeakRSS
		}
		if items[j].PeakRSS != nil {
			right = *items[j].PeakRSS
		}
		if left != right {
			return left > right
		}
		return items[i].PID < items[j].PID
	})
	if len(items) > DefaultShortProcs {
		items = items[:DefaultShortProcs]
	}
	return items
}

// updateBurst decides whether this sample starts, continues or ends a burst.
// It mutates sample.Burst/ShortLived and returns operation events to record
// after the sample is written.
func (m *Monitor) updateBurst(sample *Sample) ([]struct {
	kind   string
	fields map[string]any
}, []ShortProcSample) {
	var events []struct {
		kind   string
		fields map[string]any
	}
	var current *uint64
	if sample.Cgroup.Available && sample.Cgroup.Stat.File != nil {
		current = sample.Cgroup.Stat.File
	}
	now := m.now().UTC()
	nowMS := now.UnixNano() / int64(time.Millisecond)
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.burst == nil {
		if current != nil && m.haveLastFile && *current > m.lastFileBytes &&
			!m.cfg.DisableBurst && *current-m.lastFileBytes >= m.cfg.BurstThresholdBytes {
			delta := int64(*current - m.lastFileBytes)
			m.burst = &burstState{
				started: now, startedMS: nowMS, triggerFile: *current,
				threshold: m.cfg.BurstThresholdBytes, interval: m.cfg.BurstInterval,
				maxDuration: m.cfg.BurstMaxDuration, stableNeeded: m.cfg.BurstStableSamples,
				samples: 1, lastFile: *current, procs: map[int]*shortProcState{},
				scanInterval: m.cfg.BurstScanInterval,
			}
			m.lastFileBytes = *current
			m.haveLastFile = true
			sample.Burst = &BurstInfo{
				Phase: "trigger", TriggerFileBytes: *current, DeltaBytes: delta,
				ThresholdBytes: m.cfg.BurstThresholdBytes, Samples: 1,
				MaxDurationS:   m.cfg.BurstMaxDuration.Seconds(),
				ScanIntervalMS: m.cfg.BurstScanInterval.Milliseconds(),
			}
			events = append(events, struct {
				kind   string
				fields map[string]any
			}{kind: "mem_burst_start", fields: map[string]any{
				"mode": "burst", "trigger": "file_growth", "delta_bytes": delta,
				"threshold_bytes": m.cfg.BurstThresholdBytes, "file_bytes": *current,
				"samples": 1, "burst_ms": m.cfg.BurstInterval.Milliseconds(),
			}})
			return events, nil
		}
		if current != nil {
			m.lastFileBytes = *current
			m.haveLastFile = true
		}
		return events, nil
	}
	state := m.burst
	state.samples++
	delta := int64(0)
	if current != nil {
		delta = int64(*current) - int64(state.lastFile)
		state.lastFile = *current
		m.lastFileBytes = *current
		m.haveLastFile = true
	}
	stableWindow := int64(state.threshold / 5)
	if stableWindow < 1 {
		stableWindow = 1
	}
	if delta <= stableWindow {
		state.stable++
	} else {
		state.stable = 0
	}
	elapsed := now.Sub(state.started)
	if elapsed < 0 {
		elapsed = 0
	}
	endReason := ""
	switch {
	case state.stable >= state.stableNeeded:
		endReason = "stable"
	case elapsed >= state.maxDuration:
		endReason = "max_duration"
	case state.samples >= maxBurstSamples:
		endReason = "max_samples"
	}
	shortList := m.shortProcSnapshotLocked(state)
	info := &BurstInfo{
		Phase: "active", TriggerFileBytes: state.triggerFile,
		ThresholdBytes: state.threshold, LastDeltaBytes: delta,
		DurationMS: elapsed.Milliseconds(), Samples: state.samples,
		StableSamples: state.stable, ShortLivedCount: len(shortList),
		ScanIntervalMS:  m.cfg.BurstScanInterval.Milliseconds(),
		StableThreshold: stableWindow, MaxDurationS: m.cfg.BurstMaxDuration.Seconds(),
	}
	if endReason != "" {
		info.Phase = "ended"
		info.EndReason = endReason
		events = append(events, struct {
			kind   string
			fields map[string]any
		}{kind: "mem_burst_end", fields: map[string]any{
			"mode": "burst", "reason": endReason, "duration_ms": elapsed.Milliseconds(),
			"samples": state.samples, "last_delta_bytes": delta,
			"file_bytes": state.lastFile, "short_lived_count": len(shortList),
			"short_lived": shortProcFields(shortList),
		}})
		m.burst = nil
	}
	sample.Burst = info
	sample.ShortLived = shortList
	return events, shortList
}

func shortProcFields(items []ShortProcSample) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if len(out) >= 8 {
			break
		}
		entry := map[string]any{
			"pid": item.PID, "comm": item.Comm,
			"first_seen_ms": item.FirstSeenMS, "last_seen_ms": item.LastSeenMS,
			"duration_ms": item.DurationMS, "scans": item.Scans,
		}
		if item.PeakRSS != nil {
			entry["peak_rss"] = *item.PeakRSS
		}
		if item.PeakPSS != nil {
			entry["peak_pss"] = *item.PeakPSS
		}
		if item.Ended {
			entry["ended"] = true
		}
		out = append(out, entry)
	}
	return out
}

// Close cancels the sampler and waits for the background goroutine to exit.
// It is safe to call concurrently and repeatedly.
func (m *Monitor) Close() {
	if m == nil {
		return
	}
	m.closeOnce.Do(func() {
		m.mu.Lock()
		m.closed = true
		cancel := m.cancel
		done := m.done
		m.cancel = nil
		m.mu.Unlock()
		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
	})
}

func (m *Monitor) sample() {
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	m.sampleLocked()
}

// sampleLocked collects, serialises and appends one sample. The caller holds
// sampleMu.
func (m *Monitor) sampleLocked() {
	m.mu.Lock()
	m.seq++
	seq := m.seq
	m.mu.Unlock()
	sample := m.collector.Collect(seq, m.cfg.Interval)
	burstEvents, _ := m.updateBurst(&sample)
	raw, trimErr := trimSampleLine(sample, m.writer.MaxLineBytes())
	sampledAt := m.now().UTC()
	if trimErr != nil {
		m.record(nil, sampledAt, fmt.Errorf("样本序列化失败：%s", trimErr.Error()))
		for _, event := range burstEvents {
			m.RecordOperation(event.kind, event.fields)
		}
		return
	}
	if writeErr := m.writer.Append(raw); writeErr != nil {
		m.record(raw, sampledAt, fmt.Errorf("日志写入失败：%s", m.redact(writeErr.Error())))
		for _, event := range burstEvents {
			m.RecordOperation(event.kind, event.fields)
		}
		return
	}
	m.record(raw, sampledAt, nil)
	for _, event := range burstEvents {
		m.RecordOperation(event.kind, event.fields)
	}
}

func (m *Monitor) record(sample []byte, at time.Time, writeErr error) {
	m.mu.Lock()
	if len(sample) > 0 {
		m.lastSample = append(m.lastSample[:0], sample...)
		m.lastSampleAt = at
	}
	var errorText string
	if writeErr != nil {
		errorText = sanitizeText(writeErr.Error(), maxErrorBytes)
		m.lastWriteError = errorText
		writable := false
		m.logWritable = &writable
	} else {
		m.samplesWritten++
		m.lastWriteError = ""
		writable := true
		m.logWritable = &writable
	}
	shouldLog := errorText != "" && errorText != m.loggedError
	if errorText == "" {
		m.loggedError = ""
	} else {
		m.loggedError = errorText
	}
	m.mu.Unlock()
	if shouldLog {
		m.logf("javsp-go: 内存监控日志写入失败（不影响主服务）: %s", errorText)
	}
}

// redact replaces the configured data directory / log path in an error
// message so the admin API never exposes absolute host paths.
func (m *Monitor) redact(message string) string {
	// Replace paths before truncating: a long error message can otherwise be
	// cut in the middle of the path and defeat the replacement.
	text := sanitizeText(message, 4096)
	type replacement struct{ old, new string }
	var replacements []replacement
	add := func(old, new string) {
		if old == "" || old == "." {
			return
		}
		replacements = append(replacements, replacement{old: old, new: new})
		slashed := filepath.ToSlash(old)
		if slashed != old {
			replacements = append(replacements, replacement{old: slashed, new: new})
		}
	}
	if m.writer != nil && m.writer.Path() != "" {
		full := m.writer.Path()
		add(full, m.writer.FileName())
		add(filepath.Dir(full), "<data-dir>")
	}
	add(m.cfg.DataDir, "<data-dir>")
	// MkdirAll can report the parent directory in its error (Windows reports
	// the blocked parent even when the missing leaf is the data dir), so the
	// parent is redacted as well when it is not a filesystem root.
	parent := filepath.Dir(m.cfg.DataDir)
	if parent != "" && parent != "." && len(parent) > len(filepath.VolumeName(parent))+1 {
		add(parent, "<data-dir>")
	}
	// Longest first so a full path is replaced before its directory prefix.
	sort.SliceStable(replacements, func(i, j int) bool {
		return len(replacements[i].old) > len(replacements[j].old)
	})
	for _, item := range replacements {
		text = strings.ReplaceAll(text, item.old, item.new)
	}
	return sanitizeText(text, maxErrorBytes)
}

// trimSampleLine serialises a sample and, when it exceeds max bytes, drops
// the process list / optional error text until it fits. The result is always a
// complete JSON object no larger than max and always marks Truncated.
func trimSampleLine(sample Sample, max int) ([]byte, error) {
	if max <= 0 {
		max = MaxLineBytes
	}
	raw, err := json.Marshal(sample)
	if err != nil {
		return nil, err
	}
	if len(raw) <= max {
		return raw, nil
	}
	trimmed := sample
	trimmed.Truncated = true
	for count := len(trimmed.Processes.Top) - 1; count >= 0; count-- {
		candidate := trimmed
		candidate.Processes.Top = trimmed.Processes.Top[:count]
		raw, err = json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if len(raw) <= max {
			return raw, nil
		}
	}
	// Burst samples can carry transient process observations; trim those next.
	for count := len(trimmed.ShortLived) - 1; count >= 0; count-- {
		candidate := trimmed
		candidate.ShortLived = trimmed.ShortLived[:count]
		raw, err = json.Marshal(candidate)
		if err != nil {
			return nil, err
		}
		if len(raw) <= max {
			return raw, nil
		}
	}
	// Still too large: drop the optional free-text fields, then the process
	// section entirely.
	candidate := trimmed
	candidate.ShortLived = nil
	candidate.Cgroup.Error = ""
	candidate.Cgroup.Path = ""
	candidate.Processes = Processes{}
	raw, err = json.Marshal(candidate)
	if err != nil {
		return nil, err
	}
	if len(raw) <= max {
		return raw, nil
	}
	// Last resort: keep only the identity/go fields needed to see a sample
	// happened at all.
	minimal := Sample{
		TS:        sample.TS,
		TSUnixMS:  sample.TSUnixMS,
		Seq:       sample.Seq,
		PID:       sample.PID,
		OS:        sample.OS,
		Arch:      sample.Arch,
		Truncated: true,
		Burst:     sample.Burst,
		Cgroup:    Cgroup{Available: sample.Cgroup.Available, Version: sample.Cgroup.Version, Error: "样本超出单行上限已截断"},
		Go:        sample.Go,
	}
	raw, err = json.Marshal(minimal)
	if err != nil {
		return nil, err
	}
	if len(raw) > max {
		return nil, fmt.Errorf("sample exceeds %d-byte line cap", max)
	}
	return raw, nil
}

// Status returns the current status payload (for GET /api/memory-monitor).
func (m *Monitor) Status() Status {
	if m == nil {
		return Status{ReadOnly: true, File: FileName, OpsFile: OpsFileName, LastSample: json.RawMessage("null")}
	}
	m.mu.Lock()
	opsFile := OpsFileName
	if m.ops != nil {
		opsFile = m.ops.FileName()
	}
	status := Status{
		Enabled:         m.cfg.Enabled,
		ReadOnly:        true,
		IntervalSeconds: m.cfg.Interval.Seconds(),
		MinIntervalSecs: MinInterval.Seconds(),
		File:            m.writer.FileName(),
		MaxFileBytes:    m.writer.MaxFileBytes(),
		MaxBackups:      m.writer.MaxBackups(),
		MaxTotalBytes:   m.writer.MaxTotalBytes(),
		MaxLineBytes:    m.writer.MaxLineBytes(),
		SamplesWritten:  m.samplesWritten,
		LastWriteError:  m.lastWriteError,
		OpsFile:         opsFile,
		BurstConfig: BurstConfigStatus{
			Enabled:             !m.cfg.DisableBurst,
			ThresholdBytes:      m.cfg.BurstThresholdBytes,
			IntervalSeconds:     m.cfg.BurstInterval.Seconds(),
			MaxDurationSeconds:  m.cfg.BurstMaxDuration.Seconds(),
			StableSamples:       m.cfg.BurstStableSamples,
			ScanIntervalSeconds: m.cfg.BurstScanInterval.Seconds(),
			ShortLivedLimit:     DefaultShortProcs,
		},
	}
	if m.logWritable != nil {
		writable := *m.logWritable
		status.LogWritable = &writable
	}
	if len(m.lastSample) > 0 {
		status.LastSample = append(json.RawMessage(nil), m.lastSample...)
	} else {
		status.LastSample = json.RawMessage("null")
	}
	if !m.lastSampleAt.IsZero() {
		status.LastSampleAt = m.lastSampleAt.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	m.mu.Unlock()
	status.History = m.writer.Stats()
	if m.ops != nil {
		status.OpsHistory = m.ops.Stats()
	}
	return status
}

// SampleNow takes one sample on demand (admin manual trigger) and returns the
// updated status. Disabled or closed monitors report a sentinel error instead
// of writing behind the operator's back.
func (m *Monitor) SampleNow() (Status, error) {
	if m == nil {
		return Status{}, ErrClosed
	}
	m.mu.Lock()
	disabled := !m.cfg.Enabled
	closed := m.closed
	m.mu.Unlock()
	if disabled {
		return Status{}, ErrDisabled
	}
	if closed {
		return Status{}, ErrClosed
	}
	m.sampleMu.Lock()
	m.sampleLocked()
	m.sampleMu.Unlock()
	return m.Status(), nil
}

// RecentHistory returns the recent JSON objects (up to limit) and metadata.
func (m *Monitor) RecentHistory(limit int) HistoryResponse {
	response := HistoryResponse{
		Limit:          limit,
		File:           m.writer.FileName(),
		MaxLines:       MaxHistoryLines,
		MaxExportBytes: MaxExportBytes,
		Lines:          []json.RawMessage{},
	}
	lines, truncated, err := m.writer.RecentLines(limit)
	if err != nil {
		response.ReadError = sanitizeText(err.Error(), maxErrorBytes)
	}
	response.Truncated = truncated
	for _, line := range lines {
		if !json.Valid([]byte(line)) {
			response.SkippedInvalid++
			continue
		}
		response.Lines = append(response.Lines, json.RawMessage(line))
	}
	response.Count = len(response.Lines)
	return response
}

// ExportHistory returns bounded chronological JSONL bytes for the export
// endpoint.
func (m *Monitor) ExportHistory(limit, maxBytes int) ([]byte, int, bool, string) {
	lines := limit
	if lines <= 0 {
		lines = MaxExportLines
	}
	body, count, truncated, err := m.writer.Export(lines, maxBytes)
	readErr := ""
	if err != nil {
		readErr = sanitizeText(err.Error(), maxErrorBytes)
	}
	return body, count, truncated, readErr
}

// RecordOperation appends one bounded structured operation event to the
// independent operation log. It is safe for concurrent use, never blocks
// business code on failures and never stores paths/titles/credentials.
func (m *Monitor) RecordOperation(kind string, fields map[string]any) {
	if m == nil || m.ops == nil {
		return
	}
	m.mu.Lock()
	enabled := m.cfg.Enabled && !m.closed
	m.mu.Unlock()
	if !enabled {
		return
	}
	raw := buildOpRecord(kind, fields, m.now())
	m.opMu.Lock()
	err := m.ops.Append(raw)
	m.opMu.Unlock()
	var errorText string
	if err != nil {
		errorText = m.redact(err.Error())
	}
	m.mu.Lock()
	shouldLog := errorText != "" && errorText != m.opLoggedError
	if errorText == "" {
		m.opLoggedError = ""
		m.opWriteError = ""
	} else {
		m.opLoggedError = errorText
		m.opWriteError = errorText
	}
	m.mu.Unlock()
	if shouldLog {
		m.logf("javsp-go: 内存操作日志写入失败（不影响主服务）: %s", errorText)
	}
}

func (m *Monitor) opsStats() HistoryStats {
	if m == nil || m.ops == nil {
		return HistoryStats{File: OpsFileName}
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.ops.Stats()
}

// RecentOperations returns the recent operation events (up to limit) and
// metadata using the same bounded history shape as RecentHistory.
func (m *Monitor) RecentOperations(limit int) HistoryResponse {
	response := HistoryResponse{
		Limit:          limit,
		File:           OpsFileName,
		MaxLines:       MaxHistoryLines,
		MaxExportBytes: MaxExportBytes,
		Lines:          []json.RawMessage{},
	}
	if m == nil || m.ops == nil {
		return response
	}
	response.File = m.ops.FileName()
	m.opMu.Lock()
	lines, truncated, err := m.ops.RecentLines(limit)
	m.opMu.Unlock()
	if err != nil {
		response.ReadError = sanitizeText(err.Error(), maxErrorBytes)
	}
	response.Truncated = truncated
	for _, line := range lines {
		if !json.Valid([]byte(line)) {
			response.SkippedInvalid++
			continue
		}
		response.Lines = append(response.Lines, json.RawMessage(line))
	}
	response.Count = len(response.Lines)
	return response
}

// ExportOperations returns bounded chronological JSONL bytes for the
// operation-log export endpoint.
func (m *Monitor) ExportOperations(limit, maxBytes int) ([]byte, int, bool, string) {
	if m == nil || m.ops == nil {
		return []byte{}, 0, false, ""
	}
	lines := limit
	if lines <= 0 {
		lines = MaxExportLines
	}
	m.opMu.Lock()
	body, count, truncated, err := m.ops.Export(lines, maxBytes)
	m.opMu.Unlock()
	readErr := ""
	if err != nil {
		readErr = sanitizeText(err.Error(), maxErrorBytes)
	}
	return body, count, truncated, readErr
}

// ClearLogs removes only the fixed memory-monitor log families for the
// requested scope ("all", "samples" or "operations"). In-memory latest status
// is kept so the admin page keeps showing the last snapshot; no database,
// media, task or configuration file is touched.
func (m *Monitor) ClearLogs(scope string) (ClearResult, error) {
	if m == nil {
		return ClearResult{}, ErrClosed
	}
	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "all"
	}
	switch scope {
	case "all", "samples", "operations":
	default:
		return ClearResult{}, ErrInvalidScope
	}
	result := ClearResult{Scope: scope, StatusKept: true, Details: []ClearScopeResult{}}
	m.sampleMu.Lock()
	defer m.sampleMu.Unlock()
	if scope == "all" || scope == "samples" {
		detail := ClearScopeResult{Scope: "samples"}
		if m.writer != nil {
			files, bytes, lines, err := m.writer.Clear()
			detail.RemovedFiles = files
			detail.RemovedBytes = bytes
			detail.RemovedLines = lines
			if err != nil {
				detail.Error = m.redact(err.Error())
			}
		}
		result.RemovedFiles += detail.RemovedFiles
		result.RemovedBytes += detail.RemovedBytes
		result.RemovedLines += detail.RemovedLines
		result.Details = append(result.Details, detail)
	}
	if scope == "all" || scope == "operations" {
		detail := ClearScopeResult{Scope: "operations"}
		if m.ops != nil {
			m.opMu.Lock()
			files, bytes, lines, err := m.ops.Clear()
			m.opMu.Unlock()
			detail.RemovedFiles = files
			detail.RemovedBytes = bytes
			detail.RemovedLines = lines
			if err != nil {
				detail.Error = m.redact(err.Error())
			}
		}
		result.RemovedFiles += detail.RemovedFiles
		result.RemovedBytes += detail.RemovedBytes
		result.RemovedLines += detail.RemovedLines
		result.Details = append(result.Details, detail)
	}
	result.History = m.writer.Stats()
	result.OpsHistory = m.opsStats()
	m.logf("javsp-go: 内存监控日志已清理 scope=%s files=%d bytes=%d lines=%d", result.Scope, result.RemovedFiles, result.RemovedBytes, result.RemovedLines)
	return result, nil
}
