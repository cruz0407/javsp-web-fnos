package memmon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func fastCollector(t *testing.T) *Collector {
	t.Helper()
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1000\nanon 2000\nkernel 300\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "3300\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "501\n")
	writeTestFile(t, filepath.Join(procRoot, "501", "status"), "Name:\tjavsp-go\nVmRSS:\t2048 kB\n")
	return &Collector{
		CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 501,
		PlatformOS: "linux", PlatformArch: "amd64",
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", message)
}

func TestParseEnabledAndInterval(t *testing.T) {
	for _, raw := range []string{"", "1", "true", "on", "yes", "anything"} {
		if !ParseEnabled(raw) {
			t.Fatalf("ParseEnabled(%q) = false, want true (default on)", raw)
		}
	}
	for _, raw := range []string{"0", "false", "FALSE", " off ", "no", "disabled", "disable"} {
		if ParseEnabled(raw) {
			t.Fatalf("ParseEnabled(%q) = true, want false", raw)
		}
	}
	cases := []struct {
		raw  string
		want time.Duration
	}{
		{"", 60 * time.Second},
		{"60", 60 * time.Second},
		{"45s", 45 * time.Second},
		{"2m", 2 * time.Minute},
		{"5s", 10 * time.Second},   // clamped to MinInterval
		{"1s", 10 * time.Second},   // clamped to MinInterval
		{"10", 10 * time.Second},   // plain seconds at the minimum
		{"0", 60 * time.Second},    // invalid -> default
		{"-5", 60 * time.Second},   // invalid -> default
		{"abc", 60 * time.Second},  // invalid -> default
		{"10ms", 10 * time.Second}, // clamped to MinInterval
	}
	for _, item := range cases {
		if got := ParseInterval(item.raw); got != item.want {
			t.Fatalf("ParseInterval(%q) = %v, want %v", item.raw, got, item.want)
		}
	}
}

func TestLoadConfigReadsEnv(t *testing.T) {
	t.Setenv(EnvEnabled, "")
	t.Setenv(EnvInterval, "")
	cfg := LoadConfig("/tmp/data")
	if !cfg.Enabled || cfg.Interval != DefaultInterval || cfg.DataDir != "/tmp/data" {
		t.Fatalf("default config = %+v", cfg)
	}
	t.Setenv(EnvEnabled, "off")
	t.Setenv(EnvInterval, "5s")
	cfg = LoadConfig("/tmp/data")
	if cfg.Enabled || cfg.Interval != MinInterval {
		t.Fatalf("env config = %+v", cfg)
	}
	t.Setenv(EnvEnabled, "1")
	t.Setenv(EnvInterval, "45s")
	cfg = LoadConfig("/tmp/data")
	if !cfg.Enabled || cfg.Interval != 45*time.Second {
		t.Fatalf("env interval config = %+v", cfg)
	}
}

func TestStatusBeforeAnySample(t *testing.T) {
	monitor := New(Config{DataDir: t.TempDir(), Enabled: true, Collector: fastCollector(t)})
	status := monitor.Status()
	if !status.Enabled || !status.ReadOnly {
		t.Fatalf("status flags = %+v", status)
	}
	if status.IntervalSeconds != 60 || status.MinIntervalSecs != 10 {
		t.Fatalf("interval status = %+v", status)
	}
	if status.File != FileName || status.MaxFileBytes != MaxFileBytes || status.MaxBackups != MaxBackups || status.MaxLineBytes != MaxLineBytes || status.MaxTotalBytes != MaxTotalBytes {
		t.Fatalf("cap status = %+v", status)
	}
	if status.LogWritable != nil {
		t.Fatalf("log_writable before sampling = %v, want nil/unknown", *status.LogWritable)
	}
	if string(status.LastSample) != "null" || status.SamplesWritten != 0 || status.LastSampleAt != "" {
		t.Fatalf("pre-sample status = %+v", status)
	}
	if status.History.File != FileName || status.History.FileExists || status.History.TotalBytes != 0 {
		t.Fatalf("history status = %+v", status.History)
	}
	// Default interval when Config.Interval is zero.
	if monitor.Interval() != DefaultInterval {
		t.Fatalf("Interval() = %v, want %v", monitor.Interval(), DefaultInterval)
	}
}

func TestMonitorStartAsyncSamplesAndStopsOnClose(t *testing.T) {
	dir := t.TempDir()
	monitor := New(Config{
		DataDir: dir, Enabled: true, Interval: 15 * time.Millisecond,
		Collector: fastCollector(t), Logf: func(string, ...any) {},
	})
	start := time.Now()
	monitor.Start(context.Background())
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("Start blocked for %v; must be asynchronous", elapsed)
	}
	waitFor(t, 2*time.Second, func() bool { return monitor.Status().SamplesWritten >= 2 }, "at least two samples")
	lines, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil || len(lines) == 0 {
		t.Fatalf("log file missing/empty: %v", err)
	}
	for _, line := range strings.Split(strings.TrimRight(string(lines), "\n"), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("invalid JSONL line: %q", line)
		}
	}

	monitor.Close()
	writable := monitor.Status().LogWritable
	if writable == nil || !*writable {
		t.Fatalf("log_writable after successful write = %v", writable)
	}
	writtenAtClose := monitor.Status().SamplesWritten
	time.Sleep(80 * time.Millisecond)
	if got := monitor.Status().SamplesWritten; got != writtenAtClose {
		t.Fatalf("sampler kept running after Close: %d -> %d", writtenAtClose, got)
	}
	// Idempotent close.
	monitor.Close()
	monitor.Close()
}

