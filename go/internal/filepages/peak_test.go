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
