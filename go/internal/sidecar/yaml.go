package sidecar

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// OrderedMap preserves YAML mapping order. config.yml output order is part of
// the settings contract (Python uses yaml.safe_dump(sort_keys=False)).
type OrderedMap struct {
	Keys   []string
	Values map[string]any
}

func NewOrderedMap() *OrderedMap {
	return &OrderedMap{Values: map[string]any{}}
}

func (m *OrderedMap) Get(key string) (any, bool) {
	if m == nil {
		return nil, false
	}
	v, ok := m.Values[key]
	return v, ok
}

func (m *OrderedMap) Set(key string, value any) {
	if m.Values == nil {
		m.Values = map[string]any{}
	}
	if _, ok := m.Values[key]; !ok {
		m.Keys = append(m.Keys, key)
	}
	m.Values[key] = value
}

func (m *OrderedMap) Delete(key string) {
	if m == nil {
		return
	}
	if _, ok := m.Values[key]; !ok {
		return
	}
	delete(m.Values, key)
	for i, k := range m.Keys {
		if k == key {
			m.Keys = append(m.Keys[:i], m.Keys[i+1:]...)
			break
		}
	}
}

func (m *OrderedMap) Clone() *OrderedMap {
	out := NewOrderedMap()
	if m == nil {
		return out
	}
	for _, k := range m.Keys {
		out.Set(k, cloneValue(m.Values[k]))
	}
	return out
}

// ToMap converts to plain map[string]any (used by JSON/validation paths).
func (m *OrderedMap) ToMap() map[string]any {
	out := map[string]any{}
	if m == nil {
		return out
	}
	for _, k := range m.Keys {
		out[k] = plainValue(m.Values[k])
	}
	return out
}

func (m *OrderedMap) MarshalJSON() ([]byte, error) {
	return json.Marshal(m.ToMap())
}

func cloneValue(v any) any {
	switch t := v.(type) {
	case *OrderedMap:
		return t.Clone()
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = cloneValue(item)
		}
		return out
	default:
		return v
	}
}

func plainValue(v any) any {
	switch t := v.(type) {
	case *OrderedMap:
		return t.ToMap()
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = plainValue(item)
		}
		return out
	default:
		return v
	}
}

func toOrdered(v any) any {
	switch t := v.(type) {
	case *OrderedMap:
		return t
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sortStrings(keys)
		out := NewOrderedMap()
		for _, k := range keys {
			out.Set(k, toOrdered(t[k]))
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = toOrdered(item)
		}
		return out
	default:
		return v
	}
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j] < items[j-1]; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

// YAMLParseError carries 1-based coordinates, matching yaml.YAMLError marks.
type YAMLParseError struct {
	Line int
	Col  int
	Msg  string
}

func (e *YAMLParseError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("YAML 格式错误（第 %d 行，第 %d 列）：%s", e.Line, e.Col, e.Msg)
	}
	return "YAML 格式错误：" + e.Msg
}

type yamlLine struct {
	no      int
	indent  int
	text    string // trimmed content without indentation/comments
	rawText string
}

type yamlParser struct {
	lines   []yamlLine
	pos     int
	anchors map[string]any
}

// ParseYAML parses the YAML subset used by JavSP config.yml/presets: block
// mappings & sequences, flow collections, quoted/plain scalars, anchors &
// aliases and `<<` merge keys. Unknown constructs yield a YAMLParseError with
// coordinates so the Chinese error message contract can be preserved.
func ParseYAML(source string) (any, error) {
	parser := &yamlParser{anchors: map[string]any{}}
	rawLines := strings.Split(strings.ReplaceAll(source, "\r\n", "\n"), "\n")
	for idx, raw := range rawLines {
		if strings.ContainsRune(raw, '\t') && leadingWhitespace(raw) != "" && strings.ContainsRune(leadingWhitespace(raw), '\t') {
			col := strings.IndexRune(raw, '\t') + 1
			return nil, &YAMLParseError{Line: idx + 1, Col: col, Msg: "缩进不能使用 Tab 字符"}
		}
		indent, text := splitYAMLComment(raw)
		if text == "" {
			continue
		}
		if strings.HasPrefix(text, "%") && len(parser.lines) == 0 {
			continue // directive
		}
		parser.lines = append(parser.lines, yamlLine{no: idx + 1, indent: indent, text: text, rawText: raw})
	}
	if len(parser.lines) == 0 {
		return nil, nil
	}
	if parser.lines[0].text == "---" {
		parser.pos++
		if parser.pos >= len(parser.lines) {
			return nil, nil
		}
	}
	value, err := parser.parseBlock(parser.lines[parser.pos].indent)
	if err != nil {
		return nil, err
	}
	if parser.pos < len(parser.lines) && parser.lines[parser.pos].text != "..." && parser.lines[parser.pos].text != "---" {
		line := parser.lines[parser.pos]
		return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "意外的缩进或不支持的内容"}
	}
	return value, nil
}

