package sidecar

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDecodeOutputHandlesInvalidUTF8(t *testing.T) {
	if got := DecodeOutput([]byte("正常输出")); got != "正常输出" {
		t.Errorf("utf8 output = %q", got)
	}
	got := DecodeOutput([]byte{0xff, 0xfe, 'a'})
	if !strings.Contains(got, "a") || !strings.Contains(got, "\uFFFD") {
		t.Errorf("invalid utf8 should be replaced: %q", got)
	}
}

func TestDecodeOutputLegacyFallbacks(t *testing.T) {
	// GB18030 bytes for "中文测试" (Python tries gb18030 before cp932).
	gb := []byte{0xd6, 0xd0, 0xce, 0xc4, 0xb2, 0xe2, 0xca, 0xd4}
	if got := DecodeOutput(gb); got != "中文测试" {
		t.Fatalf("gb18030 decode = %q", got)
	}
	// CP932-only single byte 0x80 is rejected by GB18030; x/text ShiftJIS
	// (CP932) fallback must decode it instead of leaving U+FFFD.
	if got := DecodeOutput([]byte{0x80}); got == "\uFFFD" || strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("cp932 fallback returned replacement: %q", got)
	}
	// Bytes invalid in every encoding end with UTF-8 replacement.
	if got := DecodeOutput([]byte{0xff, 0xfe, 'a'}); !strings.ContainsRune(got, '\uFFFD') || !strings.Contains(got, "a") {
		t.Fatalf("final replacement = %q", got)
	}
}

func TestStreamLineUsesLastCarriageReturnSegment(t *testing.T) {
	raw := []byte("progress 10%\rprogress 55%\rfinal line\n")
	if got := StreamLine(raw); got != "final line" {
		t.Fatalf("StreamLine = %q", got)
	}
	if got := StreamLine([]byte("first\r   \r\n")); got != "first" {
		t.Fatalf("StreamLine fallback = %q", got)
	}
	if got := StreamLine([]byte("\r\r\n")); got != "" {
		t.Fatalf("StreamLine blank = %q", got)
	}
}

func TestCleanLogLinesDedupesProgressAndTqdmNoise(t *testing.T) {
	lines := []string{
		"扫描: 10% 1/10",
		"扫描: 55% 5/10",
		"javsp.web.javdb: 刮削中: 30%|███ |",
		"Downloading extrafanart 3 from url: https://x/y.jpg",
		"movie.jpg: 12.3MiB [00:01",
		"重复行",
		"重复行",
		"Downloading: 100%|██████████| 3/3",
		"扫描: 100% 10/10",
		"",
	}
	cleaned := CleanLogLines(lines)
	want := []string{"扫描: 100% 10/10", "重复行"}
	if strings.Join(cleaned, "|") != strings.Join(want, "|") {
		t.Fatalf("CleanLogLines = %#v, want %#v", cleaned, want)
	}
}

func TestProcessFailureReasonAndExitMapping(t *testing.T) {
	logs := []string{
		`普通日志`,
		`JAVSP_PROGRESS {"stage":"movie","status":"failed","error":"目标已存在，未覆盖"}`,
	}
	if got := ProcessFailureReason(logs); got != "目标已存在，未覆盖" {
		t.Fatalf("ProcessFailureReason = %q", got)
	}
	if got := ProcessFailureReason([]string{"影片刮削失败: 网络不可达"}); got != "网络不可达" {
		t.Fatalf("failure line reason = %q", got)
	}
	if got := ProcessFailureReason([]string{"all good"}); got != "" {
		t.Fatalf("expected empty reason, got %q", got)
	}
	if got := TaskErrorForExit([]string{"没有 2 个抓取器均未获取到影片信息"}, 1); got != "抓取器均未获取到影片信息" {
		t.Fatalf("no-result mapping = %q", got)
	}
	if got := TaskErrorForExit([]string{"random"}, 2); got != "JavSP 执行失败（退出码: 2）" {
		t.Fatalf("exit mapping = %q", got)
	}
}

func TestParseProgressEventUsesContractsParser(t *testing.T) {
	ev, ok := ParseProgressEvent(`prefix JAVSP_PROGRESS {"stage":"crawler","name":"javsp.web.avsox","status":"success"}`)
	if !ok || ev.Stage != "crawler" {
		t.Fatalf("ParseProgressEvent = %+v, %v", ev, ok)
	}
	if _, ok := ParseProgressEvent("plain log line"); ok {
		t.Fatal("plain line must not parse as event")
	}
	if _, ok := ParseProgressEvent("JAVSP_PROGRESS {broken"); ok {
		t.Fatal("broken JSON must not parse")
	}
}

func TestLogBufferRingAndConsecutiveDedupe(t *testing.T) {
	buf := NewLogBuffer(3)
	if !buf.Append("a") || !buf.Append("b") {
		t.Fatal("append failed")
	}
	if buf.Append("b") {
		t.Fatal("consecutive duplicate must be ignored")
	}
	buf.Append("c")
	buf.Append("d")
	got := strings.Join(buf.Lines(), ",")
	if got != "b,c,d" {
		t.Fatalf("ring = %q", got)
	}
}

