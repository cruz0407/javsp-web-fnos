package memmon

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Operation-event keys accepted by the bounded op log. Unknown keys are
// dropped so arbitrary caller data (media titles, paths, credentials) can
// never reach disk through this channel.
var opTopLevelKeys = map[string]bool{
	"task_id": true, "task_type": true, "operation": true, "op": true,
	"status": true, "stage": true, "kind": true, "source": true,
	"count": true, "total": true, "current": true, "done": true,
	"files": true, "bytes": true, "attempted": true, "released": true,
	"skipped": true, "failed": true, "deduped": true,
	"error": true, "reason": true, "duration_ms": true, "mode": true,
	"trigger": true, "delta_bytes": true, "threshold_bytes": true,
	"file_bytes": true, "before_file_bytes": true, "after_file_bytes": true,
	"peak_before_bytes": true, "peak_after_bytes": true, "peak_delta_bytes": true,
	"peak_threshold_bytes": true, "cooldown_ms": true, "merges": true,
	"file_before_bytes": true, "file_after_bytes": true, "file_delta_bytes": true,
	"active_file_before_bytes": true, "active_file_after_bytes": true, "active_file_delta_bytes": true,
	"inactive_file_before_bytes": true, "inactive_file_after_bytes": true, "inactive_file_delta_bytes": true,
	"anon_before_bytes": true, "anon_after_bytes": true, "anon_delta_bytes": true,
	"current_before_bytes": true, "current_after_bytes": true, "current_delta_bytes": true,
	"pages_reduced": true,
	"samples":       true, "burst_ms": true, "end_reason": true,
	"short_lived_count": true, "short_lived": true, "kinds": true,
	"cgroup_before": true, "cgroup_after": true, "cgroup_delta": true,
	"failures": true, "frames": true, "columns": true, "exit_code": true,
	"index": true, "pid": true, "supported": true,
	"queue_wait_ms": true, "batch_blocked": true,
	"copy_success": true, "copy_not_found": true, "copy_empty": true, "copy_mismatch": true, "copy_verification": true,
	"copy_timeout": true, "copy_network": true, "copy_parse": true, "copy_other": true,
}

var opDeniedKeys = map[string]bool{
	"title": true, "name": true, "path": true, "file": true, "filename": true,
	"url": true, "uri": true, "cookie": true, "password": true, "token": true,
	"secret": true, "authorization": true, "cmdline": true, "environ": true,
	"cmd": true, "dir": true, "directory": true, "save_dir": true,
	"input_files": true, "output": true, "path_list": true,
}

var safeKeyRE = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)
var urlTokenRE = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://\S+`)

// cgroupDigestKeys are the only keys accepted inside a cgroup_before/after/
// delta map. "file" is allowed here even though a top-level "file" field is
// denied as path-like: inside the cgroup digest it is the kernel page-cache
// counter, never a filename.
var cgroupDigestKeys = map[string]bool{
	"available": true, "version": true, "file": true, "active_file": true,
	"inactive_file": true, "anon": true, "current": true, "peak": true,
	"error": true,
}

