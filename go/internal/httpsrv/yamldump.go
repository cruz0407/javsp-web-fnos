package httpsrv

import (
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"javsp-go/internal/contracts/pyjson"
)

// This file is a faithful port of PyYAML's block emitter (yaml.safe_dump with
// allow_unicode=True, sort_keys=False, default_flow_style=False, width=80).
// It replaces the previous ad-hoc dumper that over-quoted any string containing
// ':' and indented sequences under their key (D3). Scalar quoting follows
// emitter.analyze_scalar + choose_scalar_style + the SafeLoader implicit
// resolvers; sequences are indentless (items at the parent key's indent); plain
// and single-quoted scalars fold at spaces past column 80.

const yamlBestWidth = 80

type yamlEmitter struct {
	b          strings.Builder
	column     int
	whitespace bool
	indention  bool
	indent     int
	openEnded  bool
	rootContext bool
}

// DumpYAML renders a block-style YAML document like yaml.safe_dump(value,
// allow_unicode=True, sort_keys=False).
func DumpYAML(value any) string {
	e := &yamlEmitter{whitespace: true, indention: true, indent: 0}
	e.emitNode(value, 0)
	if e.openEnded {
		e.writeLineBreak()
		e.b.WriteString("...")
	}
	out := e.b.String()
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out
}

func (e *yamlEmitter) writeIndicator(indicator string, needWhitespace, whitespace, indention bool) {
	if !e.whitespace && needWhitespace {
		e.b.WriteByte(' ')
		e.column++
	}
	e.b.WriteString(indicator)
	e.column += len(indicator)
	e.whitespace = whitespace
	e.indention = e.indention && indention
	e.openEnded = false
}

func (e *yamlEmitter) writeLineBreak() {
	e.b.WriteByte('\n')
	e.whitespace = true
	e.indention = true
	e.column = 0
}

func (e *yamlEmitter) writeIndent() {
	indent := e.indent
	if !e.indention || e.column > indent || (e.column == indent && !e.whitespace) {
		e.writeLineBreak()
	}
	if e.column < indent {
		e.whitespace = true
		n := indent - e.column
		e.b.WriteString(strings.Repeat(" ", n))
		e.column = indent
	}
}

// emitNode dispatches a root value at the given indent (block context).
func (e *yamlEmitter) emitNode(value any, indent int) {
	switch v := value.(type) {
	case *OrderedMap:
		if v == nil || v.Len() == 0 {
			e.writeIndicator("{}", true, false, false)
			return
		}
		e.emitMapping(v.Keys(), func(key string) any { val, _ := v.Get(key); return val }, indent, false)
	case map[string]any:
		if len(v) == 0 {
			e.writeIndicator("{}", true, false, false)
			return
		}
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		e.emitMapping(keys, func(key string) any { return v[key] }, indent, false)
	case []any:
		if len(v) == 0 {
			e.writeIndicator("[]", true, false, false)
			return
		}
		e.emitSequence(v, indent, false)
	case []string:
		if len(v) == 0 {
			e.writeIndicator("[]", true, false, false)
			return
		}
		items := make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
		e.emitSequence(items, indent, false)
	default:
		e.rootContext = true
		saved := e.indent
		e.indent = 2 // root scalars fold at the best indent (2)
		e.emitScalarValue(value, false)
		e.indent = saved
		e.rootContext = false
	}
}

func (e *yamlEmitter) emitMapping(keys []string, get func(string) any, indent int, inlineFirst bool) {
	for i, key := range keys {
		e.indent = indent
		if key == "" || analyzeYAMLScalar(key).multiline || utf8.RuneCountInString(key) >= 123 {
			// Empty, multiline or long keys cannot be simple keys
			// (emitter.check_simple_key: length<128 including the 5-char !!str
			// tag prefix, so len(key)<123): PyYAML emits the explicit key form
			// (? key / : value), the key scalar in non-simple context.
			e.writeIndent()
			e.writeIndicator("?", true, false, true)
			saved := e.indent
			e.indent = indent + 2
			e.writeScalar(key, false)
			e.indent = saved
			e.writeIndent()
			e.writeIndicator(":", true, false, true)
			e.emitValueInline(get(key), indent+2)
			continue
		}
		if i == 0 && inlineFirst {
			// First key sits inline after the parent '-' indicator.
		} else {
			e.writeIndent()
		}
		e.writeScalar(key, true)
		e.writeIndicator(":", false, false, false)
		e.emitValue(get(key), indent, false)
	}
}

