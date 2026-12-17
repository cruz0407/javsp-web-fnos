package httpsrv

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// YAMLError carries parser coordinates (never the source excerpt), mirroring
// how server.yaml_error_message reports yaml.YAMLError marks.
type YAMLError struct {
	Line    int
	Col     int
	HasMark bool
	Detail  string
}

func (e *YAMLError) Error() string {
	if e == nil {
		return ""
	}
	if e.HasMark {
		return fmt.Sprintf("YAML error at line %d column %d: %s", e.Line, e.Col, e.Detail)
	}
	return "YAML error: " + e.Detail
}

type yamlLine struct {
	no     int
	indent int
	text   string
}

// ParseYAML parses the configuration subset used by vendor/JavSP/config.yml
// (block maps/lists, flow lists/maps, quoted scalars, comments) without an
// external dependency (go.mod is coordinator-owned). Errors carry 1-based line
// and column coordinates.
//
// PyYAML's safe_dump writes block sequences at the SAME indentation as their
// parent key ("key:\n- item"), which the parser accepts after
// normalizeYAMLSequences re-indents those runs by two spaces. Line numbers are
// preserved one-to-one, so error coordinates still point at the original lines.
func ParseYAML(content string) (any, *YAMLError) {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	normalized = normalizeYAMLSequences(normalized)
	rawLines := strings.Split(normalized, "\n")
	lines := make([]yamlLine, 0, len(rawLines))
	for index, raw := range rawLines {
		lineNo := index + 1
		if strings.ContainsRune(raw, '\t') {
			if before := strings.TrimLeft(raw, " "); strings.HasPrefix(before, "\t") {
				return nil, &YAMLError{Line: lineNo, Col: len(raw) - len(before) + 1, HasMark: true, Detail: "tab indentation"}
			}
		}
		clean := stripYAMLComment(raw)
		trimmed := strings.TrimSpace(clean)
		if trimmed == "" || trimmed == "---" || trimmed == "..." {
			continue
		}
		indent := len(clean) - len(strings.TrimLeft(clean, " "))
		lines = append(lines, yamlLine{no: lineNo, indent: indent, text: strings.TrimRight(clean[indent:], " ")})
	}
	if len(lines) == 0 {
		return nil, nil
	}
	parser := &yamlParser{lines: lines}
	value, pos, err := parser.parseBlock(0, lines[0].indent)
	if err != nil {
		return nil, err
	}
	if pos < len(lines) {
		return nil, &YAMLError{Line: lines[pos].no, Col: lines[pos].indent + 1, HasMark: true, Detail: "unexpected indentation"}
	}
	return value, nil
}

// stripYAMLComment removes a trailing YAML comment outside quotes. '#' starts
// a comment at line start or after whitespace, like PyYAML.
// normalizeYAMLSequences re-indents PyYAML-style block sequences whose items
// sit at the same column as the mapping key that introduces them
// ("key:\n- item"). Each pass fixes one nesting level (nested maps inside list
// items can introduce another such run), so the pass repeats until stable.
// Line count is never changed.
func normalizeYAMLSequences(content string) string {
	for pass := 0; pass < 8; pass++ {
		next := normalizeYAMLSequencePass(content)
		if next == content {
			return content
		}
		content = next
	}
	return content
}

func normalizeYAMLSequencePass(content string) string {
	lines := strings.Split(content, "\n")
	out := make([]string, 0, len(lines))
	inRun := false
	base := 0
	prevIndent := -1
	prevTrimmed := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			out = append(out, line)
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		isSeq := trimmed == "-" || strings.HasPrefix(trimmed, "- ")
		if inRun {
			if indent > base || (indent == base && isSeq) {
				out = append(out, strings.Repeat(" ", indent+2)+trimmed)
				prevIndent, prevTrimmed = indent, trimmed
				continue
			}
			inRun = false
		}
		if isSeq && prevIndent == indent && yamlMappingKeyLine(prevTrimmed) {
			inRun = true
			base = indent
			out = append(out, strings.Repeat(" ", indent+2)+trimmed)
			prevIndent, prevTrimmed = indent, trimmed
			continue
		}
		out = append(out, line)
		prevIndent, prevTrimmed = indent, trimmed
	}
	return strings.Join(out, "\n")
}

