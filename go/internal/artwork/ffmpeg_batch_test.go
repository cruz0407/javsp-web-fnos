package artwork

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// newHardwareFakeFFmpeg wires the fake runner with a usable VAAPI device so
// Detect() picks the vaapi decoder (docs/reports/vaapi-intel-fnos-146.md).
func newHardwareFakeFFmpeg(runner *fakeFFmpegCommandRunner) *FFmpeg {
	return NewFFmpeg(FFmpegDeps{
		LookPath: fakeFFmpegLookPath,
		Run:      runner.Run,
		Platform: "linux",
		OSName:   "linux",
		Glob: func(pattern string) []string {
			if pattern == "/dev/dri/renderD*" {
				return []string{"/dev/dri/renderD128"}
			}
			return nil
		},
		Access: func(path string) bool { return path == "/dev/dri/renderD128" },
		Env:    func(string) string { return "" },
		Now:    func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) },
	})
}

func countExtractionRuns(calls []string) (batches int, singles int) {
	for _, call := range calls {
		if !strings.Contains(call, ".jpg") {
			continue
		}
		if strings.Contains(call, "-map ") {
			batches++
		} else {
			singles++
		}
	}
	return batches, singles
}

func modePtr(value string) *string { return &value }

func frameSpecs(dir string, count int) []FrameSpec {
	frames := make([]FrameSpec, count)
	for i := 0; i < count; i++ {
		frames[i] = FrameSpec{
			Timestamp: float64(i) + 1.5,
			Target:    filepath.Join(dir, fmt.Sprintf("%03d-0.jpg", i+1)),
		}
	}
	return frames
}

