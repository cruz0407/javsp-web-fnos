package pyjson

import (
	"unicode/utf8"
)

// DecodeError reproduces CPython json.JSONDecodeError's (pos, msg) for a
// malformed JSON document, so FastAPI's json_invalid 422 items byte-match
// (loc ["body", pos], ctx.error = msg). Positions are rune offsets into the
// UTF-8 decoded text, exactly like the C scanner. ok=false means the document
// is valid JSON (including Python's NaN/Infinity constants and lone
// surrogates); the returned pos/msg are then meaningless.
//
// Mirrors json/decoder.py + _json.c: scan_once / parse_object / parse_array /
// scanstring, with the C scanner's message texts and positions.
func DecodeError(data []byte) (pos int, msg string, ok bool) {
	text := string(data)
	if !utf8.Valid(data) {
		// json.loads(bytes) decodes strictly; invalid UTF-8 is a
		// UnicodeDecodeError, not a JSONDecodeError. FastAPI answers 500 for
		// it; callers keep their own fallback. Report the first bad byte.
		for i := 0; i < len(data); {
			r, size := utf8.DecodeRune(data[i:])
			if r == utf8.RuneError && size == 1 {
				return i, "Expecting value", true
			}
			i += size
		}
	}
	r := []rune(text)
	idx := skipJSONWS(r, 0)
	end, epos, emsg, failed := scanJSONValue(r, idx)
	if failed {
		return epos, emsg, true
	}
	end = skipJSONWS(r, end)
	if end < len(r) {
		return end, "Extra data", true
	}
	return 0, "", false
}

func skipJSONWS(r []rune, idx int) int {
	for idx < len(r) {
		switch r[idx] {
		case ' ', '\t', '\n', '\r':
			idx++
		default:
			return idx
		}
	}
	return idx
}

func hasPrefixAt(r []rune, idx int, word string) bool {
	w := []rune(word)
	if idx+len(w) > len(r) {
		return false
	}
	for i, c := range w {
		if r[idx+i] != c {
			return false
		}
	}
	return true
}

// scanJSONValue mirrors scan_once: returns (end, errPos, errMsg, failed).
func scanJSONValue(r []rune, idx int) (int, int, string, bool) {
	if idx >= len(r) {
		return idx, idx, "Expecting value", true
	}
	switch r[idx] {
	case '"':
		return scanJSONString(r, idx)
	case '{':
		return scanJSONObject(r, idx)
	case '[':
		return scanJSONArray(r, idx)
	case 'n':
		if hasPrefixAt(r, idx, "null") {
			return idx + 4, 0, "", false
		}
	case 't':
		if hasPrefixAt(r, idx, "true") {
			return idx + 4, 0, "", false
		}
	case 'f':
		if hasPrefixAt(r, idx, "false") {
			return idx + 5, 0, "", false
		}
	case 'N':
		if hasPrefixAt(r, idx, "NaN") {
			return idx + 3, 0, "", false
		}
	case 'I':
		if hasPrefixAt(r, idx, "Infinity") {
			return idx + 8, 0, "", false
		}
	case '-':
		if hasPrefixAt(r, idx, "-Infinity") {
			return idx + 9, 0, "", false
		}
	}
	if end, matched := scanJSONNumber(r, idx); matched {
		return end, 0, "", false
	}
	return idx, idx, "Expecting value", true
}

// scanJSONNumber mirrors NUMBER_RE: -?(?:0|[1-9]\d*)(\.\d+)?([eE][-+]?\d+)?
func scanJSONNumber(r []rune, idx int) (int, bool) {
	start := idx
	if idx < len(r) && r[idx] == '-' {
		idx++
	}
	if idx >= len(r) {
		return start, false
	}
	if r[idx] == '0' {
		idx++
	} else if r[idx] >= '1' && r[idx] <= '9' {
		for idx < len(r) && r[idx] >= '0' && r[idx] <= '9' {
			idx++
		}
	} else {
		return start, false
	}
	if idx < len(r) && r[idx] == '.' {
		frac := idx + 1
		digits := frac
		for digits < len(r) && r[digits] >= '0' && r[digits] <= '9' {
			digits++
		}
		if digits > frac {
			idx = digits
		}
	}
	if idx < len(r) && (r[idx] == 'e' || r[idx] == 'E') {
		exp := idx + 1
		if exp < len(r) && (r[exp] == '+' || r[exp] == '-') {
			exp++
		}
		digits := exp
		for digits < len(r) && r[digits] >= '0' && r[digits] <= '9' {
			digits++
		}
		if digits > exp {
			idx = digits
		}
	}
	return idx, true
}

