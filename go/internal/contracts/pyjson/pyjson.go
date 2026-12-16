// Package pyjson is the single canonical Python-compatible JSON codec shared
// by every workstream (plan §10 / inventory §21). It reproduces the exact bytes
// of CPython's
//
//	json.dumps(value, ensure_ascii=False, separators=(",", ":"))
//
// and, for indented output, the `indent=2` layout used by storage._write_json:
//
//   - object key order follows insertion order (*OrderedMap / OrderedObject),
//     never Go's randomized map order (plain Go maps fall back to sorted keys
//     because their insertion order is unrecoverable);
//   - strings keep raw UTF-8: no HTML escaping, no U+2028/U+2029 escaping,
//     C0 controls use \b \f \n \r \t or \u00xx;
//   - floats use CPython's repr() shortest round-trip form (always a ".0" for
//     integral floats in the fixed-point range, exponent form outside
//     -4 <= exp < 16, two-digit signed exponent, NaN/Infinity literals).
//
// httpsrv (A1) and tasks (A2) both delegate here; do not add a third encoder.
package pyjson

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"reflect"
	"sort"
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
	case Number:
		return string(t)
	case json.Number:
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

// Number keeps a numeric literal from a parsed payload so re-serialisation
// reproduces the original spelling exactly (int vs float repr).
type Number string

// RawJSON embeds an already-serialised JSON fragment in encoder output.
type RawJSON string

// JSONPair / OrderedObject provide deterministic insertion-order JSON output
// for callers that build pair lists directly (Python dicts preserve insertion
// order; Go maps do not).
type JSONPair struct {
	Key   string
	Value any
}

// OrderedObject encodes pairs in slice order.
type OrderedObject []JSONPair

// MarshalJSON makes OrderedObject usable with encoding/json as well.
func (o OrderedObject) MarshalJSON() ([]byte, error) {
	return Encode(o)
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
	case Number:
		f, err := strconv.ParseFloat(string(t), 64)
		return err != nil || f != 0
	case json.Number:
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

// ---------------------------------------------------------------------------
// Encoder
// ---------------------------------------------------------------------------

type encoder struct {
	buf    strings.Builder
	pretty bool
}

func (e *encoder) encodeString(s string) {
	e.buf.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			e.buf.WriteString(`\"`)
		case '\\':
			e.buf.WriteString(`\\`)
		case '\b':
			e.buf.WriteString(`\b`)
		case '\f':
			e.buf.WriteString(`\f`)
		case '\n':
			e.buf.WriteString(`\n`)
		case '\r':
			e.buf.WriteString(`\r`)
		case '\t':
			e.buf.WriteString(`\t`)
		default:
			if r < 0x20 {
				fmt.Fprintf(&e.buf, `\u%04x`, r)
			} else if r == utf8.RuneError {
				// Preserve invalid bytes as the replacement character; Python
				// would have decoded the input as UTF-8 already.
				e.buf.WriteRune(r)
			} else {
				// U+2028/U+2029 and all other non-ASCII runes stay raw UTF-8
				// (ensure_ascii=False), unlike encoding/json.
				e.buf.WriteRune(r)
			}
		}
	}
	e.buf.WriteByte('"')
}

// FormatFloat reproduces CPython's repr(float) / json.dumps(float).
//
// Shortest round-trip digits come from strconv's -1 precision; the notation is
// chosen with CPython's rule (float_repr_style "short"): fixed point when
// -4 <= decimal exponent < 16, otherwise scientific with a two-digit signed
// exponent. NaN/Infinity are emitted as bare literals (allow_nan=True).
func FormatFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		switch {
		case math.IsNaN(f):
			return "NaN"
		case f > 0:
			return "Infinity"
		default:
			return "-Infinity"
		}
	}
	scientific := strconv.FormatFloat(f, 'e', -1, 64)
	idx := strings.IndexByte(scientific, 'e')
	if idx < 0 {
		return scientific
	}
	mantissa := scientific[:idx]
	exponent, err := strconv.Atoi(scientific[idx+1:])
	if err != nil {
		return scientific
	}
	if exponent < -4 || exponent >= 16 {
		// Scientific form: CPython keeps the shortest mantissa digits with no
		// forced fraction ("1e+16", not "1.0e+16") and a >=2 digit exponent.
		sign := "+"
		digits := exponent
		if exponent < 0 {
			sign = "-"
			digits = -exponent
		}
		if digits < 10 {
			return fmt.Sprintf("%se%s0%d", mantissa, sign, digits)
		}
		return fmt.Sprintf("%se%s%d", mantissa, sign, digits)
	}
	fixed := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(fixed, ".") {
		fixed += ".0"
	}
	return fixed
}

