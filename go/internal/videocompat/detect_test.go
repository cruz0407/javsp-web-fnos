package videocompat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnalyzeRiskRequiresMissingCttsAndBFrames(t *testing.T) {
	dir := t.TempDir()
	risky := writeFixture(t, dir, "risky.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: []string{"I", "P", "B", "P", "B"},
	})
	result := Analyze(risky)
	if result.State != "ok" || !result.MissingCtts || !result.HasBFrames || !result.Risk {
		t.Fatalf("risky verdict = %+v", result)
	}
	if !strings.Contains(result.DetectMethod, "h264_sps_vui_max_num_reorder_frames") {
		t.Fatalf("risky method = %q", result.DetectMethod)
	}
	if result.VideoCodec != "h264" || result.Container != "mp4" || result.VideoTracks != 1 {
		t.Fatalf("risky metadata = %+v", result)
	}

	withCtts := writeFixture(t, dir, "with-ctts.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: true,
		slices: []string{"I", "P", "B", "P"},
	})
	if got := Analyze(withCtts); got.MissingCtts || !got.HasBFrames || got.Risk || got.State != "ok" {
		t.Fatalf("with ctts verdict = %+v", got)
	}

	missingOnly := writeFixture(t, dir, "missing-no-b.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 0, restriction: true, ctts: false,
		slices: []string{"I", "P", "P", "P"},
	})
	if got := Analyze(missingOnly); !got.MissingCtts || got.HasBFrames || got.Risk || got.State != "ok" {
		t.Fatalf("missing ctts without B verdict = %+v", got)
	}
}

func TestAnalyzeH264BaselineAndSliceFallback(t *testing.T) {
	dir := t.TempDir()
	baseline := writeFixture(t, dir, "baseline.mp4", fixtureSpec{
		codec: "h264", profile: 66, constraints: 0x40, ctts: false,
		slices: []string{"I", "P", "P"},
	})
	got := Analyze(baseline)
	if got.Risk || got.HasBFrames || !got.MissingCtts {
		t.Fatalf("baseline verdict = %+v", got)
	}
	if !strings.Contains(got.DetectMethod, "baseline") {
		t.Fatalf("baseline method = %q", got.DetectMethod)
	}

	fallbackRisk := writeFixture(t, dir, "main-no-vui-b.mp4", fixtureSpec{
		codec: "h264", profile: 77, restriction: false, ctts: false,
		slices: []string{"I", "P", "B", "P"},
	})
	got = Analyze(fallbackRisk)
	if !got.Risk || !got.HasBFrames || !got.MissingCtts {
		t.Fatalf("main slice fallback verdict = %+v", got)
	}
	if !strings.Contains(got.DetectMethod, "slice_scan_b") {
		t.Fatalf("fallback method = %q", got.DetectMethod)
	}

	fallbackSafe := writeFixture(t, dir, "main-no-vui-p.mp4", fixtureSpec{
		codec: "h264", profile: 77, restriction: false, ctts: false,
		slices: []string{"I", "P", "P", "P"},
	})
	got = Analyze(fallbackSafe)
	if got.Risk || got.HasBFrames {
		t.Fatalf("main slice safe verdict = %+v", got)
	}
}

func TestAnalyzeHEVC(t *testing.T) {
	dir := t.TempDir()
	risky := writeFixture(t, dir, "risky-hevc.mp4", fixtureSpec{
		codec: "hevc", maxReorder: 2, ctts: false, slices: []string{"I", "P", "B"},
	})
	got := Analyze(risky)
	if got.State != "ok" || got.VideoCodec != "hevc" || !got.MissingCtts || !got.HasBFrames || !got.Risk {
		t.Fatalf("hevc risky verdict = %+v", got)
	}
	if !strings.Contains(got.DetectMethod, "hevc_sps_max_num_reorder_pics") {
		t.Fatalf("hevc method = %q", got.DetectMethod)
	}
	withCtts := writeFixture(t, dir, "safe-hevc.mov", fixtureSpec{
		ext: ".mov", codec: "hevc", maxReorder: 2, ctts: true, slices: []string{"I", "P", "B"},
	})
	got = Analyze(withCtts)
	if got.Container != "mov" || got.MissingCtts || !got.HasBFrames || got.Risk {
		t.Fatalf("hevc mov verdict = %+v", got)
	}
	noB := writeFixture(t, dir, "no-b-hevc.mp4", fixtureSpec{
		codec: "hevc", maxReorder: 0, ctts: false, slices: []string{"I", "P", "P"},
	})
	got = Analyze(noB)
	if !got.MissingCtts || got.HasBFrames || got.Risk {
		t.Fatalf("hevc no B verdict = %+v", got)
	}
}

func TestAnalyzeLargeStscTable(t *testing.T) {
	// More than the old repair cap (100,000): stsc entries are sorted by
	// first_chunk, so scanning the first 180 samples only needs the leading
	// entries and must still report risk without truncating the verdict.
	const count = 100001
	slices := make([]string, count)
	for i := range slices {
		slices[i] = "P"
	}
	slices[0] = "I"
	for i := 2; i < 180; i += 3 {
		slices[i] = "B"
	}
	dir := t.TempDir()
	path := writeFixture(t, dir, "large-stsc.mp4", fixtureSpec{
		codec: "h264", profile: 100, maxReorder: 2, restriction: true, ctts: false,
		slices: slices, oneChunkPerSample: true,
	})
	got := Analyze(path)
	if got.State != "ok" || !got.MissingCtts || !got.HasBFrames || !got.Risk {
		t.Fatalf("large stsc verdict = %+v", got)
	}
	if got.DetectMethod == "" || got.VideoCodec != "h264" {
		t.Fatalf("large stsc metadata = %+v", got)
	}
}

func TestAnalyzeSkipsUnsupportedCorruptAndMissing(t *testing.T) {
	dir := t.TempDir()
	nonMP4 := filepath.Join(dir, "sample.mkv")
	if err := os.WriteFile(nonMP4, []byte("not an mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Analyze(nonMP4); got.State != "unsupported" || got.Risk {
		t.Fatalf("mkv verdict = %+v", got)
	}

	corrupt := filepath.Join(dir, "broken.mp4")
	if err := os.WriteFile(corrupt, []byte("definitely-not-an-mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := Analyze(corrupt); got.State != "error" || got.Risk || got.Reason == "" {
		t.Fatalf("corrupt verdict = %+v", got)
	}

	truncated := writeFixture(t, dir, "truncated.mp4", fixtureSpec{truncatedMoov: true})
	if got := Analyze(truncated); got.State != "error" || got.Risk {
		t.Fatalf("truncated moov verdict = %+v", got)
	}

	fragmented := writeFixture(t, dir, "fragmented.mp4", fixtureSpec{fragmented: true, ctts: false, maxReorder: 2, restriction: true})
	if got := Analyze(fragmented); got.State != "unsupported" || got.Risk {
		t.Fatalf("fragmented verdict = %+v", got)
	}

	missing := filepath.Join(dir, "does-not-exist.mp4")
	if got := Analyze(missing); got.State != "missing" || got.Risk {
		t.Fatalf("missing verdict = %+v", got)
	}
}
