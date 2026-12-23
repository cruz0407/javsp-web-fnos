package artwork

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
)

// ---------------------------------------------------------------------------
// Python-like value helpers for task/catalog JSON documents.
// Task records are decoded by tasks.TaskStore with json.Number scalars, while
// tests and adapters may use float64/int/string/bool. These helpers accept all
// of those shapes and mirror the truthiness/str() rules the Python code uses.
// ---------------------------------------------------------------------------

func asMap(value any) map[string]any {
	switch t := value.(type) {
	case nil:
		return nil
	case map[string]any:
		return t
	case *pyjson.OrderedMap:
		if t == nil {
			return nil
		}
		out := map[string]any{}
		for _, key := range t.Keys() {
			v, _ := t.Get(key)
			out[key] = v
		}
		return out
	case pyjson.OrderedMap:
		out := map[string]any{}
		for _, key := range t.Keys() {
			v, _ := t.Get(key)
			out[key] = v
		}
		return out
	}
	return nil
}

func asList(value any) []any {
	switch t := value.(type) {
	case nil:
		return nil
	case []any:
		return t
	case []string:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = v
		}
		return out
	case []map[string]any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = v
		}
		return out
	}
	return nil
}

// pythonTruthy mirrors Python's bool(value).
func pythonTruthy(value any) bool {
	switch t := value.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case json.Number:
		f, err := t.Float64()
		return err == nil && f != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0 && !math.IsNaN(t)
	case []any:
		return len(t) > 0
	case map[string]any:
		return len(t) > 0
	case *pyjson.OrderedMap:
		return t != nil && t.Len() > 0
	}
	return true
}

// pyStr mirrors str(value) for the scalar shapes stored in task documents.
func pyStr(value any) string {
	switch t := value.(type) {
	case nil:
		return ""
	case string:
		return t
	case json.Number:
		return string(t)
	case pyjson.Number:
		return string(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return pythonFloatRepr(t)
	case bool:
		if t {
			return "True"
		}
		return "False"
	case []byte:
		return string(t)
	}
	return fmt.Sprint(value)
}

// pythonFloatRepr mirrors CPython repr(float); the pyjson package already
// implements the exact rule used by the wire layer, so reuse it through a
// tiny JSON round trip-free formatting helper.
func pythonFloatRepr(value float64) string {
	if math.IsNaN(value) {
		return "nan"
	}
	if math.IsInf(value, 1) {
		return "inf"
	}
	if math.IsInf(value, -1) {
		return "-inf"
	}
	if value == math.Trunc(value) && math.Abs(value) < 1e16 {
		return strconv.FormatFloat(value, 'f', 1, 64)
	}
	formatted := strconv.FormatFloat(value, 'g', -1, 64)
	// strconv emits exponents without a sign/leading zero padding in a few
	// cases; task documents mostly carry integers as json.Number, so the
	// compact form is sufficient here.
	return formatted
}

// pyOr mirrors `value or fallback`.
func pyOr(value, fallback any) any {
	if pythonTruthy(value) {
		return value
	}
	return fallback
}

func stringOf(value any) string {
	if s, ok := value.(string); ok {
		return s
	}
	if value == nil {
		return ""
	}
	return pyStr(value)
}

func trimmed(value any) string { return strings.TrimSpace(stringOf(value)) }

func trimmedOr(value any, fallback string) string {
	text := strings.TrimSpace(stringOf(value))
	if text == "" {
		return fallback
	}
	return text
}

func intOf(value any, fallback int) int {
	switch t := value.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return int(i)
		}
		if f, err := t.Float64(); err == nil {
			return int(f)
		}
	case pyjson.Number:
		if i, err := strconv.ParseInt(string(t), 10, 64); err == nil {
			return int(i)
		}
		if f, err := strconv.ParseFloat(string(t), 64); err == nil {
			return int(f)
		}
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		text := strings.TrimSpace(t)
		if text == "" {
			return fallback
		}
		if i, err := strconv.Atoi(text); err == nil {
			return i
		}
		if f, err := strconv.ParseFloat(text, 64); err == nil {
			return int(f)
		}
	}
	return fallback
}

