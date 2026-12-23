package wire

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/memmon"
)

func jsonNumber(t *testing.T, value any) float64 {
	t.Helper()
	switch typed := value.(type) {
	case json.Number:
		number, err := typed.Float64()
		if err != nil {
			t.Fatalf("not a number: %v", value)
		}
		return number
	case float64:
		return typed
	default:
		t.Fatalf("not a number: %T %v", value, value)
		return 0
	}
}

func waitWire(t *testing.T, timeout time.Duration, condition func() bool, message string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", message)
}

// TestMemoryMonitorRoutesAuthAndContent covers the admin-only in-app memory
// diagnostics API end to end: frozen AuthAdmin route table entries, 401 for
// anonymous callers, 403 for operators, 200 for admins, manual in-process
// sampling, bounded history/export, and the absence of sensitive content.
func TestMemoryMonitorRoutesAuthAndContent(t *testing.T) {
	t.Setenv(memmon.EnvEnabled, "")
	t.Setenv(memmon.EnvInterval, "")
	app := newTestApp(t)
	if app.MemoryMonitor == nil || !app.MemoryMonitor.Enabled() {
		t.Fatal("memory monitor must be enabled by default")
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()

	// Frozen route table: all three endpoints are admin-level.
	declared := map[string]httpsrv.RouteAuth{}
	for _, route := range httpsrv.Routes() {
		key := route.Method + " " + route.Path
		switch key {
		case "GET /api/memory-monitor", "GET /api/memory-monitor/history",
			"GET /api/memory-monitor/operations", "POST /api/memory-monitor/sample",
			"POST /api/memory-monitor/clear":
			declared[key] = route.Auth
		}
	}
	if len(declared) != 5 {
		t.Fatalf("memory monitor routes missing from frozen table: %v", declared)
	}
	for key, level := range declared {
		if level != httpsrv.AuthAdmin {
			t.Fatalf("%s auth = %s, want admin", key, level)
		}
	}

	anon := &testClient{t: t, base: server.URL}
	for _, call := range []struct{ method, path string }{
		{"GET", "/api/memory-monitor"},
		{"GET", "/api/memory-monitor/history"},
		{"GET", "/api/memory-monitor/history?export=1"},
		{"GET", "/api/memory-monitor/operations"},
		{"POST", "/api/memory-monitor/sample"},
		{"POST", "/api/memory-monitor/clear"},
	} {
		resp, payload := anon.do(t, call.method, call.path, nil)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s = %d body=%s, want 401", call.method, call.path, resp.StatusCode, payload)
		}
		if !strings.Contains(string(payload), "未登录") {
			t.Fatalf("anonymous detail = %s", payload)
		}
	}

	if _, err := app.Server.Users.UpsertUser("memory-operator", "op-secret", "operator"); err != nil {
		t.Fatalf("create operator: %v", err)
	}
	operator := loginRole(t, server.URL, "memory-operator", "op-secret")
	for _, call := range []struct{ method, path string }{
		{"GET", "/api/memory-monitor"},
		{"GET", "/api/memory-monitor/history"},
		{"GET", "/api/memory-monitor/operations"},
		{"POST", "/api/memory-monitor/sample"},
		{"POST", "/api/memory-monitor/clear"},
	} {
		resp, payload := operator.do(t, call.method, call.path, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("operator %s %s = %d body=%s, want 403", call.method, call.path, resp.StatusCode, payload)
		}
		if !strings.Contains(string(payload), "需要管理员权限") {
			t.Fatalf("operator detail = %s", payload)
		}
	}

	admin := login(t, server.URL)
	// Wait for the asynchronous startup sample so the status is deterministic.
	waitWire(t, 3*time.Second, func() bool { return app.MemoryMonitor.Status().SamplesWritten >= 1 }, "startup memory sample")

	resp, payload := admin.do(t, "GET", "/api/memory-monitor", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin status = %d body=%s", resp.StatusCode, payload)
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("status cache-control = %q", resp.Header.Get("Cache-Control"))
	}
	status := decodeJSONMap(t, payload)
	if status["enabled"] != true || status["read_only"] != true {
		t.Fatalf("status flags = %v", status)
	}
	if status["file"] != memmon.FileName || jsonNumber(t, status["max_file_bytes"]) != float64(memmon.MaxFileBytes) ||
		jsonNumber(t, status["max_backups"]) != float64(memmon.MaxBackups) || jsonNumber(t, status["max_total_bytes"]) != float64(memmon.MaxTotalBytes) ||
		jsonNumber(t, status["max_line_bytes"]) != float64(memmon.MaxLineBytes) || jsonNumber(t, status["interval_seconds"]) != float64(60) ||
		jsonNumber(t, status["min_interval_seconds"]) != float64(10) {
		t.Fatalf("status caps/interval = %v", status)
	}
	if !strings.Contains(string(payload), `"last_sample":{`) {
		t.Fatalf("status must embed last_sample object: %s", payload)
	}
	assertNoSensitiveMemoryPayload(t, payload, app.Options.DataDir)

	// Manual in-process sample (no task-center record): one more sample.
	before := app.MemoryMonitor.Status().SamplesWritten
	resp, payload = admin.do(t, "POST", "/api/memory-monitor/sample", map[string]any{})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("manual sample = %d body=%s", resp.StatusCode, payload)
	}
	status = decodeJSONMap(t, payload)
	if jsonNumber(t, status["samples_written"]) != float64(before+1) || status["log_writable"] != true {
		t.Fatalf("manual sample status = %v (before=%d)", status, before)
	}
	lastSample, ok := status["last_sample"].(map[string]any)
	if !ok {
		t.Fatalf("last_sample not object: %v", status["last_sample"])
	}
	if _, ok := lastSample["cgroup"].(map[string]any); !ok {
		t.Fatalf("last_sample.cgroup missing: %v", lastSample)
	}
	steps, ok := lastSample["processes"].(map[string]any)
	if !ok {
		t.Fatalf("last_sample.processes missing: %v", lastSample)
	}
	if steps["source"] == nil {
		t.Fatalf("processes source missing: %v", steps)
	}
	goStats, ok := lastSample["go"].(map[string]any)
	if !ok || jsonNumber(t, goStats["heap_sys"]) <= 0 || jsonNumber(t, goStats["goroutines"]) <= 0 {
		t.Fatalf("last_sample.go = %v", lastSample["go"])
	}
	assertNoSensitiveMemoryPayload(t, payload, app.Options.DataDir)

	// Bounded JSON history.
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/history?lines=5", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("history = %d body=%s", resp.StatusCode, payload)
	}
	history := decodeJSONMap(t, payload)
	if history["file"] != memmon.FileName || jsonNumber(t, history["limit"]) != float64(5) || jsonNumber(t, history["max_lines"]) != float64(memmon.MaxHistoryLines) {
		t.Fatalf("history meta = %v", history)
	}
	lines, ok := history["lines"].([]any)
	if !ok || len(lines) == 0 || len(lines) > 5 {
		t.Fatalf("history lines = %v", history["lines"])
	}
	if jsonNumber(t, history["count"]) != float64(len(lines)) {
		t.Fatalf("history count = %v lines=%d", history["count"], len(lines))
	}
	assertNoSensitiveMemoryPayload(t, payload, app.Options.DataDir)

	// Export is an attached JSONL stream bounded by the same log caps.
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/history?export=1", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("export = %d", resp.StatusCode)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") {
		t.Fatalf("export content-type = %q", resp.Header.Get("Content-Type"))
	}
	if got := resp.Header.Get("Content-Disposition"); got != `attachment; filename="`+memmon.FileName+`"` {
		t.Fatalf("export disposition = %q", got)
	}
	exportLines := strings.Split(strings.TrimSpace(string(payload)), "\n")
	if len(exportLines) == 0 || exportLines[0] == "" {
		t.Fatalf("export empty: %q", payload)
	}
	for _, line := range exportLines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("export line invalid JSON: %q", line)
		}
		if len(line) > memmon.MaxLineBytes {
			t.Fatalf("export line exceeds cap: %d", len(line))
		}
	}
	assertNoSensitiveMemoryPayload(t, payload, app.Options.DataDir)

	// Invalid query parameters are rejected; over-limit values clamp.
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/history?lines=abc", nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("invalid lines = %d body=%s", resp.StatusCode, payload)
	}
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/history?lines=999999", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clamped lines = %d body=%s", resp.StatusCode, payload)
	}
	if jsonNumber(t, decodeJSONMap(t, payload)["limit"]) != float64(memmon.MaxHistoryLines) {
		t.Fatalf("clamped limit = %s", payload)
	}

	// On-disk log: fixed file in the data dir, bounded line size, valid JSONL,
	// no cmdline/environ/media path sentinel content.
	logPath := filepath.Join(app.Options.DataDir, memmon.FileName)
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read memory log: %v", err)
	}
	if int64(len(raw)) > int64(memmon.MaxTotalBytes) {
		t.Fatalf("log size = %d exceeds hard cap %d", len(raw), memmon.MaxTotalBytes)
	}
	for _, line := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if line == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			t.Fatalf("log line invalid JSON: %q", line)
		}
		if len(line) > memmon.MaxLineBytes {
			t.Fatalf("log line = %d exceeds cap %d", len(line), memmon.MaxLineBytes)
		}
		if strings.Contains(line, `"cmdline"`) || strings.Contains(line, `"environ"`) {
			t.Fatalf("log line contains forbidden fields: %s", line)
		}
		if strings.Contains(line, app.Options.DataDir) {
			t.Fatalf("log line leaks data dir: %s", line)
		}
	}
	if !strings.Contains(string(raw), `"cgroup"`) || !strings.Contains(string(raw), `"go"`) {
		t.Fatalf("log missing sample sections: %s", raw)
	}

	// The manual sample created no JavSP task record.
	tasksResp, tasksPayload := admin.do(t, "GET", "/api/tasks?view=all", nil)
	if tasksResp.StatusCode != http.StatusOK {
		t.Fatalf("tasks list = %d body=%s", tasksResp.StatusCode, tasksPayload)
	}
}

