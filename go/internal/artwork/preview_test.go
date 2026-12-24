package artwork

import (
	"context"
	"image/color"
	"math"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"javsp-go/internal/imaging"
)

func TestPreviewPublicStatusStateMachine(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)

	// No state -> missing.
	status := f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "missing" || status.String("stage") != "missing" || intOf(mustGet(status, "columns"), 0) != 4 {
		t.Errorf("initial status = %v", status)
	}

	// A pre-existing manual preview.jpg is served as done without a state record.
	manual := filepath.Join(f.saveDir, previewName)
	writeJPEGFile(t, manual, 640, 480, color.NRGBA{R: 50, G: 60, B: 70, A: 255})
	status = f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), -1) != 0 || status.String("stage") != "done" {
		t.Errorf("manual preview status = %v", status)
	}
	if got := f.service.previewPath(f.taskID, item); got != manual {
		t.Errorf("previewPath = %q, want manual %q", got, manual)
	}
	_ = os.Remove(manual)

	// Pending/running states are surfaced as-is (columns clamped/defaulted).
	f.service.writePreviewState(f.taskID, map[string]any{"status": "pending", "stage": "queued", "columns": 4})
	status = f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "pending" || status.String("stage") != "queued" || intOf(mustGet(status, "columns"), 0) != 4 {
		t.Errorf("pending status = %v", status)
	}
	if got := status.String("error"); got != "" {
		t.Errorf("pending error = %q", got)
	}
	f.service.writePreviewState(f.taskID, map[string]any{"status": "running", "stage": "extract", "frames_done": 2, "frames_total": 5, "columns": 3})
	status = f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "running" || intOf(mustGet(status, "frames_done"), -1) != 2 || intOf(mustGet(status, "frames_total"), -1) != 5 || intOf(mustGet(status, "columns"), -1) != 3 {
		t.Errorf("running status = %v", status)
	}

	// Done record is only valid while the source/fingerprint/target still match.
	target := filepath.Join(f.dataDir, "preview-cache", "done-target.jpg")
	writeJPEGFile(t, target, 100, 80, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	source, _ := previewSourceRecord(f.video)
	doneState := map[string]any{
		"status": "done", "stage": "extract", "frames_done": 2, "frames_total": 5, "columns": 3,
		"source": source, "task_fingerprint": previewTaskFingerprint(item), "target": target, "error": "",
	}
	f.service.writePreviewState(f.taskID, doneState)
	status = f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), -1) != 2 || intOf(mustGet(status, "frames_total"), -1) != 5 || status.String("stage") != "extract" {
		t.Errorf("done status = %v", status)
	}
	if got := f.service.previewPath(f.taskID, item); got != target {
		t.Errorf("previewPath done = %q, want %q", got, target)
	}
	// Finish writing state with an empty stage: public status reports "done".
	doneState["stage"] = ""
	f.service.writePreviewState(f.taskID, doneState)
	if got := f.service.previewPublicStatus(f.taskID, item).String("stage"); got != "done" {
		t.Errorf("empty done stage = %q, want done", got)
	}
	// Missing target -> missing.
	_ = os.Remove(target)
	if got := f.service.previewPublicStatus(f.taskID, item).String("status"); got != "missing" {
		t.Errorf("missing target status = %q", got)
	}
	// Restore target but change task fingerprint -> missing.
	writeJPEGFile(t, target, 100, 80, color.NRGBA{R: 1, G: 2, B: 3, A: 255})
	doneState["stage"] = "done"
	f.service.writePreviewState(f.taskID, doneState)
	changed := cloneValue(item).(map[string]any)
	changed["task_type"] = "copy"
	if got := f.service.previewPublicStatus(f.taskID, changed).String("status"); got != "missing" {
		t.Errorf("stale fingerprint status = %q", got)
	}
	// Unknown status values never leave the UI polling pending forever.
	f.service.writePreviewState(f.taskID, map[string]any{"status": "weird", "stage": "x"})
	if got := f.service.previewPublicStatus(f.taskID, item).String("status"); got != "missing" {
		t.Errorf("unknown status = %q, want missing", got)
	}
	// A stale record survives as missing even when target file exists.
	if got := f.service.previewPath(f.taskID, item); got != "" {
		t.Errorf("previewPath for unknown state = %q", got)
	}
}