// yamlMappingKeyLine reports whether a trimmed line opens a mapping key whose
// value starts on the next line ("key:" or "key: # comment").
func yamlMappingKeyLine(trimmed string) bool {
	if trimmed == "" || strings.HasPrefix(trimmed, "- ") || trimmed == "-" || strings.HasPrefix(trimmed, "#") {
		return false
	}
	if !strings.HasSuffix(trimmed, ":") {
		return false
	}
	return strings.Contains(trimmed, ":")
}

func stripYAMLComment(line string) string {
	inSingle, inDouble := false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(line) && line[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '#':
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

type yamlParser struct {
	lines []yamlLine
}

func isListItem(text string) bool {
	return text == "-" || strings.HasPrefix(text, "- ")
}

func (p *yamlParser) parseBlock(pos, indent int) (any, int, *YAMLError) {
	if pos >= len(p.lines) {
		return nil, pos, nil
	}
	if isListItem(p.lines[pos].text) {
		return p.parseList(pos, indent)
	}
	return p.parseMap(pos, indent)
}

func (p *yamlParser) parseMap(pos, indent int) (any, int, *YAMLError) {
	obj := NewOrderedMap()
	for pos < len(p.lines) {
		line := p.lines[pos]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, pos, &YAMLError{Line: line.no, Col: line.indent + 1, HasMark: true, Detail: "unexpected indentation"}
		}
		if isListItem(line.text) {
			break
		}
		colon := topLevelColon(line.text)
		if colon < 0 {
			return nil, pos, &YAMLError{Line: line.no, Col: indent + 1, HasMark: true, Detail: "expected ':'"}
		}
		key := strings.TrimSpace(line.text[:colon])
		key = unquoteSimpleKey(key)
		if key == "" {
			return nil, pos, &YAMLError{Line: line.no, Col: indent + 1, HasMark: true, Detail: "empty key"}
		}
		rest := line.text[colon+1:]
		restTrimmed := strings.TrimLeft(rest, " ")
		baseCol := indent + colon + 1 + (len(rest) - len(restTrimmed)) + 1 // 1-based column of first value char
		if restTrimmed == "" {
			pos++
			if pos < len(p.lines) && p.lines[pos].indent > indent {
				value, newPos, err := p.parseBlock(pos, p.lines[pos].indent)
				if err != nil {
					return nil, pos, err
				}
				obj.Set(key, value)
				pos = newPos
			} else {
				obj.Set(key, nil)
			}
			continue
		}
		value, err := parseInlineValue(restTrimmed, line.no, baseCol)
		if err != nil {
			return nil, pos, err
		}
		obj.Set(key, value)
		pos++
	}
	return obj, pos, nil
}

func (p *yamlParser) parseList(pos, indent int) (any, int, *YAMLError) {
	items := []any{}
	for pos < len(p.lines) {
		line := p.lines[pos]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, pos, &YAMLError{Line: line.no, Col: line.indent + 1, HasMark: true, Detail: "unexpected indentation"}
		}
		if !isListItem(line.text) {
			break
		}
		afterDash := strings.TrimPrefix(line.text, "-")
		trimmed := strings.TrimLeft(afterDash, " ")
		if trimmed == "" {
			pos++
			if pos < len(p.lines) && p.lines[pos].indent > indent {
				value, newPos, err := p.parseBlock(pos, p.lines[pos].indent)
				if err != nil {
					return nil, pos, err
				}
				items = append(items, value)
				pos = newPos
			} else {
				items = append(items, nil)
			}
			continue
		}
		baseCol := line.indent + 1 + (len(afterDash) - len(trimmed)) + 1
		if colon := topLevelColon(trimmed); colon >= 0 {
			// Sequence item that is a block mapping: keys align at indent+2.
			itemIndent := indent + 2
			synthetic := []yamlLine{{no: line.no, indent: itemIndent, text: trimmed}}
			j := pos + 1
			for j < len(p.lines) && p.lines[j].indent > indent {
				if p.lines[j].indent < itemIndent {
					return nil, j, &YAMLError{Line: p.lines[j].no, Col: p.lines[j].indent + 1, HasMark: true, Detail: "bad list item indentation"}
				}
				synthetic = append(synthetic, p.lines[j])
				j++
			}
			sub := &yamlParser{lines: synthetic}
			value, _, err := sub.parseMap(0, itemIndent)
			if err != nil {
				return nil, pos, err
			}
			items = append(items, value)
			pos = j
			continue
		}
		value, err := parseInlineValue(trimmed, line.no, baseCol)
		if err != nil {
			return nil, pos, err
		}
		items = append(items, value)
		pos++
	}
	return items, pos, nil
}