func TestMonitorConcurrentClose(t *testing.T) {
	monitor := New(Config{
		DataDir: t.TempDir(), Enabled: true, Interval: 10 * time.Millisecond,
		Collector: fastCollector(t), Logf: func(string, ...any) {},
	})
	monitor.Start(context.Background())
	waitFor(t, 2*time.Second, func() bool { return monitor.Status().SamplesWritten >= 1 }, "first sample")

	var wg sync.WaitGroup
	done := make(chan struct{})
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			monitor.Close()
		}()
	}
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("concurrent Close deadlocked or hung")
	}
	if _, err := monitor.SampleNow(); !errors.Is(err, ErrClosed) {
		t.Fatalf("SampleNow after Close = %v, want ErrClosed", err)
	}
	// Start after Close must not restart the sampler.
	monitor.Start(context.Background())
	time.Sleep(40 * time.Millisecond)
	at := monitor.Status().SamplesWritten
	time.Sleep(50 * time.Millisecond)
	if monitor.Status().SamplesWritten != at {
		t.Fatal("Start after Close restarted the sampler")
	}
}

func TestMonitorCloseBeforeStartAndDoubleStart(t *testing.T) {
	monitor := New(Config{
		DataDir: t.TempDir(), Enabled: true, Interval: 10 * time.Millisecond,
		Collector: fastCollector(t), Logf: func(string, ...any) {},
	})
	monitor.Close()
	if _, err := monitor.SampleNow(); !errors.Is(err, ErrClosed) {
		t.Fatalf("SampleNow after Close-before-Start = %v", err)
	}

	second := New(Config{
		DataDir: t.TempDir(), Enabled: true, Interval: 10 * time.Millisecond,
		Collector: fastCollector(t), Logf: func(string, ...any) {},
	})
	second.Start(context.Background())
	second.Start(context.Background()) // no-op, must not fork a second loop
	second.mu.Lock()
	started := second.started
	second.mu.Unlock()
	if !started {
		t.Fatal("Start did not mark the monitor started")
	}
	waitFor(t, 2*time.Second, func() bool { return second.Status().SamplesWritten >= 1 }, "second monitor sample")
	second.Close()
}