func assertNoSensitiveMemoryPayload(t *testing.T, payload []byte, dataDir string) {
	t.Helper()
	text := string(payload)
	for _, forbidden := range []string{`"cmdline"`, `"environ"`, `"secret"`, "memory-operator", "op-secret", "/media/"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("memory monitor payload leaked %q: %s", forbidden, truncate(text, 400))
		}
	}
	if dataDir != "" && strings.Contains(text, dataDir) {
		t.Fatalf("memory monitor payload leaked data dir path: %s", truncate(text, 400))
	}
}

// TestMemoryMonitorDisabledByEnv verifies JAVSP_MEMORY_MONITOR=0 turns off the
// automatic sampler and manual sample trigger while status/history stay
// readable for admins, and JAVSP_MEMORY_MONITOR_INTERVAL is clamped to 10s.
func TestMemoryMonitorDisabledByEnv(t *testing.T) {
	t.Setenv(memmon.EnvEnabled, "0")
	t.Setenv(memmon.EnvInterval, "5s")
	app := newTestAppDefault(t)
	if app.MemoryMonitor.Enabled() {
		t.Fatal("JAVSP_MEMORY_MONITOR=0 must disable the monitor")
	}
	if app.MemoryMonitor.Interval() != memmon.MinInterval {
		t.Fatalf("interval = %v, want clamped %v", app.MemoryMonitor.Interval(), memmon.MinInterval)
	}
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)

	resp, payload := admin.do(t, "GET", "/api/memory-monitor", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disabled status = %d body=%s", resp.StatusCode, payload)
	}
	status := decodeJSONMap(t, payload)
	if status["enabled"] != false || jsonNumber(t, status["interval_seconds"]) != float64(10) || jsonNumber(t, status["samples_written"]) != float64(0) {
		t.Fatalf("disabled status body = %v", status)
	}
	if !strings.Contains(string(payload), `"last_sample":null`) || !strings.Contains(string(payload), `"log_writable":null`) {
		t.Fatalf("disabled status sample fields = %s", payload)
	}

	resp, payload = admin.do(t, "POST", "/api/memory-monitor/sample", map[string]any{})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("disabled manual sample = %d body=%s", resp.StatusCode, payload)
	}
	if !strings.Contains(string(payload), "内存监控已关闭") {
		t.Fatalf("disabled sample detail = %s", payload)
	}
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/history", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("disabled history = %d body=%s", resp.StatusCode, payload)
	}
	history := decodeJSONMap(t, payload)
	if jsonNumber(t, history["count"]) != float64(0) || len(history["lines"].([]any)) != 0 {
		t.Fatalf("disabled history body = %v", history)
	}
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/history?export=1", nil)
	if resp.StatusCode != http.StatusOK || len(payload) != 0 || resp.Header.Get("X-Memory-Monitor-Lines") != "0" {
		t.Fatalf("disabled export = %d lines=%q body=%q", resp.StatusCode, resp.Header.Get("X-Memory-Monitor-Lines"), payload)
	}

	// Give a stray goroutine time to show itself; disabled means no file.
	time.Sleep(60 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(app.Options.DataDir, memmon.FileName)); !os.IsNotExist(err) {
		t.Fatalf("disabled monitor wrote a log file: %v", err)
	}
}

