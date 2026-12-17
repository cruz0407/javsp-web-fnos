package sidecar

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestHealth(t *testing.T) (*HealthService, string) {
	t.Helper()
	dir := t.TempDir()
	svc := NewHealthService(dir)
	return svc, dir
}

func crawlerEvent(source, status, healthStatus, reason string) CrawlerEvent {
	return CrawlerEvent{Name: "javsp.web." + source, Status: status, HealthStatus: healthStatus, Reason: reason}
}

func TestBreakerTripsAfterTwoChannelFailures(t *testing.T) {
	svc, dir := newTestHealth(t)
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "请求超时"))
	rows := svc.HealthOverview([]string{"avsox"})
	if len(rows) != 1 || rows[0].Breaker != BreakerClosed || rows[0].ConsecutiveFailures != 1 {
		t.Fatalf("after 1 failure row = %+v", rows)
	}
	if svc.IsSkipped("avsox") {
		t.Fatal("must not skip after one failure")
	}
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "请求超时"))
	rows = svc.HealthOverview([]string{"avsox"})
	row := rows[0]
	if row.Breaker != BreakerOpen || row.ConsecutiveFailures != 2 || row.CooldownRemaining <= 0 {
		t.Fatalf("after 2 failures row = %+v", row)
	}
	if !svc.IsSkipped("avsox") || !contains(svc.SkippedSources(), "avsox") {
		t.Fatalf("breaker must skip source: %v", svc.SkippedSources())
	}
	if row.Trips != 1 || row.Skipped != true || row.BreakerText != "已熔断，等待冷却" {
		t.Fatalf("decorated row = %+v", row)
	}
	// Skip file is Go-written for the Python worker (two JSON files contract).
	skipData, err := os.ReadFile(filepath.Join(dir, HealthSkipFile))
	if err != nil {
		t.Fatal(err)
	}
	var skipped []string
	if err := json.Unmarshal(skipData, &skipped); err != nil || len(skipped) != 1 || skipped[0] != "avsox" {
		t.Fatalf("skip file = %s (%v)", skipData, err)
	}
	stateData, err := os.ReadFile(filepath.Join(dir, HealthStateFile))
	if err != nil {
		t.Fatal(err)
	}
	var state struct {
		Version  int            `json:"version"`
		Settings map[string]any `json:"settings"`
		Sources  map[string]any `json:"sources"`
	}
	if err := json.Unmarshal(stateData, &state); err != nil || state.Version != 1 || state.Sources["avsox"] == nil {
		t.Fatalf("state file = %s (%v)", stateData, err)
	}
}

func contains(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

func TestHealthyStatusesNeverTrip(t *testing.T) {
	svc, _ := newTestHealth(t)
	for i := 0; i < 3; i++ {
		svc.NoteCrawlerEvent(crawlerEvent("avsox", "not_found", "", "未找到影片"))
		svc.NoteCrawlerEvent(crawlerEvent("javdb", "failed", "invalid_response", "页面结构变化"))
	}
	for _, row := range svc.HealthOverview([]string{"avsox", "javdb"}) {
		if row.ConsecutiveFailures != 0 || row.Breaker != BreakerClosed {
			t.Fatalf("healthy row tripped: %+v", row)
		}
	}
}

func TestInconclusiveProbeIsNeutral(t *testing.T) {
	svc, _ := newTestHealth(t)
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "请求超时"))
	elapsed := 0
	row, err := svc.ProbeSource("avsox", 20, func(string, float64) ProbeResult {
		return ProbeResult{Status: "inconclusive", Reason: "探活预算不足，未判定", ElapsedMS: &elapsed}
	}, true, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if row.Status != "inconclusive" || row.ConsecutiveFailures != 1 || row.Breaker != BreakerClosed {
		t.Fatalf("inconclusive must not clear or trip a closed breaker: %+v", row)
	}
	// Open breaker stays open and trial is deferred (opened_at refreshed).
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "请求超时"))
	svc.SetClock(func() float64 { return 100000 }, nil)
	// force cooldown expiry by resetting opened_at in state
	svc.mu.Lock()
	svc.state.Sources["avsox"].OpenedAt = 0
	svc.mu.Unlock()
	row, err = svc.ProbeSource("avsox", 20, func(string, float64) ProbeResult {
		return ProbeResult{Status: "inconclusive", Reason: "探活预算不足，未判定", ElapsedMS: &elapsed}
	}, true, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if row.Breaker != BreakerOpen || row.Status != "inconclusive" {
		t.Fatalf("inconclusive must keep open breaker: %+v", row)
	}
}