func leadingWhitespace(raw string) string {
	i := 0
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t') {
		i++
	}
	return raw[:i]
}

func splitYAMLComment(raw string) (int, string) {
	indent := 0
	for indent < len(raw) && raw[indent] == ' ' {
		indent++
	}
	if indent < len(raw) && raw[indent] == '\t' {
		indent++
	}
	body := raw[indent:]
	// Strip comment outside quotes, respecting ':' followed by space etc.
	var b strings.Builder
	var quote byte
	escaped := false
	for i := 0; i < len(body); i++ {
		c := body[i]
		if quote != 0 {
			b.WriteByte(c)
			if quote == '"' && escaped {
				escaped = false
				continue
			}
			if quote == '"' && c == '\\' {
				escaped = true
				continue
			}
			if c == quote {
				if quote == '\'' && i+1 < len(body) && body[i+1] == '\'' {
					b.WriteByte(body[i+1])
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			b.WriteByte(c)
			continue
		}
		if c == '#' && (i == 0 || body[i-1] == ' ' || body[i-1] == '\t') {
			break
		}
		b.WriteByte(c)
	}
	return indent, strings.TrimRight(b.String(), " \t")
}

func (p *yamlParser) parseBlock(indent int) (any, error) {
	if p.pos >= len(p.lines) {
		return nil, nil
	}
	line := p.lines[p.pos]
	if line.indent < indent {
		return nil, nil
	}
	if strings.HasPrefix(line.text, "- ") || line.text == "-" {
		return p.parseSequence(line.indent)
	}
	if _, _, ok, err := splitMappingLine(line.text); err != nil {
		return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: err.Error()}
	} else if ok {
		return p.parseMapping(line.indent)
	}
	// Scalar / flow document
	p.pos++
	return p.parseScalarOrFlow(line.text, line)
}

func (p *yamlParser) parseSequence(indent int) ([]any, error) {
	out := []any{}
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "列表项缩进不一致"}
		}
		if line.text != "-" && !strings.HasPrefix(line.text, "- ") {
			break
		}
		rest := strings.TrimSpace(strings.TrimPrefix(line.text, "-"))
		p.pos++
		if rest == "" {
			if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				value, err := p.parseBlock(p.lines[p.pos].indent)
				if err != nil {
					return nil, err
				}
				out = append(out, value)
			} else {
				out = append(out, nil)
			}
			continue
		}
		anchor := ""
		if strings.HasPrefix(rest, "&") {
			anchor, rest = splitAnchor(rest)
			rest = strings.TrimSpace(rest)
			if rest == "" {
				if p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
					value, err := p.parseBlock(p.lines[p.pos].indent)
					if err != nil {
						return nil, err
					}
					p.anchors[anchor] = value
					out = append(out, value)
				} else {
					p.anchors[anchor] = nil
					out = append(out, nil)
				}
				continue
			}
		}
		// Inline mapping item: "- key: value"
		if k, v, ok, err := splitMappingLine(rest); err == nil && ok {
			item := NewOrderedMap()
			if err := p.assignMappingEntry(item, k, v, line, indent+2); err != nil {
				return nil, err
			}
			// Subsequent lines at deeper indent belong to this mapping.
			for p.pos < len(p.lines) && p.lines[p.pos].indent > indent {
				next := p.lines[p.pos]
				k2, v2, ok2, err2 := splitMappingLine(next.text)
				if err2 != nil || !ok2 {
					return nil, &YAMLParseError{Line: next.no, Col: next.indent + 1, Msg: "列表项内映射格式无效"}
				}
				if next.indent != indent+2 && next.indent > indent {
					// Allow arbitrary deeper indent as long as consistent with first key.
				}
				p.pos++
				if err := p.assignMappingEntry(item, k2, v2, next, next.indent); err != nil {
					return nil, err
				}
			}
			if anchor != "" {
				p.anchors[anchor] = item
			}
			out = append(out, item)
			continue
		}
		value, err := p.parseScalarOrFlow(rest, line)
		if err != nil {
			return nil, err
		}
		if anchor != "" {
			p.anchors[anchor] = value
		}
		out = append(out, value)
	}
	return out, nil
}

