package memmon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func readJSONLines(t *testing.T, path string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimRight(string(data), "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(line) > MaxLineBytes {
			t.Fatalf("line exceeds cap: %d > %d", len(line), MaxLineBytes)
		}
		var item map[string]any
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			t.Fatalf("invalid JSONL line %q: %v", line, err)
		}
		out = append(out, item)
	}
	return out
}

func burstFixture(t *testing.T, fileValue int) (*Collector, string, string, string) {
	t.Helper()
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	procRoot := filepath.Join(root, "proc")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), fmt.Sprintf("file %d\nanon 2000\nkernel 300\n", fileValue))
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), fmt.Sprintf("%d\n", fileValue+2300))
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "501\n")
	writeTestFile(t, filepath.Join(procRoot, "501", "status"), "Name:\tjavsp-go\nVmRSS:\t2048 kB\n")
	return &Collector{
		CgroupRoot: cgroupRoot, ProcRoot: procRoot, SelfPID: 501,
		PlatformOS: "linux", PlatformArch: "amd64",
	}, root, cgroupRoot, procRoot
}

func TestBurstTriggersOnFileGrowthCapturesShortProcessAndStopsWhenStable(t *testing.T) {
	dir := t.TempDir()
	collector, _, cgroupRoot, procRoot := burstFixture(t, 1000)
	monitor := New(Config{
		DataDir: dir, Enabled: true, Interval: 15 * time.Millisecond,
		BurstThresholdBytes: 1000, BurstInterval: 35 * time.Millisecond,
		BurstMaxDuration: 2 * time.Second, BurstStableSamples: 2,
		BurstScanInterval: 5 * time.Millisecond,
		Collector:         collector, Logf: func(string, ...any) {},
	})
	monitor.Start(context.Background())
	defer monitor.Close()
	waitFor(t, 2*time.Second, func() bool { return monitor.Status().SamplesWritten >= 1 }, "baseline sample")

	// A short-lived ffmpeg-like process appears while page cache grows 2000 bytes.
	writeTestFile(t, filepath.Join(procRoot, "777", "status"), "Name:\tffmpeg\nVmRSS:\t51200 kB\nRssAnon:\t40960 kB\n")
	writeTestFile(t, filepath.Join(procRoot, "777", "smaps_rollup"), "Pss:\t30720 kB\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "501\n777\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 3000\nanon 2000\nkernel 300\n")
	writeTestFile(t, filepath.Join(cgroupRoot, "memory.current"), "5300\n")

	logPath := filepath.Join(dir, FileName)
	waitFor(t, 2*time.Second, func() bool {
		if _, err := os.Stat(logPath); err != nil {
			return false
		}
		data, err := os.ReadFile(logPath)
		return err == nil && strings.Contains(string(data), `"phase":"trigger"`)
	}, "burst trigger sample")

	// Let the 5ms scanner observe the process in a short_lived list, then let it exit.
	waitFor(t, 2*time.Second, func() bool {
		data, err := os.ReadFile(logPath)
		if err != nil {
			return false
		}
		for _, raw := range strings.Split(strings.TrimSpace(string(data)), "\n") {
			if raw == "" {
				continue
			}
			var line map[string]any
			if json.Unmarshal([]byte(raw), &line) != nil {
				continue
			}
			short, _ := line["short_lived"].([]any)
			for _, itemRaw := range short {
				item, _ := itemRaw.(map[string]any)
				if item != nil && item["comm"] == "ffmpeg" {
					return true
				}
			}
		}
		return false
	}, "short-lived process captured during burst")
	_ = os.RemoveAll(filepath.Join(procRoot, "777"))
	writeTestFile(t, filepath.Join(cgroupRoot, "cgroup.procs"), "501\n")

	waitFor(t, 3*time.Second, func() bool {
		data, err := os.ReadFile(logPath)
		return err == nil && strings.Contains(string(data), `"phase":"ended"`)
	}, "burst stable exit")
	monitor.Close()

	lines := readJSONLines(t, logPath)
	var trigger, active, ended map[string]any
	var ffmpegSeen bool
	for _, line := range lines {
		burst, _ := line["burst"].(map[string]any)
		if burst == nil {
			continue
		}
		phase, _ := burst["phase"].(string)
		switch phase {
		case "trigger":
			trigger = burst
		case "active":
			active = burst
		case "ended":
			ended = burst
		}
		short, _ := line["short_lived"].([]any)
		for _, raw := range short {
			item, _ := raw.(map[string]any)
			if item != nil && item["comm"] == "ffmpeg" {
				ffmpegSeen = true
				if rss, _ := item["peak_rss"].(float64); rss < 50*1024*1024 {
					t.Fatalf("ffmpeg peak rss = %v, want >= 50MiB", item["peak_rss"])
				}
				if pss, _ := item["peak_pss"].(float64); pss < 30*1024*1024 {
					t.Fatalf("ffmpeg peak pss = %v, want >= 30MiB", item["peak_pss"])
				}
			}
		}
	}
	if trigger == nil || active == nil || ended == nil {
		t.Fatalf("burst phases missing trigger=%v active=%v ended=%v", trigger, active, ended)
	}
	if ended["end_reason"] != "stable" {
		t.Fatalf("end_reason = %v, want stable", ended["end_reason"])
	}
	if !ffmpegSeen {
		t.Fatalf("short-lived ffmpeg was not captured: %v", lines)
	}
	// Operation log records burst start/end without paths.
	ops := readJSONLines(t, filepath.Join(dir, OpsFileName))
	types := map[string]bool{}
	for _, item := range ops {
		kind, _ := item["type"].(string)
		types[kind] = true
		raw, _ := json.Marshal(item)
		if strings.Contains(string(raw), dir) || strings.Contains(string(raw), "cmdline") || strings.Contains(string(raw), "ffmpeg.exe") {
			t.Fatalf("operation log leaked sensitive content: %s", raw)
		}
	}
	if !types["mem_burst_start"] || !types["mem_burst_end"] {
		t.Fatalf("burst operation events missing: %v", types)
	}
	status := monitor.Status()
	if !status.BurstConfig.Enabled || status.BurstConfig.ThresholdBytes != 1000 || status.BurstConfig.ScanIntervalSeconds != 0.005 {
		t.Fatalf("status burst config = %+v", status.BurstConfig)
	}
}

func TestBurstHasBoundedDurationWhenFileKeepsGrowing(t *testing.T) {
	dir := t.TempDir()
	decode := func(path string) ([]byte, error) {
		return os.ReadFile(path)
	}
	var mu sync.Mutex
	calls := 0
	read := func(path string) ([]byte, error) {
		base := filepath.Base(path)
		switch {
		case base == "memory.stat":
			mu.Lock()
			calls++
			value := 1000 + calls*2000
			mu.Unlock()
			return []byte(fmt.Sprintf("file %d\nanon 1\n", value)), nil
		case base == "cgroup.procs":
			return []byte("501\n"), nil
		case path == filepath.Join("proc", "501", "status"):
			return []byte("Name:\tjavsp-go\nVmRSS:\t1024 kB\n"), nil
		case strings.HasSuffix(path, filepath.Join("501", "status")):
			return []byte("Name:\tjavsp-go\nVmRSS:\t1024 kB\n"), nil
		case base == "memory.current":
			return []byte("999999\n"), nil
		}
		return decode(path)
	}
	collector := &Collector{
		CgroupRoot: filepath.Join(dir, "cgroup"), ProcRoot: filepath.Join(dir, "proc"),
		SelfPID: 501, PlatformOS: "linux", PlatformArch: "amd64", ReadFile: read,
	}
	monitor := New(Config{
		DataDir: dir, Enabled: true, Interval: 15 * time.Millisecond,
		BurstThresholdBytes: 1000, BurstInterval: 10 * time.Millisecond,
		BurstMaxDuration: 70 * time.Millisecond, BurstStableSamples: 3,
		BurstScanInterval: 10 * time.Millisecond,
		Collector:         collector, Logf: func(string, ...any) {},
	})
	monitor.Start(context.Background())
	defer monitor.Close()
	logPath := filepath.Join(dir, FileName)
	waitFor(t, 3*time.Second, func() bool {
		data, err := os.ReadFile(logPath)
		return err == nil && strings.Contains(string(data), `"phase":"ended"`)
	}, "bounded burst end")
	monitor.Close()
	lines := readJSONLines(t, logPath)
	ended := false
	burstCount := 0
	for _, line := range lines {
		burst, _ := line["burst"].(map[string]any)
		if burst == nil {
			continue
		}
		burstCount++
		if burst["phase"] == "ended" {
			ended = true
			if burst["end_reason"] != "max_duration" && burst["end_reason"] != "max_samples" {
				t.Fatalf("end_reason = %v, want max_duration/max_samples", burst["end_reason"])
			}
		}
	}
	if !ended {
		t.Fatalf("burst never ended: %v", lines)
	}
	if burstCount > maxBurstSamples+2 {
		t.Fatalf("burst samples unbounded: %d", burstCount)
	}
	// Sample log family stays inside its hard storage ceiling.
	stats := monitor.Status().History
	if stats.TotalBytes > int64(MaxTotalBytes) {
		t.Fatalf("log family = %d exceeds hard cap", stats.TotalBytes)
	}
}

func TestOperationLogSanitizesAndStaysBounded(t *testing.T) {
	dir := t.TempDir()
	monitor := New(Config{DataDir: dir, Enabled: true, Collector: fastCollector(t), Logf: func(string, ...any) {}})
	monitor.RecordOperation("file_release", map[string]any{
		"task_id": "task-42", "operation": "preview_extraction", "bytes": 4096,
		"path": "/media/ABC-123/preview.jpg", "title": "Secret Title",
		"error":         "open /media/ABC-123/secret.mp4: permission denied",
		"cgroup_before": map[string]any{"available": true, "file": 1000},
		"short_lived":   []map[string]any{{"pid": 7, "comm": "ffmpeg", "peak_rss": 123}},
		"password":      "hunter2",
	})
	lines := readJSONLines(t, filepath.Join(dir, OpsFileName))
	if len(lines) != 1 {
		t.Fatalf("ops lines = %d", len(lines))
	}
	raw, _ := json.Marshal(lines[0])
	text := string(raw)
	if !strings.Contains(text, `"type":"file_release"`) || !strings.Contains(text, `"task_id":"task-42"`) || !strings.Contains(text, `"bytes":4096`) {
		t.Fatalf("expected fields missing: %s", text)
	}
	for _, secret := range []string{"/media/", "ABC-123", "Secret Title", "hunter2", "password", "title", `"path"`, dir} {
		if strings.Contains(text, secret) {
			t.Fatalf("operation log leaked %q: %s", secret, text)
		}
	}
	if errValue, _ := lines[0]["error"].(string); !strings.Contains(errValue, "<path>") {
		t.Fatalf("path in error was not scrubbed: %q", errValue)
	}

	// Disabled monitor never creates an operation log.
	disabledDir := t.TempDir()
	disabled := New(Config{DataDir: disabledDir, Enabled: false, Collector: fastCollector(t), Logf: func(string, ...any) {}})
	disabled.RecordOperation("task_start", map[string]any{"task_id": "t1"})
	if _, err := os.Stat(filepath.Join(disabledDir, OpsFileName)); !os.IsNotExist(err) {
		t.Fatalf("disabled monitor wrote ops log: %v", err)
	}
}

func TestClearAPIAuthConfirmScopeAndOnlyMonitorFiles(t *testing.T) {
	dir := t.TempDir()
	monitor, server := newHandlerServer(t, Config{DataDir: dir, Enabled: true, Interval: 10 * time.Millisecond})
	// Produce samples and operation events, plus a rotated backup.
	if _, err := monitor.SampleNow(); err != nil {
		t.Fatal(err)
	}
	if _, err := monitor.SampleNow(); err != nil {
		t.Fatal(err)
	}
	monitor.RecordOperation("task_start", map[string]any{"task_id": "task-1"})
	monitor.RecordOperation("preview_end", map[string]any{"task_id": "task-1", "status": "done"})
	backup := filepath.Join(dir, FileName+".1")
	writeTestFile(t, backup, `{"seq":0}`+"\n")
	// Unrelated business/config files in the same data dir must survive.
	dbPath := filepath.Join(dir, "tasks.db")
	cfgPath := filepath.Join(dir, "config.yml")
	mediaPath := filepath.Join(dir, "poster.jpg")
	writeTestFile(t, dbPath, "sqlite-data")
	writeTestFile(t, cfgPath, "config: true")
	writeTestFile(t, mediaPath, "jpeg-data")

	// Missing explicit confirmation is refused.
	resp, body := postJSON(t, server.URL+"/api/memory-monitor/clear", map[string]any{})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "confirm") {
		t.Fatalf("missing confirm = %d body=%s", resp.StatusCode, body)
	}
	// Invalid scope is refused without deleting anything.
	resp, body = postJSON(t, server.URL+"/api/memory-monitor/clear", map[string]any{"confirm": true, "scope": "everything"})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "scope") {
		t.Fatalf("invalid scope = %d body=%s", resp.StatusCode, body)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		t.Fatalf("refused clear removed sample log: %v", err)
	}

	// Samples-only scope leaves operation events untouched.
	resp, body = postJSON(t, server.URL+"/api/memory-monitor/clear", map[string]any{"confirm": true, "scope": "samples"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear samples = %d body=%s", resp.StatusCode, body)
	}
	var clearResult ClearResult
	if err := json.Unmarshal(body, &clearResult); err != nil {
		t.Fatalf("decode clear: %v body=%s", err, body)
	}
	if clearResult.Scope != "samples" || clearResult.RemovedFiles != 2 || clearResult.RemovedLines < 2 || clearResult.RemovedBytes <= 0 {
		t.Fatalf("clear samples result = %+v", clearResult)
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
		t.Fatalf("sample log still exists after clear: %v", err)
	}
	if _, err := os.Stat(backup); !os.IsNotExist(err) {
		t.Fatalf("backup still exists after clear: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, OpsFileName)); err != nil {
		t.Fatalf("samples-only clear removed ops log: %v", err)
	}

	// All scope clears the operation log too, and keeps status/latest snapshot.
	resp, body = postJSON(t, server.URL+"/api/memory-monitor/clear", map[string]any{"confirm": true, "scope": "all"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear all = %d body=%s", resp.StatusCode, body)
	}
	clearResult = ClearResult{}
	if err := json.Unmarshal(body, &clearResult); err != nil {
		t.Fatal(err)
	}
	if clearResult.RemovedFiles < 1 || clearResult.RemovedLines < 1 || !clearResult.StatusKept {
		t.Fatalf("clear all result = %+v", clearResult)
	}
	if _, err := os.Stat(filepath.Join(dir, OpsFileName)); !os.IsNotExist(err) {
		t.Fatalf("ops log still exists after all clear: %v", err)
	}
	for path, want := range map[string]string{dbPath: "sqlite-data", cfgPath: "config: true", mediaPath: "jpeg-data"} {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != want {
			t.Fatalf("clear touched unrelated file %s: data=%q err=%v", filepath.Base(path), data, err)
		}
	}
	statusResp, statusBody := getBody(t, "GET", server.URL+"/api/memory-monitor")
	if statusResp.StatusCode != http.StatusOK {
		t.Fatalf("status after clear = %d body=%s", statusResp.StatusCode, statusBody)
	}
	var status Status
	if err := json.Unmarshal(statusBody, &status); err != nil {
		t.Fatal(err)
	}
	if string(status.LastSample) == "null" {
		t.Fatalf("clear must keep the latest in-memory status snapshot: %s", statusBody)
	}
	if status.History.FileExists || status.OpsHistory.FileExists {
		t.Fatalf("history stats after clear = %+v / %+v", status.History, status.OpsHistory)
	}

	// Operations read/export endpoint remains bounded and validates lines.
	monitor.RecordOperation("task_start", map[string]any{"task_id": "task-2"})
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/operations?lines=5")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("operations = %d body=%s", resp.StatusCode, body)
	}
	var opsHistory HistoryResponse
	if err := json.Unmarshal(body, &opsHistory); err != nil {
		t.Fatal(err)
	}
	if opsHistory.Count != 1 || opsHistory.File != OpsFileName || opsHistory.Lines[0] == nil {
		t.Fatalf("operations history = %+v", opsHistory)
	}
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/operations?export=1&lines=1")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") ||
		resp.Header.Get("X-Memory-Monitor-Lines") != "1" || !json.Valid([]byte(strings.TrimSpace(string(body)))) {
		t.Fatalf("operations export = %d headers=%v body=%q", resp.StatusCode, resp.Header, body)
	}
	resp, body = getBody(t, "GET", server.URL+"/api/memory-monitor/operations?lines=abc")
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("operations invalid lines = %d body=%s", resp.StatusCode, body)
	}
}

func TestClearConcurrentWithSampling(t *testing.T) {
	dir := t.TempDir()
	monitor := New(Config{
		DataDir: dir, Enabled: true, Interval: 5 * time.Millisecond,
		Collector: fastCollector(t), Logf: func(string, ...any) {},
	})
	monitor.Start(context.Background())
	defer monitor.Close()
	waitFor(t, 2*time.Second, func() bool { return monitor.Status().SamplesWritten >= 1 }, "first sample")
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				monitor.RecordOperation("preview_end", map[string]any{"task_id": "t", "status": "done"})
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 10; j++ {
			if _, err := monitor.ClearLogs("all"); err != nil {
				t.Errorf("clear: %v", err)
			}
		}
	}()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("clear concurrent with sampling deadlocked")
	}
	monitor.Close()
	// Any file re-written after the last clear must still be valid JSONL.
	for _, name := range []string{FileName, OpsFileName} {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err == nil {
			_ = readJSONLines(t, path)
		}
	}
}

func postJSON(t *testing.T, url string, payload any) (*http.Response, []byte) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", url, strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, data
}
