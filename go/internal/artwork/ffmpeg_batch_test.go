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

// extractionInputCounts returns the -map (multi-input) count of every
// extraction command; single-frame commands are reported as 1.
func extractionInputCounts(calls []string) []int {
	var counts []int
	for _, call := range calls {
		if !strings.Contains(call, ".jpg") {
			continue
		}
		n := strings.Count(call, " -map ")
		if n == 0 {
			n = 1
		}
		counts = append(counts, n)
	}
	return counts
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

// TestPreviewJobChunksHardwareDecodeAtMostEightInputs pins the Python-parity
// chunking: a 27-frame preview runs hardware ffmpeg processes of at most 8
// inputs, like javsp_web.ffmpeg_hwaccel.extract_frames (local_preview's
// _FRAME_BATCH=8). The previous Go-only job-level batch sent all 27/40 inputs
// to one process, which multiplies VAAPI contexts and can time out under the
// 10 s per-process hardware budget; that failure degraded the whole process to
// software. The fake runner rejects any hardware invocation above 8 inputs so
// the regression is deterministic without a real GPU.
func TestPreviewJobChunksHardwareDecodeAtMostEightInputs(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	runner.maxHardwareInputs = previewFrameBatch
	f.service.ffmpeg = newHardwareFakeFFmpeg(runner)
	item := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generatePreview(f.taskID, item, true, 4, 30, nil)
	if err != nil {
		t.Fatalf("generatePreview failed: %v", err)
	}
	if result.Status != "done" || result.FramesTotal != 27 || result.FramesDone < 1 {
		t.Fatalf("result = %+v", result)
	}
	if chosen := f.service.ffmpeg.Detect("ffmpeg", false); chosen.Name != "vaapi" {
		t.Fatalf("decoder after preview = %+v, want vaapi (no degrade)", chosen)
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	if batches != 4 || singles != 0 {
		t.Fatalf("extraction runs = %d batches / %d singles, want 4/0", batches, singles)
	}
	for i, n := range extractionInputCounts(runner.callsSnapshot()) {
		if n > previewFrameBatch {
			t.Fatalf("hardware extraction %d has %d inputs, want <= %d", i, n, previewFrameBatch)
		}
	}
	// Every hardware chunk registers the render node once and shares it.
	hardwareChunks := 0
	for _, call := range runner.callsSnapshot() {
		if !strings.Contains(call, ".jpg") || !strings.Contains(call, "-hwaccel") {
			continue
		}
		hardwareChunks++
		if got := strings.Count(call, "-init_hw_device vaapi=javsp_hw:/dev/dri/renderD128"); got != 1 {
			t.Fatalf("chunk registers VAAPI device %d times, want 1: %s", got, call)
		}
		if strings.Contains(call, "-hwaccel_device /dev/dri/renderD128") {
			t.Fatalf("chunk repeats the render node per input instead of the named device: %s", call)
		}
		if got := strings.Count(call, "-hwaccel_device javsp_hw"); got == 0 {
			t.Fatalf("chunk does not reference the shared VAAPI device: %s", call)
		}
	}
	if hardwareChunks != 4 {
		t.Fatalf("hardware chunks = %d, want 4", hardwareChunks)
	}
}

// TestStillsJobHardwareBatchStaysWithinChunk mirrors the preview chunking for
// the FC2 stills job (8 frames by default): one hardware process of 8 inputs.
func TestStillsJobHardwareBatchStaysWithinChunk(t *testing.T) {
	f := newFC2Fixture(t)
	runner := newFakeFFmpegRunner()
	runner.maxHardwareInputs = stillsFrameBatch
	f.service.ffmpeg = newHardwareFakeFFmpeg(runner)
	task := f.service.getFilmDetail(context.Background(), f.taskID)
	result, err := f.service.generateStills(task, 8, nil, rand.New(rand.NewSource(1)), 60)
	if err != nil {
		t.Fatalf("generateStills failed: %v", err)
	}
	if result.Generated < 1 {
		t.Fatalf("result = %+v", result)
	}
	if chosen := f.service.ffmpeg.Detect("ffmpeg", false); chosen.Name != "vaapi" {
		t.Fatalf("decoder after stills = %+v, want vaapi", chosen)
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	if batches != 1 || singles != 0 {
		t.Fatalf("stills extraction runs = %d batches / %d singles, want 1/0", batches, singles)
	}
	for i, n := range extractionInputCounts(runner.callsSnapshot()) {
		if n > stillsFrameBatch {
			t.Fatalf("stills batch %d has %d inputs, want <= %d", i, n, stillsFrameBatch)
		}
	}
}

// TestExtractFramesDegradesOnHardwareFailureAndStatusShowsNone covers the
// Python fallback contract: a failed hardware extraction degrades the cached
// decoder to software. The status payload then reports effective=none with the
// degrade reason while the backend probe still says vaapi ready, which is the
// "probe succeeded but extraction is software" branch observed in production.
func TestExtractFramesDegradesOnHardwareFailureAndStatusShowsNone(t *testing.T) {
	runner := newFakeFFmpegRunner()
	runner.failExtraction = true
	ff := newHardwareFakeFFmpeg(runner)
	dir := t.TempDir()
	frames := frameSpecs(dir, 8)

	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "vaapi" {
		t.Fatalf("decoder before extraction = %q, want vaapi", chosen.Name)
	}
	results := ff.ExtractFrames(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3", nil)
	for i, ok := range results {
		if ok {
			t.Fatalf("frame %d settled although the hardware extraction failed", i)
		}
	}
	degraded := ff.Detect("ffmpeg", false)
	if degraded.Name != "none" || !strings.Contains(degraded.Reason, "已回退软件解码") {
		t.Fatalf("decoder after failure = %+v, want software fallback", degraded)
	}
	status := ff.Status()
	effective := asMap(mustGet(status, "effective"))
	if effective["name"] != "none" || effective["hardware"] != false || !strings.Contains(stringOf(effective["reason"]), "已回退软件解码") {
		t.Fatalf("status effective = %v, want none/software fallback", effective)
	}
	backends := asList(mustGet(status, "backends"))
	vaapi := asMap(backends[0])
	if vaapi["ready"] != true {
		t.Fatalf("vaapi backend = %v, want ready=true (probe still succeeds)", vaapi)
	}

	// The degraded decoder is cached: a second extraction starts no hardware
	// process and sends no -hwaccel flags.
	runner.mu.Lock()
	runner.failExtraction = false
	runner.mu.Unlock()
	before := len(runner.callsSnapshot())
	second := ff.ExtractFrames(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3", nil)
	for i, ok := range second {
		if !ok {
			t.Fatalf("software fallback frame %d failed", i)
		}
	}
	for _, call := range runner.callsSnapshot()[before:] {
		if strings.Contains(call, ".jpg") && strings.Contains(call, "-hwaccel ") {
			t.Fatalf("degraded decoder started a hardware extraction: %s", call)
		}
	}

	// Reset clears the degraded decoder and the probe cache (existing contract).
	ff.Reset()
	runner.failExtraction = false
	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "vaapi" {
		t.Fatalf("decoder after Reset = %q, want vaapi", chosen)
	}
	// SetMode also clears the cached decoder.
	if err := ff.SetMode(modePtr("none")); err != nil {
		t.Fatal(err)
	}
	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "none" {
		t.Fatalf("decoder after SetMode(none) = %q, want none", chosen)
	}
	if err := ff.SetMode(modePtr("vaapi")); err != nil {
		t.Fatal(err)
	}
	if chosen := ff.Detect("ffmpeg", false); chosen.Name != "vaapi" || chosen.Device != "/dev/dri/renderD128" {
		t.Fatalf("decoder after SetMode(vaapi) = %+v", chosen)
	}
}

// TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails keeps the fallback:
// when a hardware chunk fails, the preview still completes in software chunks
// of 8 with the existing per-frame retries.
func TestPreviewJobFallsBackToChunkedSoftwareWhenHardwareFails(t *testing.T) {
	f := newTestFixture(t)
	runner := newFakeFFmpegRunner()
	f.service.ffmpeg = newHardwareFakeFFmpeg(runner)
	// The first hardware batch fails once, then software chunks work.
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
	// 1 failed hardware chunk + ceil(27/8)=4 software chunks.
	if batches != 5 || singles != 0 {
		t.Fatalf("fallback extraction runs = %d batches / %d singles, want 5/0", batches, singles)
	}
	hwBatches := 0
	for _, call := range runner.callsSnapshot() {
		if !strings.Contains(call, ".jpg") || !strings.Contains(call, "-hwaccel ") {
			continue
		}
		hwBatches++
		if got := strings.Count(call, " -map "); got > previewFrameBatch {
			t.Fatalf("hardware chunk maps %d frames, want <= %d", got, previewFrameBatch)
		}
		if hwBatches > 1 {
			t.Fatal("only the failed hardware chunk may run before the degrade")
		}
	}
	if hwBatches != 1 {
		t.Fatalf("hardware chunks = %d, want the single failed chunk", hwBatches)
	}
}

// TestFramesCommandHardwareUsesOneNamedVAAPIDevice pins the multi-input VAAPI
// command shape: one -init_hw_device per process and the named device per
// input; FrameCommand (single frame) keeps the Python-identical render-node
// arguments.
func TestFramesCommandHardwareUsesOneNamedVAAPIDevice(t *testing.T) {
	dir := t.TempDir()
	frames := frameSpecs(dir, 3)
	decoder := Decoder{Requested: "vaapi", Name: "vaapi", Device: "/dev/dri/renderD128"}
	command := FramesCommand("ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, decoder, "3")
	joined := strings.Join(command, " ")
	if got := strings.Count(joined, "-init_hw_device vaapi=javsp_hw:/dev/dri/renderD128"); got != 1 {
		t.Fatalf("command registers VAAPI device %d times, want 1: %s", got, joined)
	}
	if strings.Contains(joined, "-hwaccel_device /dev/dri/renderD128") {
		t.Fatalf("multi-input command repeats the render node: %s", joined)
	}
	if got := strings.Count(joined, "-hwaccel vaapi -hwaccel_device javsp_hw"); got != len(frames) {
		t.Fatalf("named hwaccel references = %d, want %d: %s", got, len(frames), joined)
	}
	if got := strings.Count(joined, " -i /movies/ABC-123.mp4"); got != len(frames) {
		t.Fatalf("inputs = %d, want %d", got, len(frames))
	}
	if !strings.HasPrefix(joined, "-nostdin -hide_banner -loglevel error -init_hw_device vaapi=javsp_hw:/dev/dri/renderD128 ") {
		t.Fatalf("unexpected command prefix: %s", joined)
	}
	if command[len(command)-1] != "-y" {
		t.Fatalf("command must end with -y: %v", command)
	}

	single := FrameCommand("ffmpeg", "/movies/ABC-123.mp4", 2.0, frames[0].Target, previewFilter, decoder, "3")
	singleJoined := strings.Join(single, " ")
	if !strings.Contains(singleJoined, "-hwaccel vaapi -hwaccel_device /dev/dri/renderD128") {
		t.Fatalf("single-frame command lost the render node: %s", singleJoined)
	}
	if strings.Contains(singleJoined, "-init_hw_device") {
		t.Fatalf("single-frame command must stay Python-identical: %s", singleJoined)
	}
}

// TestExtractFramesSoftwareSendsNoHwaccel keeps the software path clean: in
// mode none ExtractFrames sends a multi-input command without -hwaccel flags.
func TestExtractFramesSoftwareSendsNoHwaccel(t *testing.T) {
	runner := newFakeFFmpegRunner()
	ff := newFakeFFmpeg(runner) // mode none
	dir := t.TempDir()
	frames := frameSpecs(dir, 8)
	results := ff.ExtractFrames(context.Background(), "ffmpeg", "/movies/ABC-123.mp4", frames, previewFilter, 60, "3", nil)
	for i, ok := range results {
		if !ok {
			t.Fatalf("software frame %d failed", i)
		}
	}
	batches, singles := countExtractionRuns(runner.callsSnapshot())
	if batches != 1 || singles != 0 {
		t.Fatalf("software extraction runs = %d/%d, want 1/0", batches, singles)
	}
	for _, call := range runner.callsSnapshot() {
		if strings.Contains(call, ".jpg") && strings.Contains(call, "-hwaccel ") {
			t.Fatalf("software extraction sent hwaccel flags: %s", call)
		}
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
