package artwork

import (
	"context"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newFC2Fixture(t *testing.T) *testFixture {
	t.Helper()
	f := newTestFixture(t)
	_ = os.Remove(f.fanart)
	task := f.repo.getRecord(f.taskID)
	asMap(asMap(task["progress"])["metadata"])["dvdid"] = "FC2-PPV-1234567"
	f.repo.setRecord(f.taskID, task)
	return f
}

func TestStillsGenerateManifestReuseAndErrors(t *testing.T) {
	f := newFC2Fixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	ctx := context.Background()
	task := f.service.getFilmDetail(ctx, f.taskID)

	result, err := f.service.generateStills(task, 2, nil, rand.New(rand.NewSource(1)), 15)
	if err != nil {
		t.Fatalf("generateStills failed: %v", err)
	}
	if result.Generated != 2 || result.Reused || result.Total != 2 || result.Skipped != 0 {
		t.Errorf("result = %+v", result)
	}
	if result.Message != "已生成 2 张本地剧照，当前共 2 张剧照" {
		t.Errorf("message = %q", result.Message)
	}
	folder := filepath.Join(f.saveDir, "extrafanart")
	for _, name := range []string{"fc2local-001.jpg", "fc2local-002.jpg"} {
		if !fileExists(filepath.Join(folder, name)) {
			t.Errorf("missing still %s", name)
		}
	}
	manifest := readJSONMap(filepath.Join(folder, stillsManifestName))
	if intOf(manifest["version"], 0) != 1 || intOf(manifest["count"], 0) != 2 {
		t.Errorf("manifest = %v", manifest)
	}
	files := stringList(manifest["files"])
	if len(files) != 2 || files[0] != "fc2local-001.jpg" || files[1] != "fc2local-002.jpg" {
		t.Errorf("manifest files = %v", files)
	}
	source := asMap(manifest["source"])
	if stringOf(source["path"]) != f.video || int64Of(source["size"], -1) != int64(len("video-bytes")) {
		t.Errorf("manifest source = %v", source)
	}
	if stringOf(manifest["created_at"]) == "" {
		t.Errorf("manifest created_at missing")
	}

	// Repeating the same request is a no-op.
	again, err := f.service.generateStills(task, 2, nil, rand.New(rand.NewSource(2)), 15)
	if err != nil {
		t.Fatalf("reuse failed: %v", err)
	}
	if !again.Reused || again.Generated != 0 || again.Total != 2 || again.Message != "本地剧照已是最新，共 2 张，未重复生成" {
		t.Errorf("reuse result = %+v", again)
	}

	// A different count regenerates and replaces the managed namespace.
	more, err := f.service.generateStills(task, 3, nil, rand.New(rand.NewSource(3)), 15)
	if err != nil {
		t.Fatalf("regenerate failed: %v", err)
	}
	if more.Generated != 3 || more.Total != 3 || more.Reused {
		t.Errorf("regenerate result = %+v", more)
	}
	if !fileExists(filepath.Join(folder, "fc2local-003.jpg")) {
		t.Errorf("regenerated third still missing")
	}

	// All-black frames fail with the Python message.
	b := newFC2Fixture(t)
	blackRunner := newFakeFFmpegRunner()
	blackRunner.blackAll = true
	b.service.ffmpeg = newFakeFFmpeg(blackRunner)
	if _, err := b.service.generateStills(b.service.getFilmDetail(ctx, b.taskID), 2, nil, rand.New(rand.NewSource(1)), 15); err == nil || err.Error() != "未能从视频中提取有效画面（可能全黑、近似重复或无法解码）" {
		t.Errorf("black stills error = %v", err)
	}

	// Short video and non-FC2 input keep their Chinese errors.
	short := newFC2Fixture(t)
	shortRunner := newFakeFFmpegRunner()
	shortRunner.duration = "10.0"
	short.service.ffmpeg = newFakeFFmpeg(shortRunner)
	if _, err := short.service.generateStills(short.service.getFilmDetail(ctx, short.taskID), 2, nil, rand.New(rand.NewSource(1)), 15); err == nil || err.Error() != "视频时长仅 10 秒，短于 30 秒，无法生成有效剧照" {
		t.Errorf("short stills error = %v", err)
	}
	plain := newTestFixture(t)
	if _, err := plain.service.generateStills(plain.service.getFilmDetail(ctx, plain.taskID), 2, nil, rand.New(rand.NewSource(1)), 15); err == nil || err.Error() != "仅 FC2 影片支持本地剧照" {
		t.Errorf("non-FC2 stills error = %v", err)
	}
	if got := normalizeFC2("FC2-PPV-1234567"); got != "FC2-1234567" {
		t.Errorf("normalizeFC2(fc2) = %q", got)
	}
	if got := normalizeFC2("fc2_ppv_123456"); got != "FC2-123456" {
		t.Errorf("normalizeFC2(fc2 underscore) = %q", got)
	}
	if got := normalizeFC2("uncensored"); got != "" {
		t.Errorf("normalizeFC2(plain) = %q", got)
	}
}

func TestStillsSettingsYAML(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(configPath, []byte("summarizer:\n  fc2_stills:\n    enabled: true\n    count: 5\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	enabled, count := stillsSettings(map[string]any{"config_path": configPath})
	if !enabled || count != 5 {
		t.Errorf("settings = %v/%d, want true/5", enabled, count)
	}
	if err := os.WriteFile(configPath, []byte("summarizer:\n  fc2_stills:\n    enabled: true\n    count: 99\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, count := stillsSettings(map[string]any{"config_path": configPath}); count != stillsMaxCount {
		t.Errorf("clamped count = %d, want %d", count, stillsMaxCount)
	}
	if err := os.WriteFile(configPath, []byte("summarizer:\n  fc2_stills:\n    enabled: false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if enabled, count := stillsSettings(map[string]any{"config_path": configPath}); enabled || count != stillsDefaultCount {
		t.Errorf("disabled settings = %v/%d", enabled, count)
	}
	if enabled, count := stillsSettings(map[string]any{"config_path": filepath.Join(dir, "missing.yml")}); enabled || count != stillsDefaultCount {
		t.Errorf("missing config settings = %v/%d", enabled, count)
	}
	if err := os.WriteFile(configPath, []byte("::: not yaml :::\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Malformed YAML or unexpected shapes fall back to defaults.
	if _, count := stillsSettings(map[string]any{"config_path": configPath}); count != stillsDefaultCount {
		t.Errorf("malformed config count = %d, want %d", count, stillsDefaultCount)
	}
}

func TestStillsGenerateRoute(t *testing.T) {
	f := newFC2Fixture(t)
	f.service.ffmpeg = newFakeFFmpeg(newFakeFFmpegRunner())
	rec := f.request(t, "POST", "/api/tasks/task-1/stills/generate?count=2", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("stills route status=%d body=%s", rec.Code, rec.Body.String())
	}
	payload := decodeJSONBody(t, rec)
	if payload["ok"] != true || intOf(payload["generated"], -1) != 2 || payload["reused"] != false || intOf(payload["count"], -1) != 2 || intOf(payload["skipped"], -1) != 0 {
		t.Errorf("stills payload = %v", payload)
	}
	if stringOf(payload["message"]) != "已生成 2 张本地剧照，当前共 2 张剧照" {
		t.Errorf("message = %v", payload["message"])
	}
	if intOf(f.repo.getRecord(f.taskID)["fanart_count"], -1) != 2 {
		t.Errorf("fanart_count not updated: %v", f.repo.getRecord(f.taskID)["fanart_count"])
	}
	recAgain := f.request(t, "POST", "/api/tasks/task-1/stills/generate?count=2", nil, "")
	again := decodeJSONBody(t, recAgain)
	if recAgain.Code != http.StatusOK || again["reused"] != true || intOf(again["generated"], -1) != 0 {
		t.Errorf("reuse route = %d %v", recAgain.Code, again)
	}
	if rec := f.request(t, "POST", "/api/tasks/task-1/stills/generate?count=0", nil, ""); rec.Code != http.StatusUnprocessableEntity || decodeJSONBody(t, rec)["detail"] != "请求参数无效：count" {
		t.Errorf("count=0 = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "POST", "/api/tasks/nope/stills/generate", nil, ""); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "影片不存在" {
		t.Errorf("missing task = %d %s", rec.Code, rec.Body.String())
	}

	// Non-FC2 / running / media records are rejected with the Python messages.
	plain := newTestFixture(t)
	if rec := plain.request(t, "POST", "/api/tasks/task-1/stills/generate", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "仅 FC2 影片支持生成 FC2 本地剧照" {
		t.Errorf("non-FC2 route = %d %s", rec.Code, rec.Body.String())
	}
	running := newFC2Fixture(t)
	task := running.repo.getRecord(running.taskID)
	task["status"] = "running"
	running.repo.setRecord(running.taskID, task)
	if rec := running.request(t, "POST", "/api/tasks/task-1/stills/generate", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "仅已完成的影片可手动生成本地剧照" {
		t.Errorf("running route = %d %s", rec.Code, rec.Body.String())
	}
	media := newTestFixture(t)
	media.repo.setCatalog("media-1", map[string]any{"id": "media-1", "task_type": "media", "status": "succeeded"})
	if rec := media.request(t, "POST", "/api/tasks/media-1/stills/generate", nil, ""); rec.Code != http.StatusBadRequest || decodeJSONBody(t, rec)["detail"] != "媒体库影片请在本地刮削记录中生成剧照" {
		t.Errorf("media route = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains("FC2-PPV-1234567", "FC2") {
		t.Fatal("sanity")
	}
}
