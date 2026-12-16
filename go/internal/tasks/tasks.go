// Package tasks implements the Go task queue, subprocess supervision, SQLite
// task/media index stores, atomic data/ JSON writer, cron scheduler and
// incremental decision state machine (plan §7.2/§7.3/§10/§21).
//
// Parity notes (mirrored from Python javsp_web):
//   - Python task statuses are "queued" (not "pending"). The frozen contracts
//     package names TaskPending = "pending"; this package keeps "queued" for
//     DB compatibility and accepts both "queued"/"pending" during recovery.
//   - Task payloads are JSON maps so unknown fields from older task records are
//     preserved byte-for-byte across Go writes.
package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Task states. Python uses "queued"; see package comment.
const (
	TaskQueued    = "queued"
	TaskPending   = "pending"
	TaskRunning   = "running"
	TaskSucceeded = "succeeded"
	TaskFailed    = "failed"
	TaskCancelled = "cancelled"
)

// Constants frozen from Python tasks.py / plan §7.
const (
	EnvTaskWorkers = "JAVSP_WEB_TASK_WORKERS"
	DefaultWorkers = 4
	MinWorkers     = 1
	MaxWorkers     = 32
	MaxLogLines    = 5000
	MaxDisplayLogs = 1500
	DefaultStableS = 15
	TaskNone       = ""
)

// Task is a JSON-compatible task record. Unknown keys are preserved.
type Task map[string]any

// String returns a trimmed string field (empty when absent).
func (t Task) String(key string) string {
	if t == nil {
		return ""
	}
	v, ok := t[key]
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

// Int returns an integer field, accepting JSON float64/json.Number/string.
func (t Task) Int(key string) (int, bool) {
	if t == nil {
		return 0, false
	}
	return ToInt(t[key])
}

// Bool returns a boolean field.
func (t Task) Bool(key string) bool {
	if t == nil {
		return false
	}
	return ToBool(t[key])
}

// Strings returns a []string field.
func (t Task) Strings(key string) []string {
	if t == nil {
		return nil
	}
	return ToStrings(t[key])
}

// Map returns a nested map field.
func (t Task) Map(key string) map[string]any {
	if t == nil {
		return nil
	}
	m, _ := t[key].(map[string]any)
	return m
}

// Has reports whether the key exists.
func (t Task) Has(key string) bool {
	if t == nil {
		return false
	}
	_, ok := t[key]
	return ok
}

// Clone deep-copies the task through JSON.
func (t Task) Clone() Task {
	if t == nil {
		return nil
	}
	b, err := json.Marshal(t)
	if err != nil {
		out := Task{}
		for k, v := range t {
			out[k] = v
		}
		return out
	}
	var out Task
	if err := json.Unmarshal(b, &out); err != nil {
		out = Task{}
		for k, v := range t {
			out[k] = v
		}
	}
	return out
}

// ID is shorthand for String("id").
func (t Task) ID() string { return t.String("id") }

// Status is shorthand for String("status").
func (t Task) Status() string { return t.String("status") }

// ToInt converts any JSON-ish numeric value to int.
func ToInt(v any) (int, bool) {
	switch n := v.(type) {
	case nil:
		return 0, false
	case int:
		return n, true
	case int8:
		return int(n), true
	case int16:
		return int(n), true
	case int32:
		return int(n), true
	case int64:
		return int(n), true
	case uint:
		return int(n), true
	case uint8:
		return int(n), true
	case uint16:
		return int(n), true
	case uint32:
		return int(n), true
	case uint64:
		return int(n), true
	case float32:
		return int(n), true
	case float64:
		return int(n), true
	case json.Number:
		i, err := n.Int64()
		if err == nil {
			return int(i), true
		}
		f, err := n.Float64()
		if err == nil {
			return int(f), true
		}
		return 0, false
	case string:
		s := strings.TrimSpace(n)
		if i, err := strconv.Atoi(s); err == nil {
			return i, true
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return int(f), true
		}
		return 0, false
	default:
		return 0, false
	}
}

// ToBool converts a JSON-ish bool.
func ToBool(v any) bool {
	switch b := v.(type) {
	case nil:
		return false
	case bool:
		return b
	case string:
		switch strings.ToLower(strings.TrimSpace(b)) {
		case "1", "true", "yes", "on":
			return true
		}
		return false
	default:
		if i, ok := ToInt(v); ok {
			return i != 0
		}
		return false
	}
}

// ToStrings converts a JSON-ish list of strings.
func ToStrings(v any) []string {
	switch list := v.(type) {
	case nil:
		return nil
	case []string:
		return append([]string(nil), list...)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if item == nil {
				continue
			}
			out = append(out, fmt.Sprint(item))
		}
		return out
	default:
		return nil
	}
}

// ClampInt clamps v to [lo, hi].
func ClampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// WorkersFromEnv mirrors tasks.py: max(1, min(32, int(env('JAVSP_WEB_TASK_WORKERS', '4')))).
func WorkersFromEnv() int {
	return ParseWorkers(os.Getenv(EnvTaskWorkers))
}

