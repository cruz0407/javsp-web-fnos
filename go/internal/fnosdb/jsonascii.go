package fnosdb

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"javsp-go/internal/contracts/pyjson"
)

// dumpsASCII mirrors json.dumps(value, ensure_ascii=True) with CPython's
// default separators (", " and ": "). It backs the revision fingerprints, so
// the byte stream must match Python for the same tree.
func dumpsASCII(value any) string {
	var b strings.Builder
	writeASCII(&b, value)
	return b.String()
}

func writeASCII(b *strings.Builder, value any) {
	switch v := value.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if v {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case string:
		writeASCIIString(b, v)
	case int:
		fmt.Fprintf(b, "%d", v)
	case int64:
		fmt.Fprintf(b, "%d", v)
	case float64:
		if math.IsNaN(v) {
			b.WriteString("NaN")
		} else if math.IsInf(v, 1) {
			b.WriteString("Infinity")
		} else if math.IsInf(v, -1) {
			b.WriteString("-Infinity")
		} else {
			b.WriteString(pyjson.FormatFloat(v))
		}
	case pyjson.Number:
		b.WriteString(string(v))
	case []any:
		b.WriteString("[")
		for i, item := range v {
			if i > 0 {
				b.WriteString(", ")
			}
			writeASCII(b, item)
		}
		b.WriteString("]")
	case *pyjson.OrderedMap:
		b.WriteString("{")
		if v != nil {
			for i, key := range sortedKeys(v) {
				if i > 0 {
					b.WriteString(", ")
				}
				writeASCIIString(b, key)
				b.WriteString(": ")
				item, _ := v.Get(key)
				writeASCII(b, item)
			}
		}
		b.WriteString("}")
	default:
		writeASCIIString(b, fmt.Sprint(value))
	}
}

func sortedKeys(obj *pyjson.OrderedMap) []string {
	keys := append([]string{}, obj.Keys()...)
	// insertion sort keeps the helper dependency-free for small key sets
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

// writeASCIIString escapes like CPython's json encoder with ensure_ascii=True:
// control characters use \b\f\n\r\t or \u00xx, everything >= 0x80 becomes
// \uXXXX (surrogate pairs above the BMP), "/" stays literal.
func writeASCIIString(b *strings.Builder, text string) {
	b.WriteByte('"')
	for _, r := range text {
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
			switch {
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			case r > 0xFFFF:
				r -= 0x10000
				high := 0xD800 + (r >> 10)
				low := 0xDC00 + (r & 0x3FF)
				fmt.Fprintf(b, `\u%04x\u%04x`, high, low)
			case r >= 0x80:
				fmt.Fprintf(b, `\u%04x`, r)
			default:
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// resolvePath mirrors Path(path).resolve(): absolute path with symlinks
// resolved when the target exists.
func resolvePath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	// Missing targets keep the absolute spelling (Python resolves the parent).
	return abs, nil
}

func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}

var _ = os.Stat