// TestExtractFramesBatchUsesOneHardwareProcessPerJob pins the B10 batching: the
// attempt-0 frames of a whole job run in a single FFmpeg process, so the VAAPI
// context is initialised once instead of once per 8-frame chunk.
func TestExtractFramesBatchUsesOneHardwareProcessPerJob(t *testing.T) {
	runner := newFakeFFmpegRunner()
	ff := newHardwareFakeFFmpeg(runner)
	dir := t.TempDir()
	frames := frameSpecs(dir, 40)

	results := ff.ExtractFramesBatch(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3")
	if len(results) != len(frames) {
		t.Fatalf("results length = %d, want %d", len(results), len(frames))
	}
	for i, ok := range results {
		if !ok {
			t.Fatalf("frame %d was not settled by the job-level hardware pass", i)
		}
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	if batches != 1 || singles != 0 {
		t.Fatalf("extraction runs = %d batches / %d singles, want 1/0", batches, singles)
	}
	var batch string
	for _, call := range runner.callsSnapshot() {
		if strings.Contains(call, "-map ") {
			batch = call
			break
		}
	}
	if got := strings.Count(batch, "-map "); got != 40 {
		t.Fatalf("batch process maps %d inputs, want 40", got)
	}
	if got := strings.Count(batch, "-hwaccel vaapi -hwaccel_device /dev/dri/renderD128"); got != 40 {
		t.Fatalf("batch process requests hwaccel %d times, want 40 (one per input)", got)
	}
	// One process, one init: every input uses the multi-input -map form.
	if strings.Count(batch, "-i /movies/ABC-123.mp4") != 40 {
		t.Fatalf("batch process inputs = %d, want 40", strings.Count(batch, "-i /movies/ABC-123.mp4"))
	}
	if got := strings.Count(batch, "-frames:v 1"); got != 40 {
		t.Fatalf("batch process outputs %d frames, want 40", got)
	}
}

// TestExtractFramesBatchSoftwareSkipsHardwareSilently keeps the software path
// untouched: with the decoder set to none the batch does nothing and the
// caller's chunked software pass handles every frame as before.
func TestExtractFramesBatchSoftwareSkipsHardwareSilently(t *testing.T) {
	runner := newFakeFFmpegRunner()
	ff := newFakeFFmpeg(runner) // mode none
	dir := t.TempDir()
	frames := frameSpecs(dir, 16)
	results := ff.ExtractFramesBatch(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3")
	for i, ok := range results {
		if ok {
			t.Fatalf("frame %d settled without a hardware decoder", i)
		}
	}
	if batches, singles := countExtractionRuns(runner.callsSnapshot()); batches != 0 || singles != 0 {
		t.Fatalf("software mode must not run the hardware batch: %d/%d", batches, singles)
	}
}

// TestExtractFramesBatchDegradesOnHardwareFailure keeps the ffmpeg_hwaccel
// semantics: a failing hardware batch degrades the decoder (soft fallback for
// the rest of the process) and every frame is left to the caller's chunked
// path; Reset/SetMode clear the degraded state again.
func TestExtractFramesBatchDegradesOnHardwareFailure(t *testing.T) {
	runner := newFakeFFmpegRunner()
	runner.failExtraction = true
	ff := newHardwareFakeFFmpeg(runner)
	dir := t.TempDir()
	frames := frameSpecs(dir, 12)

	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "vaapi" {
		t.Fatalf("decoder before batch = %q, want vaapi", chosen.Name)
	}
	results := ff.ExtractFramesBatch(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3")
	for i, ok := range results {
		if ok {
			t.Fatalf("frame %d settled although the hardware batch failed", i)
		}
	}
	// The batch process ran once and was not retried frame by frame.
	if batches, singles := countExtractionRuns(runner.callsSnapshot()); batches != 1 || singles != 0 {
		t.Fatalf("extraction runs after failure = %d/%d, want 1/0", batches, singles)
	}
	degraded := ff.Detect("ffmpeg", false)
	if degraded.Name != "none" || !strings.Contains(degraded.Reason, "已回退软件解码") {
		t.Fatalf("decoder after batch failure = %+v, want software fallback", degraded)
	}
	// The degraded decoder is cached: a second batch starts no ffmpeg process.
	before := len(runner.callsSnapshot())
	second := ff.ExtractFramesBatch(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3")
	for i, ok := range second {
		if ok {
			t.Fatalf("frame %d settled after degrade", i)
		}
	}
	if len(runner.callsSnapshot()) != before {
		t.Fatal("degraded decoder must not start another hardware batch")
	}

	// Reset clears the degraded decoder and the probe cache (existing contract).
	ff.Reset()
	runner.failExtraction = false
	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "vaapi" {
		t.Fatalf("decoder after Reset = %q, want vaapi", chosen.Name)
	}
	// SetMode also clears the cached decoder.
	if err := ff.SetMode(modePtr("none")); err != nil {
		t.Fatal(err)
	}
	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "none" {
		t.Fatalf("decoder after SetMode(none) = %q, want none", chosen.Name)
	}
	if err := ff.SetMode(modePtr("vaapi")); err != nil {
		t.Fatal(err)
	}
	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "vaapi" || chosen.Device != "/dev/dri/renderD128" {
		t.Fatalf("decoder after SetMode(vaapi) = %+v", chosen)
	}
}

// TestPreviewJobRunsOneHardwareProcessPerJob covers the caller wiring: a
// 27-frame preview with VAAPI available starts one extraction process (not
// four 8-frame chunks) and still produces the same collage.
func TestPreviewJobRunsOneHardwareProcessPerJob(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newHardwareFakeFFmpeg(runner)
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generatePreview(f.taskID, item, true, 4, 30, nil)
	if err != nil {
		t.Fatalf("generatePreview failed: %v", err)
	}
	if result.Status != "done" || result.FramesTotal != 27 || result.FramesDone < 1 {
		t.Fatalf("result = %+v", result)
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	if batches != 1 {
		t.Fatalf("preview extraction processes = %d, want 1 (one VAAPI init per job)", batches)
	}
	if singles != 0 {
		t.Fatalf("preview single-frame retries = %d, want 0 when every frame settled", singles)
	}
	var batch string
	for _, call := range runner.callsSnapshot() {
		if strings.Contains(call, "-map ") {
			batch = call
			break
		}
	}
	if got := strings.Count(batch, "-map "); got != 27 {
		t.Fatalf("preview batch maps %d frames, want 27", got)
	}
}

// TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails keeps the fallback:
// when the job-level hardware batch fails, the preview still completes in
// software chunks of 8 with the existing per-frame retries.
func TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newHardwareFakeFFmpeg(runner)
	// The first frame batch fails once (hardware), then software chunks work.
	runner.failFirstBatch = true
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generatePreview(f.taskID, item, true, 4, 30, nil)
	if err != nil {
		t.Fatalf("generatePreview failed: %v", err)
	}
	if result.Status != "done" || result.FramesTotal != 27 || result.FramesDone < 1 {
		t.Fatalf("result = %+v", result)
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	// 1 failed job-level hardware process + ceil(27/8)=4 software chunks.
	if batches != 5 || singles != 0 {
		t.Fatalf("fallback extraction runs = %d batches / %d singles, want 5/0", batches, singles)
	}
	hwBatches := 0
	for _, call := range runner.callsSnapshot() {
		if !strings.Contains(call, "-map ") || !strings.Contains(call, "-hwaccel") {
			continue
		}
		hwBatches++
		if hwBatches > 1 {
			t.Fatal("only the failed job-level hardware batch may run before the degrade")
		}
	}
	if hwBatches != 1 {
		t.Fatalf("hardware batches = %d, want the single failed job-level attempt", hwBatches)
	}
}

// TestStillsJobRunsOneHardwareProcessPerJob mirrors the preview wiring for the
// FC2 stills job (8 frames by default).
func TestStillsJobRunsOneHardwareProcessPerJob(t *testing.T) {
	f := newFC2Fixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newHardwareFakeFFmpeg(runner)
	task := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generateStills(task, 8, nil, rand.New(rand.NewSource(1)), 60)
	if err != nil {
		t.Fatalf("generateStills failed: %v", err)
	}
	if result.Generated < 1 {
		t.Fatalf("result = %+v", result)
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	if batches != 1 || singles != 0 {
		t.Fatalf("stills extraction runs = %d batches / %d singles, want 1/0", batches, singles)
	}
}

// TestFramesCommandMatchesSingleFrameCommandsWithRealFFmpeg proves the batching
// claim against a real ffmpeg (software decode, skipped when ffmpeg is absent):
// the multi-input process produces byte-identical JPEGs to separate
// single-frame processes.
func TestFramesCommandMatchesSingleFrameCommandsWithRealFFmpeg(t *testing.T) {
	binary, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")
	generate := exec.Command(binary, "-nostdin", "-hide_banner", "-loglevel", "error",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25:duration=3",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-y", clip)
	if output, err := generate.CombinedOutput(); err != nil {
		t.Skipf("ffmpeg cannot generate a test clip: %v %s", err, string(output))
	}
	timestamps := []float64{0.2, 0.6, 1.0, 1.4, 1.8, 2.2, 2.6, 2.8}
	batchFrames := make([]FrameSpec, len(timestamps))
	single := make([]FrameSpec, len(timestamps))
	for i, ts := range timestamps {
		batchFrames[i] = FrameSpec{Timestamp: ts, Target: filepath.Join(dir, fmt.Sprintf("batch-%02d.jpg", i+1))}
		single[i] = FrameSpec{Timestamp: ts, Target: filepath.Join(dir, fmt.Sprintf("single-%02d.jpg", i+1))}
	}
	run := func(args []string) {
		command := exec.Command(binary, args...)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("ffmpeg failed: %v %s", err, string(output))
		}
	}
	// One process for all eight frames.
	run(FramesCommand(binary, clip, batchFrames, previewFilter, Decoder{Requested: "none", Name: "none"}, "3"))
	// Eight separate processes.
	for _, frame := range single {
		run(FrameCommand(binary, clip, frame.Timestamp, frame.Target, previewFilter, Decoder{Requested: "none", Name: "none"}, "3"))
	}
	for i := range timestamps {
		batchBytes, err := os.ReadFile(batchFrames[i].Target)
		if err != nil {
			t.Fatalf("batch frame %d: %v", i, err)
		}
		singleBytes, err := os.ReadFile(single[i].Target)
		if err != nil {
			t.Fatalf("single frame %d: %v", i, err)
		}
		if len(batchBytes) == 0 {
			t.Fatalf("batch frame %d is empty", i)
		}
		if string(batchBytes) != string(singleBytes) {
			t.Fatalf("frame %d differs: batched %d bytes vs single %d bytes", i, len(batchBytes), len(singleBytes))
		}
	}
}
