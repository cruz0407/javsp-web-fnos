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
	ErrDisabled = errors.New("memory monitor disabled")
	ErrClosed   = errors.New("memory monitor closed")
)

// Config controls the sampler. LoadConfig reads the environment; tests can
// construct Config directly with a short Interval.
type Config struct {
	DataDir   string
	Enabled   bool
	Interval  time.Duration
	Collector *Collector
	Writer    *Writer
	Now       func() time.Time
	Logf      func(format string, args ...any)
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

// LoadConfig builds the production configuration from the environment:
// default enabled, interval 60s (minimum 10s).
func LoadConfig(dataDir string) Config {
	return Config{
		DataDir:  dataDir,
		Enabled:  ParseEnabled(os.Getenv(EnvEnabled)),
		Interval: ParseInterval(os.Getenv(EnvInterval)),
	}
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
}

// New builds a Monitor. It does not start the sampler; call Start.
func New(cfg Config) *Monitor {
	if cfg.Interval <= 0 {
		cfg.Interval = DefaultInterval
	}
	collector := cfg.Collector
	if collector == nil {
		collector = NewCollector()
	}
	writer := cfg.Writer
	if writer == nil {
		writer = NewWriter(WriterConfig{Path: filepath.Join(cfg.DataDir, FileName)})
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	logf := cfg.Logf
	if logf == nil {
		logf = log.Printf
	}
	return &Monitor{cfg: cfg, writer: writer, collector: collector, now: nowFn, logf: logf}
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

func (m *Monitor) loop(ctx context.Context) {
	// Take one sample right away so a fresh process has a startup baseline,
	// then follow the configured interval.
	m.sample()
	ticker := time.NewTicker(m.cfg.Interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.sample()
		}
	}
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
	raw, trimErr := trimSampleLine(sample, m.writer.MaxLineBytes())
	sampledAt := m.now().UTC()
	if trimErr != nil {
		m.record(nil, sampledAt, fmt.Errorf("样本序列化失败：%s", trimErr.Error()))
		return
	}
	if writeErr := m.writer.Append(raw); writeErr != nil {
		m.record(raw, sampledAt, fmt.Errorf("日志写入失败：%s", m.redact(writeErr.Error())))
		return
	}
	m.record(raw, sampledAt, nil)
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
	// Still too large: drop the optional free-text fields, then the process
	// section entirely.
	candidate := trimmed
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
		return Status{ReadOnly: true, File: FileName, LastSample: json.RawMessage("null")}
	}
	m.mu.Lock()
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