func splitAnchor(text string) (string, string) {
	text = strings.TrimSpace(text)
	if !strings.HasPrefix(text, "&") {
		return "", text
	}
	rest := text[1:]
	i := 0
	for i < len(rest) && rest[i] != ' ' && rest[i] != '\t' {
		i++
	}
	return rest[:i], strings.TrimSpace(rest[i:])
}

func splitMappingLine(text string) (string, string, bool, error) {
	var quote byte
	escaped := false
	depth := 0
	for i := 0; i < len(text); i++ {
		c := text[i]
		if quote != 0 {
			if quote == '"' && escaped {
				escaped = false
			} else if quote == '"' && c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
		case '[', '{':
			depth++
		case ']', '}':
			depth--
		case ':':
			if depth == 0 && (i+1 == len(text) || text[i+1] == ' ' || text[i+1] == '\t') {
				key := strings.TrimSpace(text[:i])
				value := strings.TrimSpace(text[i+1:])
				if key == "" {
					return "", "", false, fmt.Errorf("配置项名称不能为空")
				}
				return unquoteMaybe(key), value, true, nil
			}
		}
	}
	return "", "", false, nil
}

func (p *yamlParser) parseMapping(indent int) (*OrderedMap, error) {
	out := NewOrderedMap()
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if line.indent < indent {
			break
		}
		if line.indent > indent {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "配置项缩进不一致"}
		}
		if strings.HasPrefix(line.text, "- ") || line.text == "-" {
			break
		}
		key, rawValue, ok, err := splitMappingLine(line.text)
		if err != nil {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: err.Error()}
		}
		if !ok {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "缺少冒号，配置项应按“配置项: 内容”填写"}
		}
		p.pos++
		if err := p.assignMappingEntry(out, key, rawValue, line, indent); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (p *yamlParser) assignMappingEntry(m *OrderedMap, key, rawValue string, line yamlLine, indent int) error {
	anchor := ""
	value := strings.TrimSpace(rawValue)
	if strings.HasPrefix(value, "&") {
		anchor, value = splitAnchor(value)
	}
	if value == "" {
		if p.pos < len(p.lines) {
			next := p.lines[p.pos]
			nextIsSeq := strings.HasPrefix(next.text, "- ") || next.text == "-"
			if next.indent > indent || (next.indent == indent && nextIsSeq) {
				parsed, err := p.parseBlock(next.indent)
				if err != nil {
					return err
				}
				if anchor != "" {
					p.anchors[anchor] = parsed
				}
				p.setMerged(m, key, parsed)
				return nil
			}
		}
		if anchor != "" {
			p.anchors[anchor] = nil
		}
		m.Set(key, nil)
		return nil
	}
	if value == "|" || value == ">" || value == "|-" || value == ">-" || value == "|+" || value == ">+" {
		text := p.collectBlockScalar(indent, value)
		if anchor != "" {
			p.anchors[anchor] = text
		}
		m.Set(key, text)
		return nil
	}
	parsed, err := p.parseScalarOrFlow(value, line)
	if err != nil {
		return err
	}
	if anchor != "" {
		p.anchors[anchor] = parsed
	}
	p.setMerged(m, key, parsed)
	return nil
}

func (p *yamlParser) setMerged(m *OrderedMap, key string, value any) {
	if key != "<<" {
		m.Set(key, value)
		return
	}
	merge := func(src any) {
		if srcMap, ok := src.(*OrderedMap); ok {
			for _, k := range srcMap.Keys {
				if _, exists := m.Get(k); !exists {
					m.Set(k, cloneValue(srcMap.Values[k]))
				}
			}
		}
	}
	switch t := value.(type) {
	case *OrderedMap:
		merge(t)
	case []any:
		for _, item := range t {
			merge(item)
		}
	default:
		m.Set(key, value)
	}
}

func (p *yamlParser) collectBlockScalar(parentIndent int, style string) string {
	folded := strings.HasPrefix(style, ">")
	chomp := ""
	if strings.HasSuffix(style, "-") {
		chomp = "-"
	} else if strings.HasSuffix(style, "+") {
		chomp = "+"
	}
	baseIndent := -1
	var lines []string
	for p.pos < len(p.lines) {
		line := p.lines[p.pos]
		if line.indent <= parentIndent {
			break
		}
		if baseIndent < 0 {
			baseIndent = line.indent
		}
		raw := line.rawText
		if len(raw) >= baseIndent {
			raw = raw[baseIndent:]
		}
		// Comments inside block scalars are content; re-derive from raw.
		lines = append(lines, raw)
		p.pos++
	}
	var text string
	if folded {
		text = strings.Join(lines, " ")
	} else {
		text = strings.Join(lines, "\n")
	}
	switch chomp {
	case "-":
	case "+":
		text += "\n"
	default:
		if text != "" {
			text += "\n"
		}
	}
	return text
}