func sanitizeCgroupDigestMap(value any) any {
	raw, ok := value.(map[string]any)
	if !ok {
		return sanitizeOpValue(value, 0)
	}
	out := map[string]any{}
	for key, item := range raw {
		lower := strings.ToLower(key)
		if !cgroupDigestKeys[lower] {
			continue
		}
		switch lower {
		case "available":
			if typed, ok := item.(bool); ok {
				out[lower] = typed
			}
		case "error":
			if typed, ok := item.(string); ok {
				out[lower] = sanitizeOpString(typed, 160)
			}
		default:
			switch item.(type) {
			case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
				out[lower] = item
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// sanitizeOpString bounds and scrubs free text: URLs, path-like tokens and
// control characters are removed before it reaches the operation log.
func sanitizeOpString(raw string, max int) string {
	if max <= 0 {
		max = 160
	}
	text := strings.ToValidUTF8(raw, "?")
	text = urlTokenRE.ReplaceAllString(text, "<url>")
	fields := strings.Fields(text)
	for index, field := range fields {
		trimmed := strings.Trim(field, "\"'`()[]{}:,;")
		if strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, `\`) ||
			(len(trimmed) > 2 && trimmed[1] == ':') {
			fields[index] = "<path>"
		}
	}
	out := strings.Join(fields, " ")
	var b strings.Builder
	for _, r := range out {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	out = strings.TrimSpace(b.String())
	if len(out) > max {
		out = out[:max]
	}
	return out
}

func sanitizeOpID(raw string, max int) string {
	if max <= 0 {
		max = 80
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == ':' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if len(out) > max {
		out = out[:max]
	}
	return out
}

func sanitizeOpValue(value any, depth int) any {
	if depth > 3 {
		return nil
	}
	switch typed := value.(type) {
	case nil, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return typed
	case string:
		return sanitizeOpString(typed, 200)
	case []string:
		out := make([]string, 0, minInt(len(typed), 16))
		for _, item := range typed {
			if len(out) >= 16 {
				break
			}
			out = append(out, sanitizeOpString(item, 120))
		}
		return out
	case []any:
		out := make([]any, 0, minInt(len(typed), 16))
		for _, item := range typed {
			if len(out) >= 16 {
				break
			}
			if clean := sanitizeOpValue(item, depth+1); clean != nil {
				out = append(out, clean)
			}
		}
		return out
	case []map[string]any:
		out := make([]any, 0, minInt(len(typed), 12))
		for _, item := range typed {
			if len(out) >= 12 {
				break
			}
			if clean := sanitizeOpValue(item, depth+1); clean != nil {
				out = append(out, clean)
			}
		}
		return out
	case []map[string]string:
		out := make([]any, 0, minInt(len(typed), 12))
		for _, item := range typed {
			if len(out) >= 12 {
				break
			}
			if clean := sanitizeOpValue(item, depth+1); clean != nil {
				out = append(out, clean)
			}
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			lower := strings.ToLower(key)
			if opDeniedKeys[lower] || !safeKeyRE.MatchString(lower) {
				continue
			}
			if clean := sanitizeOpValue(item, depth+1); clean != nil {
				out[lower] = clean
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case map[string]int:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			lower := strings.ToLower(key)
			if !safeKeyRE.MatchString(lower) || opDeniedKeys[lower] {
				continue
			}
			out[lower] = item
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			lower := strings.ToLower(key)
			if !safeKeyRE.MatchString(lower) || opDeniedKeys[lower] {
				continue
			}
			out[lower] = sanitizeOpString(item, 160)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	default:
		return nil
	}
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// buildOpRecord serialises one bounded operation event. It always returns
// valid JSON; the type is required and unknown fields are dropped.
func buildOpRecord(kind string, fields map[string]any, now time.Time) []byte {
	event := strings.ToLower(strings.TrimSpace(kind))
	if event == "" {
		event = "event"
	}
	event = sanitizeOpID(event, 48)
	record := map[string]any{
		"ts":         now.UTC().Format("2006-01-02T15:04:05.000Z"),
		"ts_unix_ms": now.UnixNano() / int64(time.Millisecond),
		"type":       event,
	}
	for key, value := range fields {
		lower := strings.ToLower(strings.TrimSpace(key))
		if !opTopLevelKeys[lower] || opDeniedKeys[lower] {
			continue
		}
		var clean any
		switch {
		case lower == "batch_blocked":
			if _, ok := value.(bool); !ok {
				continue
			}
		case lower == "queue_wait_ms" || strings.HasPrefix(lower, "copy_"):
			switch value.(type) {
			case int, int64:
			default:
				continue
			}
		}
		switch lower {
		case "task_id", "task_type", "operation", "op", "status", "stage", "kind", "source", "mode", "trigger", "end_reason":
			text, ok := value.(string)
			if !ok {
				continue
			}
			clean = sanitizeOpID(text, 64)
		case "error", "reason":
			text, ok := value.(string)
			if !ok {
				continue
			}
			clean = sanitizeOpString(text, 200)
		case "cgroup_before", "cgroup_after", "cgroup_delta":
			clean = sanitizeCgroupDigestMap(value)
		default:
			clean = sanitizeOpValue(value, 0)
		}
		if clean != nil {
			record[lower] = clean
		}
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return []byte(`{"type":"event","error":"serialize_failed"}`)
	}
	if len(raw) > MaxLineBytes {
		// Keep identity/duration and drop bulky nested evidence.
		for _, key := range []string{"short_lived", "cgroup_before", "cgroup_after", "cgroup_delta", "kinds", "failures"} {
			delete(record, key)
		}
		record["truncated"] = true
		if retry, retryErr := json.Marshal(record); retryErr == nil {
			raw = retry
		}
	}
	return raw
}
