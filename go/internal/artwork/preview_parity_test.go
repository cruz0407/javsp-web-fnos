package artwork

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image/color"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"javsp-go/internal/imaging"
)

// ---------------------------------------------------------------------------
// Golden fingerprint (local_preview.task_fingerprint)
// ---------------------------------------------------------------------------

// TestPreviewTaskFingerprintGolden pins task_fingerprint against values
// computed by Python 3.12 (testdata/gen_preview_fingerprint.py). The digest
// keeps 32 hex chars and the payload is json.dumps(ensure_ascii=False,
// sort_keys=True); a shorter digest or compact separators would reject every
// preview state written by the Python runtime (NAS migration: the collage
// exists on disk but Go reports "missing" and GET /preview answers 404).
func TestPreviewTaskFingerprintGolden(t *testing.T) {
	cases := []struct {
		name string
		item map[string]any
		want string
	}{
		{
			name: "organized scrape task",
			item: map[string]any{
				"id": "task-1", "task_type": "scrape",
				"input_directory": "/video/ABP-123.mp4",
				"input_files":     []any{"/video/ABP-123.mp4"},
				"file_organizer":  map[string]any{"organized_files": []any{"/out/ABP-123/ABP-123.mp4"}},
				"progress":        map[string]any{"output": map[string]any{"save_dir": "/out/ABP-123"}},
			},
			want: "9b29efc8ff16c1d45d9b27a5bcc5acb1",
		},
		{
			name: "CJK paths, empty entry filtered, save_dir fallback",
			item: map[string]any{
				"id": "任务-2", "task_type": "",
				"input_directory": "/video/中文 目录/FC2-1234567.mp4",
				"input_files":     []any{"/video/中文 目录/FC2-1234567.mp4", ""},
				"save_dir":        "/out/中文",
			},
			want: "8ea45bf84c436de897b64ceed0468ec4",
		},
		{
			name: "empty item",
			item: map[string]any{},
			want: "c02ee568c25b2b1370a1b4de044fdb6c",
		},
	}
	for _, c := range cases {
		if got := previewTaskFingerprint(c.item); got != c.want {
			t.Errorf("%s: fingerprint = %q, want Python golden %q", c.name, got, c.want)
		}
		if len(previewTaskFingerprint(c.item)) != 32 {
			t.Errorf("%s: fingerprint must keep 32 hex chars", c.name)
		}
	}
}