// topLevelColon finds the ':' separating a mapping key from its value. It must
// be outside quotes/brackets and followed by whitespace or end of text.
func topLevelColon(text string) int {
	inSingle, inDouble := false, false
	depth := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(text) && text[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '[', '{':
			depth++
		case ']', '}':
			if depth > 0 {
				depth--
			}
		case ':':
			if depth == 0 && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t') {
				return i
			}
		}
	}
	return -1
}

func unquoteSimpleKey(key string) string {
	if len(key) >= 2 {
		if key[0] == '\'' && key[len(key)-1] == '\'' {
			return strings.ReplaceAll(key[1:len(key)-1], "''", "'")
		}
		if key[0] == '"' && key[len(key)-1] == '"' {
			if value, err := strconv.Unquote(key); err == nil {
				return value
			}
		}
	}
	return key
}

var yamlIntRE = regexp.MustCompile(`^[-+]?[0-9]+$`)
var yamlFloatRE = regexp.MustCompile(`^[-+]?(?:[0-9]+\.[0-9]*|\.[0-9]+)(?:[eE][-+]?[0-9]+)?$`)
var yamlExpRE = regexp.MustCompile(`^[-+]?[0-9]+[eE][-+]?[0-9]+$`)

func parseInlineValue(text string, lineNo, baseCol int) (any, *YAMLError) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return nil, nil
	}
	switch trimmed[0] {
	case '[':
		return parseFlowList(trimmed, lineNo, baseCol)
	case '{':
		return parseFlowMap(trimmed, lineNo, baseCol)
	case '\'':
		if len(trimmed) < 2 || trimmed[len(trimmed)-1] != '\'' {
			return nil, &YAMLError{Line: lineNo, Col: baseCol + len(trimmed), HasMark: true, Detail: "unterminated string"}
		}
		inner := trimmed[1 : len(trimmed)-1]
		// Reject odd unescaped quote runs inside the string.
		for i := 0; i < len(inner); i++ {
			if inner[i] == '\'' {
				if i+1 < len(inner) && inner[i+1] == '\'' {
					i++
					continue
				}
				return nil, &YAMLError{Line: lineNo, Col: baseCol + i + 1, HasMark: true, Detail: "unexpected quote"}
			}
		}
		return strings.ReplaceAll(inner, "''", "'"), nil
	case '"':
		if len(trimmed) < 2 || trimmed[len(trimmed)-1] != '"' {
			return nil, &YAMLError{Line: lineNo, Col: baseCol + len(trimmed), HasMark: true, Detail: "unterminated string"}
		}
		value, err := strconv.Unquote(trimmed)
		if err != nil {
			return nil, &YAMLError{Line: lineNo, Col: baseCol, HasMark: true, Detail: "invalid escape"}
		}
		return value, nil
	}
	switch trimmed {
	case "null", "Null", "NULL", "~":
		return nil, nil
	case "true", "True", "TRUE", "yes", "Yes", "YES", "on", "On", "ON":
		return true, nil
	case "false", "False", "FALSE", "no", "No", "NO", "off", "Off", "OFF":
		return false, nil
	}
	if yamlIntRE.MatchString(trimmed) {
		if value, err := strconv.ParseInt(trimmed, 10, 64); err == nil {
			return int(value), nil
		}
	}
	if yamlFloatRE.MatchString(trimmed) || yamlExpRE.MatchString(trimmed) {
		if value, err := strconv.ParseFloat(trimmed, 64); err == nil {
			return value, nil
		}
	}
	return trimmed, nil
}

