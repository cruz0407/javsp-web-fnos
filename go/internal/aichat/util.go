package aichat

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"javsp-go/internal/contracts/pyjson"
)

// newHexID mirrors uuid.uuid4().hex (32 lowercase hex characters).
func newHexID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

func randomHexN(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		panic(err)
	}
	return hex.EncodeToString(buf)
}

// jsonPlain converts pyjson/ordered values into plain JSON-marshalable trees.
func jsonPlain(v any) any {
	switch t := v.(type) {
	case *pyjson.OrderedMap:
		if t == nil {
			return nil
		}
		m := make(map[string]any, t.Len())
		for _, key := range t.Keys() {
			value, _ := t.Get(key)
			m[key] = jsonPlain(value)
		}
		return m
	case map[string]any:
		out := make(map[string]any, len(t))
		for key, value := range t {
			out[key] = jsonPlain(value)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = jsonPlain(item)
		}
		return out
	case []string:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = item
		}
		return out
	case []map[string]any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = jsonPlain(item)
		}
		return out
	case pyjson.Number:
		return string(t)
	case json.Number:
		return string(t)
	case nil, bool, string, int, int64, float64:
		return t
	default:
		return v
	}
}

// marshalJSONPython encodes like json.dumps(..., ensure_ascii=False,
// separators=(",", ":"), default=str).
func marshalJSONPython(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(jsonPlain(v)); err != nil {
		// Fall back to fmt.Sprint with default=str semantics for values JSON
		// cannot marshal (Python json.dumps(..., default=str) does the same).
		var b strings.Builder
		fallbackJSON(&b, v)
		return b.String()
	}
	return strings.TrimRight(buf.String(), "\n")
}

func fallbackJSON(b *strings.Builder, v any) {
	encoded, err := json.Marshal(v)
	if err == nil {
		b.Write(encoded)
		return
	}
	raw, _ := json.Marshal(fmt.Sprint(v))
	b.Write(raw)
}

func truncateRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit])
}

func mapValue(v any) map[string]any {
	switch t := v.(type) {
	case map[string]any:
		return t
	case *pyjson.OrderedMap:
		if t == nil {
			return nil
		}
		out := make(map[string]any, t.Len())
		for _, key := range t.Keys() {
			value, _ := t.Get(key)
			out[key] = jsonPlain(value)
		}
		return out
	}
	return nil
}

func anyMapSlice(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		out := make([]map[string]any, 0, len(t))
		for _, item := range t {
			if m := mapValue(item); m != nil {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func boolValue(v any) bool {
	flag, _ := v.(bool)
	return flag
}