func TestCooldownTrialSuccessClosesBreaker(t *testing.T) {
	svc, _ := newTestHealth(t)
	svc.SetClock(func() float64 { return 10000 }, nil)
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "超时"))
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "超时"))
	svc.mu.Lock()
	svc.state.Sources["avsox"].OpenedAt = 10000 - 3600
	svc.mu.Unlock()
	calls := []string{}
	elapsed := 12
	row, err := svc.ProbeSource("avsox", 20, func(source string, timeout float64) ProbeResult {
		calls = append(calls, source)
		return ProbeResult{Status: "ok", StatusCode: 200, ElapsedMS: &elapsed}
	}, false, "probe")
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0] != "avsox" {
		t.Fatalf("calls = %v", calls)
	}
	if row.Breaker != BreakerClosed || row.ConsecutiveFailures != 0 || row.Status != "ok" || svc.IsSkipped("avsox") {
		t.Fatalf("row = %+v", row)
	}
}

func TestSkipDetailsAndEnv(t *testing.T) {
	svc, _ := newTestHealth(t)
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "连接超时 https://secret.example/x?token=abc"))
	svc.NoteCrawlerEvent(crawlerEvent("avsox", "failed", "timeout", "连接超时 https://secret.example/x?token=abc"))
	env := svc.Env()
	if !contains(env.SkipSources, "avsox") || env.SkipFile == "" {
		t.Fatalf("env = %+v", env)
	}
	detail := env.SkipReasons["avsox"]
	if !strings.Contains(detail, "已熔断，等待冷却：") {
		t.Fatalf("detail = %q", detail)
	}
	if strings.Contains(detail, "secret.example") || strings.Contains(detail, "abc") {
		t.Fatalf("detail leaked url/secret: %q", detail)
	}
}

func TestHealthSettingsClampAndPersist(t *testing.T) {
	svc, dir := newTestHealth(t)
	got := svc.UpdateHealthSettings(map[string]any{
		"probe_interval_seconds": 1, "cooldown_seconds": 999999, "cooldown_max_seconds": 1,
	})
	if got.ProbeIntervalSeconds != 30 || got.CooldownSeconds != 86400 || got.CooldownMaxSeconds != 86400 {
		t.Fatalf("clamped settings = %+v", got)
	}
	// Reload from disk in a fresh service.
	svc2 := NewHealthService(dir)
	if settings := svc2.HealthSettings(); settings.CooldownSeconds != 86400 {
		t.Fatalf("reloaded settings = %+v", settings)
	}
}

func TestClassifyReasonEvidenceMapping(t *testing.T) {
	cases := map[string]string{
		"Error 1005: has banned the autonomous system number": "ip_banned",
		"站点屏蔽了来自日本地区的IP地址，请使用其他地区的代理服务器":                      "geo_blocked",
		"403 Forbidden: 无法通过CloudFlare检测":                     "challenge_required",
		"站点已改为纯前端渲染，静态抓取取不到数据":                                "client_rendered",
		"站点已失效，页面不再提供番号详情":                                    "source_defunct",
		"403 Forbidden": "blocked",
	}
	for reason, want := range cases {
		if got := ClassifyReason(reason, 403, "SiteBlocked"); got != want {
			t.Errorf("ClassifyReason(%q) = %q, want %q", reason, got, want)
		}
	}
	if got := ClassifyReason("Invalid IPX number", 0, ""); got != "not_found" {
		t.Errorf("code mismatch = %q", got)
	}
	if got := ClassifyReason("slow", 0, "ReadTimeout"); got != "timeout" {
		t.Errorf("timeout = %q", got)
	}
	if got := ClassifyReason("certificate expired", 0, "SSLError"); got != "tls_error" {
		t.Errorf("tls = %q", got)
	}
	if got := ClassifyReason("xpath", 0, "IndexError"); got != "invalid_response" {
		t.Errorf("parse = %q", got)
	}
	if got := ClassifyReason("unexpected", 0, "RuntimeError"); got != "other" {
		t.Errorf("other = %q", got)
	}
	if got := EventStatus("success", "", ""); got != "ok" {
		t.Errorf("event success = %q", got)
	}
	if got := EventStatus("running", "", ""); got != "" {
		t.Errorf("running must be ignored = %q", got)
	}
	if got := EventStatus("failed", "Just a moment... cf_chl_opt", ""); got != "challenge_required" {
		t.Errorf("event classify = %q", got)
	}
}

