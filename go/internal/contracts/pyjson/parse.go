package pyjson

import (
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxParseDepth mirrors encoding/json's 10000 nesting limit.
const maxParseDepth = 10000

// ParseJSON decodes JSON into an order-preserving value tree. Numbers stay as
// Number literals so serialising the tree reproduces the input spelling.
//
// The scanner is hand-written instead of driving encoding/json's Token()
// decoder: Token() allocates a new string for every object key and token and
// re-scans the input through a buffered reader, which made parsing the 10k
// library_films summaries (the cold overview build) allocate ~200 MiB and
// dominated the first request. The accepted grammar is RFC 8259 /
// encoding/json strict mode (no trailing commas, comments, NaN/Infinity,
// leading zeros or raw control characters in strings).
//
// ParseJSON copies every returned string, so the caller may reuse the input
// buffer. Use ParseJSONString to parse text that is already a string without
// copying each key/value (see its doc comment for the retention trade-off).
func ParseJSON(data []byte) (any, error) {
	return parseJSON(string(data), true)
}

// ParseJSONString decodes a JSON string into an order-preserving tree. The
// returned keys/values/numbers may share the input string's backing array
// (zero-copy substrings), which removes one allocation per JSON token but
// keeps the whole input alive as long as any parsed value is referenced.
// Callers that keep the parsed tree (library_films summaries, task JSON files)
// save far more memory and GC work than the input text itself costs.
func ParseJSONString(text string) (any, error) {
	return parseJSON(text, false)
}

func parseJSON(data string, cloneStrings bool) (any, error) {
	p := parser{data: data, cloneStrings: cloneStrings}
	p.skipSpace()
	if p.pos >= len(p.data) {
		return nil, fmt.Errorf("unexpected end of JSON input")
	}
	value, err := p.value()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.pos < len(p.data) {
		return nil, fmt.Errorf("invalid character %q after top-level value", p.data[p.pos])
	}
	return value, nil
}

type parser struct {
	data         string
	pos          int
	depth        int
	cloneStrings bool
}

func (p *parser) skipSpace() {
	data := p.data
	i := p.pos
	for i < len(data) {
		c := data[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		break
	}
	p.pos = i
}

func (p *parser) value() (any, error) {
	if p.pos >= len(p.data) {
		return nil, fmt.Errorf("unexpected end of JSON input")
	}
	switch c := p.data[p.pos]; c {
	case '{':
		return p.object()
	case '[':
		return p.array()
	case '"':
		return p.str()
	case 't':
		return p.literal("true", true)
	case 'f':
		return p.literal("false", false)
	case 'n':
		return p.literal("null", nil)
	default:
		if c == '-' || (c >= '0' && c <= '9') {
			return p.number()
		}
		return nil, fmt.Errorf("invalid character %q looking for beginning of value", c)
	}
}

func (p *parser) literal(word string, result any) (any, error) {
	if len(p.data)-p.pos < len(word) {
		return nil, fmt.Errorf("unexpected end of JSON input")
	}
	for i := 0; i < len(word); i++ {
		if p.data[p.pos+i] != word[i] {
			return nil, fmt.Errorf("invalid character %q in literal", p.data[p.pos+i])
		}
	}
	p.pos += len(word)
	return result, nil
}

func (p *parser) number() (Number, error) {
	data := p.data
	start := p.pos
	i := start
	if i < len(data) && data[i] == '-' {
		i++
	}
	if i >= len(data) {
		return "", fmt.Errorf("unexpected end of JSON input")
	}
	if data[i] == '0' {
		i++
	} else if data[i] >= '1' && data[i] <= '9' {
		i++
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	} else {
		return "", fmt.Errorf("invalid character %q in numeric literal", data[i])
	}
	if i < len(data) && data[i] == '.' {
		i++
		if i >= len(data) || data[i] < '0' || data[i] > '9' {
			return "", fmt.Errorf("invalid character in numeric literal")
		}
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	if i < len(data) && (data[i] == 'e' || data[i] == 'E') {
		i++
		if i < len(data) && (data[i] == '+' || data[i] == '-') {
			i++
		}
		if i >= len(data) || data[i] < '0' || data[i] > '9' {
			return "", fmt.Errorf("invalid character in numeric literal")
		}
		for i < len(data) && data[i] >= '0' && data[i] <= '9' {
			i++
		}
	}
	p.pos = i
	literal := data[start:i]
	if p.cloneStrings {
		literal = strings.Clone(literal)
	}
	return Number(literal), nil
}

func (p *parser) str() (string, error) {
	data := p.data
	start := p.pos + 1
	i := start
	nonASCII := false
	for i < len(data) {
		c := data[i]
		if c == '"' {
			raw := data[start:i]
			p.pos = i + 1
			if nonASCII && !utf8.ValidString(raw) {
				return validUTF8String(raw), nil
			}
			if p.cloneStrings {
				return strings.Clone(raw), nil
			}
			return raw, nil
		}
		if c == '\\' {
			return p.strEscaped(start, i)
		}
		if c < 0x20 {
			return "", fmt.Errorf("invalid character %q in string literal", c)
		}
		if c >= 0x80 {
			nonASCII = true
		}
		i++
	}
	return "", fmt.Errorf("unexpected end of JSON input")
}

// strEscaped decodes a string that contains at least one escape sequence;
// i points at the first backslash and data[start:i] is plain text.
func (p *parser) strEscaped(start, i int) (string, error) {
	data := p.data
	buf := make([]byte, 0, len(data)-start)
	buf = append(buf, data[start:i]...)
	for i < len(data) {
		c := data[i]
		if c == '"' {
			p.pos = i + 1
			return validUTF8StringBytes(buf), nil
		}
		if c == '\\' {
			i++
			if i >= len(data) {
				return "", fmt.Errorf("unexpected end of JSON input")
			}
			switch data[i] {
			case '"', '\\', '/':
				buf = append(buf, data[i])
				i++
			case 'b':
				buf = append(buf, '\b')
				i++
			case 'f':
				buf = append(buf, '\f')
				i++
			case 'n':
				buf = append(buf, '\n')
				i++
			case 'r':
				buf = append(buf, '\r')
				i++
			case 't':
				buf = append(buf, '\t')
				i++
			case 'u':
				r, next, err := parseUnicodeEscape(data, i+1)
				if err != nil {
					return "", err
				}
				i = next
				if utf16.IsSurrogate(r) {
					if i+1 < len(data) && data[i] == '\\' && data[i+1] == 'u' {
						if r2, next2, err2 := parseUnicodeEscape(data, i+2); err2 == nil {
							if combined := utf16.DecodeRune(r, r2); combined != utf8.RuneError {
								buf = utf8.AppendRune(buf, combined)
								i = next2
								continue
							}
						}
					}
					buf = utf8.AppendRune(buf, utf8.RuneError)
				} else {
					buf = utf8.AppendRune(buf, r)
				}
			default:
				return "", fmt.Errorf("invalid character %q in string escape code", data[i])
			}
			continue
		}
		if c < 0x20 {
			return "", fmt.Errorf("invalid character %q in string literal", c)
		}
		buf = append(buf, c)
		i++
	}
	return "", fmt.Errorf("unexpected end of JSON input")
}

func parseUnicodeEscape(data string, i int) (rune, int, error) {
	if i+4 > len(data) {
		return 0, 0, fmt.Errorf("unexpected end of JSON input")
	}
	var value rune
	for j := 0; j < 4; j++ {
		c := data[i+j]
		var digit rune
		switch {
		case c >= '0' && c <= '9':
			digit = rune(c - '0')
		case c >= 'a' && c <= 'f':
			digit = rune(c-'a') + 10
		case c >= 'A' && c <= 'F':
			digit = rune(c-'A') + 10
		default:
			return 0, 0, fmt.Errorf("invalid character %q in \\u hexadecimal character escape", c)
		}
		value = value<<4 | digit
	}
	return value, i + 4, nil
}

// validUTF8String replaces invalid bytes with U+FFFD, matching encoding/json's
// handling of malformed UTF-8 in string literals.
func validUTF8String(raw string) string {
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRuneInString(raw[i:])
		if r == utf8.RuneError && size == 1 {
			return validUTF8StringBytes([]byte(raw))
		}
		i += size
	}
	return raw
}

func validUTF8StringBytes(raw []byte) string {
	if utf8.Valid(raw) {
		return string(raw)
	}
	out := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		r, size := utf8.DecodeRune(raw[i:])
		if r == utf8.RuneError && size == 1 {
			out = append(out, 0xEF, 0xBF, 0xBD)
			i++
			continue
		}
		out = append(out, raw[i:i+size]...)
		i += size
	}
	return string(out)
}

func (p *parser) object() (any, error) {
	p.depth++
	if p.depth > maxParseDepth {
		return nil, fmt.Errorf("exceeded max depth")
	}
	defer func() { p.depth-- }()
	p.pos++ // consume '{'
	// Start with a nil map: empty objects (crawlers, images, ...) are common
	// in task summaries and allocating a bucket for each one is pure waste.
	obj := &OrderedMap{}
	p.skipSpace()
	if p.pos < len(p.data) && p.data[p.pos] == '}' {
		p.pos++
		return obj, nil
	}
	for {
		p.skipSpace()
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("unexpected end of JSON input")
		}
		if p.data[p.pos] != '"' {
			return nil, fmt.Errorf("invalid character %q looking for beginning of object key string", p.data[p.pos])
		}
		key, err := p.str()
		if err != nil {
			return nil, err
		}
		p.skipSpace()
		if p.pos >= len(p.data) || p.data[p.pos] != ':' {
			return nil, fmt.Errorf("invalid character after object key")
		}
		p.pos++
		p.skipSpace()
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		obj.Set(key, val)
		p.skipSpace()
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("unexpected end of JSON input")
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case '}':
			p.pos++
			return obj, nil
		default:
			return nil, fmt.Errorf("invalid character %q after object key:value pair", p.data[p.pos])
		}
	}
}

func (p *parser) array() (any, error) {
	p.depth++
	if p.depth > maxParseDepth {
		return nil, fmt.Errorf("exceeded max depth")
	}
	defer func() { p.depth-- }()
	p.pos++ // consume '['
	list := []any{}
	p.skipSpace()
	if p.pos < len(p.data) && p.data[p.pos] == ']' {
		p.pos++
		return list, nil
	}
	for {
		p.skipSpace()
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		list = append(list, val)
		p.skipSpace()
		if p.pos >= len(p.data) {
			return nil, fmt.Errorf("unexpected end of JSON input")
		}
		switch p.data[p.pos] {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return list, nil
		default:
			return nil, fmt.Errorf("invalid character %q after array element", p.data[p.pos])
		}
	}
}