func TestPreviewFrameTotalRangeAndPickPoints(t *testing.T) {
	cases := []struct {
		duration float64
		want     int
	}{{0, 1}, {5, 1}, {30, 13}, {60, 27}, {100, 40}, {10000, 40}}
	for _, c := range cases {
		if got := previewFrameTotal(c.duration); got != c.want {
			t.Errorf("previewFrameTotal(%v) = %d, want %d", c.duration, got, c.want)
		}
	}
	start, end := previewRange(60)
	if start != 3 || end != 57 {
		t.Errorf("previewRange(60) = %v..%v, want 3..57", start, end)
	}
	start, end = previewRange(10)
	if start != 2 || end != 8 {
		t.Errorf("previewRange(10) = %v..%v, want 2..8", start, end)
	}
	rng := rand.New(rand.NewSource(1))
	points := previewPickPoints(0, 10, 0, 4, rng)
	if len(points) != 4 {
		t.Fatalf("previewPickPoints length = %d, want 4", len(points))
	}
	// index 0 of 4 over 0..10: width 2.5, inset min(0.5,1)=0.5 -> [0.5, 2.0]
	for i, point := range points {
		if point < 0.5 || point > 2.0 {
			t.Errorf("point[%d] = %v outside [0.5, 2.0]", i, point)
		}
	}
	// Degenerate segment returns a single point.
	if one := previewPickPoints(5, 5, 0, 4, rng); len(one) != 1 || one[0] != 5 {
		t.Errorf("degenerate points = %v", one)
	}
}

