package httpsrv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// OrderedMap is a JSON object that preserves insertion order like a CPython
// dict. The web frontend and the ETag parity contract compare the exact
// serialised payload bytes produced by json.dumps(..., ensure_ascii=False,
// separators=(",", ":")), whose key order follows dict insertion order, so Go
// maps (which randomise order) cannot be used for these payloads.
type OrderedMap struct {
	keys []string
	vals map[string]any
}

// NewOrderedMap returns an empty ordered object.
func NewOrderedMap() *OrderedMap { return &OrderedMap{vals: map[string]any{}} }

// Set stores a value. Updating an existing key keeps its original position,
// exactly like a Python dict; a new key is appended.
func (m *OrderedMap) Set(key string, value any) *OrderedMap {
	if m == nil {
		return m
	}
	if m.vals == nil {
		m.vals = map[string]any{}
	}
	if _, exists := m.vals[key]; !exists {
		m.keys = append(m.keys, key)
	}
	m.vals[key] = value
	return m
}

// SetDefault stores value only when key is absent.
func (m *OrderedMap) SetDefault(key string, value any) *OrderedMap {
	if _, ok := m.Get(key); !ok {
		m.Set(key, value)
	}
	return m
}

// Get returns a value and whether the key exists.
func (m *OrderedMap) Get(key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.vals[key]
	return v, ok
}

// Has reports whether the key exists.
func (m *OrderedMap) Has(key string) bool {
	_, ok := m.Get(key)
	return ok
}

// Delete removes a key, keeping the order of the remaining keys.
func (m *OrderedMap) Delete(key string) {
	if m == nil {
		return
	}
	if _, ok := m.vals[key]; !ok {
		return
	}
	delete(m.vals, key)
	for i, k := range m.keys {
		if k == key {
			m.keys = append(m.keys[:i], m.keys[i+1:]...)
			break
		}
	}
}

// Keys returns the ordered key slice (do not mutate the returned backing array).
func (m *OrderedMap) Keys() []string {
	if m == nil {
		return nil
	}
	return m.keys
}

// Len returns the number of keys.
func (m *OrderedMap) Len() int {
	if m == nil {
		return 0
	}
	return len(m.keys)
}

// Clone makes a shallow copy with the same key order and list values copied one
// level deep (matching the lists the Python merge mutates).
func (m *OrderedMap) Clone() *OrderedMap {
	out := NewOrderedMap()
	if m == nil {
		return out
	}
	for _, k := range m.keys {
		v := m.vals[k]
		if list, ok := v.([]any); ok {
			cp := make([]any, len(list))
			copy(cp, list)
			v = cp
		}
		out.Set(k, v)
	}
	return out
}

// String returns the field as a string, or "" when absent/nil. Non-string
// scalars use their JSON text, mirroring str() for the simple values stored in
// task summaries.
func (m *OrderedMap) String(key string) string {
	v, ok := m.Get(key)
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case jsonNumber:
		return string(t)
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case bool:
		if t {
			return "true"
		}
		return "false"
	default:
		return fmt.Sprint(t)
	}
}

// Map returns the nested object value.
func (m *OrderedMap) Map(key string) *OrderedMap {
	v, _ := m.Get(key)
	if obj, ok := v.(*OrderedMap); ok {
		return obj
	}
	return nil
}

// List returns the nested list value.
func (m *OrderedMap) List(key string) []any {
	v, _ := m.Get(key)
	if list, ok := v.([]any); ok {
		return list
	}
	return nil
}

// Truthy mirrors Python truthiness for values that appear in task records.
func Truthy(v any) bool {
	switch t := v.(type) {
	case nil:
		return false
	case bool:
		return t
	case string:
		return t != ""
	case jsonNumber:
		f, err := strconv.ParseFloat(string(t), 64)
		return err != nil || f != 0
	case int:
		return t != 0
	case int64:
		return t != 0
	case float64:
		return t != 0
	case []any:
		return len(t) > 0
	case *OrderedMap:
		return t.Len() > 0
	default:
		return true
	}
}

// jsonNumber keeps a numeric literal from a parsed payload so re-serialisation
// reproduces Python's number formatting exactly (int vs float spelling).
type jsonNumber string

// DumpJSON serialises a value like Python json.dumps(ensure_ascii=False,
// separators=(",", ":")). Supported Go values: *OrderedMap, map[string]any
// (sorted keys for determinism), []any, []string, []*OrderedMap, string, bool,
// nil, int/int64/int32, float64 (Python float repr), json.Number and jsonNumber.
func DumpJSON(v any) []byte {
	var b strings.Builder
	writeJSONValue(&b, v)
	return []byte(b.String())
}

