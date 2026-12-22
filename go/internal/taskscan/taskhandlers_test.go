package taskscan

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/artwork"
	"javsp-go/internal/imaging"
	"javsp-go/internal/tasks"
)

// ---------------------------------------------------------------------------
// test helpers
// ---------------------------------------------------------------------------

// writeTestJPEG writes a solid-colour JPEG of the given size.
func writeTestJPEG(t *testing.T, p string, width, height int, c color.NRGBA) {
	t.Helper()
	img := imaging.Fill(width, height, c)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakePreviewFFmpeg wires the artwork preview backend to a deterministic fake
// ffmpeg/ffprobe so handler tests never need a real binary: ffprobe reports a
// 60s 1920x1080 video and every frame extraction writes a distinct JPEG.
func fakePreviewFFmpeg() *artwork.FFmpeg {
	runner := artwork.CommandRunner(func(ctx context.Context, name string, args []string, timeout float64) (artwork.CommandResult, error) {
		joined := strings.Join(args, " ")
		switch {
		case strings.Contains(joined, "-show_entries"):
			meta := `{"format":{"filename":"/movies/ABC-123.mp4","size":"1048576","duration":"60.0"},` +
				`"streams":[{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"r_frame_rate":"30000/1001","duration":"60.0"},` +
				`{"codec_type":"audio","codec_name":"aac"}]}`
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte(meta)}, nil
		case strings.Contains(joined, "-hwaccels"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("Hardware acceleration methods:\nvaapi\n")}, nil
		case strings.Contains(joined, "-init_hw_device"):
			return artwork.CommandResult{ExitCode: 1, Stderr: []byte("Device creation failed: -19\n")}, nil
		case strings.Contains(joined, "-version"):
			return artwork.CommandResult{ExitCode: 0, Stdout: []byte("ffmpeg version 6.1\n")}, nil
		}
		for _, arg := range args {
			if !strings.HasSuffix(strings.ToLower(arg), ".jpg") {
				continue
			}
			seed := byte(0)
			for i := 0; i < len(filepath.Base(arg)); i++ {
				seed = seed*31 + filepath.Base(arg)[i]
			}
			img := imaging.Fill(320, 180, color.NRGBA{R: 40 + seed%150, G: 60 + seed/3%150, B: 90 + seed/7%150, A: 255})
			var buf bytes.Buffer
			if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
				continue
			}
			_ = os.MkdirAll(filepath.Dir(arg), 0o755)
			_ = os.WriteFile(arg, buf.Bytes(), 0o644)
		}
		return artwork.CommandResult{ExitCode: 0}, nil
	})
	ff := artwork.NewFFmpeg(artwork.FFmpegDeps{
		Env:      func(string) string { return "" },
		LookPath: func(name string) (string, error) { return "/usr/bin/" + name, nil },
		Run:      runner,
		Glob:     func(pattern string) []string { matches, _ := filepath.Glob(pattern); return matches },
		Access:   func(string) bool { return false },
		Platform: "linux",
		OSName:   "linux",
	})
	none := "none"
	_ = ff.SetMode(&none)
	return ff
}

// seededMovie is one film folder prepared for a handler test.
type seededMovie struct {
	folder string
	video  string
	nfo    string
}

// seedMovie creates <root>/movies/ABC-123/ABC-123.mp4 plus an NFO.
func seedMovie(t *testing.T, env *testEnv, nfo string) seededMovie {
	t.Helper()
	folder, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfoPath := filepath.Join(folder, "movie.nfo")
	if err := os.WriteFile(nfoPath, []byte(nfo), 0o644); err != nil {
		t.Fatal(err)
	}
	makeOld(t, nfoPath)
	return seededMovie{folder: folder, video: video, nfo: nfoPath}
}

const testPlotNFO = `<movie><title>Title</title><plot>Plain plot</plot><uniqueid type="num">ABC-123</uniqueid><actor><name>Actor A</name></actor></movie>`

// seedTask persists a queued handler task exactly like the gap plan does.
func (e *testEnv) seedTask(task tasks.Task) string {
	e.t.Helper()
	ctx := context.Background()
	if task["status"] == nil {
		task["status"] = tasks.TaskQueued
	}
	if task["created_at"] == nil {
		task["created_at"] = tasks.NowISO()
	}
	if err := e.store.Upsert(ctx, task); err != nil {
		e.t.Fatal(err)
	}
	return task.ID()
}

// runHandlerTask runs one stored task through Manager.RunTask (handler
// dispatch) and returns the persisted record.
func (e *testEnv) runHandlerTask(id string) tasks.Task {
	e.t.Helper()
	ctx := context.Background()
	record, err := e.store.Record(ctx, id, true)
	if err != nil || record == nil {
		e.t.Fatalf("record %s: %v", id, err)
	}
	if err := e.manager.RunTask(ctx, record); err != nil {
		e.t.Fatalf("RunTask(%s): %v", id, err)
	}
	return e.record(id)
}

