package crawlerconfig

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// This file contains a deliberately small Python lexer. It exists only to
// answer the two AST questions copy_crawlers asks without executing user code:
//
//   - does the module contain an attribute access whose name is "plot"
//     (ast.Attribute attr == "plot")?
//   - does the module contain a string constant whose value is "plot"
//     (ast.Constant value == "plot")?
//
// Comments are skipped, string literals are decoded (so a "plot" constant is
// found, while the text inside "movie.plot" is NOT mistaken for an attribute),
// and an unterminated literal reports the same "not parseable" outcome a
// Python SyntaxError produces (source_supports_copy returns False).

type pyTokenKind int

const (
	pyIdent pyTokenKind = iota
	pyString
	pyNumber
	pyDot
	pyOp
)

type pyToken struct {
	kind  pyTokenKind
	text  string
	line  int
	value string // decoded value for string tokens
}

// pyLexError marks a source the mini lexer cannot tokenize (unterminated
// string / unterminated bracket). Python would raise SyntaxError there.
type pyLexError struct {
	Message string
	Line    int
}

func (e *pyLexError) Error() string { return e.Message }

func isPyIdentStart(r rune) bool {
	return r == '_' || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r >= 0x80
}

func isPyIdentPart(r rune) bool {
	return isPyIdentStart(r) || (r >= '0' && r <= '9')
}

// stringPrefixes are the valid Python string literal prefixes (lowercase).
var stringPrefixes = map[string]bool{
	"r": true, "u": true, "b": true, "f": true,
	"rb": true, "br": true, "fr": true, "rf": true,
}

// lexPython tokenizes source. It returns a *pyLexError on an unterminated
// string literal or unbalanced closing bracket.
func lexPython(source string) ([]pyToken, error) {
	tokens := make([]pyToken, 0, 256)
	i := 0
	line := 1
	n := len(source)
	advance := func(count int) {
		for k := 0; k < count && i < n; k++ {
			if source[i] == '\n' {
				line++
			}
			i++
		}
	}
	readRune := func() (rune, int) {
		if i >= n {
			return 0, 0
		}
		r, size := utf8.DecodeRuneInString(source[i:])
		return r, size
	}
	for i < n {
		c := source[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '\f' || c == '\v':
			advance(1)
		case c == '\\' && i+1 < n && source[i+1] == '\n':
			advance(2)
		case c == '#':
			for i < n && source[i] != '\n' {
				advance(1)
			}
		case c == '\'' || c == '"':
			tok, next, err := scanPyString(source, i, "", line)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, tok)
			advance(next - i)
		case c >= '0' && c <= '9':
			end := scanPyNumberEnd(source, i)
			tokens = append(tokens, pyToken{kind: pyNumber, text: source[i:end], line: line})
			advance(end - i)
		case c == '.':
			tokens = append(tokens, pyToken{kind: pyDot, text: ".", line: line})
			advance(1)
		default:
			r, size := readRune()
			if isPyIdentStart(r) {
				start := i
				advance(size)
				for i < n {
					r2, size2 := readRune()
					if !isPyIdentPart(r2) {
						break
					}
					advance(size2)
				}
				word := source[start:i]
				// A string prefix immediately followed by a quote belongs to
				// the string literal, not to an identifier.
				if i < n && (source[i] == '\'' || source[i] == '"') && stringPrefixes[strings.ToLower(word)] {
					tok, next, err := scanPyString(source, i, strings.ToLower(word), line)
					if err != nil {
						return nil, err
					}
					tokens = append(tokens, tok)
					advance(next - i)
					continue
				}
				tokens = append(tokens, pyToken{kind: pyIdent, text: word, line: line})
				continue
			}
			if size == 0 {
				break
			}
			tokens = append(tokens, pyToken{kind: pyOp, text: string(r), line: line})
			advance(size)
		}
	}
	return tokens, nil
}