// scanJSONString mirrors the C scanstring: start is the opening quote.
func scanJSONString(r []rune, start int) (int, int, string, bool) {
	idx := start + 1
	for idx < len(r) {
		c := r[idx]
		if c == '"' {
			return idx + 1, 0, "", false
		}
		if c < 0x20 {
			return idx, idx, "Invalid control character at", true
		}
		if c != '\\' {
			idx++
			continue
		}
		// Escape sequence.
		if idx+1 >= len(r) {
			return start, start, "Unterminated string starting at", true
		}
		esc := r[idx+1]
		switch esc {
		case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
			idx += 2
		case 'u':
			if idx+5 >= len(r) || !isHexRune(r[idx+2]) || !isHexRune(r[idx+3]) || !isHexRune(r[idx+4]) || !isHexRune(r[idx+5]) {
				return idx + 1, idx + 1, "Invalid \\uXXXX escape", true
			}
			idx += 6
		default:
			return idx, idx, "Invalid \\escape", true
		}
	}
	return start, start, "Unterminated string starting at", true
}

func isHexRune(c rune) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// scanJSONObject mirrors parse_object; start is the '{'.
func scanJSONObject(r []rune, start int) (int, int, string, bool) {
	idx := skipJSONWS(r, start+1)
	if idx < len(r) && r[idx] == '}' {
		return idx + 1, 0, "", false
	}
	if idx >= len(r) || r[idx] != '"' {
		return idx, idx, "Expecting property name enclosed in double quotes", true
	}
	for {
		end, epos, emsg, failed := scanJSONString(r, idx)
		if failed {
			return end, epos, emsg, true
		}
		idx = skipJSONWS(r, end)
		if idx >= len(r) || r[idx] != ':' {
			return idx, idx, "Expecting ':' delimiter", true
		}
		idx = skipJSONWS(r, idx+1)
		end, epos, emsg, failed = scanJSONValue(r, idx)
		if failed {
			return end, epos, emsg, true
		}
		idx = skipJSONWS(r, end)
		if idx < len(r) && r[idx] == '}' {
			return idx + 1, 0, "", false
		}
		if idx >= len(r) || r[idx] != ',' {
			return idx, idx, "Expecting ',' delimiter", true
		}
		idx = skipJSONWS(r, idx+1)
		if idx >= len(r) || r[idx] != '"' {
			return idx, idx, "Expecting property name enclosed in double quotes", true
		}
	}
}

// scanJSONArray mirrors parse_array; start is the '['.
func scanJSONArray(r []rune, start int) (int, int, string, bool) {
	idx := skipJSONWS(r, start+1)
	if idx < len(r) && r[idx] == ']' {
		return idx + 1, 0, "", false
	}
	for {
		end, epos, emsg, failed := scanJSONValue(r, idx)
		if failed {
			return end, epos, emsg, true
		}
		idx = skipJSONWS(r, end)
		if idx < len(r) && r[idx] == ']' {
			return idx + 1, 0, "", false
		}
		if idx >= len(r) || r[idx] != ',' {
			return idx, idx, "Expecting ',' delimiter", true
		}
		idx = skipJSONWS(r, idx+1)
	}
}

// JSONDecodeMessage is the convenience wrapper used by HTTP handlers: it
// returns the FastAPI ctx.error text and character position for a body that
// failed to parse.
func JSONDecodeMessage(data []byte) (int, string) {
	pos, msg, failed := DecodeError(data)
	if !failed {
		return 0, "Expecting value"
	}
	return pos, msg
}