func TestMonitorParentContextCancelStopsSampling(t *testing.T) {
	monitor := New(Config{
		DataDir: t.TempDir(), Enabled: true, Interval: 10 * time.Millisecond,
		Collector: fastCollector(t), Logf: func(string, ...any) {},
	})
	ctx, cancel := context.WithCancel(context.Background())
	monitor.Start(ctx)
	waitFor(t, 2*time.Second, func() bool { return monitor.Status().SamplesWritten >= 1 }, "sample before cancel")
	cancel()
	waitFor(t, 2*time.Second, func() bool {
		monitor.mu.Lock()
		defer monitor.mu.Unlock()
		done := monitor.done
		if done == nil {
			return true
		}
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, "loop exit after parent cancel")
	at := monitor.Status().SamplesWritten
	time.Sleep(60 * time.Millisecond)
	if monitor.Status().SamplesWritten != at {
		t.Fatal("sampler kept sampling after parent context cancel")
	}
	monitor.Close()
}

func TestMonitorDisabledDoesNotSampleOrWrite(t *testing.T) {
	dir := t.TempDir()
	monitor := New(Config{DataDir: dir, Enabled: false, Interval: 5 * time.Millisecond, Collector: fastCollector(t), Logf: func(string, ...any) {}})
	monitor.Start(context.Background())
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatalf("disabled monitor created log file: %v", err)
	}
	status := monitor.Status()
	if status.Enabled || status.SamplesWritten != 0 || string(status.LastSample) != "null" {
		t.Fatalf("disabled status = %+v", status)
	}
	if _, err := monitor.SampleNow(); !errors.Is(err, ErrDisabled) {
		t.Fatalf("SampleNow disabled = %v, want ErrDisabled", err)
	}
	monitor.Close()
}

func TestMonitorSampleNowWritesAndUpdatesStatus(t *testing.T) {
	dir := t.TempDir()
	monitor := New(Config{DataDir: dir, Enabled: true, Collector: fastCollector(t), Logf: func(string, ...any) {}})
	status, err := monitor.SampleNow()
	if err != nil {
		t.Fatalf("SampleNow: %v", err)
	}
	if status.SamplesWritten != 1 || status.LastSampleAt == "" || status.LogWritable == nil || !*status.LogWritable {
		t.Fatalf("status after SampleNow = %+v", status)
	}
	var sample Sample
	if err := json.Unmarshal(status.LastSample, &sample); err != nil {
		t.Fatalf("last_sample not JSON: %v", err)
	}
	if sample.Seq != 1 || !sample.Cgroup.Available || sample.Cgroup.Current == nil || *sample.Cgroup.Current != 3300 {
		t.Fatalf("last_sample = %+v", sample)
	}
	if len(sample.Processes.Top) != 1 || sample.Processes.Top[0].Comm != "javsp-go" {
		t.Fatalf("last_sample processes = %+v", sample.Processes)
	}
	status, err = monitor.SampleNow()
	if err != nil {
		t.Fatalf("second SampleNow: %v", err)
	}
	if status.SamplesWritten != 2 {
		t.Fatalf("samples_written = %d, want 2", status.SamplesWritten)
	}
	if err := json.Unmarshal(status.LastSample, &sample); err != nil || sample.Seq != 2 {
		t.Fatalf("second sample seq = %d err=%v", sample.Seq, err)
	}
	history := monitor.RecentHistory(10)
	if history.Count != 2 || len(history.Lines) != 2 || history.Truncated {
		t.Fatalf("history = %+v", history)
	}
	body, count, truncated, readErr := monitor.ExportHistory(0, MaxExportBytes)
	if readErr != "" || count != 2 || truncated || !strings.HasSuffix(string(body), "\n") {
		t.Fatalf("export = count %d truncated=%v readErr=%q body=%q", count, truncated, readErr, body)
	}
}