// ParseWorkers parses a worker count and clamps it to 1..32 (default 4).
func ParseWorkers(raw string) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return DefaultWorkers
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return DefaultWorkers
	}
	return ClampInt(n, MinWorkers, MaxWorkers)
}

// TimezoneName mirrors timeutils.timezone_name.
func TimezoneName() string {
	if value := strings.TrimSpace(os.Getenv("JAVSP_WEB_TIMEZONE")); value != "" {
		return value
	}
	return "Asia/Shanghai"
}

// LocalNow returns the local time in the configured timezone.
func LocalNow() time.Time {
	name := TimezoneName()
	if loc, err := time.LoadLocation(name); err == nil {
		return time.Now().In(loc)
	}
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		return time.Now().In(loc)
	}
	return time.Now().In(time.FixedZone("CST", 8*3600))
}

// NowISO mirrors timeutils.now_iso (ISO-8601 with the local offset).
func NowISO() string {
	return FormatISO(LocalNow())
}

// FormatISO formats a time like Python's datetime.isoformat(): microseconds are
// printed as exactly six digits when non-zero, otherwise omitted.
func FormatISO(t time.Time) string {
	base := t.Format("2006-01-02T15:04:05")
	if micro := t.Nanosecond() / 1000; micro != 0 {
		base += fmt.Sprintf(".%06d", micro)
	}
	return base + t.Format("-07:00")
}

// ParseTimestamp mirrors timeutils.timestamp: epoch seconds or false.
func ParseTimestamp(value string) (float64, bool) {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0, false
	}
	text = strings.ReplaceAll(text, "Z", "+00:00")
	layouts := []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999-07:00",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			return float64(parsed.UnixNano()) / 1e9, true
		}
	}
	// Go's RFC3339Nano rejects lengths other than 9? It accepts variable fractional seconds;
	// also accept timezone offsets without a colon is not needed for Python output.
	return 0, false
}

// NormalizePath mirrors task_store.normalize_path: backslashes -> '/', strip
// trailing '/', casefold (approximated with Unicode lower-case).
func NormalizePath(value string) string {
	s := strings.ReplaceAll(value, "\\", "/")
	s = strings.TrimRight(s, "/")
	return strings.ToLower(s)
}

// AbsPath mirrors os.path.abspath(os.path.expanduser(value.strip())).
func AbsPath(value string) string {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(value, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			if value == "~" {
				value = home
			} else if strings.HasPrefix(value, "~/") || strings.HasPrefix(value, `~\`) {
				value = filepath.Join(home, value[2:])
			}
		}
	}
	abs, err := filepath.Abs(value)
	if err != nil {
		return filepath.Clean(value)
	}
	return abs
}

// PathKey mirrors media_index.key: normcase(abspath(path)).
func PathKey(path string) string {
	abs := AbsPath(path)
	return normCase(abs)
}

// normCase mirrors os.path.normcase.
func normCase(path string) string {
	if runtime.GOOS == "windows" {
		return strings.ToLower(strings.ReplaceAll(path, "/", "\\"))
	}
	return path
}

// DumpJSON encodes compact JSON with UTF-8 preserved (ensure_ascii=False,
// separators=(',',':')).
func DumpJSON(value any) (string, error) {
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(value); err != nil {
		return "", err
	}
	return strings.TrimSuffix(sb.String(), "\n"), nil
}

// MustBytes encodes compact JSON bytes.
func DumpBytes(value any) ([]byte, error) {
	s, err := DumpJSON(value)
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}

// DeepCopyMap clones a generic map through JSON-like recursion.
func DeepCopyValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = DeepCopyValue(v)
		}
		return out
	case Task:
		out := make(map[string]any, len(x))
		for k, v := range x {
			out[k] = DeepCopyValue(v)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, v := range x {
			out[i] = DeepCopyValue(v)
		}
		return out
	case []string:
		return append([]string(nil), x...)
	default:
		return v
	}
}

// MapValue returns v as map[string]any if possible.
func MapValue(v any) map[string]any {
	switch m := v.(type) {
	case map[string]any:
		return m
	case Task:
		return map[string]any(m)
	default:
		return nil
	}
}

// StringSliceValue returns []string from JSON-ish values.
func StringSliceValue(v any) []string { return ToStrings(v) }

// SortedStrings returns a sorted copy.
func SortedStrings(values []string) []string {
	out := append([]string(nil), values...)
	sort.Strings(out)
	return out
}

// UniqueStrings deduplicates preserving first occurrence.
func UniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, v := range values {
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

// pack is a small helper to build positional JSON payloads for state.
type orderedMap struct {
	mu sync.Mutex
	m  map[string]any
}

func newOrderedMap() *orderedMap { return &orderedMap{m: map[string]any{}} }
func (o *orderedMap) Set(k string, v any) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.m[k] = v
}
func (o *orderedMap) Map() map[string]any {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make(map[string]any, len(o.m))
	for k, v := range o.m {
		out[k] = v
	}
	return out
}
