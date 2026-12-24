package memmon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestOpLogKeepsCgroupFileCounterAndWindowFields(t *testing.T) {
	fields := map[string]any{
		"operation": "preview_failed_release", "task_id": "task-1",
		"file_before_bytes": uint64(1000), "file_after_bytes": uint64(400), "file_delta_bytes": int64(-600),
		"anon_before_bytes": uint64(2000), "anon_after_bytes": uint64(2000), "anon_delta_bytes": int64(0),
		"peak_before_bytes": uint64(5000), "peak_after_bytes": uint64(6000), "peak_delta_bytes": int64(1000),
		"pages_reduced": true,
		"cgroup_before": map[string]any{
			"available": true, "version": 2, "file": uint64(1000), "active_file": uint64(700),
			"inactive_file": uint64(300), "anon": uint64(2000), "current": uint64(3300),
			"peak": uint64(5000), "error": "/secret/media/ABC-123.mp4 failed",
		},
		"cgroup_after": map[string]any{"available": true, "version": 2, "file": uint64(400)},
		"cgroup_delta": map[string]any{"file": int64(-600), "anon": int64(0)},
		// A top-level path-like key must still be rejected.
		"file": "/secret/media/ABC-123.mp4",
		"path": "/secret/media/ABC-123.mp4",
	}
	raw := buildOpRecord("file_release", fields, time.Unix(0, 0).UTC())
	if len(raw) > MaxLineBytes {
		t.Fatalf("record exceeds line cap: %d", len(raw))
	}
	if strings.Contains(string(raw), "/secret/media") || strings.Contains(string(raw), "ABC-123") {
		t.Fatalf("record leaked a path: %s", raw)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	before, ok := decoded["cgroup_before"].(map[string]any)
	if !ok {
		t.Fatalf("cgroup_before missing: %v", decoded)
	}
	if before["file"] != float64(1000) {
		t.Fatalf("cgroup_before.file = %v (page-cache counter must survive sanitisation)", before["file"])
	}
	for _, key := range []string{"active_file", "inactive_file", "anon", "current", "peak", "available", "version"} {
		if _, ok := before[key]; !ok {
			t.Fatalf("cgroup_before.%s missing: %v", key, before)
		}
	}
	if _, ok := before["error"]; ok && strings.Contains(before["error"].(string), "/secret") {
		t.Fatalf("cgroup_before.error leaked path: %v", before["error"])
	}
	delta, _ := decoded["cgroup_delta"].(map[string]any)
	if delta == nil || delta["file"] != float64(-600) {
		t.Fatalf("cgroup_delta = %v", decoded["cgroup_delta"])
	}
	if decoded["file_delta_bytes"] != float64(-600) || decoded["pages_reduced"] != true {
		t.Fatalf("flat window fields = %v", decoded)
	}
	for _, key := range []string{"file_before_bytes", "file_after_bytes", "anon_before_bytes", "anon_after_bytes", "anon_delta_bytes", "peak_before_bytes", "peak_after_bytes", "peak_delta_bytes"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("flat field %s missing: %v", key, decoded)
		}
	}
	if _, ok := decoded["file"]; ok {
		t.Fatalf("top-level file key must stay denied: %s", raw)
	}
	if _, ok := decoded["path"]; ok {
		t.Fatalf("top-level path key must stay denied: %s", raw)
	}
}