func (e *yamlEmitter) emitSequence(items []any, indent int, inlineFirst bool) {
	for i, item := range items {
		e.indent = indent
		if i == 0 && inlineFirst {
			e.writeIndicator("-", true, false, true)
		} else {
			e.writeIndent()
			e.writeIndicator("-", true, false, true)
		}
		e.emitValue(item, indent+2, true)
	}
}

// emitValue writes a mapping/sequence entry value. afterDash distinguishes a
// sequence item (content inline after '-') from a mapping value (after ':').
// indent is the key indent for mapping values, the content indent for items.
func (e *yamlEmitter) emitValue(value any, indent int, afterDash bool) {
	switch v := value.(type) {
	case *OrderedMap:
		if v == nil || v.Len() == 0 {
			e.writeIndicator("{}", true, false, false)
			return
		}
		childIndent := indent + 2
		if afterDash {
			childIndent = indent
		} else {
			e.writeLineBreak()
		}
		e.emitMapping(v.Keys(), func(key string) any { val, _ := v.Get(key); return val }, childIndent, afterDash)
	case map[string]any:
		if len(v) == 0 {
			e.writeIndicator("{}", true, false, false)
			return
		}
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		childIndent := indent + 2
		if afterDash {
			childIndent = indent
		} else {
			e.writeLineBreak()
		}
		e.emitMapping(keys, func(key string) any { return v[key] }, childIndent, afterDash)
	case []any:
		if len(v) == 0 {
			e.writeIndicator("[]", true, false, false)
			return
		}
		if !afterDash {
			e.writeLineBreak()
		}
		e.emitSequence(v, indent, afterDash) // indentless under a mapping key
	case []string:
		if len(v) == 0 {
			e.writeIndicator("[]", true, false, false)
			return
		}
		items := make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
		if !afterDash {
			e.writeLineBreak()
		}
		e.emitSequence(items, indent, afterDash)
	default:
		foldIndent := indent + 2
		if afterDash {
			foldIndent = indent
		}
		saved := e.indent
		e.indent = foldIndent
		e.emitScalarValue(value, false)
		e.indent = saved
	}
}

// emitValueInline writes an explicit-key value: collections start inline at
// indent (first key/item after ': '), scalars follow the ':' directly.
func (e *yamlEmitter) emitValueInline(value any, indent int) {
	switch v := value.(type) {
	case *OrderedMap:
		if v == nil || v.Len() == 0 {
			e.writeIndicator("{}", true, false, false)
			return
		}
		e.emitMapping(v.Keys(), func(key string) any { val, _ := v.Get(key); return val }, indent, true)
	case map[string]any:
		if len(v) == 0 {
			e.writeIndicator("{}", true, false, false)
			return
		}
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		e.emitMapping(keys, func(key string) any { return v[key] }, indent, true)
	case []any:
		if len(v) == 0 {
			e.writeIndicator("[]", true, false, false)
			return
		}
		e.emitSequence(v, indent, true)
	case []string:
		if len(v) == 0 {
			e.writeIndicator("[]", true, false, false)
			return
		}
		items := make([]any, len(v))
		for i, s := range v {
			items[i] = s
		}
		e.emitSequence(items, indent, true)
	default:
		saved := e.indent
		e.indent = indent
		e.emitScalarValue(value, false)
		e.indent = saved
	}
}

// emitScalarValue writes a scalar value. Non-string scalars (int/float/bool/
// null) are always emitted plain (their PyYAML representation resolves to their
// own tag); strings go through the analyze/choose quoting decision.
func (e *yamlEmitter) emitScalarValue(value any, simpleKey bool) {
	if _, isStr := value.(string); isStr {
		e.writeScalar(yamlScalarText(value), simpleKey)
		return
	}
	e.writePlain(yamlScalarText(value), !simpleKey)
	e.whitespace = false
	e.indention = false
}

// yamlScalarText renders a non-string scalar in its PyYAML representation.
// Strings pass through unchanged (quoting is decided by writeScalar).
func yamlScalarText(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case string:
		return v
	case bool:
		if v {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case int32:
		return strconv.FormatInt(int64(v), 10)
	case uint64:
		return strconv.FormatUint(v, 10)
	case float64:
		return yamlFloatText(v)
	case float32:
		return yamlFloatText(float64(v))
	case pyjson.Number:
		return string(v)
	default:
		return pyjson.DumpString(v)
	}
}