func (e *encoder) encodeFloat(f float64) {
	e.buf.WriteString(FormatFloat(f))
}

func (e *encoder) openObject(depth int) bool {
	e.buf.WriteByte('{')
	if e.pretty {
		e.buf.WriteByte('\n')
	}
	return true
}

func (e *encoder) closeObject(depth int, empty bool) {
	if e.pretty && !empty {
		e.indent(depth)
		e.buf.WriteByte('\n')
	}
	e.buf.WriteByte('}')
}

func (e *encoder) closeObjectNoNewline(depth int) {
	if e.pretty {
		e.indent(depth)
	}
	e.buf.WriteByte('}')
}

func (e *encoder) indent(depth int) {
	for i := 0; i < depth; i++ {
		e.buf.WriteString("  ")
	}
}

func (e *encoder) key(name string) {
	if e.pretty {
		e.buf.WriteString(": ")
	} else {
		e.buf.WriteByte(':')
	}
	_ = name
}

func (e *encoder) encodeValue(v any, depth int) error {
	if v == nil {
		e.buf.WriteString("null")
		return nil
	}
	switch typed := v.(type) {
	case OrderedObject:
		return e.encodePairs(typed, depth)
	case *OrderedObject:
		if typed == nil {
			e.buf.WriteString("null")
			return nil
		}
		return e.encodePairs(*typed, depth)
	case *OrderedMap:
		if typed == nil {
			e.buf.WriteString("null")
			return nil
		}
		return e.encodeOrderedMap(typed, depth)
	case RawJSON:
		e.buf.WriteString(string(typed))
		return nil
	case Number:
		if _, err := strconv.ParseFloat(string(typed), 64); err != nil {
			return err
		}
		e.buf.WriteString(string(typed))
		return nil
	case json.Number:
		if _, err := strconv.ParseFloat(string(typed), 64); err != nil {
			return err
		}
		e.buf.WriteString(string(typed))
		return nil
	case string:
		e.encodeString(typed)
		return nil
	case bool:
		if typed {
			e.buf.WriteString("true")
		} else {
			e.buf.WriteString("false")
		}
		return nil
	case float64:
		e.encodeFloat(typed)
		return nil
	case float32:
		e.encodeFloat(float64(typed))
		return nil
	case int:
		e.buf.WriteString(strconv.FormatInt(int64(typed), 10))
		return nil
	case int64:
		e.buf.WriteString(strconv.FormatInt(typed, 10))
		return nil
	case int32:
		e.buf.WriteString(strconv.FormatInt(int64(typed), 10))
		return nil
	case uint:
		e.buf.WriteString(strconv.FormatUint(uint64(typed), 10))
		return nil
	case uint64:
		e.buf.WriteString(strconv.FormatUint(typed, 10))
		return nil
	}
	return e.encodeReflect(reflect.ValueOf(v), depth)
}

func (e *encoder) encodeOrderedMap(m *OrderedMap, depth int) error {
	keys := m.keys
	if len(keys) == 0 {
		e.buf.WriteString("{}")
		return nil
	}
	e.openObject(depth)
	for idx, name := range keys {
		if e.pretty {
			e.indent(depth + 1)
		}
		e.encodeString(name)
		e.key(name)
		if err := e.encodeValue(m.vals[name], depth+1); err != nil {
			return err
		}
		if idx < len(keys)-1 {
			e.buf.WriteByte(',')
		}
		if e.pretty {
			e.buf.WriteByte('\n')
		}
	}
	e.closeObjectNoNewline(depth)
	return nil
}

func (e *encoder) encodePairs(pairs OrderedObject, depth int) error {
	if len(pairs) == 0 {
		e.buf.WriteString("{}")
		return nil
	}
	e.openObject(depth)
	for idx, pair := range pairs {
		if e.pretty {
			e.indent(depth + 1)
		}
		e.encodeString(pair.Key)
		e.key(pair.Key)
		if err := e.encodeValue(pair.Value, depth+1); err != nil {
			return err
		}
		if idx < len(pairs)-1 {
			e.buf.WriteByte(',')
		}
		if e.pretty {
			e.buf.WriteByte('\n')
		}
	}
	e.closeObjectNoNewline(depth)
	return nil
}