func (p *yamlParser) parseScalarOrFlow(text string, line yamlLine) (any, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	if strings.HasPrefix(text, "*") {
		name := strings.TrimSpace(text[1:])
		if value, ok := p.anchors[name]; ok {
			return cloneValue(value), nil
		}
		return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: fmt.Sprintf("未知锚点引用 *%s", name)}
	}
	if strings.HasPrefix(text, "[") {
		if !strings.HasSuffix(text, "]") {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "列表括号未闭合"}
		}
		inner := strings.TrimSpace(text[1 : len(text)-1])
		if inner == "" {
			return []any{}, nil
		}
		parts, err := splitFlowItems(inner)
		if err != nil {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: err.Error()}
		}
		out := []any{}
		for _, part := range parts {
			value, err := p.parseScalarOrFlow(part, line)
			if err != nil {
				return nil, err
			}
			out = append(out, value)
		}
		return out, nil
	}
	if strings.HasPrefix(text, "{") {
		if !strings.HasSuffix(text, "}") {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "映射括号未闭合"}
		}
		inner := strings.TrimSpace(text[1 : len(text)-1])
		out := NewOrderedMap()
		if inner == "" {
			return out, nil
		}
		parts, err := splitFlowItems(inner)
		if err != nil {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: err.Error()}
		}
		for _, part := range parts {
			k, v, ok, err := splitMappingLine(part)
			if err != nil || !ok {
				// Flow mappings allow "k: v" without space after colon.
				if idx := strings.IndexByte(part, ':'); idx > 0 {
					k = unquoteMaybe(strings.TrimSpace(part[:idx]))
					v = strings.TrimSpace(part[idx+1:])
					ok = true
				}
			}
			if !ok {
				return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "流式映射格式无效"}
			}
			value, err := p.parseScalarOrFlow(v, line)
			if err != nil {
				return nil, err
			}
			p.setMerged(out, k, value)
		}
		return out, nil
	}
	if strings.HasPrefix(text, "[") || strings.HasPrefix(text, "{") {
		return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "括号格式无效"}
	}
	return parseYAMLScalar(text, line)
}

func splitFlowItems(inner string) ([]string, error) {
	var parts []string
	var b strings.Builder
	var quote byte
	escaped := false
	depth := 0
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if quote != 0 {
			b.WriteByte(c)
			if quote == '"' && escaped {
				escaped = false
			} else if quote == '"' && c == '\\' {
				escaped = true
			} else if c == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"':
			quote = c
			b.WriteByte(c)
		case '[', '{':
			depth++
			b.WriteByte(c)
		case ']', '}':
			depth--
			b.WriteByte(c)
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(b.String()))
				b.Reset()
				continue
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	if quote != 0 || depth != 0 {
		return nil, fmt.Errorf("括号或引号未闭合")
	}
	if strings.TrimSpace(b.String()) != "" {
		parts = append(parts, strings.TrimSpace(b.String()))
	}
	return parts, nil
}

func unquoteMaybe(text string) string {
	text = strings.TrimSpace(text)
	if len(text) >= 2 && text[0] == '\'' && text[len(text)-1] == '\'' {
		return strings.ReplaceAll(text[1:len(text)-1], "''", "'")
	}
	if len(text) >= 2 && text[0] == '"' && text[len(text)-1] == '"' {
		if value, err := unquoteDouble(text); err == nil {
			return value
		}
	}
	return text
}

func unquoteDouble(text string) (string, error) {
	var b strings.Builder
	for i := 1; i < len(text)-1; i++ {
		c := text[i]
		if c != '\\' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(text)-1 {
			return "", fmt.Errorf("字符串转义不完整")
		}
		switch text[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '\\':
			b.WriteByte('\\')
		case '"':
			b.WriteByte('"')
		case '/':
			b.WriteByte('/')
		case '0':
			b.WriteByte(0)
		case 'u':
			if i+4 >= len(text) {
				return "", fmt.Errorf("Unicode 转义不完整")
			}
			code, err := strconv.ParseInt(text[i+1:i+5], 16, 32)
			if err != nil {
				return "", fmt.Errorf("Unicode 转义无效")
			}
			b.WriteRune(rune(code))
			i += 4
		default:
			b.WriteByte(text[i])
		}
	}
	return b.String(), nil
}

