package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// JSONPair / OrderedObject provide deterministic insertion-order JSON output
// (Python dicts preserve insertion order; Go maps do not). A1 can build
// OrderedObject values for ETag-sensitive payloads, or use DumpJSON on maps
// when sorted-key canonicalization is acceptable.
type JSONPair struct {
	Key   string
	Value any
}

// OrderedObject encodes pairs in slice order.
type OrderedObject []JSONPair

// MarshalJSON makes OrderedObject usable with encoding/json as well.
func (o OrderedObject) MarshalJSON() ([]byte, error) {
	return DumpBytes(o)
}

// pyJSONEncoder mirrors Python json.dumps(..., ensure_ascii=False) string
// escaping: no HTML escaping, no U+2028/U+2029 escaping, control chars use
// \b \f \n \r \t or \u00xx, other runes stay raw UTF-8.
type pyJSONEncoder struct {
	buf    bytes.Buffer
	pretty bool
}

func (e *pyJSONEncoder) indent(depth int) {
	for i := 0; i < depth; i++ {
		e.buf.WriteString("  ")
	}
}

func (e *pyJSONEncoder) encodeString(s string) {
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
				e.buf.WriteString(fmt.Sprintf(`\u%04x`, r))
			} else if r == utf8.RuneError {
				// Preserve replacement character as raw UTF-8.
				e.buf.WriteRune(r)
			} else {
				e.buf.WriteRune(r)
			}
		}
	}
	e.buf.WriteByte('"')
}

func (e *pyJSONEncoder) encodeFloat(f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return fmt.Errorf("unsupported float value: %v", f)
	}
	abs := math.Abs(f)
	format := byte('f')
	if abs != 0 && (abs < 1e-6 || abs >= 1e21) {
		format = 'e'
	}
	b := strconv.AppendFloat(nil, f, format, -1, 64)
	if format == 'e' {
		// Clean e-09 -> e-9, matching Go encoding/json's exponent cleanup.
		if n := len(b); n >= 4 && b[n-4] == 'e' && (b[n-3] == '-' || b[n-3] == '+') && b[n-2] == '0' {
			b = append(b[:n-2], b[n-1])
		}
	}
	e.buf.Write(b)
	return nil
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

type structFieldValue struct {
	name  string
	value reflect.Value
}

func structFields(v reflect.Value) []structFieldValue {
	t := v.Type()
	out := make([]structFieldValue, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" { // unexported
			continue
		}
		tag := field.Tag.Get("json")
		if tag == "-" {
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
		fv := v.Field(i)
		if field.Anonymous && tag == "" {
			// Flatten embedded structs.
			embedded := fv
			if embedded.Kind() == reflect.Pointer {
				if embedded.IsNil() {
					continue
				}
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				out = append(out, structFields(embedded)...)
				continue
			}
		}
		if omitEmpty && isEmptyValue(fv) {
			continue
		}
		out = append(out, structFieldValue{name: name, value: fv})
	}
	return out
}

func (e *pyJSONEncoder) encodeValue(v any, depth int) error {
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
		return e.encodeFloat(typed)
	case float32:
		return e.encodeFloat(float64(typed))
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

func (e *pyJSONEncoder) encodePairs(pairs OrderedObject, depth int) error {
	if len(pairs) == 0 {
		e.buf.WriteString("{}")
		return nil
	}
	e.buf.WriteByte('{')
	if e.pretty {
		e.buf.WriteByte('\n')
	}
	for idx, pair := range pairs {
		if e.pretty {
			e.indent(depth + 1)
		}
		e.encodeString(pair.Key)
		if e.pretty {
			e.buf.WriteString(": ")
		} else {
			e.buf.WriteByte(':')
		}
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
	if e.pretty {
		e.indent(depth)
	}
	e.buf.WriteByte('}')
	return nil
}

func (e *pyJSONEncoder) encodeReflect(v reflect.Value, depth int) error {
	for v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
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
	if v.CanInterface() {
		switch typed := v.Interface().(type) {
		case OrderedObject:
			return e.encodePairs(typed, depth)
		case json.Number:
			e.buf.WriteString(string(typed))
			return nil
		}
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
		if err := e.encodeFloat(v.Float()); err != nil {
			return err
		}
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
			if e.pretty {
				e.buf.WriteString(": ")
			} else {
				e.buf.WriteByte(':')
			}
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
		e.buf.WriteByte('{')
		if e.pretty {
			e.buf.WriteByte('\n')
		}
		for idx, field := range fields {
			if e.pretty {
				e.indent(depth + 1)
			}
			e.encodeString(field.name)
			if e.pretty {
				e.buf.WriteString(": ")
			} else {
				e.buf.WriteByte(':')
			}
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
		if e.pretty && len(fields) > 0 {
			e.indent(depth)
		}
		e.buf.WriteByte('}')
	default:
		// Fallback for exotic types: use encoding/json without HTML escaping.
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(v.Interface()); err != nil {
			return err
		}
		e.buf.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
	}
	return nil
}

func encodePythonJSON(value any, pretty bool) (string, error) {
	encoder := &pyJSONEncoder{pretty: pretty}
	if err := encoder.encodeValue(value, 0); err != nil {
		return "", err
	}
	return encoder.buf.String(), nil
}

// DumpJSON encodes compact JSON byte-compatible with Python
// json.dumps(value, ensure_ascii=False, separators=(',',':')) for ordered
// values (maps are emitted with sorted keys). OrderedObject preserves order.
func DumpJSON(value any) (string, error) {
	return encodePythonJSON(value, false)
}

// DumpJSONPretty encodes JSON with indent=2, ensure_ascii=False and no trailing
// newline, matching storage._write_json.
func DumpJSONPretty(value any) (string, error) {
	return encodePythonJSON(value, true)
}

// DumpBytes encodes compact JSON bytes.
func DumpBytes(value any) ([]byte, error) {
	s, err := DumpJSON(value)
	if err != nil {
		return nil, err
	}
	return []byte(s), nil
}