func TestPreviewGenerateQueueAndServe(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newFakeFFmpeg(runner)
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)

	// Before any generation the route returns the Python detail.
	if rec := f.request(t, "GET", "/api/tasks/task-1/preview", nil, ""); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "预览图尚未生成" {
		t.Errorf("preview before generate = %d %s", rec.Code, rec.Body.String())
	}
	if rec := f.request(t, "GET", "/api/tasks/task-1/preview/status", nil, ""); rec.Code != http.StatusOK || decodeJSONBody(t, rec)["status"] != "missing" {
		t.Errorf("status before generate = %d %s", rec.Code, rec.Body.String())
	}

	result, err := f.service.generatePreview(f.taskID, item, true, 4, 15, nil)
	if err != nil {
		t.Fatalf("generatePreview failed: %v", err)
	}
	if result.Status != "done" || result.FramesTotal != 27 || result.FramesDone < 1 || result.Columns != 4 {
		t.Errorf("result = %+v", result)
	}
	wantTarget := filepath.Join(f.saveDir, previewName)
	if result.Path != wantTarget || !fileExists(wantTarget) {
		t.Fatalf("preview target = %q (exists=%v), want %q", result.Path, fileExists(wantTarget), wantTarget)
	}
	cfg, _, err := imaging.DecodeConfigBytes(mustRead(t, wantTarget))
	if err != nil {
		t.Fatalf("preview is not JPEG: %v", err)
	}
	rows := (result.FramesDone + 4 - 1) / 4
	if cfg.Width != 4*320 || cfg.Height != 132+rows*180 {
		t.Errorf("collage dims = %dx%d, want %dx%d", cfg.Width, cfg.Height, 4*320, 132+rows*180)
	}
	state := f.service.loadPreviewState(f.taskID)
	if stringOf(state["status"]) != "done" || stringOf(state["stage"]) != "done" || intOf(state["frames_done"], 0) != result.FramesDone {
		t.Errorf("state = %v", state)
	}
	if stringOf(state["output_digest"]) != fileDigestHex(wantTarget) {
		t.Errorf("output_digest = %v", state["output_digest"])
	}
	if stored := f.repo.getRecord(f.taskID); stringOf(stored["artwork_version"]) == "" || stringOf(stored["artwork_version"]) == stringOf(stored["updated_at"]) {
		t.Errorf("preview generation must move artwork_version forward: %v", stored["artwork_version"])
	}
	status := f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), 0) != result.FramesDone || intOf(mustGet(status, "columns"), 0) != 4 {
		t.Errorf("publicStatus = %v", status)
	}

	rec := f.request(t, "GET", "/api/tasks/task-1/preview", nil, "")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("preview GET = %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if rec.Body.String() != string(mustRead(t, wantTarget)) {
		t.Errorf("preview GET must stream the stored file bytes")
	}
	info, _ := os.Stat(wantTarget)
	_, etag := imaging.Revision(imaging.AbsolutePath(wantTarget), info.ModTime().UnixNano(), info.Size(), "False", "")
	if rec.Header().Get("ETag") != etag {
		t.Errorf("preview ETag = %q, want %q", rec.Header().Get("ETag"), etag)
	}

	// A black first attempt is retried with the next sampled timestamp.
	g := newTestFixture(t)
	runner2 := newFakeFFmpegRunner()
	runner2.blackPrefixes["002"] = true
	g.service.ffmpeg = newFakeFFmpeg(runner2)
	item2 := g.service.getFilmDetail(ctx, g.taskID)
	result2, err := g.service.generatePreview(g.taskID, item2, true, 4, 15, nil)
	if err != nil || result2.FramesDone < 1 {
		t.Fatalf("black retry generate failed: %+v err=%v", result2, err)
	}
	foundRetry := false
	for _, call := range runner2.callsSnapshot() {
		if strings.Contains(call, "002-1.jpg") {
			foundRetry = true
			break
		}
	}
	if !foundRetry {
		t.Errorf("expected a single-frame retry for black frame 002; calls=%d", len(runner2.callsSnapshot()))
	}

	// All-black video reports the Python failure and records a failed state.
	b := newTestFixture(t)
	runner3 := newFakeFFmpegRunner()
	runner3.blackAll = true
	b.service.ffmpeg = newFakeFFmpeg(runner3)
	item3 := b.service.getFilmDetail(ctx, b.taskID)
	if _, err := b.service.generatePreview(b.taskID, item3, true, 4, 15, nil); err == nil || err.Error() != "未能从视频中提取有效画面（可能全黑、近似重复或无法解码）" {
		t.Errorf("all-black error = %v", err)
	}
	failedState := b.service.loadPreviewState(b.taskID)
	if stringOf(failedState["status"]) != "failed" || stringOf(failedState["error"]) != "未能从视频中提取有效画面（可能全黑、近似重复或无法解码）" {
		t.Errorf("failed state = %v", failedState)
	}
	failedStatus := b.service.previewPublicStatus(b.taskID, item3)
	if failedStatus.String("status") != "failed" || failedStatus.String("stage") != "failed" {
		t.Errorf("failed publicStatus = %v", failedStatus)
	}

	// POST queues in the background and returns 202 {"status": "queued"}.
	q := newTestFixture(t)
	q.service.ffmpeg = newFakeFFmpeg(newFakeFFmpegRunner())
	recQueue := q.request(t, "POST", "/api/tasks/task-1/preview", nil, "")
	if recQueue.Code != http.StatusAccepted || decodeJSONBody(t, recQueue)["status"] != "queued" {
		t.Fatalf("queue preview = %d %s", recQueue.Code, recQueue.Body.String())
	}
	// Wait for the explicit terminal status, then for the background worker
	// to finish (slot/film released) before reading status or cleaning up.
	waitFor(t, 30*time.Second, func() bool {
		item := q.service.getFilmDetail(ctx, q.taskID)
		return q.service.previewPublicStatus(q.taskID, item).String("status") == "done"
	}, "queued preview completion")
	waitPreviewBackgroundIdle(t, q.service, 30*time.Second)
	recStatus := q.request(t, "GET", "/api/tasks/task-1/preview/status", nil, "")
	payload := decodeJSONBody(t, recStatus)
	if recStatus.Code != http.StatusOK || payload["status"] != "done" || intOf(payload["frames_done"], 0) < 1 {
		t.Errorf("queued preview status = %v", payload)
	}
	if rec := q.request(t, "POST", "/api/tasks/task-1/preview?columns=99", nil, ""); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("columns=99 status = %d", rec.Code)
	}
	if rec := q.request(t, "POST", "/api/tasks/nope/preview", nil, ""); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "任务不存在" {
		t.Errorf("missing preview task = %d %s", rec.Code, rec.Body.String())
	}
	if rec := q.request(t, "GET", "/api/tasks/nope/preview/status", nil, ""); rec.Code != http.StatusNotFound || decodeJSONBody(t, rec)["detail"] != "任务不存在" {
		t.Errorf("missing preview status task = %d %s", rec.Code, rec.Body.String())
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

var _ = math.Abs