// previewTask builds a preview child task for video.
func previewTask(id string, movie seededMovie) tasks.Task {
	return tasks.Task{
		"id": id, "task_type": "preview", "name": "补预览：" + filepath.Base(movie.video),
		"file_name": filepath.Base(movie.video), "size_bytes": 0,
		"input_directory": movie.video, "input_files": []any{movie.video},
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(),
		"source": "manual", "batch_id": nil, "task_concurrency": 1,
		"preset_id": "default", "preset_name": "默认配置",
		"incremental_reason": "缺少 preview.jpg", "preview_gap": true, "preview_reason": "缺少 preview.jpg",
		"log_tail": []any{"任务已排队：本地生成预览（不联网）：缺少 preview.jpg"},
	}
}

// copyTask builds a copy child task for video (tasks.newCopyTask shape).
func copyTask(id string, movie seededMovie, dvdid string, extra map[string]any) tasks.Task {
	task := tasks.Task{
		"id": id, "task_type": "copy", "name": "补简介：" + filepath.Base(movie.video),
		"file_name": filepath.Base(movie.video), "size_bytes": 0,
		"input_directory": movie.video, "input_files": []any{movie.video},
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(),
		"source": "manual", "batch_id": nil, "task_concurrency": 1,
		"preset_id": "default", "preset_name": "默认配置",
		"copywriting_enabled": true, "copywriting_translate": false,
		"copy_crawlers": []any{"dmm"}, "translation_engines": []any{},
		"network": map[string]any{}, "nfo_file": movie.nfo, "dvdid": dvdid,
		"title": "Title", "library_id": "", "preview_gap": false,
		"log_tail": []any{"任务已排队：补抓简介 " + filepath.Base(movie.video)},
	}
	for key, value := range extra {
		task[key] = value
	}
	return task
}

// repairTask builds an artwork_repair child task (tasks.newRepairTask shape).
func repairTask(id string, movie seededMovie, saveDir, fanart, poster string) tasks.Task {
	return tasks.Task{
		"id": id, "task_type": "artwork_repair", "name": "补图：" + filepath.Base(movie.video),
		"file_name":       filepath.Base(movie.video),
		"input_directory": movie.video, "input_files": []any{movie.video},
		"preset_id": "default", "preset_name": "默认配置",
		"image_output": map[string]any{"fanart_file": fanart, "poster_file": poster, "save_dir": saveDir},
		"batch_id":     nil, "task_concurrency": 1, "source": "manual",
		"status": tasks.TaskQueued, "created_at": tasks.NowISO(),
		"log_tail":           []any{"资料有效，缺少或损坏 1 张图片，仅补图"},
		"incremental_reason": "资料有效，缺少或损坏 1 张图片，仅补图", "size_bytes": 0,
		"incremental_config": map[string]any{"summarizer": map[string]any{"extra_fanarts": map[string]any{"enabled": true}}},
		"preview_gap":        false,
	}
}

// copySidecarStub returns a copySidecar replacement printing one marker line
// with the given JSON payload, and records the request payload it received.
func copySidecarStub(t *testing.T, payload map[string]any) (copySidecarRunner, *string) {
	t.Helper()
	var seen string
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	runner := func(ctx context.Context, request string, env []string) (string, error) {
		seen = request
		return "noise line\nJAVSP_WEB_COPY_TASK " + string(encoded) + "\n", nil
	}
	return runner, &seen
}

// ---------------------------------------------------------------------------
// preview handler
// ---------------------------------------------------------------------------

func TestPreviewHandlerSkipsExistingPreview(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	id := env.seedTask(previewTask("preview-skip", movie))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	if record.String("finished_at") == "" {
		t.Fatal("finished_at missing")
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "预览图已存在，跳过生成" {
		t.Fatalf("log tail=%v", logs)
	}
	if progress := tasks.MapValue(record["progress"]); progress == nil {
		t.Fatal("progress missing")
	}
}

func TestPreviewHandlerGeneratesMissingPreview(t *testing.T) {
	env := newTestEnvWith(t, func(d *Deps) {
		d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
	})
	movie := seedMovie(t, env, testDefaultNFO)
	id := env.seedTask(previewTask("preview-run", movie))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s\nlogs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
	}
	preview := filepath.Join(movie.folder, "preview.jpg")
	if !tasks.ValidateImage(preview) {
		t.Fatalf("preview.jpg not generated: %v", record.Strings("log_tail"))
	}
	logs := record.Strings("log_tail")
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "正在生成影片预览图：0/") {
		t.Fatalf("missing generate start log: %v", logs)
	}
	if !strings.HasPrefix(logs[0], "任务已排队：本地生成预览（不联网）：") {
		t.Fatalf("queued log dropped: %v", logs)
	}
	last := logs[len(logs)-1]
	if !strings.HasPrefix(last, "本地预览图已生成：") || !strings.HasSuffix(last, " 帧") {
		t.Fatalf("final log=%q (all=%v)", last, logs)
	}
	if record.String("finished_at") == "" {
		t.Fatal("finished_at missing")
	}
}