func int64Of(value any, fallback int64) int64 {
	switch t := value.(type) {
	case json.Number:
		if i, err := t.Int64(); err == nil {
			return i
		}
		if f, err := t.Float64(); err == nil {
			return int64(f)
		}
	case int:
		return int64(t)
	case int64:
		return t
	case float64:
		return int64(t)
	case string:
		if i, err := strconv.ParseInt(strings.TrimSpace(t), 10, 64); err == nil {
			return i
		}
	}
	return fallback
}

func floatOf(value any, fallback float64) float64 {
	switch t := value.(type) {
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return f
		}
	case pyjson.Number:
		if f, err := strconv.ParseFloat(string(t), 64); err == nil {
			return f
		}
	case int:
		return float64(t)
	case int64:
		return float64(t)
	case float64:
		return t
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(t), 64); err == nil {
			return f
		}
	}
	return fallback
}

func boolOf(value any, fallback bool) bool {
	switch t := value.(type) {
	case bool:
		return t
	case string:
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "true", "1", "on", "yes", "y", "t":
			return true
		case "false", "0", "off", "no", "n", "f", "":
			return false
		}
	case json.Number:
		if f, err := t.Float64(); err == nil {
			return f != 0
		}
	case float64:
		return t != 0
	case int:
		return t != 0
	case nil:
		return fallback
	}
	return fallback
}

// deepCopyValue clones JSON-like values (maps, lists, scalars) so mutations do
// not leak into cached or caller-owned documents.
func deepCopyValue(value any) any {
	switch t := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[k] = deepCopyValue(v)
		}
		return out
	case *pyjson.OrderedMap:
		if t == nil {
			return nil
		}
		out := make(map[string]any, t.Len())
		for _, k := range t.Keys() {
			v, _ := t.Get(k)
			out[k] = deepCopyValue(v)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = deepCopyValue(v)
		}
		return out
	case []string:
		return append([]string(nil), t...)
	default:
		return value
	}
}

func deepCopyMap(value map[string]any) map[string]any {
	if value == nil {
		return nil
	}
	return deepCopyValue(value).(map[string]any)
}

// nestedMap returns the map at key, creating it when requested.
func nestedMap(parent map[string]any, key string, create bool) map[string]any {
	if parent == nil {
		return nil
	}
	if value, ok := parent[key]; ok {
		if m := asMap(value); m != nil {
			return m
		}
	}
	if !create {
		return nil
	}
	out := map[string]any{}
	parent[key] = out
	return out
}

// nestedList returns the list at key as []any (nil when absent).
func nestedList(parent map[string]any, key string) []any {
	if parent == nil {
		return nil
	}
	return asList(parent[key])
}

func stringList(value any) []string {
	items := asList(value)
	if items == nil {
		if values, ok := value.([]string); ok {
			return append([]string(nil), values...)
		}
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		out = append(out, stringOf(item))
	}
	return out
}

// canonicalJSON mirrors Python json.dumps(value, ensure_ascii=False,
// sort_keys=True) for the simple maps/lists/scalars used in fingerprints.
func canonicalJSON(value any) string {
	var b strings.Builder
	writeCanonical(&b, normalizeCanonical(value))
	return b.String()
}

func normalizeCanonical(value any) any {
	switch t := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, v := range t {
			out[k] = normalizeCanonical(v)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = normalizeCanonical(v)
		}
		return out
	case []string:
		out := make([]any, len(t))
		for i, v := range t {
			out[i] = v
		}
		return out
	default:
		return value
	}
}

func writeCanonical(b *strings.Builder, value any) {
	switch t := value.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		b.WriteString(jsonQuote(t))
	case json.Number:
		b.WriteString(string(t))
	case pyjson.Number:
		b.WriteString(string(t))
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		b.WriteString(pythonFloatRepr(t))
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, key := range keys {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(jsonQuote(key))
			b.WriteString(": ")
			writeCanonical(b, t[key])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				b.WriteString(", ")
			}
			writeCanonical(b, item)
		}
		b.WriteByte(']')
	default:
		b.WriteString(jsonQuote(pyStr(value)))
	}
}

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func jsonQuote(text string) string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(text)
	return strings.TrimRight(b.String(), "\n")
}

// isoSeconds mirrors image_search.local_now().isoformat(timespec='seconds').
func isoSeconds(now time.Time) string {
	return now.In(localLocation()).Format("2006-01-02T15:04:05-07:00")
}