func TestHalfOpenRecoversToOpenOnReload(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, HealthStateFile)
	state := map[string]any{
		"version": 1,
		"sources": map[string]any{
			"avsox": map[string]any{"breaker": "half_open", "opened_at": 0},
		},
	}
	data, _ := json.Marshal(state)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	svc := NewHealthService(dir)
	svc.mu.Lock()
	loaded := svc.ensureLocked().Sources["avsox"]
	svc.mu.Unlock()
	if loaded.Breaker != BreakerOpen || loaded.OpenedAt == 0 {
		t.Fatalf("reload half_open => %+v", loaded)
	}
}
func TestParseHealthProbeOutputSkipsMalformed(t *testing.T) {
	stdout := "log line\nJAVSP_HEALTH {broken\nJAVSP_HEALTH {\"status\":\"timeout\",\"reason\":\"请求超时\",\"status_code\":408}\n"
	result, ok := ParseHealthProbeOutput(stdout)
	if !ok || result.Status != "timeout" || result.StatusCode != 408 || result.Reason != "请求超时" {
		t.Fatalf("parse = %#v, %v", result, ok)
	}
	if _, ok := ParseHealthProbeOutput("no marker"); ok {
		t.Fatal("missing marker must not parse")
	}
	argv := HealthProbeCommand("python3", "/cfg.yml", "avsox", 20, 25)
	want := []string{"python3", "-m", "javsp_web.health_probe", "-c", "/cfg.yml", "--source", "avsox", "--timeout", "20", "--deadline", "25"}
	if strings.Join(argv, "|") != strings.Join(want, "|") {
		t.Fatalf("argv = %v, want %v", argv, want)
	}
}

func TestRunHealthProbeSubprocess(t *testing.T) {
	python := findPython(t)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "vendor", "JavSP"), 0o755); err != nil {
		t.Fatal(err)
	}
	moduleDir := filepath.Join(root, "javsp_web")
	if err := os.MkdirAll(moduleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := `import json, os, sys
assert os.environ.get("JAVSP_PROGRESS") == "1"
assert os.environ.get("JAVSP_WEB_DATA_DIR")
print("JAVSP_HEALTH " + json.dumps({"status": "ok", "reason": "", "status_code": 200, "elapsed_ms": 5}))
`
	if err := os.WriteFile(filepath.Join(moduleDir, "__init__.py"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "health_probe.py"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := DefaultTaskPaths(root)
	result := RunHealthProbe(context.Background(), HealthProbeConfig{
		Python: python, Paths: paths, ConfigPath: filepath.Join(root, "config.yml"),
		Source: "avsox", Timeout: 20, Budget: 25,
		BaseEnv: []string{"PYTHONIOENCODING=utf-8"},
	})
	if result.Status != "ok" || result.StatusCode != 200 || result.BudgetMS != 25000 || result.ParentTimeoutMS != 40000 || result.ElapsedMS == nil {
		t.Fatalf("probe result = %+v", result)
	}
	// Child without marker yields inconclusive child_exit and never trips.
	if err := os.WriteFile(filepath.Join(moduleDir, "health_probe.py"), []byte("import sys\nprint('boom')\nsys.exit(3)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	result = RunHealthProbe(context.Background(), HealthProbeConfig{
		Python: python, Paths: paths, ConfigPath: filepath.Join(root, "config.yml"),
		Source: "avsox", Timeout: 20, Budget: 25,
		BaseEnv: []string{"PYTHONIOENCODING=utf-8"},
	})
	if result.Status != "inconclusive" || result.Stage != "child_exit" || !strings.Contains(result.Reason, "探活进程异常退出（3）") {
		t.Fatalf("child_exit result = %+v", result)
	}
}