func isPyHexDigit(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// scanPyNumberEnd returns the offset just past a numeric literal: digits /
// underscores, an optional fractional part only when a digit follows the dot
// (so "1 .real" and "1..real" still produce a dot token), and an optional
// exponent. A hex/octal/binary prefix stops the scan at the prefix body.
func scanPyNumberEnd(source string, start int) int {
	i := start
	n := len(source)
	for i < n && ((source[i] >= '0' && source[i] <= '9') || source[i] == '_') {
		i++
	}
	if i+1 < n && (source[i] == 'x' || source[i] == 'X' || source[i] == 'o' || source[i] == 'O' || source[i] == 'b' || source[i] == 'B') {
		i++
		for i < n && (isPyHexDigit(source[i]) || source[i] == '_') {
			i++
		}
		return i
	}
	if i < n && source[i] == '.' {
		if i+1 < n && source[i+1] >= '0' && source[i+1] <= '9' {
			i++
			for i < n && ((source[i] >= '0' && source[i] <= '9') || source[i] == '_') {
				i++
			}
		}
	}
	if i < n && (source[i] == 'e' || source[i] == 'E') {
		j := i + 1
		if j < n && (source[j] == '+' || source[j] == '-') {
			j++
		}
		if j < n && source[j] >= '0' && source[j] <= '9' {
			i = j
			for i < n && (source[i] >= '0' && source[i] <= '9') {
				i++
			}
		}
	}
	return i
}

// scanPyString scans a string literal starting at the first quote. It returns
// the token and the offset just past the closing quote.
func scanPyString(source string, start int, prefix string, line int) (pyToken, int, error) {
	n := len(source)
	quote := source[start]
	triple := start+2 < n && source[start+1] == quote && source[start+2] == quote
	raw := strings.Contains(prefix, "r")
	width := 1
	if triple {
		width = 3
	}
	i := start + width
	var value strings.Builder
	for i < n {
		c := source[i]
		if c == '\\' {
			if i+1 >= n {
				break
			}
			if raw {
				value.WriteByte(c)
				value.WriteByte(source[i+1])
				i += 2
				continue
			}
			decoded, next := decodePyEscape(source, i)
			value.WriteString(decoded)
			i = next
			continue
		}
		if triple {
			if c == quote && i+2 < n && source[i+1] == quote && source[i+2] == quote {
				return pyToken{kind: pyString, text: source[start : i+3], line: line, value: value.String()}, i + 3, nil
			}
			value.WriteByte(c)
			i++
			continue
		}
		if c == quote {
			return pyToken{kind: pyString, text: source[start : i+1], line: line, value: value.String()}, i + 1, nil
		}
		if c == '\n' {
			break
		}
		value.WriteByte(c)
		i++
	}
	msg := "unterminated string literal"
	if triple {
		msg = "unterminated triple-quoted string literal"
	}
	return pyToken{}, n, &pyLexError{Message: msg, Line: line}
}

// decodePyEscape decodes one backslash escape starting at the backslash.
func decodePyEscape(source string, index int) (string, int) {
	n := len(source)
	if index+1 >= n {
		return "\\", n
	}
	c := source[index+1]
	switch c {
	case 'n':
		return "\n", index + 2
	case 't':
		return "\t", index + 2
	case 'r':
		return "\r", index + 2
	case '0':
		return "\x00", index + 2
	case '\\', '\'', '"':
		return string(c), index + 2
	case 'x':
		if index+4 <= n {
			if v, ok := pyHex(source[index+2 : index+4]); ok {
				return string(rune(v)), index + 4
			}
		}
	case 'u':
		if index+6 <= n {
			if v, ok := pyHex(source[index+2 : index+6]); ok {
				return string(rune(v)), index + 6
			}
		}
	case 'U':
		if index+10 <= n {
			if v, ok := pyHex(source[index+2 : index+10]); ok {
				return string(rune(v)), index + 10
			}
		}
	case '\n':
		return "", index + 2
	}
	return "\\" + string(c), index + 2
}

func pyHex(text string) (int, bool) {
	if text == "" {
		return 0, false
	}
	value := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		value *= 16
		switch {
		case c >= '0' && c <= '9':
			value += int(c - '0')
		case c >= 'a' && c <= 'f':
			value += int(c-'a') + 10
		case c >= 'A' && c <= 'F':
			value += int(c-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

// SourceSupportsCopy mirrors copy_crawlers.source_supports_copy: an AST scan
// for a "plot" attribute or a "plot" string constant. Unparseable sources
// report false, exactly like the Python SyntaxError path.
func SourceSupportsCopy(raw []byte) bool {
	tokens, err := lexPython(string(raw))
	if err != nil {
		return false
	}
	for i, tok := range tokens {
		if tok.kind == pyIdent && tok.text == "plot" && i > 0 && tokens[i-1].kind == pyDot {
			return true
		}
		if tok.kind == pyString && tok.value == "plot" {
			return true
		}
	}
	return false
}

// pythonSyntaxProblem performs the subset of compile() checks the mini lexer
// can prove (unterminated literals, unbalanced brackets). It returns a Python
// style message and 1-based line, or an empty message when nothing is found.
// When a real Python interpreter is wired (Deps.PythonPath) the caller runs
// compile() instead for the exact CPython message.
func pythonSyntaxProblem(source string) (message string, line int) {
	tokens, err := lexPython(source)
	if err != nil {
		if lexErr, ok := err.(*pyLexError); ok {
			return lexErr.Message, lexErr.Line
		}
		return err.Error(), 1
	}
	type bracket struct {
		char byte
		line int
	}
	stack := make([]bracket, 0, 8)
	closing := map[byte]byte{')': '(', ']': '[', '}': '{'}
	for _, tok := range tokens {
		if tok.kind != pyOp || len(tok.text) != 1 {
			continue
		}
		char := tok.text[0]
		switch char {
		case '(', '[', '{':
			stack = append(stack, bracket{char: char, line: tok.line})
		case ')', ']', '}':
			if len(stack) == 0 || stack[len(stack)-1].char != closing[char] {
				return fmt.Sprintf("unmatched '%c'", char), tok.line
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		open := stack[len(stack)-1]
		return fmt.Sprintf("'%c' was never closed", open.char), open.line
	}
	return "", 0
}
