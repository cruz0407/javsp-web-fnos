package memmon

import (
	"encoding/json"
	"testing"
	"time"
)

func TestQueueMetricsNumericOnly(t *testing.T) {
	raw := buildOpRecord("task_end", map[string]any{"queue_wait_ms": int64(20), "batch_blocked": true, "copy_timeout": 1, "copy_other": "private", "copy_empty": []string{"private"}}, time.Now())
	var e map[string]any
	if json.Unmarshal(raw, &e) != nil || e["queue_wait_ms"] != float64(20) || e["batch_blocked"] != true || e["copy_timeout"] != float64(1) || e["copy_other"] != nil || e["copy_empty"] != nil {
		t.Fatal("missing or untyped queue metric")
	}
}