func (e *encoder) encodeReflect(v reflect.Value, depth int) error {
	// Unwrap interfaces first so the dynamic type (e.g. *OrderedMap stored in
	// an []any element) is recognised before pointer dereferencing.
	for v.Kind() == reflect.Interface {
		if v.IsNil() {
			e.buf.WriteString("null")
			return nil
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		e.buf.WriteString("null")
		return nil
	}
	for {
		if handled, err := e.encodeKnown(v, depth); handled || err != nil {
			return err
		}
		if v.Kind() != reflect.Pointer {
			break
		}
		if v.IsNil() {
			e.buf.WriteString("null")
			return nil
		}
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			e.buf.WriteString("true")
		} else {
			e.buf.WriteString("false")
		}
	case reflect.String:
		e.encodeString(v.String())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		e.buf.WriteString(strconv.FormatInt(v.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		e.buf.WriteString(strconv.FormatUint(v.Uint(), 10))
	case reflect.Float32, reflect.Float64:
		e.encodeFloat(v.Float())
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.IsNil() {
			e.buf.WriteString("null")
			return nil
		}
		n := v.Len()
		if n == 0 {
			e.buf.WriteString("[]")
			return nil
		}
		e.buf.WriteByte('[')
		if e.pretty {
			e.buf.WriteByte('\n')
		}
		for idx := 0; idx < n; idx++ {
			if e.pretty {
				e.indent(depth + 1)
			}
			if err := e.encodeReflect(v.Index(idx), depth+1); err != nil {
				return err
			}
			if idx < n-1 {
				e.buf.WriteByte(',')
			}
			if e.pretty {
				e.buf.WriteByte('\n')
			}
		}
		if e.pretty {
			e.indent(depth)
		}
		e.buf.WriteByte(']')
	case reflect.Map:
		if v.IsNil() {
			e.buf.WriteString("null")
			return nil
		}
		keys := v.MapKeys()
		if len(keys) == 0 {
			e.buf.WriteString("{}")
			return nil
		}
		names := make([]string, 0, len(keys))
		byName := make(map[string]reflect.Value, len(keys))
		for _, key := range keys {
			name := fmt.Sprint(key.Interface())
			names = append(names, name)
			byName[name] = key
		}
		// Go maps are unordered; sort for deterministic output. Payloads that
		// must byte-match Python use *OrderedMap instead.
		sort.Strings(names)
		e.buf.WriteByte('{')
		if e.pretty {
			e.buf.WriteByte('\n')
		}
		for idx, name := range names {
			if e.pretty {
				e.indent(depth + 1)
			}
			e.encodeString(name)
			e.key(name)
			if err := e.encodeReflect(v.MapIndex(byName[name]), depth+1); err != nil {
				return err
			}
			if idx < len(names)-1 {
				e.buf.WriteByte(',')
			}
			if e.pretty {
				e.buf.WriteByte('\n')
			}
		}
		if e.pretty {
			e.indent(depth)
		}
		e.buf.WriteByte('}')
	case reflect.Struct:
		fields := structFields(v)
		if len(fields) == 0 {
			e.buf.WriteString("{}")
			return nil
		}
		e.buf.WriteByte('{')
		if e.pretty {
			e.buf.WriteByte('\n')
		}
		for idx, field := range fields {
			if e.pretty {
				e.indent(depth + 1)
			}
			e.encodeString(field.name)
			e.key(field.name)
			if err := e.encodeReflect(field.value, depth+1); err != nil {
				return err
			}
			if idx < len(fields)-1 {
				e.buf.WriteByte(',')
			}
			if e.pretty {
				e.buf.WriteByte('\n')
			}
		}
		if e.pretty {
			e.indent(depth)
		}
		e.buf.WriteByte('}')
	default:
		// Fallback for exotic types: encoding/json without HTML escaping,
		// compacted onto one line.
		var buf strings.Builder
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v.Interface()); err != nil {
			return err
		}
		e.buf.WriteString(strings.TrimSuffix(buf.String(), "\n"))
	}
	return nil
}

type structFieldValue struct {
	name  string
	value reflect.Value
}

// encodeKnown writes values whose Go type has a Python-compatible encoding and
// reports whether it handled v.
func (e *encoder) encodeKnown(v reflect.Value, depth int) (bool, error) {
	if !v.CanInterface() {
		return false, nil
	}
	switch typed := v.Interface().(type) {
	case OrderedObject:
		return true, e.encodePairs(typed, depth)
	case *OrderedObject:
		if typed == nil {
			e.buf.WriteString("null")
			return true, nil
		}
		return true, e.encodePairs(*typed, depth)
	case *OrderedMap:
		if typed == nil {
			e.buf.WriteString("null")
			return true, nil
		}
		return true, e.encodeOrderedMap(typed, depth)
	case OrderedMap:
		return true, e.encodeOrderedMap(&typed, depth)
	case RawJSON:
		e.buf.WriteString(string(typed))
		return true, nil
	case Number:
		e.buf.WriteString(string(typed))
		return true, nil
	case json.Number:
		e.buf.WriteString(string(typed))
		return true, nil
	case json.Marshaler:
		raw, err := typed.MarshalJSON()
		if err != nil {
			return true, err
		}
		e.buf.Write(raw)
		return true, nil
	}
	return false, nil
}

// isSpecialStruct reports whether a struct type carries its own JSON encoding
// and must therefore not be flattened as an embedded field.
func isSpecialStruct(v reflect.Value) bool {
	if !v.CanInterface() {
		return false
	}
	switch v.Interface().(type) {
	case OrderedMap, *OrderedMap, OrderedObject, *OrderedObject:
		return true
	}
	return false
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Array, reflect.Map, reflect.Slice, reflect.String:
		return v.Len() == 0
	case reflect.Bool:
		return !v.Bool()
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int() == 0
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return v.Uint() == 0
	case reflect.Float32, reflect.Float64:
		return v.Float() == 0
	case reflect.Interface, reflect.Pointer:
		return v.IsNil()
	}
	return false
}

