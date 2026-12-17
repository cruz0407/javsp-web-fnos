package taskscan

import (
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// Python dict insertion order for freshly created scan/gap tasks (task_scans.
// submit_scan / tasks.create_gap_plan). The POST /api/tasks and /api/tasks/plan
// responses return the task in this order (D1); the stored DB payload is keyed
// alphabetically by the JSON writer, so the response is re-projected here.
var scanTaskKeyOrder = []string{
	"id", "task_type", "name", "file_name", "input_directory", "input_files",
	"preset_id", "preset_name", "source", "skip_scraped", "review_guard",
	"retry_of", "status", "created_at", "started_at", "finished_at",
	"batch_id", "task_concurrency", "size_bytes", "error", "scan", "log_tail",
	"backfill", "updated_at",
}

var gapTaskKeyOrder = []string{
	"id", "task_type", "name", "file_name", "size_bytes", "input_directory",
	"input_files", "status", "created_at", "started_at", "finished_at",
	"error", "batch_id", "task_concurrency", "source", "schedule_id",
	"preset_id", "preset_name", "gap_plan", "log_tail", "updated_at",
}

var scanProgressKeyOrder = []string{"discovered_files", "created_tasks", "message"}

var gapPlanKeyOrder = []string{
	"phase", "message", "checked", "total", "items_total", "items",
	"counts", "gap_counts", "gap_total", "created", "skipped_complete",
	"skipped_attention", "skipped_active", "failed", "failures",
}

// taskIntFields are counters Python keeps as ints; Task.Clone round-trips them
// through JSON as float64, so they are narrowed back to int for the response (D5).
var taskIntFields = map[string]bool{
	"size_bytes": true, "task_concurrency": true, "return_code": true,
	"cover_count": true, "fanart_count": true, "discovered_files": true,
	"created_tasks": true, "checked": true, "total": true, "items_total": true,
	"gap_total": true, "created": true, "skipped_complete": true,
	"skipped_attention": true, "skipped_active": true, "failed": true,
}

func renderTaskInt(key string, value any) any {
	if !taskIntFields[key] {
		return orderedTaskValue(value)
	}
	switch n := value.(type) {
	case float64:
		if n == float64(int64(n)) {
			return int(n)
		}
	case int:
		return n
	}
	return orderedTaskValue(value)
}

// orderedCreatedTask renders a created scan/gap task in Python's creation order.
// trailing keys (reused/stopping) are appended in the given order.
func orderedCreatedTask(task tasks.Task, trailing ...string) *httpsrv.OrderedMap {
	order := gapTaskKeyOrder
	if task.String("task_type") == "scan" {
		order = scanTaskKeyOrder
	}
	out := httpsrv.NewOrderedMap()
	for _, key := range order {
		value, ok := task[key]
		if !ok {
			continue
		}
		switch key {
		case "scan":
			out.Set(key, orderedSubMap(value, scanProgressKeyOrder))
		case "gap_plan":
			out.Set(key, orderedGapPlan(value))
		default:
			out.Set(key, renderTaskInt(key, value))
		}
	}
	for _, key := range trailing {
		if value, ok := task[key]; ok {
			out.Set(key, orderedTaskValue(value))
		}
	}
	return out
}

func orderedGapPlan(value any) any {
	plan, ok := value.(map[string]any)
	if !ok {
		return orderedTaskValue(value)
	}
	out := httpsrv.NewOrderedMap()
	for _, key := range gapPlanKeyOrder {
		if v, ok := plan[key]; ok {
			out.Set(key, renderTaskInt(key, v))
		}
	}
	for _, key := range sortedMapKeys(plan) {
		if !out.Has(key) {
			out.Set(key, orderedTaskValue(plan[key]))
		}
	}
	return out
}

func orderedSubMap(value any, order []string) any {
	m, ok := value.(map[string]any)
	if !ok {
		return orderedTaskValue(value)
	}
	out := httpsrv.NewOrderedMap()
	for _, key := range order {
		if v, ok := m[key]; ok {
			out.Set(key, renderTaskInt(key, v))
		}
	}
	for _, key := range sortedMapKeys(m) {
		if !out.Has(key) {
			out.Set(key, orderedTaskValue(m[key]))
		}
	}
	return out
}

// orderedTaskValue converts nested maps to ordered (sorted) values, keeping
// scalars/slices as-is so int counters stay ints (D5).
func orderedTaskValue(value any) any {
	switch v := value.(type) {
	case map[string]any:
		out := httpsrv.NewOrderedMap()
		for _, key := range sortedMapKeys(v) {
			out.Set(key, orderedTaskValue(v[key]))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = orderedTaskValue(item)
		}
		return out
	default:
		return value
	}
}

func sortedMapKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}