func fakePythonProject(t *testing.T, script string) TaskPaths {
	t.Helper()
	root := t.TempDir()
	vendor := filepath.Join(root, "vendor", "JavSP")
	moduleDir := filepath.Join(vendor, "javsp")
	if err := os.MkdirAll(moduleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "__init__.py"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(moduleDir, "__main__.py"), []byte(script), 0o644); err != nil {
		t.Fatal(err)
	}
	return TaskPaths{RootDir: root, DataDir: filepath.Join(root, "data"), VendorDir: vendor, CrawlersDir: filepath.Join(root, "data", "crawlers")}
}

func findPython(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"python", "python3"} {
		if path, err := exec.LookPath(name); err == nil {
			return path
		}
	}
	t.Skip("no python interpreter available")
	return ""
}

func TestTaskRunnerStreamsProgressAndExitCode(t *testing.T) {
	python := findPython(t)
	paths := fakePythonProject(t, `
import json, sys
print('JAVSP_PROGRESS ' + json.dumps({'stage': 'crawler', 'name': 'javsp.web.avsox', 'status': 'success'}))
print('plain log line', flush=True)
sys.stderr.write('stderr merged\n')
sys.exit(0)
`)
	cfg := filepath.Join(t.TempDir(), "task.yml")
	if err := os.WriteFile(cfg, []byte("scanner: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := &TaskRunner{
		Python: python, ConfigPath: cfg, Paths: paths,
		Env: BuildEnv(SpawnEnv{Paths: paths, BaseEnv: []string{"PYTHONIOENCODING=utf-8"}}),
	}
	result := runner.Run(context.Background())
	if result.Cancelled || result.ExitCode != 0 || result.Error != "" {
		t.Fatalf("result = %+v", result)
	}
	joined := strings.Join(result.Logs, "\n")
	if !strings.Contains(joined, "JAVSP_PROGRESS") || !strings.Contains(joined, "plain log line") || !strings.Contains(joined, "stderr merged") {
		t.Fatalf("logs missing content: %q", joined)
	}
}

func TestTaskRunnerMapsChildFailureReason(t *testing.T) {
	python := findPython(t)
	paths := fakePythonProject(t, `
import sys
print('影片刮削失败: 站点要求人工验证', flush=True)
sys.exit(1)
`)
	cfg := filepath.Join(t.TempDir(), "task.yml")
	_ = os.WriteFile(cfg, []byte("scanner: {}\n"), 0o644)
	runner := &TaskRunner{Python: python, ConfigPath: cfg, Paths: paths, Env: BuildEnv(SpawnEnv{Paths: paths, BaseEnv: []string{"PYTHONIOENCODING=utf-8"}})}
	result := runner.Run(context.Background())
	if result.ExitCode != 1 || result.Error != "站点要求人工验证" {
		t.Fatalf("result = %+v", result)
	}
}

func TestTaskRunnerCancellationPropagates(t *testing.T) {
	python := findPython(t)
	paths := fakePythonProject(t, `
import time
print('started', flush=True)
time.sleep(30)
`)
	cfg := filepath.Join(t.TempDir(), "task.yml")
	_ = os.WriteFile(cfg, []byte("scanner: {}\n"), 0o644)
	ctx, cancel := context.WithCancel(context.Background())
	runner := &TaskRunner{Python: python, ConfigPath: cfg, Paths: paths, Env: BuildEnv(SpawnEnv{Paths: paths, BaseEnv: []string{"PYTHONIOENCODING=utf-8"}})}
	started := time.Now()
	go func() {
		time.Sleep(300 * time.Millisecond)
		cancel()
	}()
	result := runner.Run(ctx)
	if !result.Cancelled || result.ExitCode != -1 {
		t.Fatalf("cancelled result = %+v", result)
	}
	if time.Since(started) > 8*time.Second {
		t.Fatalf("cancellation took too long: %s", time.Since(started))
	}
}

func TestClampWorkersAndGate(t *testing.T) {
	if ClampWorkers(0) != 4 || ClampWorkers(99) != 32 || ClampWorkers(-1) != 1 {
		t.Fatal("ClampWorkers contract broken")
	}
	if ClampTaskConcurrency(0) != 1 || ClampTaskConcurrency(100) != 32 {
		t.Fatal("ClampTaskConcurrency contract broken")
	}
	gate := NewGate(2)
	ctx := context.Background()
	if err := gate.Acquire(ctx, "batch", 1); err != nil {
		t.Fatal(err)
	}
	if gate.InFlight() != 1 || gate.Capacity() != 2 {
		t.Fatalf("gate state = %d/%d", gate.InFlight(), gate.Capacity())
	}
	gate.Release("batch", 1)
	if gate.InFlight() != 0 {
		t.Fatalf("gate did not release: %d", gate.InFlight())
	}
}

var _ = time.Second