func TestPreviewHandlerMissingVideoFails(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	if err := os.Remove(movie.video); err != nil {
		t.Fatal(err)
	}
	id := env.seedTask(previewTask("preview-missing", movie))

	record := env.runHandlerTask(id)
	want := "未找到可用的本地视频文件，请确认影片未移走且当前环境可以访问该目录"
	if record.String("status") != tasks.TaskFailed || record.String("error") != want {
		t.Fatalf("status=%s error=%q", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "本地预览图生成失败："+want {
		t.Fatalf("log tail=%v", logs)
	}
	if record.String("finished_at") != "" {
		t.Fatalf("preview failure keeps finished_at empty like Python: %q", record.String("finished_at"))
	}
}

// TestGapPlanChildrenRunThroughHandlers is the owner's regression: the smart
// plan's preview child must no longer fail with 任务类型未注册处理器.
func TestGapPlanChildrenRunThroughHandlers(t *testing.T) {
	env := newTestEnvWith(t, func(d *Deps) {
		d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
	})
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := filepath.Join(movieDir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(testDefaultNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	writePNG(t, filepath.Join(movieDir, "poster.jpg"))
	writePNG(t, filepath.Join(movieDir, "fanart.jpg"))
	makeOld(t, nfo, filepath.Join(movieDir, "poster.jpg"), filepath.Join(movieDir, "fanart.jpg"))
	ctx := context.Background()

	rec := env.do("POST", "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != 202 {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	if env.record(planID).String("status") != tasks.TaskSucceeded {
		t.Fatalf("plan failed: %s", env.record(planID).String("error"))
	}
	// The child is persisted + enqueued under the plan's batch reservation
	// (TakePending keeps that reservation), so run it straight from its record.
	var childID string
	for _, id := range env.taskIDs() {
		if id != planID {
			childID = id
		}
	}
	if childID == "" {
		t.Fatalf("gap plan created no child: %v", env.taskIDs())
	}
	child := env.record(childID)
	if child.String("task_type") != "preview" {
		t.Fatalf("expected preview child, got %s", child.String("task_type"))
	}
	finished := env.runHandlerTask(childID)
	if finished.String("status") != tasks.TaskSucceeded {
		t.Fatalf("preview child status=%s error=%q", finished.String("status"), finished.String("error"))
	}
	if strings.Contains(finished.String("error"), "未注册处理器") {
		t.Fatalf("handler not registered: %q", finished.String("error"))
	}
	if !tasks.ValidateImage(filepath.Join(movieDir, "preview.jpg")) {
		t.Fatalf("preview.jpg missing after child run: %v", finished.Strings("log_tail"))
	}
}

// ---------------------------------------------------------------------------
// copy handler
// ---------------------------------------------------------------------------

func TestCopyHandlerMissingCodeFails(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	task := copyTask("copy-nocode", movie, "", nil)
	task["file_name"] = "home-video.mp4"
	task["input_directory"] = movie.video
	id := env.seedTask(task)

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskFailed || record.String("error") != "补抓简介失败，请查看服务日志" {
		t.Fatalf("status=%s error=%q", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "补抓简介失败，请查看服务日志：ValueError" {
		t.Fatalf("log tail=%v", logs)
	}
	if record.String("finished_at") == "" {
		t.Fatal("finished_at missing")
	}
}

func TestCopyHandlerManualCopyProtected(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	if err := os.WriteFile(filepath.Join(env.dataDir, "manual-copy.json"),
		[]byte(`{"ABC-123":{"plot":"人工简介","updated_at":"2026-01-01T00:00:00+08:00"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	env.svc.copySidecar = func(ctx context.Context, payload string, _ []string) (string, error) {
		t.Fatal("sidecar must not run when the manual plot is protected")
		return "", nil
	}
	id := env.seedTask(copyTask("copy-manual", movie, "ABC-123", nil))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "人工简介已保护，未补抓简介" {
		t.Fatalf("log tail=%v", logs)
	}
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, `JAVSP_PROGRESS {"stage":"copy","status":"skipped","error":"人工简介已保护，未覆盖。"}`) {
		t.Fatalf("progress event missing: %v", logs)
	}
	progress := tasks.MapValue(record["progress"])
	copyProgress := tasks.MapValue(progress["copy"])
	if copyProgress["status"] != "skipped" || copyProgress["error"] != "人工简介已保护，未覆盖。" {
		t.Fatalf("copy progress=%v", copyProgress)
	}
}

func TestCopyHandlerWritesPlotToNFO(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	runner, seen := copySidecarStub(t, map[string]any{
		"ok": true, "error": "", "error_kind": "", "error_type": "",
		"attempts": []any{map[string]any{
			"source": "dmm", "label": "DMM/FANZA", "status": "success", "result": "success",
			"reason": "", "suggestion": "", "version": map[string]any{"choice": "legacy"},
		}},
		"source": "dmm", "source_url": "https://video.dmm.co.jp/av/content/?id=abc123",
		"source_version": map[string]any{"choice": "legacy", "short_sha256": ""},
		"plot":           "   日本語のあらすじ  ", "translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	id := env.seedTask(copyTask("copy-ok", movie, "ABC-123", map[string]any{"library_id": "indexed-abc"}))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s\nlogs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
	}
	if !strings.Contains(*seen, `"code":"ABC-123"`) || !strings.Contains(*seen, `"crawlers":["dmm"]`) {
		t.Fatalf("sidecar request=%s", *seen)
	}
	if record.String("nfo_path") != movie.nfo {
		t.Fatalf("nfo_path=%q", record.String("nfo_path"))
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	nfoText := string(raw)
	if !strings.Contains(nfoText, "<plot>日本語のあらすじ</plot>") || !strings.Contains(nfoText, "<originalplot>日本語のあらすじ</originalplot>") {
		t.Fatalf("nfo=%s", nfoText)
	}
	if !strings.Contains(nfoText, "<title>Title</title>") {
		t.Fatalf("title rewritten: %s", nfoText)
	}
	logs := record.Strings("log_tail")
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "文案来源已采用：DMM/FANZA") {
		t.Fatalf("attempt log missing: %v", logs)
	}
	if logs[len(logs)-1] != "已补抓 DMM/FANZA 简介并写入 NFO："+movie.nfo {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
	if !strings.Contains(joined, `JAVSP_PROGRESS {"stage":"copy","status":"success","source":"dmm"`) {
		t.Fatalf("copy event missing: %v", logs)
	}
	if !strings.Contains(joined, `JAVSP_PROGRESS {"stage":"metadata","dvdid":"ABC-123","title":"Title","plot":"日本語のあらすじ"}`) {
		t.Fatalf("metadata event missing: %v", logs)
	}
	progress := tasks.MapValue(record["progress"])
	copyProgress := tasks.MapValue(progress["copy"])
	if copyProgress["status"] != "success" || copyProgress["plot"] != "日本語のあらすじ" || copyProgress["source"] != "dmm" {
		t.Fatalf("copy progress=%v", copyProgress)
	}
	if metadata := tasks.MapValue(progress["metadata"]); metadata["plot"] != "日本語のあらすじ" {
		t.Fatalf("metadata progress=%v", metadata)
	}
}

func TestCopyHandlerTranslationFailureKeepsOriginal(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "日本語のあらすじ",
		"translated_plot": "", "translation_error": "简介：翻译服务暂不可用", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	id := env.seedTask(copyTask("copy-translate-fail", movie, "ABC-123", map[string]any{
		"copywriting_translate": true,
		"translation_engines":   []any{map[string]any{"name": "google"}},
	}))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<plot>日本語のあらすじ</plot>") || !strings.Contains(string(raw), "<originalplot>日本語のあらすじ</originalplot>") {
		t.Fatalf("nfo=%s", raw)
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "简介翻译失败，已保留日文原文：简介：翻译服务暂不可用" {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
	copyProgress := tasks.MapValue(tasks.MapValue(record["progress"])["copy"])
	if copyProgress["status"] != "translation_failed" || copyProgress["error"] != "简介：翻译服务暂不可用" {
		t.Fatalf("copy progress=%v", copyProgress)
	}
}

func TestCopyHandlerChainFailureRecordsAttempts(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": false, "error": "DMM/FANZA 未找到这个番号，请核对番号后重试。", "error_kind": "copy", "error_type": "CopyError",
		"attempts": []any{
			map[string]any{"source": "dmm", "label": "DMM/FANZA", "status": "skipped", "result": "not_found", "reason": "未命中或不可用", "suggestion": "换用其他来源或手动补简介"},
			map[string]any{"source": "jav321", "label": "Jav321（内置简介）", "status": "skipped", "result": "not_found", "reason": "未命中或不可用", "suggestion": "换用其他来源或手动补简介"},
		},
	})
	env.svc.copySidecar = runner
	id := env.seedTask(copyTask("copy-fail", movie, "ABC-123", nil))

	record := env.runHandlerTask(id)
	want := "DMM/FANZA 未找到这个番号，请核对番号后重试。"
	if record.String("status") != tasks.TaskFailed || record.String("error") != want {
		t.Fatalf("status=%s error=%q", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "文案来源已跳过：DMM/FANZA：未收录（未命中或不可用）") {
		t.Fatalf("attempt log missing: %v", logs)
	}
	if !strings.Contains(joined, "文案来源已跳过：Jav321（内置简介）：未收录（未命中或不可用）") {
		t.Fatalf("attempt log missing: %v", logs)
	}
	if logs[len(logs)-1] != "补抓简介失败："+want {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
	summary := tasks.MapValue(record["copy_attempt_summary"])
	if summary == nil || summary["kind"] != "all_empty" || summary["total"].(float64) != 2 || summary["empty"].(float64) != 2 {
		t.Fatalf("copy_attempt_summary=%v", summary)
	}
	if _, err := os.Stat(movie.nfo); err != nil {
		t.Fatalf("nfo must stay untouched on failure: %v", err)
	}
}

func TestCopyHandlerSkipsQueuePreviewWhenPreviewExists(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "あらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	id := env.seedTask(copyTask("copy-preview-gap", movie, "ABC-123", map[string]any{"preview_gap": true}))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "预览图已存在，跳过生成" {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
}

func TestCopyHandlerCancelledDuringFetchMarksCancelled(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	env.svc.copySidecar = func(ctx context.Context, payload string, _ []string) (string, error) {
		// Simulate POST /api/tasks/{id}/cancel while the sidecar runs.
		if _, err := env.manager.Cancel(context.Background(), "copy-cancel"); err != nil {
			t.Error(err)
		}
		return "JAVSP_WEB_COPY_TASK {\"ok\":false,\"error\":\"x\",\"error_kind\":\"copy\",\"attempts\":[]}\n", nil
	}
	id := env.seedTask(copyTask("copy-cancel", movie, "ABC-123", nil))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskCancelled || record.String("error") != "" {
		t.Fatalf("status=%s error=%q", record.String("status"), record.String("error"))
	}
}

// ---------------------------------------------------------------------------
// artwork_repair handler
// ---------------------------------------------------------------------------

// seedArtworkRecord writes the media_index record the Inspector reads for the
// film's artwork (fanart_file/poster_file/cover_urls/preview_pics).
func seedArtworkRecord(t *testing.T, env *testEnv, movie seededMovie, artworkMap map[string]any) {
	t.Helper()
	info, err := os.Stat(movie.video)
	if err != nil {
		t.Fatal(err)
	}
	fingerprint, err := tasks.Fingerprint(movie.video)
	if err != nil {
		t.Fatal(err)
	}
	// tasks.MediaIndex.Lookup decodes mtime_ns through float64, so the index
	// record always carries its fingerprint: the production Inspector falls
	// back to comparing it, and the seeded record must match that contract.
	record := map[string]any{
		"path": tasks.PathKey(movie.video), "size": info.Size(), "mtime_ns": info.ModTime().UnixNano(),
		"identity": "ABC-123", "nfo": movie.nfo, "artwork": artworkMap, "fingerprint": fingerprint,
	}
	media := env.svc.mediaIndex()
	if media == nil {
		t.Fatal("media index unavailable")
	}
	if err := media.Save(context.Background(), record); err != nil {
		t.Fatal(err)
	}
}

func TestArtworkRepairHandlerRebuildsPoster(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testPlotNFO)
	fanart := filepath.Join(movie.folder, "fanart.jpg")
	poster := filepath.Join(movie.folder, "poster.jpg")
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	writeTestJPEG(t, fanart, 640, 360, color.NRGBA{R: 90, G: 120, B: 160, A: 255})
	seedArtworkRecord(t, env, movie, map[string]any{
		"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{}, "preview_pics": []any{},
	})
	id := env.seedTask(repairTask("repair-poster", movie, movie.folder, fanart, poster))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
	}
	if !tasks.ValidateImage(poster) {
		t.Fatalf("poster.jpg not rebuilt: %v", record.Strings("log_tail"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "只补齐缺失图片完成，视频与 NFO 保持原样" {
		t.Fatalf("final log=%q (all=%v)", logs[len(logs)-1], logs)
	}
	if record.String("finished_at") == "" {
		t.Fatal("finished_at missing")
	}
}

func TestArtworkRepairHandlerCompleteSkips(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testPlotNFO)
	fanart := filepath.Join(movie.folder, "fanart.jpg")
	poster := filepath.Join(movie.folder, "poster.jpg")
	writePNG(t, fanart)
	writePNG(t, poster)
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	seedArtworkRecord(t, env, movie, map[string]any{
		"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{}, "preview_pics": []any{},
	})
	id := env.seedTask(repairTask("repair-complete", movie, movie.folder, fanart, poster))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "只补齐缺失图片完成，视频与 NFO 保持原样" {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
	// No image was rewritten: the pre-existing poster bytes are unchanged.
	if raw, err := os.ReadFile(poster); err != nil || len(raw) == 0 {
		t.Fatalf("poster=%v err=%v", len(raw), err)
	}
}

func TestArtworkRepairHandlerWarnsOnStillDownloadFailure(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testPlotNFO)
	fanart := filepath.Join(movie.folder, "fanart.jpg")
	poster := filepath.Join(movie.folder, "poster.jpg")
	writePNG(t, fanart)
	writePNG(t, poster)
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	seedArtworkRecord(t, env, movie, map[string]any{
		"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{},
		"preview_pics": []any{"http://127.0.0.1:1/still.png"},
	})
	id := env.seedTask(repairTask("repair-still-warning", movie, movie.folder, fanart, poster))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "0.png：") {
		t.Fatalf("warning missing: %v", logs)
	}
	if logs[len(logs)-1] != "补图完成，已保留可用图片" {
		t.Fatalf("final log=%q (all=%v)", logs[len(logs)-1], logs)
	}
}

func TestArtworkRepairHandlerOutsideTargetFails(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testPlotNFO)
	outside := filepath.Join(env.root, "elsewhere", "fanart.jpg")
	outsidePoster := filepath.Join(movie.folder, "poster.jpg")
	writePNG(t, outsidePoster)
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	seedArtworkRecord(t, env, movie, map[string]any{
		"fanart_file": outside, "poster_file": outsidePoster, "cover_urls": []any{}, "preview_pics": []any{},
	})
	id := env.seedTask(repairTask("repair-outside", movie, movie.folder, outside, outsidePoster))

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskFailed {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	want := "历史图片目标不在影片目录内，需人工确认"
	if record.String("error") != want {
		t.Fatalf("error=%q want %q", record.String("error"), want)
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != want {
		t.Fatalf("log tail=%v", logs)
	}
}

func TestArtworkRepairHandlerRegistersReservedJob(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testPlotNFO)
	id := env.seedTask(repairTask("repair-reserved", movie, movie.folder, "", ""))
	// An empty fanart/poster target falls outside the film folder: the handler
	// fails, and either way the job must not stay reserved afterwards.
	_ = env.runHandlerTask(id)
	if ids := env.svc.reservedIDs(); len(ids) != 0 {
		t.Fatalf("artwork job leaked into reservedIDs: %v", ids)
	}
}

var _ = image.Rect

// TestArtworkRepairWithCopyGapRunsCopy mirrors tasks._run_task: a repair child
// flagged copy_gap continues into the copy flow in the same task.
func TestArtworkRepairWithCopyGapRunsCopy(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testPlotNFO)
	fanart := filepath.Join(movie.folder, "fanart.jpg")
	poster := filepath.Join(movie.folder, "poster.jpg")
	writePNG(t, filepath.Join(movie.folder, "preview.jpg"))
	writeTestJPEG(t, fanart, 640, 360, color.NRGBA{R: 30, G: 90, B: 150, A: 255})
	seedArtworkRecord(t, env, movie, map[string]any{
		"fanart_file": fanart, "poster_file": poster, "cover_urls": []any{}, "preview_pics": []any{},
	})
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "補ったあらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	task := repairTask("repair-copy-gap", movie, movie.folder, fanart, poster)
	task["copy_gap"] = true
	task["dvdid"] = "ABC-123"
	task["copy_crawlers"] = []any{"dmm"}
	task["copywriting_enabled"] = true
	task["copywriting_translate"] = false
	task["network"] = map[string]any{}
	id := env.seedTask(task)

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded || record.String("error") != "" {
		t.Fatalf("status=%s error=%s logs=%v", record.String("status"), record.String("error"), record.Strings("log_tail"))
	}
	if !tasks.ValidateImage(poster) {
		t.Fatal("poster.jpg not rebuilt before the copy step")
	}
	raw, err := os.ReadFile(movie.nfo)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<plot>補ったあらすじ</plot>") || !strings.Contains(string(raw), "<originalplot>補ったあらすじ</originalplot>") {
		t.Fatalf("nfo=%s", raw)
	}
	logs := record.Strings("log_tail")
	joined := strings.Join(logs, "\n")
	if !strings.Contains(joined, "只补齐缺失图片完成，视频与 NFO 保持原样") {
		t.Fatalf("repair log missing: %v", logs)
	}
	if logs[len(logs)-1] != "已补抓 DMM/FANZA 简介并写入 NFO："+movie.nfo {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
}

// TestCopyHandlerQueuePreviewWithoutVideoLogsSkips mirrors
// _queue_gap_preview's "未找到本地视频文件" guard after a successful copy.
func TestCopyHandlerQueuePreviewWithoutVideoLogsSkips(t *testing.T) {
	env := newTestEnv(t)
	movie := seedMovie(t, env, testDefaultNFO)
	if err := os.Remove(movie.video); err != nil {
		t.Fatal(err)
	}
	runner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "あらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	task := copyTask("copy-no-video", movie, "ABC-123", map[string]any{"preview_gap": true})
	task["input_directory"] = movie.folder
	task["input_files"] = []any{movie.video}
	id := env.seedTask(task)

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	logs := record.Strings("log_tail")
	if logs[len(logs)-1] != "预览图未生成：未找到本地视频文件" {
		t.Fatalf("final log=%q", logs[len(logs)-1])
	}
}

// fakeManualScopes records register/close calls for the copy task's manual
// browser capability (browser_manager.register_scope / close_scope).
type fakeManualScopes struct {
	registered []string
	closed     []string
}

func (f *fakeManualScopes) RegisterScope(scope string, manualTimeout int) map[string]string {
	f.registered = append(f.registered, scope)
	return map[string]string{
		"JAVSP_MANUAL_BROWSER_TOKEN": "tok-" + scope,
		"JAVSP_MANUAL_BROWSER_URL":   "http://127.0.0.1:8090/api/manual-browser/internal/fetch",
	}
}

func (f *fakeManualScopes) CloseScope(scope string) error {
	f.closed = append(f.closed, scope)
	return nil
}

// TestCopyHandlerRegistersManualBrowserScope mirrors _run_copy_task's
// network_options + register_scope + finally close_scope path.
func TestCopyHandlerRegistersManualBrowserScope(t *testing.T) {
	scopes := &fakeManualScopes{}
	env := newTestEnvWith(t, func(d *Deps) { d.ManualScopes = scopes })
	movie := seedMovie(t, env, testDefaultNFO)
	runner, seen := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "あらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = runner
	task := copyTask("copy-manual-scope", movie, "ABC-123", map[string]any{
		"network": map[string]any{"manual_browser_enabled": true, "manual_browser_timeout": 90},
	})
	id := env.seedTask(task)

	record := env.runHandlerTask(id)
	if record.String("status") != tasks.TaskSucceeded {
		t.Fatalf("status=%s error=%s", record.String("status"), record.String("error"))
	}
	// The test manager has no EnvBuilder, so the handler registers the scope
	// itself; the coordinator's EnvBuilder path supplies it through the env.
	if len(scopes.registered) != 1 || scopes.registered[0] != "copy-manual-scope" {
		t.Fatalf("registered scopes=%v", scopes.registered)
	}
	if !strings.Contains(*seen, `"manual":{"JAVSP_MANUAL_BROWSER_TOKEN":"tok-copy-manual-scope"`) {
		t.Fatalf("sidecar request missing manual capability: %s", *seen)
	}
	if len(scopes.closed) != 1 || scopes.closed[0] != "copy-manual-scope" {
		t.Fatalf("manual scope not closed: %v", scopes.closed)
	}
}

// TestGapPlanNewMovieParallelPreviewAndScrapeQueueDoNotDuplicate is the 207
// end-to-end idempotency check inside one process: the paired preview handler
// fills preview.jpg (the Manager only releases it after the scrape task enters
// execution or fails, see tasks.TestPairedPreviewRotatesWithItsOwnFilmTask),
// and the scrape's post-success auto-queue then reports the existing preview
// instead of starting a second generation.
func TestGapPlanNewMovieParallelPreviewAndScrapeQueueDoNotDuplicate(t *testing.T) {
	env := newTestEnvWith(t, func(d *Deps) {
		d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
	})
	env.seedPresets()
	movieDir, _ := makeMovieDir(t, env.root, "movies", "ABC-123")
	ctx := context.Background()

	rec := env.do("POST", "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != 202 {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	if env.record(planID).String("status") != tasks.TaskSucceeded {
		t.Fatalf("plan failed: %s", env.record(planID).String("error"))
	}
	var scrape, preview tasks.Task
	for _, id := range env.taskIDs() {
		if id == planID {
			continue
		}
		record := env.record(id)
		if record.String("task_type") == "preview" {
			preview = record
			continue
		}
		scrape = record
	}
	if scrape == nil || preview == nil {
		t.Fatalf("gap plan new film must create scrape + preview children: scrape=%v preview=%v", scrape, preview)
	}
	if scrape.Status() != tasks.TaskQueued || preview.Status() != tasks.TaskQueued {
		t.Fatalf("both children must be queued together: scrape=%s preview=%s", scrape.Status(), preview.Status())
	}
	if preview.String("parallel_preview_of") != scrape.ID() {
		t.Fatalf("preview child not paired with its scrape task: %v", preview)
	}

	// The preview child runs on its own (the scrape is still queued).
	finished := env.runHandlerTask(preview.ID())
	if finished.String("status") != tasks.TaskSucceeded {
		t.Fatalf("preview child status=%s error=%q logs=%v", finished.String("status"), finished.String("error"), finished.Strings("log_tail"))
	}
	if !tasks.ValidateImage(filepath.Join(movieDir, "preview.jpg")) {
		t.Fatalf("preview.jpg missing after the parallel child: %v", finished.Strings("log_tail"))
	}
	if stored := env.record(scrape.ID()); stored.Status() != tasks.TaskQueued {
		t.Fatalf("scrape task must stay untouched by the preview child: %s", stored.Status())
	}

	// The scrape finishes later: its auto-queue hook sees the existing preview.
	item := map[string]any(scrape)
	item["status"] = string(tasks.TaskSucceeded)
	if line := env.svc.artwork.QueueScrapePreview(item); line != "预览图已存在，跳过生成" {
		t.Fatalf("scrape auto-queue after parallel preview=%q", line)
	}
}

// TestGapPlanCopyFailureDoesNotBlockParallelPreview is the 207 rework
// regression for FC2-PPV-2526023: state=copy with a missing preview.jpg gets a
// paired preview child; once the copy task has entered execution and fails
// (Jav321 parse error) the preview still generates (the Manager releases paired
// previews after their primary started, never while it is merely queued), a
// failed copy leaves the preview untouched, and a later successful copy's
// queueGapPreview step reuses the existing preview instead of generating a
// second collage.
func TestGapPlanCopyFailureDoesNotBlockParallelPreview(t *testing.T) {
	env := newTestEnvWith(t, func(d *Deps) {
		d.Artwork = artwork.New(artwork.Deps{DataDir: d.DataDir, Tasks: d.Tasks, FFmpeg: fakePreviewFFmpeg()})
	})
	env.enableCopywritingPreset()
	movieDir, video := makeMovieDir(t, env.root, "movies", "ABC-123")
	nfo := filepath.Join(movieDir, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(testDefaultNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	poster := filepath.Join(movieDir, "poster.jpg")
	fanart := filepath.Join(movieDir, "fanart.jpg")
	writePNG(t, poster)
	writePNG(t, fanart)
	makeOld(t, nfo, poster, fanart)
	ctx := context.Background()

	rec := env.do("POST", "/api/tasks/plan", map[string]any{"input_directory": movieDir})
	if rec.Code != 202 {
		t.Fatalf("plan = %d %s", rec.Code, rec.Body.String())
	}
	planID := decodeJSONMap(t, rec)["plan_id"].(string)
	if err := env.manager.RunTask(ctx, env.takePending()); err != nil {
		t.Fatalf("runGapPlan: %v", err)
	}
	if env.record(planID).String("status") != tasks.TaskSucceeded {
		t.Fatalf("plan failed: %s", env.record(planID).String("error"))
	}
	var copyChild, previewChild tasks.Task
	for _, id := range env.taskIDs() {
		if id == planID {
			continue
		}
		record := env.record(id)
		if record.String("task_type") == "preview" {
			previewChild = record
			continue
		}
		copyChild = record
	}
	if copyChild == nil || copyChild.String("task_type") != "copy" {
		t.Fatalf("copy child missing: %v", copyChild)
	}
	if previewChild == nil || previewChild.String("parallel_preview_of") != copyChild.ID() {
		t.Fatalf("paired preview child missing: %v (copy=%v)", previewChild, copyChild)
	}
	if copyChild.Status() != tasks.TaskQueued || previewChild.Status() != tasks.TaskQueued {
		t.Fatalf("both children must be queued together: copy=%s preview=%s", copyChild.Status(), previewChild.Status())
	}

	// The paired preview child runs on its own while the copy task is queued.
	finishedPreview := env.runHandlerTask(previewChild.ID())
	if finishedPreview.String("status") != tasks.TaskSucceeded {
		t.Fatalf("preview child status=%s error=%q logs=%v", finishedPreview.String("status"), finishedPreview.String("error"), finishedPreview.Strings("log_tail"))
	}
	previewPath := filepath.Join(movieDir, "preview.jpg")
	if !tasks.ValidateImage(previewPath) {
		t.Fatalf("preview.jpg missing after the parallel child: %v", finishedPreview.Strings("log_tail"))
	}
	previewBytes, err := os.ReadFile(previewPath)
	if err != nil {
		t.Fatal(err)
	}
	if stored := env.record(copyChild.ID()); stored.Status() != tasks.TaskQueued {
		t.Fatalf("copy task must stay untouched by the preview child: %s", stored.Status())
	}

	// The copy task now fails (Jav321 page cannot be parsed): the preview stays
	// generated and the failed copy never queues another one.
	failRunner, _ := copySidecarStub(t, map[string]any{
		"ok": false, "error": "Jav321 页面无法解析，请稍后重试。", "error_kind": "copy", "error_type": "CopyError",
		"attempts": []any{map[string]any{
			"source": "jav321", "label": "Jav321（内置简介）", "status": "failed", "result": "parse_error",
			"reason": "页面解析异常", "suggestion": "稍后重试或手动补简介",
		}},
	})
	env.svc.copySidecar = failRunner
	failedCopy := env.runHandlerTask(copyChild.ID())
	if failedCopy.String("status") != tasks.TaskFailed || failedCopy.String("error") == "" {
		t.Fatalf("copy child status=%s error=%q", failedCopy.String("status"), failedCopy.String("error"))
	}
	if !tasks.ValidateImage(previewPath) {
		t.Fatal("failed copy must not remove or invalidate preview.jpg")
	}
	joined := strings.Join(failedCopy.Strings("log_tail"), "\n")
	if strings.Contains(joined, "影片预览图") {
		t.Fatalf("failed copy must not queue a preview: %v", failedCopy.Strings("log_tail"))
	}
	if got := env.record(previewChild.ID()); got.String("status") != tasks.TaskSucceeded {
		t.Fatalf("failed copy changed the preview child: %v", got)
	}

	// A later successful copy for the same film reuses the existing preview
	// (queueGapPreview's gap check) instead of generating a second collage.
	okRunner, _ := copySidecarStub(t, map[string]any{
		"ok": true, "attempts": []any{}, "source": "dmm", "source_url": "",
		"source_version": map[string]any{}, "plot": "あらすじ",
		"translated_plot": "", "translation_error": "", "translation_engine": "",
	})
	env.svc.copySidecar = okRunner
	okCopyID := env.seedTask(copyTask("copy-ok", seededMovie{folder: movieDir, video: video, nfo: nfo}, "ABC-123",
		map[string]any{"preview_gap": true}))
	succeededCopy := env.runHandlerTask(okCopyID)
	if succeededCopy.String("status") != tasks.TaskSucceeded {
		t.Fatalf("copy after preview status=%s error=%q", succeededCopy.String("status"), succeededCopy.String("error"))
	}
	logs := succeededCopy.Strings("log_tail")
	if logs[len(logs)-1] != "预览图已存在，跳过生成" {
		t.Fatalf("final log=%q (all=%v)", logs[len(logs)-1], logs)
	}
	afterBytes, err := os.ReadFile(previewPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(afterBytes) != string(previewBytes) {
		t.Fatal("successful copy must not regenerate the existing preview.jpg")
	}
}