// yamlFloatText mirrors SafeRepresenter.represent_float.
func yamlFloatText(f float64) string {
	if math.IsNaN(f) {
		return ".nan"
	}
	if math.IsInf(f, 1) {
		return ".inf"
	}
	if math.IsInf(f, -1) {
		return "-.inf"
	}
	value := strings.ToLower(pyjson.FormatFloat(f))
	if !strings.Contains(value, ".") && strings.Contains(value, "e") {
		value = strings.Replace(value, "e", ".0e", 1)
	}
	return value
}

// writeScalar chooses the style and writes the scalar (block context).
func (e *yamlEmitter) writeScalar(text string, simpleKey bool) {
	a := analyzeYAMLScalar(text)
	style := chooseYAMLStyle(a, simpleKey)
	switch style {
	case '\'':
		e.writeSingleQuoted(text, !simpleKey)
	case '"':
		e.writeDoubleQuoted(text, !simpleKey)
	default:
		e.writePlain(text, !simpleKey)
	}
	e.whitespace = false
	e.indention = false
}

type yamlScalarAnalysis struct {
	text              string
	empty             bool
	multiline         bool
	allowBlockPlain   bool
	allowSingleQuoted bool
	allowDoubleQuoted bool
	allowBlock        bool
}

func isYAMLBreak(ch rune) bool {
	return ch == '\n' || ch == '\u0085' || ch == '\u2028' || ch == '\u2029'
}

func isYAMLWS(ch rune) bool {
	return ch == 0 || ch == ' ' || ch == '\t' || ch == '\r' || isYAMLBreak(ch)
}

// analyzeYAMLScalar ports emitter.analyze_scalar (allow_unicode=True).
func analyzeYAMLScalar(s string) yamlScalarAnalysis {
	if s == "" {
		return yamlScalarAnalysis{text: s, empty: true, allowBlockPlain: true, allowSingleQuoted: true, allowDoubleQuoted: true}
	}
	r := []rune(s)
	blockIndicators := false
	lineBreaks := false
	specialCharacters := false
	leadingSpace, leadingBreak, trailingSpace, trailingBreak := false, false, false, false
	breakSpace, spaceBreak := false, false
	if strings.HasPrefix(s, "---") || strings.HasPrefix(s, "...") {
		blockIndicators = true
	}
	precededByWhitespace := true
	previousSpace, previousBreak := false, false
	for i, ch := range r {
		followedByWhitespace := i+1 >= len(r) || isYAMLWS(r[i+1])
		if i == 0 {
			if strings.ContainsRune("#,[]{}&*!|>'\"%@`", ch) {
				blockIndicators = true
			}
			if ch == '?' || ch == ':' {
				if followedByWhitespace {
					blockIndicators = true
				}
			}
			if ch == '-' && followedByWhitespace {
				blockIndicators = true
			}
		} else {
			if ch == ':' && followedByWhitespace {
				blockIndicators = true
			}
			if ch == '#' && precededByWhitespace {
				blockIndicators = true
			}
		}
		if isYAMLBreak(ch) {
			lineBreaks = true
		}
		if !(ch == '\n' || (ch >= 0x20 && ch <= 0x7E)) {
			if (ch == 0x85 || (ch >= 0xA0 && ch <= 0xD7FF) || (ch >= 0xE000 && ch <= 0xFFFD) || (ch >= 0x10000 && ch < 0x10FFFF)) && ch != 0xFEFF {
				// unicode characters allowed with allow_unicode=True
			} else {
				specialCharacters = true
			}
		}
		if ch == ' ' {
			if i == 0 {
				leadingSpace = true
			}
			if i == len(r)-1 {
				trailingSpace = true
			}
			if previousBreak {
				breakSpace = true
			}
			previousSpace, previousBreak = true, false
		} else if isYAMLBreak(ch) {
			if i == 0 {
				leadingBreak = true
			}
			if i == len(r)-1 {
				trailingBreak = true
			}
			if previousSpace {
				spaceBreak = true
			}
			previousSpace, previousBreak = false, true
		} else {
			previousSpace, previousBreak = false, false
		}
		precededByWhitespace = isYAMLWS(ch)
	}
	a := yamlScalarAnalysis{
		text:              s,
		multiline:         lineBreaks,
		allowBlockPlain:   true,
		allowSingleQuoted: true,
		allowDoubleQuoted: true,
		allowBlock:        true,
	}
	if leadingSpace || leadingBreak || trailingSpace || trailingBreak {
		a.allowBlockPlain = false
	}
	if trailingSpace {
		a.allowBlock = false
	}
	if breakSpace {
		a.allowBlockPlain = false
		a.allowSingleQuoted = false
	}
	if spaceBreak || specialCharacters {
		a.allowBlockPlain = false
		a.allowSingleQuoted = false
		a.allowBlock = false
	}
	if lineBreaks {
		a.allowBlockPlain = false
	}
	if blockIndicators {
		a.allowBlockPlain = false
	}
	return a
}