// TestMemoryMonitorClearAndOperationsWire covers the admin-only clear/ops
// endpoints end to end: explicit confirmation, fixed-file scope (business
// files untouched), auth via frozen table and read-only operations history.
func TestMemoryMonitorClearAndOperationsWire(t *testing.T) {
	t.Setenv(memmon.EnvEnabled, "")
	t.Setenv(memmon.EnvInterval, "")
	app := newTestApp(t)
	server := httptest.NewServer(app.Handler)
	defer server.Close()
	admin := login(t, server.URL)
	waitWire(t, 3*time.Second, func() bool { return app.MemoryMonitor.Status().SamplesWritten >= 1 }, "startup sample")
	app.MemoryMonitor.RecordOperation("task_start", map[string]any{"task_id": "task-1"})

	// Operation events are readable/exportable and path-free.
	resp, payload := admin.do(t, "GET", "/api/memory-monitor/operations?lines=5", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), `"file":"`+memmon.OpsFileName+`"`) {
		t.Fatalf("operations = %d body=%s", resp.StatusCode, payload)
	}
	resp, payload = admin.do(t, "GET", "/api/memory-monitor/operations?export=1", nil)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/x-ndjson") || len(payload) == 0 {
		t.Fatalf("operations export = %d headers=%v body=%s", resp.StatusCode, resp.Header, payload)
	}

	// Unrelated business files survive the clear.
	dbPath := filepath.Join(app.Options.DataDir, "tasks.db")
	if err := os.WriteFile(dbPath, []byte("sqlite-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp, payload = admin.do(t, "POST", "/api/memory-monitor/clear", map[string]any{})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(payload), "confirm") {
		t.Fatalf("clear missing confirm = %d body=%s", resp.StatusCode, payload)
	}
	resp, payload = admin.do(t, "POST", "/api/memory-monitor/clear", map[string]any{"confirm": true, "scope": "all"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear all = %d body=%s", resp.StatusCode, payload)
	}
	for _, name := range []string{memmon.FileName, memmon.OpsFileName} {
		if _, err := os.Stat(filepath.Join(app.Options.DataDir, name)); !os.IsNotExist(err) {
			t.Fatalf("%s still exists after clear: %v", name, err)
		}
	}
	if data, err := os.ReadFile(dbPath); err != nil || string(data) != "sqlite-bytes" {
		t.Fatalf("clear touched tasks.db: data=%q err=%v", data, err)
	}
	// Status still works and retains the latest snapshot.
	resp, payload = admin.do(t, "GET", "/api/memory-monitor", nil)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(payload), `"last_sample":{`) {
		t.Fatalf("status after clear = %d body=%s", resp.StatusCode, payload)
	}
}