func writeJSONValue(b *strings.Builder, v any) {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writeJSONString(b, t)
	case rawJSON:
		b.WriteString(string(t))
	case jsonNumber:
		b.WriteString(string(t))
	case json.Number:
		b.WriteString(string(t))
	case int:
		b.WriteString(strconv.Itoa(t))
	case int32:
		b.WriteString(strconv.FormatInt(int64(t), 10))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case uint:
		b.WriteString(strconv.FormatUint(uint64(t), 10))
	case uint64:
		b.WriteString(strconv.FormatUint(t, 10))
	case float32:
		writePyFloat(b, float64(t))
	case float64:
		writePyFloat(b, t)
	case *OrderedMap:
		if t == nil {
			b.WriteString("null")
			return
		}
		b.WriteByte('{')
		for i, k := range t.keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, k)
			b.WriteByte(':')
			writeJSONValue(b, t.vals[k])
		}
		b.WriteByte('}')
	case []any:
		b.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONValue(b, item)
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, item := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, item)
		}
		b.WriteByte(']')
	case map[string]any:
		// Go maps are unordered; sort for deterministic output. Payloads that
		// must byte-match Python use *OrderedMap instead.
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sortStrings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, k)
			b.WriteByte(':')
			writeJSONValue(b, t[k])
		}
		b.WriteByte('}')
	default:
		// Fallback for structs and other values: standard JSON, compacted.
		raw, err := json.Marshal(v)
		if err != nil {
			b.WriteString("null")
			return
		}
		var out strings.Builder
		var tmp any
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.UseNumber()
		if err := dec.Decode(&tmp); err == nil {
			writeJSONValue(&out, convertDecoded(tmp))
			b.WriteString(out.String())
			return
		}
		b.Write(raw)
	}
}

// writePyFloat reproduces Python's repr(float) used by json.dumps: integers
// still carry ".0" and exponents keep at least two digits.
func writePyFloat(b *strings.Builder, f float64) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		// Python's json.dumps emits NaN/Infinity by default (allow_nan=True).
		switch {
		case math.IsNaN(f):
			b.WriteString("NaN")
		case f > 0:
			b.WriteString("Infinity")
		default:
			b.WriteString("-Infinity")
		}
		return
	}
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	} else if i := strings.IndexAny(s, "eE"); i >= 0 {
		// Go already writes e+05/e-05; Python writes 1e-05, 1e+20, same form.
		mantissa, exponent := s[:i], s[i:]
		if !strings.Contains(mantissa, ".") {
			s = mantissa + ".0" + exponent
		}
	}
	b.WriteString(s)
}

// writeJSONString escapes a string like Python json.dumps(ensure_ascii=False):
// only quote, backslash and C0 control characters are escaped, and U+2028 /
// U+2029 stay raw (encoding/json would escape them).
func writeJSONString(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else if r == utf8.RuneError {
				// Preserve invalid bytes as replacement chars; Python would have
				// decoded the input as UTF-8 already.
				b.WriteRune(r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// ParseJSON decodes JSON into an order-preserving value tree. Numbers stay as
// jsonNumber literals so serialising the tree reproduces the input spelling.
func ParseJSON(data []byte) (any, error) {
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.UseNumber()
	v, err := parseJSONValue(dec)
	if err != nil {
		return nil, err
	}
	// Reject trailing content, like json.loads.
	if tok, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("trailing JSON token %v", tok)
		}
		return nil, err
	}
	return v, nil
}

func parseJSONValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			obj := NewOrderedMap()
			for dec.More() {
				keyTok, err := dec.Token()
				if err != nil {
					return nil, err
				}
				key, ok := keyTok.(string)
				if !ok {
					return nil, errors.New("object key is not a string")
				}
				val, err := parseJSONValue(dec)
				if err != nil {
					return nil, err
				}
				obj.Set(key, val)
			}
			if _, err := dec.Token(); err != nil { // consume '}'
				return nil, err
			}
			return obj, nil
		case '[':
			list := []any{}
			for dec.More() {
				val, err := parseJSONValue(dec)
				if err != nil {
					return nil, err
				}
				list = append(list, val)
			}
			if _, err := dec.Token(); err != nil { // consume ']'
				return nil, err
			}
			return list, nil
		}
	case json.Number:
		return jsonNumber(t.String()), nil
	case string, bool, nil:
		return t, nil
	}
	return tok, nil
}

func convertDecoded(v any) any {
	switch t := v.(type) {
	case map[string]any:
		obj := NewOrderedMap()
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sortStrings(keys)
		for _, k := range keys {
			obj.Set(k, convertDecoded(t[k]))
		}
		return obj
	case []any:
		for i := range t {
			t[i] = convertDecoded(t[i])
		}
		return t
	case json.Number:
		return jsonNumber(t.String())
	default:
		return v
	}
}

// sortStrings is a tiny insertion sort wrapper kept here to avoid importing
// sort just for the fallback map path (which is cold).
func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}