// pythonStyleTaskFingerprint recomputes local_preview.task_fingerprint with a
// serializer written independently of canonicalJSON (Python json.dumps
// ensure_ascii=False, sort_keys=True over the six payload keys). It anchors
// the cross-runtime state test below without trusting the production helper.
func pythonStyleTaskFingerprint(item map[string]any) string {
	str := func(key string) string {
		value := item[key]
		if value == nil || value == "" {
			return ""
		}
		if s, ok := value.(string); ok {
			return s
		}
		return fmt.Sprint(value)
	}
	list := func(value any) []string {
		out := []string{}
		if items, ok := value.([]any); ok {
			for _, item := range items {
				if s, ok := item.(string); ok && s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	}
	organizer, _ := item["file_organizer"].(map[string]any)
	progress, _ := item["progress"].(map[string]any)
	output, _ := progress["output"].(map[string]any)
	organized := []string{}
	if organizer != nil {
		organized = list(organizer["organized_files"])
	}
	saveDir := ""
	if output != nil {
		if s, ok := output["save_dir"].(string); ok {
			saveDir = s
		}
	}
	if saveDir == "" {
		saveDir = str("save_dir")
	}
	quote := func(s string) string {
		var b strings.Builder
		b.WriteByte('"')
		for _, r := range s {
			switch r {
			case '"':
				b.WriteString(`\"`)
			case '\\':
				b.WriteString(`\\`)
			case '\n':
				b.WriteString(`\n`)
			case '\r':
				b.WriteString(`\r`)
			case '\t':
				b.WriteString(`\t`)
			case '\b':
				b.WriteString(`\b`)
			case '\f':
				b.WriteString(`\f`)
			default:
				if r < 0x20 {
					fmt.Fprintf(&b, `\u%04x`, r)
				} else {
					b.WriteRune(r)
				}
			}
		}
		b.WriteByte('"')
		return b.String()
	}
	quotedList := func(items []string) string {
		parts := make([]string, len(items))
		for i, s := range items {
			parts[i] = quote(s)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	}
	// Keys in Python sort order.
	text := `{"id": ` + quote(str("id")) +
		`, "input_directory": ` + quote(str("input_directory")) +
		`, "input_files": ` + quotedList(list(item["input_files"])) +
		`, "organized_files": ` + quotedList(organized) +
		`, "save_dir": ` + quote(saveDir) +
		`, "task_type": ` + quote(str("task_type")) + `}`
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])[:32]
}

// TestPythonStyleFingerprintHelperAgrees sanity-checks the independent test
// serializer against the production helper on the live fixture item.
func TestPythonStyleFingerprintHelperAgrees(t *testing.T) {
	f := newTestFixture(t)
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	if a, b := pythonStyleTaskFingerprint(item), previewTaskFingerprint(item); a != b {
		t.Fatalf("independent serializer %q != production %q", a, b)
	}
}

// ---------------------------------------------------------------------------
// Cross-runtime state compatibility (Python-written preview state)
// ---------------------------------------------------------------------------

// writePythonPreviewState writes a state file byte-shaped like
// local_preview._write_state (json.dumps indent=2 ensure_ascii=False plus the
// version/task_id/updated_at envelope) with a Python-computed fingerprint.
func writePythonPreviewState(t *testing.T, f *testFixture, item map[string]any, target string, status, stage string) {
	t.Helper()
	info, err := os.Stat(f.video)
	if err != nil {
		t.Fatal(err)
	}
	record := map[string]any{
		"status": status, "stage": stage, "error": "",
		"frames_done": 40, "frames_total": 40, "columns": 4,
		"source": map[string]any{
			"path": f.video, "size": info.Size(), "mtime_ns": info.ModTime().UnixNano(),
		},
		"task_fingerprint": pythonStyleTaskFingerprint(item),
		"target":           target, "owner": "generated",
		"output_digest": fileDigestHex(target),
		"started_at":    "2026-12-17T10:00:00+08:00",
		"finished_at":   "2026-12-17T10:01:00+08:00",
		"version":       1, "task_id": f.taskID, "updated_at": "2026-12-17T10:01:00+08:00",
	}
	var buf strings.Builder
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(record); err != nil {
		t.Fatal(err)
	}
	path := f.service.previewStatePath(f.taskID)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(buf.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// TestPreviewStateWrittenByPythonIsServed is the NAS migration regression: a
// preview.jpg + state file produced by the Python runtime must be served by
// Go without regeneration (status done, GET /preview 200 with the stored
// bytes), and restart recovery must adopt an interrupted Python job.
func TestPreviewStateWrittenByPythonIsServed(t *testing.T) {
	f := newTestFixture(t)
	ctx := context.Background()
	item := f.service.getFilmDetail(ctx, f.taskID)
	target := filepath.Join(f.saveDir, previewName)
	writeJPEGFile(t, target, 1280, 1932, color.NRGBA{R: 90, G: 120, B: 160, A: 255})

	writePythonPreviewState(t, f, item, target, "done", "done")
	status := f.service.previewPublicStatus(f.taskID, item)
	if status.String("status") != "done" || intOf(mustGet(status, "frames_done"), 0) != 40 ||
		intOf(mustGet(status, "frames_total"), 0) != 40 || intOf(mustGet(status, "columns"), 0) != 4 {
		t.Fatalf("Python-written done state not adopted: %v", status)
	}
	if got := f.service.previewPath(f.taskID, item); got != target {
		t.Fatalf("previewPath = %q, want %q", got, target)
	}
	rec := f.request(t, "GET", "/api/tasks/task-1/preview", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET preview of Python-generated collage = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Body.String() != string(mustRead(t, target)) {
		t.Errorf("GET preview must stream the Python-written file bytes")
	}
	recStatus := f.request(t, "GET", "/api/tasks/task-1/preview/status", nil, "")
	if recStatus.Code != http.StatusOK || decodeJSONBody(t, recStatus)["status"] != "done" {
		t.Errorf("preview/status = %d %s", recStatus.Code, recStatus.Body.String())
	}

	// A 16-char fingerprint (the pre-fix Go digest) must NOT validate: this is
	// exactly the stale-state rejection that hid the collage on the NAS.
	state := f.service.loadPreviewState(f.taskID)
	state["task_fingerprint"] = stringOf(state["task_fingerprint"])[:16]
	f.service.writePreviewState(f.taskID, state)
	if got := f.service.previewPublicStatus(f.taskID, item).String("status"); got != "missing" {
		t.Errorf("truncated fingerprint status = %q, want missing", got)
	}

	// Restart recovery adopts an interrupted Python job whose source record,
	// fingerprint and target are still current (local_preview._recover_one).
	writePythonPreviewState(t, f, item, target, "running", "extract")
	f.service.recoverPreviewState(f.service.previewStatePath(f.taskID))
	recovered := f.service.loadPreviewState(f.taskID)
	if stringOf(recovered["status"]) != "done" || stringOf(recovered["stage"]) != "done" || stringOf(recovered["error"]) != "" {
		t.Errorf("recovery of current Python state = %v", recovered)
	}

	// Go's own writes keep the 32-char contract (rollback to Python stays valid).
	f.service.writePreviewState(f.taskID, map[string]any{"status": "pending", "task_fingerprint": previewTaskFingerprint(item)})
	if got := len(stringOf(f.service.loadPreviewState(f.taskID)["task_fingerprint"])); got != 32 {
		t.Errorf("Go-written fingerprint length = %d, want 32", got)
	}
}

// ---------------------------------------------------------------------------
// 40-frame collage structure
// ---------------------------------------------------------------------------

// TestPreviewCollage40FrameStructure generates the full 40-frame collage with
// the fake toolchain and locks the layout contract the frontend renders:
// columns=4 -> 1280x1932 (10 rows), columns=5 -> 1600x1572 (8 rows), header
// band 132px, every cell filled, JPEG q85 decodable.
func TestPreviewCollage40FrameStructure(t *testing.T) {
	for _, columns := range []int{4, 5} {
		f := newTestFixture(t)
		runner := newFakeFFmpegRunner()
		runner.duration = "120.0" // frame_total -> 40
		f.service.ffmpeg = newFakeFFmpeg(runner)
		item := f.service.getFilmDetail(context.Background(), f.taskID)
		result, err := f.service.generatePreview(f.taskID, item, true, columns, 30, nil)
		if err != nil {
			t.Fatalf("columns=%d generate: %v", columns, err)
		}
		if result.FramesTotal != 40 || result.FramesDone != 40 {
			t.Fatalf("columns=%d frames = %d/%d, want 40/40", columns, result.FramesDone, result.FramesTotal)
		}
		data := mustRead(t, result.Path)
		cfg, format, err := imaging.DecodeConfigBytes(data)
		if err != nil || format != "jpeg" {
			t.Fatalf("columns=%d collage not JPEG: %v", columns, err)
		}
		rows := (40 + columns - 1) / columns
		wantW, wantH := columns*320, 132+rows*180
		if cfg.Width != wantW || cfg.Height != wantH {
			t.Fatalf("columns=%d dims = %dx%d, want %dx%d", columns, cfg.Width, cfg.Height, wantW, wantH)
		}
		img, err := imaging.DecodeBytes(data)
		if err != nil {
			t.Fatal(err)
		}
		// Header band keeps its canvas color away from the text margin.
		hr, hg, hb, _ := img.At(5, 5).RGBA()
		if hr>>8 != 14 || hg>>8 != 14 || hb>>8 != 14 {
			t.Errorf("columns=%d header pixel = %d,%d,%d want 14,14,14", columns, hr>>8, hg>>8, hb>>8)
		}
		// Every cell center carries a frame, not the (18,18,18) canvas.
		for i := 0; i < 40; i++ {
			x := (i%columns)*320 + 160
			y := 132 + (i/columns)*180 + 90
			r, g, b, _ := img.At(x, y).RGBA()
			if r>>8 == 18 && g>>8 == 18 && b>>8 == 18 {
				t.Errorf("columns=%d cell %d center is empty canvas", columns, i)
			}
		}
		state := f.service.loadPreviewState(f.taskID)
		if intOf(state["columns"], 0) != columns || stringOf(state["status"]) != "done" {
			t.Errorf("columns=%d state = %v", columns, state)
		}
		if stringOf(state["output_digest"]) != fileDigestHex(result.Path) {
			t.Errorf("columns=%d output_digest mismatch", columns)
		}
	}
}

// TestPreviewGenerateWithRealFFmpeg is the end-to-end generation proof on a
// synthetic clip (software decode, no network): probe -> batched extraction ->
// black/duplicate filtering -> Compose -> state -> GET serving -> reuse.
// Skips when ffmpeg is unavailable (the fake-toolchain tests above still lock
// the state machine and layout).
func TestPreviewGenerateWithRealFFmpeg(t *testing.T) {
	binary, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	f := newTestFixture(t)
	// Replace the placeholder video with a real 100s clip (frame_total -> 40).
	clip := filepath.Join(f.dir, "real.mp4")
	generate := exec.Command(binary, "-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=100",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-y", clip)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot generate a test clip: %v %s", err, string(output))
	}
	if err := os.Rename(clip, f.video); err != nil {
		t.Fatal(err)
	}
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generatePreview(f.taskID, item, true, 4, 120, nil)
	if err != nil {
		t.Fatalf("real generate: %v", err)
	}
	if result.FramesTotal != 40 || result.FramesDone < 30 {
		t.Fatalf("real frames = %d/%d, want 40 total and >=30 kept", result.FramesDone, result.FramesTotal)
	}
	data := mustRead(t, result.Path)
	cfg, format, err := imaging.DecodeConfigBytes(data)
	if err != nil || format != "jpeg" {
		t.Fatalf("real collage not JPEG: %v", err)
	}
	rows := (result.FramesDone + 3) / 4
	if cfg.Width != 1280 || cfg.Height != 132+rows*180 {
		t.Errorf("real collage dims = %dx%d, want 1280x%d", cfg.Width, cfg.Height, 132+rows*180)
	}
	state := f.service.loadPreviewState(f.taskID)
	if stringOf(state["status"]) != "done" || stringOf(state["output_digest"]) != fileDigestHex(result.Path) {
		t.Errorf("real state = %v", state)
	}
	if len(stringOf(state["task_fingerprint"])) != 32 {
		t.Errorf("real fingerprint length = %d", len(stringOf(state["task_fingerprint"])))
	}
	rec := f.request(t, "GET", "/api/tasks/task-1/preview", nil, "")
	if rec.Code != http.StatusOK || rec.Body.String() != string(data) {
		t.Fatalf("real GET preview = %d (%d bytes)", rec.Code, rec.Body.Len())
	}
	// A second non-forced generation reuses the current preview.
	again, err := f.service.generatePreview(f.taskID, item, false, 4, 120, nil)
	if err != nil || !again.Reused || again.Path != result.Path {
		t.Errorf("reuse = %+v err=%v", again, err)
	}
}
