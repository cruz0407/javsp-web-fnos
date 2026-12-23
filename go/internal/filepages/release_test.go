package filepages

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReleaseFiltersProtectedAndOutsidePaths(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	mediaRoot := filepath.Join(root, "media", "ABC-123")
	frameRoot := filepath.Join(mediaRoot, "tmp")
	previewCache := filepath.Join(dataDir, "preview-cache")
	outside := filepath.Join(root, "other")

	video := writeFile(t, filepath.Join(mediaRoot, "ABC-123.mp4"), "video-bytes")
	frame := writeFile(t, filepath.Join(frameRoot, "001.jpg"), "jpg-bytes")
	target := writeFile(t, filepath.Join(mediaRoot, "preview.jpg"), "out-bytes")
	cacheFile := writeFile(t, filepath.Join(previewCache, "task-1.jpg"), "cache-bytes")
	db := writeFile(t, filepath.Join(mediaRoot, "tasks.db"), "sqlite")
	cfg := writeFile(t, filepath.Join(mediaRoot, "config.yml"), "config: 1")
	jsonFile := writeFile(t, filepath.Join(mediaRoot, "state.json"), "{}")
	outer := writeFile(t, filepath.Join(outside, "secret.jpg"), "secret")
	configFile := writeFile(t, filepath.Join(dataDir, "memory-monitor.jsonl"), `{"x":1}`)
	// A nested subdirectory inside the data dir is controllable only when it
	// is itself an allowed root (preview-cache), never the whole data dir.
	badDataFile := writeFile(t, filepath.Join(dataDir, "media", "nested.jpg"), "nested")
	_ = target
	// Simulate a cgroup fixture so the report records before/after summaries.
	cgroupRoot := filepath.Join(root, "cgroup")
	writeFile(t, filepath.Join(cgroupRoot, "memory.stat"), "file 1000\nactive_file 400\ninactive_file 600\nanon 200\n")
	writeFile(t, filepath.Join(cgroupRoot, "memory.current"), "1300\n")

	report := Release(Options{
		TaskID: "task-1",
		Op:     "preview_extraction",
		Paths: []string{
			video, frame, target, cacheFile, db, cfg, jsonFile, outer,
			configFile, badDataFile, video, "relative.jpg", "",
		},
		AllowedRoots: []string{mediaRoot, frameRoot, previewCache, dataDir},
		DataDir:      dataDir,
		CgroupRoot:   cgroupRoot,
	})

	if report.Supported != featureSupported() {
		t.Fatalf("supported = %v want %v", report.Supported, featureSupported())
	}
	if report.Deduped != 1 {
		t.Fatalf("deduped = %d, want 1", report.Deduped)
	}
	if report.Attempted != 4 {
		t.Fatalf("attempted = %d, want 4 safe candidates (video/frame/target/cache)", report.Attempted)
	}
	if featureSupported() {
		if report.Released != 4 || report.Failed != 0 {
			t.Fatalf("released/failed = %d/%d report=%+v", report.Released, report.Failed, report)
		}
		if report.Bytes != int64(len("video-bytes")+len("jpg-bytes")+len("out-bytes")+len("cache-bytes")) {
			t.Fatalf("bytes = %d", report.Bytes)
		}
		if report.Kinds["video"] != 1 || report.Kinds["image"] != 3 {
			t.Fatalf("kinds = %v", report.Kinds)
		}
		if report.CgroupBefore == nil || !report.CgroupBefore.Available || report.CgroupBefore.File == nil || *report.CgroupBefore.File != 1000 {
			t.Fatalf("cgroup before = %+v", report.CgroupBefore)
		}
	} else {
		if report.Released != 0 || !strings.Contains(report.Reason, "posix_fadvise 仅支持 Linux") {
			t.Fatalf("non-linux degradation = %+v", report)
		}
	}
	reasons := map[string]int{}
	for _, item := range report.SkippedItems {
		reasons[item.Reason]++
	}
	for _, want := range []string{"protected_data_file", "unsupported_extension", "outside_allowed_roots", "protected_data_root", "relative_path", "empty_path"} {
		if reasons[want] == 0 {
			t.Fatalf("missing skip reason %q: %+v", want, report.SkippedItems)
		}
	}

	// The report must never leak absolute paths or media names.
	encoded := ""
	for _, item := range report.SkippedItems {
		encoded += item.Reason + " "
	}
	for _, item := range report.Failures {
		encoded += item.Reason + " "
	}
	for _, secret := range []string{root, "ABC-123", "secret.jpg", "preview.jpg", "tasks.db"} {
		if strings.Contains(encoded, secret) {
			t.Fatalf("report leaked %q: %s", secret, encoded)
		}
	}
}

func TestReleaseRequiresAllowedRoots(t *testing.T) {
	root := t.TempDir()
	file := writeFile(t, filepath.Join(root, "a.jpg"), "x")
	report := Release(Options{Op: "test", Paths: []string{file}})
	if report.Attempted != 0 {
		t.Fatalf("no allowed roots must not attempt files: %+v", report)
	}
	found := false
	for _, item := range report.SkippedItems {
		if item.Reason == "missing_allowed_roots" || item.Reason == "outside_allowed_roots" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected missing/outside root skip: %+v", report.SkippedItems)
	}
}

func TestReleaseRejectsFilesystemRootAsAllowedRoot(t *testing.T) {
	roots, notes := resolveAllowedRoots([]string{"/"})
	if len(roots) != 0 || len(notes) == 0 {
		t.Fatalf("filesystem root must be rejected: roots=%v notes=%v", roots, notes)
	}
}
