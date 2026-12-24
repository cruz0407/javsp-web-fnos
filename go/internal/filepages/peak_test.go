package filepages

import (
	"path/filepath"
	"testing"
)

func TestCgroupDigestReadsPeakAndFieldsExposePeakDelta(t *testing.T) {
	root := t.TempDir()
	cgroupRoot := filepath.Join(root, "cgroup")
	writeFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1000\nanon 2000\nactive_file 600\ninactive_file 400\n")
	writeFile(t, filepath.Join(cgroupRoot, "memory.current"), "3300\n")
	writeFile(t, filepath.Join(cgroupRoot, "memory.peak"), "5000\n")

	digest := readCgroupDigest(filepath.Join(root, "proc"), cgroupRoot)
	if !digest.Available {
		t.Fatalf("digest unavailable: %+v", digest)
	}
	if digest.Peak == nil || *digest.Peak != 5000 {
		t.Fatalf("digest peak = %v, want 5000", digest.Peak)
	}
	if digest.File == nil || *digest.File != 1000 {
		t.Fatalf("digest file = %v, want 1000", digest.File)
	}

	before := &CgroupDigest{Available: true, Version: 2, File: digest.File, Peak: digest.Peak}
	afterPeak := uint64(5632)
	afterFile := uint64(1000)
	after := &CgroupDigest{Available: true, Version: 2, File: &afterFile, Peak: &afterPeak}
	report := Report{
		Supported: true, Op: "preview_extraction", TaskID: "task-1",
		Attempted: 1, Released: 1, CgroupBefore: before, CgroupAfter: after,
	}
	fields := report.Fields()
	if fields["peak_before_bytes"] != uint64(5000) {
		t.Fatalf("peak_before_bytes = %v", fields["peak_before_bytes"])
	}
	if fields["peak_after_bytes"] != uint64(5632) {
		t.Fatalf("peak_after_bytes = %v", fields["peak_after_bytes"])
	}
	if fields["peak_delta_bytes"] != int64(632) {
		t.Fatalf("peak_delta_bytes = %v", fields["peak_delta_bytes"])
	}
	beforeMap, ok := fields["cgroup_before"].(map[string]any)
	if !ok || beforeMap["peak"] != uint64(5000) {
		t.Fatalf("cgroup_before = %v", fields["cgroup_before"])
	}
	deltaMap, ok := fields["cgroup_delta"].(map[string]any)
	if !ok || deltaMap["peak"] != int64(632) {
		t.Fatalf("cgroup_delta = %v", fields["cgroup_delta"])
	}
}

func TestPeakBytesNeverPanics(t *testing.T) {
	if value, ok := PeakBytes(); ok && value == 0 {
		t.Fatal("PeakBytes reported ok with a zero high-water mark")
	}
}

func TestWindowFieldsEmitBeforeAfterDeltaAndReduction(t *testing.T) {
	fileBefore, fileAfter := uint64(1000), uint64(400)
	activeBefore, activeAfter := uint64(700), uint64(250)
	inactiveBefore, inactiveAfter := uint64(300), uint64(150)
	anonBefore, anonAfter := uint64(2000), uint64(2000)
	currentBefore, currentAfter := uint64(3300), uint64(2700)
	peakBefore, peakAfter := uint64(5000), uint64(5000)
	before := &CgroupDigest{
		Available: true, Version: 2,
		File: &fileBefore, ActiveFile: &activeBefore, InactiveFile: &inactiveBefore,
		Anon: &anonBefore, Current: &currentBefore, Peak: &peakBefore,
	}
	after := &CgroupDigest{
		Available: true, Version: 2,
		File: &fileAfter, ActiveFile: &activeAfter, InactiveFile: &inactiveAfter,
		Anon: &anonAfter, Current: &currentAfter, Peak: &peakAfter,
	}
	fields := WindowFields(before, after)
	want := map[string]any{
		"file_before_bytes":          uint64(1000),
		"file_after_bytes":           uint64(400),
		"file_delta_bytes":           int64(-600),
		"active_file_before_bytes":   uint64(700),
		"active_file_after_bytes":    uint64(250),
		"active_file_delta_bytes":    int64(-450),
		"inactive_file_before_bytes": uint64(300),
		"inactive_file_after_bytes":  uint64(150),
		"inactive_file_delta_bytes":  int64(-150),
		"anon_before_bytes":          uint64(2000),
		"anon_after_bytes":           uint64(2000),
		"anon_delta_bytes":           int64(0),
		"current_before_bytes":       uint64(3300),
		"current_after_bytes":        uint64(2700),
		"current_delta_bytes":        int64(-600),
		"peak_before_bytes":          uint64(5000),
		"peak_after_bytes":           uint64(5000),
		"peak_delta_bytes":           int64(0),
		"pages_reduced":              true,
	}
	for key, expected := range want {
		if got := fields[key]; got != expected {
			t.Fatalf("WindowFields[%s] = %v, want %v", key, got, expected)
		}
	}
	// A release that did not shrink page cache is reported as such.
	flat := uint64(5000)
	noDrop := WindowFields(&CgroupDigest{Available: true, File: &flat}, &CgroupDigest{Available: true, File: &flat})
	if noDrop["pages_reduced"] != false || noDrop["file_delta_bytes"] != int64(0) {
		t.Fatalf("no-drop window = %v", noDrop)
	}
	// Unavailable digests must not fabricate zeros.
	empty := WindowFields(&CgroupDigest{Available: false}, &CgroupDigest{Available: false})
	if len(empty) != 0 {
		t.Fatalf("unavailable window emitted %v", empty)
	}
	// Report.Fields exposes the same flat fields alongside the digest maps.
	report := Report{Supported: true, Op: "preview_failed_release", CgroupBefore: before, CgroupAfter: after}
	reportFields := report.Fields()
	for key := range want {
		if _, ok := reportFields[key]; !ok {
			t.Fatalf("Report.Fields missing %s", key)
		}
	}
	if reportFields["file_delta_bytes"] != int64(-600) {
		t.Fatalf("Report.Fields file_delta_bytes = %v", reportFields["file_delta_bytes"])
	}
}