func structFields(v reflect.Value) []structFieldValue {
	t := v.Type()
	out := make([]structFieldValue, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		fv := v.Field(i)
		if field.Anonymous && tag == "" {
			// Embedded structs (including unexported struct types, matching
			// encoding/json) are flattened into the parent object.
			embedded := fv
			if embedded.Kind() == reflect.Pointer {
				if embedded.IsNil() {
					continue
				}
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct && !isSpecialStruct(embedded) {
				out = append(out, structFields(embedded)...)
				continue
			}
		}
		if field.PkgPath != "" { // unexported
			continue
		}
		name := field.Name
		omitEmpty := false
		if tag != "" {
			parts := strings.Split(tag, ",")
			if parts[0] != "" {
				name = parts[0]
			}
			for _, opt := range parts[1:] {
				if opt == "omitempty" {
					omitEmpty = true
				}
			}
		}
		if omitEmpty && isEmptyValue(fv) {
			continue
		}
		out = append(out, structFieldValue{name: name, value: fv})
	}
	return out
}

func encode(value any, pretty bool) (string, error) {
	enc := &encoder{pretty: pretty}
	if err := enc.encodeValue(value, 0); err != nil {
		return "", err
	}
	return enc.buf.String(), nil
}

// Encode encodes value as compact Python-compatible JSON bytes.
func Encode(value any) ([]byte, error) {
	text, err := encode(value, false)
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

// EncodeString encodes value as a compact Python-compatible JSON string.
func EncodeString(value any) (string, error) { return encode(value, false) }

// EncodePretty encodes value with indent=2, ensure_ascii=False and no trailing
// newline, matching storage._write_json.
func EncodePretty(value any) ([]byte, error) {
	text, err := encode(value, true)
	if err != nil {
		return nil, err
	}
	return []byte(text), nil
}

// EncodePrettyString is EncodePretty as a string.
func EncodePrettyString(value any) (string, error) { return encode(value, true) }

// Dump serialises a value like Python json.dumps(ensure_ascii=False,
// separators=(",", ":")). Encoding failures degrade to "null" so callers that
// cannot propagate an error (HTTP writers, cache keys) stay panic-free.
func Dump(v any) []byte {
	out, err := Encode(v)
	if err != nil {
		return []byte("null")
	}
	return out
}

// DumpString is Dump as a string.
func DumpString(v any) string { return string(Dump(v)) }

// DumpBytes encodes compact JSON bytes and reports errors (alias of Encode).
func DumpBytes(v any) ([]byte, error) { return Encode(v) }

// DumpPretty encodes indented JSON bytes and reports errors.
func DumpPretty(v any) ([]byte, error) { return EncodePretty(v) }

// ---------------------------------------------------------------------------
// Parser
// ---------------------------------------------------------------------------

// ParseJSON decodes JSON into an order-preserving value tree. Numbers stay as
// Number literals so serialising the tree reproduces the input spelling.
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
		return Number(t.String()), nil
	case string, bool, nil:
		return t, nil
	}
	return tok, nil
}

// ConvertToOrdered deep-converts a decoded Go value tree (map[string]any /
// []any / json.Number) into ordered values: maps become *OrderedMap with
// sorted keys (Go maps cannot recover Python insertion order), slices stay
// []any with their elements converted, numbers become Number literals.
func ConvertToOrdered(v any) any {
	switch t := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		obj := NewOrderedMap()
		for _, k := range keys {
			obj.Set(k, ConvertToOrdered(t[k]))
		}
		return obj
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = ConvertToOrdered(item)
		}
		return out
	case json.Number:
		return Number(t.String())
	case float64:
		// float64 stays float64 so Python's repr applies on output.
		return t
	default:
		return v
	}
}