// chooseYAMLStyle ports choose_scalar_style for block context with implicit[0]
// set when the plain scalar resolves to the str tag.
func chooseYAMLStyle(a yamlScalarAnalysis, simpleKey bool) byte {
	if !(simpleKey && (a.empty || a.multiline)) && a.allowBlockPlain && yamlResolvesToStr(a) {
		return 0 // plain
	}
	if a.allowSingleQuoted && !(simpleKey && a.multiline) {
		return '\''
	}
	return '"'
}

// yamlResolvesToStr reports whether the plain scalar would resolve to the str
// tag (i.e. matches none of the SafeLoader implicit non-str resolvers).
func yamlResolvesToStr(a yamlScalarAnalysis) bool { return !yamlNonStrResolver(a.text) }

var (
	yamlBoolRE      = regexp.MustCompile(`^(?:yes|Yes|YES|no|No|NO|true|True|TRUE|false|False|FALSE|on|On|ON|off|Off|OFF)$`)
	yamlFloatRE2    = regexp.MustCompile(`^(?:[-+]?(?:[0-9][0-9_]*)\.[0-9_]*(?:[eE][-+][0-9]+)?|\.[0-9][0-9_]*(?:[eE][-+][0-9]+)?|[-+]?[0-9][0-9_]*(?::[0-5]?[0-9])+\.[0-9_]*|[-+]?\.(?:inf|Inf|INF)|\.(?:nan|NaN|NAN))$`)
	yamlIntRE2      = regexp.MustCompile(`^(?:[-+]?0b[0-1_]+|[-+]?0[0-7_]+|[-+]?(?:0|[1-9][0-9_]*)|[-+]?0x[0-9a-fA-F_]+|[-+]?[1-9][0-9_]*(?::[0-5]?[0-9])+)$`)
	yamlMergeRE     = regexp.MustCompile(`^<<$`)
	yamlNullRE      = regexp.MustCompile(`^(?:~|null|Null|NULL|)$`)
	yamlTimestampRE = regexp.MustCompile(`^(?:[0-9][0-9][0-9][0-9]-[0-9][0-9]-[0-9][0-9]|[0-9][0-9][0-9][0-9]-[0-9][0-9]?-[0-9][0-9]?(?:[Tt]|[ \t]+)[0-9][0-9]?:[0-9][0-9]:[0-9][0-9](?:\.[0-9]*)?(?:[ \t]*(?:Z|[-+][0-9][0-9]?(?::[0-9][0-9])?))?)$`)
	yamlValueRE     = regexp.MustCompile(`^=$`)
	yamlTagRE       = regexp.MustCompile(`^(?:!|&|\*)$`)
)

// yamlNonStrResolver reports whether text resolves to a non-str implicit tag.
func yamlNonStrResolver(text string) bool {
	if text == "" {
		return true // null
	}
	switch text[0] {
	case 'y', 'Y', 'n', 'N', 't', 'T', 'f', 'F', 'o', 'O':
		if yamlBoolRE.MatchString(text) {
			return true
		}
	}
	if yamlNullRE.MatchString(text) || yamlMergeRE.MatchString(text) || yamlValueRE.MatchString(text) || yamlTagRE.MatchString(text) {
		return true
	}
	switch text[0] {
	case '-', '+', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9', '.':
		if yamlFloatRE2.MatchString(text) || yamlIntRE2.MatchString(text) || yamlTimestampRE.MatchString(text) {
			return true
		}
	}
	return false
}

// writePlain ports write_plain (split at spaces past best_width).
func (e *yamlEmitter) writePlain(text string, split bool) {
	if e.rootContext {
		e.openEnded = true
	}
	if text == "" {
		return
	}
	if !e.whitespace {
		e.b.WriteByte(' ')
		e.column++
	}
	e.whitespace = false
	e.indention = false
	r := []rune(text)
	spaces := false
	start, end := 0, 0
	for end <= len(r) {
		var ch rune = -1
		if end < len(r) {
			ch = r[end]
		}
		if spaces {
			if ch != ' ' {
				if start+1 == end && e.column > yamlBestWidth && split && start != 0 && end != len(r) {
					e.writeIndent()
				} else {
					data := string(r[start:end])
					e.column += len([]rune(data))
					e.b.WriteString(data)
				}
				start = end
			}
		} else {
			if ch == -1 || ch == ' ' || isYAMLBreak(ch) {
				data := string(r[start:end])
				e.column += len([]rune(data))
				e.b.WriteString(data)
				start = end
			}
		}
		if ch != -1 {
			spaces = ch == ' '
		}
		end++
	}
}