// flowParts splits flow-collection content on top-level commas, returning each
// part's starting byte offset.
type flowPart struct {
	text  string
	start int
}

func splitFlow(content string) []flowPart {
	parts := []flowPart{}
	depth := 0
	inSingle, inDouble := false, false
	start := 0
	for i := 0; i < len(content); i++ {
		c := content[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(content) && content[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case '[', '{':
			depth++
		case ']', '}':
			if depth > 0 {
				depth--
			}
		case ',':
			if depth == 0 {
				parts = append(parts, flowPart{text: content[start:i], start: start})
				start = i + 1
			}
		}
	}
	parts = append(parts, flowPart{text: content[start:], start: start})
	return parts
}

func findMatchingBracket(text string, open, close byte) int {
	depth := 0
	inSingle, inDouble := false, false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if inSingle {
			if c == '\'' {
				if i+1 < len(text) && text[i+1] == '\'' {
					i++
					continue
				}
				inSingle = false
			}
			continue
		}
		if inDouble {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inDouble = false
			}
			continue
		}
		switch c {
		case '\'':
			inSingle = true
		case '"':
			inDouble = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func parseFlowList(text string, lineNo, baseCol int) (any, *YAMLError) {
	closeIdx := findMatchingBracket(text, '[', ']')
	if closeIdx < 0 {
		return nil, &YAMLError{Line: lineNo, Col: baseCol + len(text), HasMark: true, Detail: "unclosed list"}
	}
	if strings.TrimSpace(text[closeIdx+1:]) != "" {
		return nil, &YAMLError{Line: lineNo, Col: baseCol + closeIdx + 1, HasMark: true, Detail: "trailing content"}
	}
	content := text[1:closeIdx]
	if strings.TrimSpace(content) == "" {
		return []any{}, nil
	}
	parts := splitFlow(content)
	items := make([]any, 0, len(parts))
	previousEmpty := false
	for _, part := range parts {
		valueText := strings.TrimSpace(part.text)
		if valueText == "" {
			// A double comma (or leading/trailing comma) is a YAML syntax error;
			// mark the comma that produced the empty slot (PyYAML points at the
			// offending token column).
			col := baseCol + 1 + part.start
			if previousEmpty {
				col = baseCol + part.start // second comma of a ",," pair
			}
			return nil, &YAMLError{Line: lineNo, Col: col, HasMark: true, Detail: "empty flow item"}
		}
		value, err := parseInlineValue(valueText, lineNo, baseCol+1+part.start)
		if err != nil {
			return nil, err
		}
		items = append(items, value)
		previousEmpty = false
	}
	return items, nil
}

func parseFlowMap(text string, lineNo, baseCol int) (any, *YAMLError) {
	closeIdx := findMatchingBracket(text, '{', '}')
	if closeIdx < 0 {
		return nil, &YAMLError{Line: lineNo, Col: baseCol + len(text), HasMark: true, Detail: "unclosed map"}
	}
	content := text[1:closeIdx]
	obj := NewOrderedMap()
	if strings.TrimSpace(content) == "" {
		return obj, nil
	}
	for _, part := range splitFlow(content) {
		partText := strings.TrimSpace(part.text)
		colon := topLevelColon(partText)
		if colon < 0 {
			return nil, &YAMLError{Line: lineNo, Col: baseCol + 1 + part.start, HasMark: true, Detail: "expected ':'"}
		}
		key := unquoteSimpleKey(strings.TrimSpace(partText[:colon]))
		value, err := parseInlineValue(strings.TrimSpace(partText[colon+1:]), lineNo, baseCol+1+part.start+colon+2)
		if err != nil {
			return nil, err
		}
		obj.Set(key, value)
	}
	return obj, nil
}