func parseYAMLScalar(text string, line yamlLine) (any, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, nil
	}
	if strings.HasPrefix(text, "'") {
		if len(text) < 2 || !strings.HasSuffix(text, "'") {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "单引号字符串未闭合"}
		}
		return strings.ReplaceAll(text[1:len(text)-1], "''", "'"), nil
	}
	if strings.HasPrefix(text, "\"") {
		if len(text) < 2 || !strings.HasSuffix(text, "\"") {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "双引号字符串未闭合"}
		}
		value, err := unquoteDouble(text)
		if err != nil {
			return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: err.Error()}
		}
		return value, nil
	}
	lower := strings.ToLower(text)
	switch lower {
	case "null", "~":
		return nil, nil
	case "true", "yes", "on":
		return true, nil
	case "false", "no", "off":
		return false, nil
	}
	if i, err := strconv.ParseInt(text, 0, 64); err == nil {
		return int(i), nil
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil && strings.ContainsAny(text, ".eE") && !strings.HasPrefix(lower, "0x") {
		return f, nil
	}
	if !utf8.ValidString(text) {
		return nil, &YAMLParseError{Line: line.no, Col: line.indent + 1, Msg: "文本编码无效"}
	}
	return text, nil
}

// formatYAML emits YAML preserving mapping order (equivalent to
// yaml.safe_dump(allow_unicode=True, sort_keys=False)).
func formatYAML(value any) string {
	var b strings.Builder
	writeYAML(&b, value, 0, false)
	out := b.String()
	if !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return out
}

func writeYAML(b *strings.Builder, value any, indent int, inline bool) {
	pad := strings.Repeat(" ", indent)
	switch t := value.(type) {
	case *OrderedMap:
		if len(t.Keys) == 0 {
			b.WriteString("{}\n")
			return
		}
		for i, k := range t.Keys {
			v := t.Values[k]
			if !(inline && i == 0) {
				b.WriteString(pad)
			}
			b.WriteString(yamlKey(k))
			b.WriteString(":")
			switch child := v.(type) {
			case *OrderedMap:
				if len(child.Keys) == 0 {
					b.WriteString(" {}\n")
				} else {
					b.WriteString("\n")
					writeYAML(b, child, indent+2, false)
				}
			case []any:
				if len(child) == 0 {
					b.WriteString(" []\n")
				} else {
					b.WriteString("\n")
					writeYAML(b, child, indent+2, false)
				}
			default:
				b.WriteString(" ")
				b.WriteString(yamlScalar(v))
				b.WriteString("\n")
			}
		}
	case []any:
		if len(t) == 0 {
			b.WriteString("[]\n")
			return
		}
		for _, item := range t {
			b.WriteString(pad)
			b.WriteString("- ")
			switch child := item.(type) {
			case *OrderedMap:
				if len(child.Keys) == 0 {
					b.WriteString("{}\n")
				} else {
					writeYAML(b, child, indent+2, true)
				}
			case []any:
				b.WriteString("\n")
				writeYAML(b, child, indent+2, false)
			default:
				b.WriteString(yamlScalar(item))
				b.WriteString("\n")
			}
		}
	default:
		b.WriteString(pad)
		b.WriteString(yamlScalar(value))
		b.WriteString("\n")
	}
}

func yamlKey(key string) string {
	if key == "" || needsQuoting(key) {
		return quoteYAMLString(key)
	}
	return key
}

func yamlScalar(v any) string {
	switch t := v.(type) {
	case nil:
		return "null"
	case bool:
		if t {
			return "true"
		}
		return "false"
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case float64:
		return strconv.FormatFloat(t, 'g', -1, 64)
	case string:
		if needsQuoting(t) {
			return quoteYAMLString(t)
		}
		return t
	default:
		return quoteYAMLString(fmt.Sprint(t))
	}
}

func needsQuoting(s string) bool {
	if s == "" {
		return true
	}
	if s != strings.TrimSpace(s) {
		return true
	}
	lower := strings.ToLower(s)
	switch lower {
	case "null", "~", "true", "false", "yes", "no", "on", "off":
		return true
	}
	if _, err := strconv.ParseFloat(s, 64); err == nil {
		return true
	}
	if strings.ContainsAny(s, ":#{}[],&*!|>'\"%@`\n\r\t") {
		return true
	}
	if strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "? ") || s == "-" {
		return true
	}
	return false
}

func quoteYAMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 {
				b.WriteString(fmt.Sprintf(`\x%02x`, r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}