// writeSingleQuoted ports write_single_quoted.
func (e *yamlEmitter) writeSingleQuoted(text string, split bool) {
	if !e.whitespace {
		e.b.WriteByte(' ')
		e.column++
	}
	e.b.WriteByte('\'')
	e.column++
	e.whitespace = false
	e.indention = false
	r := []rune(text)
	spaces := false
	breaks := false
	start, end := 0, 0
	for end <= len(r) {
		var ch rune = -1
		if end < len(r) {
			ch = r[end]
		}
		if spaces {
			if ch == -1 || ch != ' ' {
				if start+1 == end && e.column > yamlBestWidth && split && start != 0 && end != len(r) {
					e.writeIndent()
				} else {
					data := string(r[start:end])
					e.column += len([]rune(data))
					e.b.WriteString(data)
				}
				start = end
			}
		} else if breaks {
			if ch == -1 || !isYAMLBreak(ch) {
				if r[start] == '\n' {
					e.writeLineBreak()
				}
				for _, br := range string(r[start:end]) {
					if br == '\n' {
						e.writeLineBreak()
					} else {
						e.writeLineBreak()
					}
				}
				e.writeIndent()
				start = end
			}
		} else {
			if ch == -1 || ch == ' ' || isYAMLBreak(ch) || ch == '\'' {
				if ch == '\'' {
					data := string(r[start:end])
					e.column += len([]rune(data))
					e.b.WriteString(data)
					e.b.WriteString("''")
					e.column += 2
					start = end + 1
				} else {
					data := string(r[start:end])
					e.column += len([]rune(data))
					e.b.WriteString(data)
					start = end
				}
			}
		}
		if ch != -1 {
			spaces = ch == ' '
			breaks = isYAMLBreak(ch)
		}
		end++
	}
	e.b.WriteByte('\'')
	e.column++
	e.whitespace = false
	e.indention = false
}

// writeDoubleQuoted ports write_double_quoted (escape non-printable/special).
func (e *yamlEmitter) writeDoubleQuoted(text string, split bool) {
	if !e.whitespace {
		e.b.WriteByte(' ')
		e.column++
	}
	e.b.WriteByte('"')
	e.column++
	e.whitespace = false
	e.indention = false
	r := []rune(text)
	start, end := 0, 0
	for end <= len(r) {
		var ch rune = -1
		if end < len(r) {
			ch = r[end]
		}
		if ch == -1 || ch == '"' || ch == '\\' || ch == 0x85 || ch == 0x2028 || ch == 0x2029 || ch == 0xFEFF ||
			(ch >= 0x20 && ch <= 0x7E) == false && !(ch >= 0xA0 && ch <= 0xD7FF) && !(ch >= 0xE000 && ch <= 0xFFFD) && !(ch >= 0x10000 && ch < 0x10FFFF) {
			if start < end {
				data := string(r[start:end])
				e.column += len([]rune(data))
				e.b.WriteString(data)
				start = end
			}
			if ch != -1 {
				esc := yamlDoubleEscape(ch)
				e.column += len(esc)
				e.b.WriteString(esc)
				start = end + 1
			}
		}
		if ch == -1 {
			break
		}
		end++
	}
	e.b.WriteByte('"')
	e.column++
	e.whitespace = false
	e.indention = false
}

func yamlDoubleEscape(ch rune) string {
	switch ch {
	case '"':
		return "\\\""
	case '\\':
		return "\\\\"
	case 0:
		return "\\0"
	case 0x07:
		return "\\a"
	case 0x08:
		return "\\b"
	case 0x09:
		return "\\t"
	case 0x0A:
		return "\\n"
	case 0x0B:
		return "\\v"
	case 0x0C:
		return "\\f"
	case 0x0D:
		return "\\r"
	case 0x1B:
		return "\\e"
	case 0x85:
		return "\\N"
	case 0xA0:
		return "\\_"
	case 0x2028:
		return "\\L"
	case 0x2029:
		return "\\P"
	}
	if ch <= 0xFF {
		return "\\x" + padHex(uint64(ch), 2)
	}
	if ch <= 0xFFFF {
		return "\\u" + padHex(uint64(ch), 4)
	}
	return "\\U" + padHex(uint64(ch), 8)
}

func padHex(v uint64, width int) string {
	s := strconv.FormatUint(v, 16)
	for len(s) < width {
		s = "0" + s
	}
	return s
}