func TestMonitorWriteFailureKeepsSnapshotAndRedactsPath(t *testing.T) {
	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(blocker, "data")
	var logged []string
	var logMu sync.Mutex
	monitor := New(Config{
		DataDir: dataDir, Enabled: true, Collector: fastCollector(t),
		Logf: func(format string, args ...any) {
			logMu.Lock()
			logged = append(logged, format)
			logMu.Unlock()
		},
	})
	status, err := monitor.SampleNow()
	if err != nil {
		t.Fatalf("SampleNow with unwritable log = %v, want nil (snapshot still available)", err)
	}
	if status.LogWritable == nil || *status.LogWritable {
		t.Fatalf("log_writable = %v, want false", status.LogWritable)
	}
	if status.LastWriteError == "" {
		t.Fatal("last_write_error must explain the failure")
	}
	if strings.Contains(status.LastWriteError, root) || strings.Contains(status.LastWriteError, blocker) {
		t.Fatalf("last_write_error leaks absolute path: %q", status.LastWriteError)
	}
	if !strings.Contains(status.LastWriteError, "<data-dir>") && !strings.Contains(status.LastWriteError, FileName) {
		t.Fatalf("last_write_error should use the redacted placeholder: %q", status.LastWriteError)
	}
	if status.SamplesWritten != 0 {
		t.Fatalf("samples_written = %d, want 0 on write failure", status.SamplesWritten)
	}
	if string(status.LastSample) == "null" {
		t.Fatal("in-memory snapshot must still be available when the log is unwritable")
	}
	// The same persistent error is logged once, not on every sample.
	if _, err := monitor.SampleNow(); err != nil {
		t.Fatalf("second SampleNow: %v", err)
	}
	logMu.Lock()
	count := len(logged)
	logMu.Unlock()
	if count != 1 {
		t.Fatalf("write failure logged %d times, want 1 (rate-limited)", count)
	}
	// The status JSON must not contain the absolute data directory either.
	raw, err := json.Marshal(monitor.Status())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), root) {
		t.Fatalf("status JSON leaks absolute data dir: %s", raw)
	}
}

func TestTrimSampleLineBoundsAndValidity(t *testing.T) {
	procs := make([]ProcSample, 0, 40)
	for i := 0; i < 40; i++ {
		rss := uint64(i * 1024)
		pss := uint64(i * 512)
		procs = append(procs, ProcSample{
			PID: i + 1, Comm: strings.Repeat("c", 32), RSS: &rss, PSS: &pss,
			HWM: &rss, RSSAnon: &rss, RSSFile: &rss,
		})
	}
	sample := Sample{
		TS: "2026-12-22T00:00:00.000Z", TSUnixMS: 1, Seq: 9, PID: 1, OS: "linux", Arch: "amd64",
		Cgroup:    Cgroup{Available: true, Version: 2, Error: strings.Repeat("e", 200), Path: strings.Repeat("p", 120)},
		Processes: Processes{Source: "cgroup.procs", Listed: 40, Inspected: 40, Top: procs, Error: strings.Repeat("x", 200)},
		Go:        GoStats{HeapAlloc: 1, HeapSys: 2, Sys: 3, Goroutines: 4},
	}
	raw, err := trimSampleLine(sample, 900)
	if err != nil {
		t.Fatalf("trimSampleLine: %v", err)
	}
	if len(raw) > 900 {
		t.Fatalf("trimmed line = %d bytes, want <= 900", len(raw))
	}
	if !json.Valid(raw) {
		t.Fatalf("trimmed line invalid JSON: %s", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["truncated"] != true {
		t.Fatalf("trimmed sample must set truncated=true: %s", raw)
	}
	// The original sample must not be mutated by trimming.
	if len(sample.Processes.Top) != 40 || sample.Truncated {
		t.Fatalf("trimSampleLine mutated the input sample")
	}
	// Untrimmed path returns an identical-length line without the flag.
	rawFull, err := trimSampleLine(Sample{TS: "t", Seq: 1, Go: GoStats{Goroutines: 1}}, MaxLineBytes)
	if err != nil || !json.Valid(rawFull) {
		t.Fatalf("full sample = %q, %v", rawFull, err)
	}
	if _, err := trimSampleLine(sample, 40); err == nil {
		t.Fatal("impossible line cap must return an error instead of an oversized line")
	}
}

func TestRedactReplacesDataDirAndLogPath(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	logPath := filepath.Join(dataDir, FileName)
	monitor := New(Config{DataDir: dataDir, Enabled: true})
	message := "open " + logPath + ": permission denied (dir " + dataDir + ")"
	redacted := monitor.redact(message)
	if strings.Contains(redacted, root) || strings.Contains(redacted, dataDir) || strings.Contains(redacted, logPath) {
		t.Fatalf("redact leaked path: %q", redacted)
	}
	if !strings.Contains(redacted, FileName) || !strings.Contains(redacted, "<data-dir>") {
		t.Fatalf("redact placeholders missing: %q", redacted)
	}
	if len(monitor.redact(strings.Repeat("z", 1000))) > maxErrorBytes {
		t.Fatal("redact must bound the message length")
	}
}
