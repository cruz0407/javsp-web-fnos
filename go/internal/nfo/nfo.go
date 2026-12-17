package nfo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	xmlDeclaration = `<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>`
	defaultMPAA    = "NC-17"
	defaultCountry = "日本"
)

// Error values mirror the Python exception classes raised by javsp/nfo.py and
// MovieInfo.get_info_dic so callers and parity tests can classify failures.
var (
	ErrInvalidXML = errors.New("ValueError: All strings must be XML compatible: Unicode or ASCII, no NULL bytes or control characters")
	ErrNilTitle   = errors.New("TypeError: bad argument type: NoneType(None)")
	// ErrMissingTemplateKey is wrapped as fmt.Errorf("%w: '%s'", ...), matching
	// Python's KeyError message format.
	ErrMissingTemplateKey = errors.New("KeyError")
)

// Info carries the MovieInfo fields consumed by write_nfo and get_info_dic.
// JSON tags match vendor/JavSP/javsp/datatype.py so unittest fixtures can be
// decoded directly. Title is a pointer because Python distinguishes None
// (E.title(None) -> TypeError) from the empty string (E.title(”) ->
// <title></title>). All other fields only use Python truthiness, where nil
// and "" / empty slices are equivalent.
type Info struct {
	DVDID            string            `json:"dvdid,omitempty"`
	CID              string            `json:"cid,omitempty"`
	URL              string            `json:"url,omitempty"`
	Plot             string            `json:"plot,omitempty"`
	Cover            string            `json:"cover,omitempty"`
	BigCover         string            `json:"big_cover,omitempty"`
	Genre            []string          `json:"genre,omitempty"`
	GenreID          []string          `json:"genre_id,omitempty"`
	GenreNorm        []string          `json:"genre_norm,omitempty"`
	Score            string            `json:"score,omitempty"`
	Title            *string           `json:"title,omitempty"`
	OriTitle         string            `json:"ori_title,omitempty"`
	Magnet           []string          `json:"magnet,omitempty"`
	Serial           string            `json:"serial,omitempty"`
	Actress          []string          `json:"actress,omitempty"`
	ActressPics      map[string]string `json:"actress_pics,omitempty"`
	Director         string            `json:"director,omitempty"`
	Duration         string            `json:"duration,omitempty"`
	Producer         string            `json:"producer,omitempty"`
	Publisher        string            `json:"publisher,omitempty"`
	Uncensored       bool              `json:"uncensored,omitempty"`
	PublishDate      string            `json:"publish_date,omitempty"`
	PreviewPics      []string          `json:"preview_pics,omitempty"`
	PreviewVideo     string            `json:"preview_video,omitempty"`
	NfoTitle         string            `json:"nfo_title,omitempty"`
	OriPlot          string            `json:"ori_plot,omitempty"`
	PreviewPicGroups json.RawMessage   `json:"preview_pic_groups,omitempty"`
}

// String returns a pointer for Info.Title, mirroring a non-None Python value.
func String(s string) *string { return &s }

// UnmarshalJSON accepts the legacy vendor fixture shape where "genre" can be
// an empty string or a string instead of a list (SHMO-031 (arzon_iv).json
// carries ""). An empty string is falsy in Python and behaves like an empty
// list; a non-empty string is kept as a single-element list.
func (info *Info) UnmarshalJSON(data []byte) error {
	type alias Info
	aux := struct {
		*alias
		Genre json.RawMessage `json:"genre"`
	}{alias: (*alias)(info)}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	info.Genre = nil
	raw := bytes.TrimSpace(aux.Genre)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		info.Genre = list
		return nil
	}
	var single string
	if err := json.Unmarshal(raw, &single); err != nil {
		return fmt.Errorf("nfo: decode genre: %w", err)
	}
	if single != "" {
		info.Genre = []string{single}
	}
	return nil
}

// Defaults mirrors summarizer.default from vendor/JavSP/config.yml.
type Defaults struct {
	Title     string
	Actress   string
	Series    string
	Director  string
	Producer  string
	Publisher string
}

// Options mirrors the summarizer configuration read by nfo.py/get_info_dic.
// Use DefaultOptions for the bundled vendor/JavSP/config.yml defaults. A nil
// slice in a zero Options is filled from the same defaults; an explicit empty
// non-nil slice disables that field (matching a YAML `[]`).
type Options struct {
	CustomGenresFields []string
	CustomTagsFields   []string
	CensorOptions      []string
	Defaults           Defaults
}

// DefaultOptions returns the values from vendor/JavSP/config.yml.
func DefaultOptions() Options {
	return Options{
		CustomGenresFields: []string{"{genre}", "{censor}"},
		CustomTagsFields:   []string{"{genre}", "{censor}"},
		CensorOptions:      []string{"无码", "有码", "打码情况未知"},
		Defaults: Defaults{
			Title:     "#未知标题",
			Actress:   "#未知女优",
			Series:    "#未知系列",
			Director:  "#未知导演",
			Producer:  "#未知制作商",
			Publisher: "#未知发行商",
		},
	}
}

func normalizeOptions(opts Options) Options {
	def := DefaultOptions()
	if opts.CustomGenresFields == nil {
		opts.CustomGenresFields = def.CustomGenresFields
	}
	if opts.CustomTagsFields == nil {
		opts.CustomTagsFields = def.CustomTagsFields
	}
	if opts.CensorOptions == nil {
		opts.CensorOptions = def.CensorOptions
	}
	if opts.Defaults == (Defaults{}) {
		opts.Defaults = def.Defaults
	}
	return opts
}

// InfoDict mirrors MovieInfo.get_info_dic() in datatype.py.
func (info Info) InfoDict(opts Options) (map[string]string, error) {
	opts = normalizeOptions(opts)
	d := make(map[string]string, 15)
	num := info.DVDID
	if num == "" {
		num = info.CID
	}
	d["num"] = num

	title := ""
	if info.Title != nil {
		title = *info.Title
	}
	if title == "" {
		title = opts.Defaults.Title
	}
	d["title"] = title

	if info.OriTitle != "" {
		d["rawtitle"] = info.OriTitle
	} else {
		d["rawtitle"] = title
	}

	if len(info.Actress) > 0 {
		d["actress"] = strings.Join(info.Actress, ",")
	} else {
		d["actress"] = opts.Defaults.Actress
	}

	if info.Score != "" {
		d["score"] = info.Score
	} else {
		d["score"] = "0"
	}

	censorIndex := 0
	if info.Uncensored {
		censorIndex = 1
	}
	if len(opts.CensorOptions) == 0 || censorIndex >= len(opts.CensorOptions) {
		return nil, fmt.Errorf("IndexError: censor_options_representation index %d out of range", censorIndex)
	}
	d["censor"] = opts.CensorOptions[censorIndex]

	if info.Serial != "" {
		d["serial"] = info.Serial
	} else {
		d["serial"] = opts.Defaults.Series
	}
	if info.Director != "" {
		d["director"] = info.Director
	} else {
		d["director"] = opts.Defaults.Director
	}
	if info.Producer != "" {
		d["producer"] = info.Producer
	} else {
		d["producer"] = opts.Defaults.Producer
	}
	if info.Publisher != "" {
		d["publisher"] = info.Publisher
	} else {
		d["publisher"] = opts.Defaults.Publisher
	}

	date := info.PublishDate
	if date == "" {
		date = "0000-00-00"
	}
	d["date"] = date
	d["year"] = strings.Split(date, "-")[0]

	parts := strings.Split(num, "-")
	if len(parts) > 1 {
		d["label"] = parts[0]
	} else {
		d["label"] = "---"
	}

	switch {
	case len(info.GenreNorm) > 0:
		d["genre"] = strings.Join(info.GenreNorm, ",")
	case len(info.Genre) > 0:
		d["genre"] = strings.Join(info.Genre, ",")
	default:
		d["genre"] = ""
	}
	return d, nil
}

// Generate mirrors write_nfo's serialization half: it builds the <movie>
// tree with the exact nfo.py field order/conditions and serializes it the way
// lxml.etree.tostring(..., encoding='unicode', pretty_print=True,
// doctype='<?xml version="1.0" encoding="UTF-8" standalone="yes" ?>') does.
func Generate(info Info, opts Options) (string, error) {
	opts = normalizeOptions(opts)
	dict, err := info.InfoDict(opts)
	if err != nil {
		return "", err
	}

	root := &node{name: "movie"}

	title := info.NfoTitle
	if title == "" {
		if info.Title == nil {
			return "", ErrNilTitle
		}
		title = *info.Title
	}
	if err := root.appendLeaf("title", title); err != nil {
		return "", err
	}
	if info.OriTitle != "" {
		if err := root.appendLeaf("originaltitle", info.OriTitle); err != nil {
			return "", err
		}
	}
	if info.Score != "" {
		if err := root.appendLeaf("rating", info.Score); err != nil {
			return "", err
		}
	}
	if info.Plot != "" {
		if err := root.appendLeaf("plot", info.Plot); err != nil {
			return "", err
		}
	}
	if info.OriPlot != "" {
		if err := root.appendLeaf("originalplot", info.OriPlot); err != nil {
			return "", err
		}
	}
	if info.Duration != "" {
		if err := root.appendLeaf("runtime", info.Duration); err != nil {
			return "", err
		}
	}
	if err := root.appendLeaf("mpaa", defaultMPAA); err != nil {
		return "", err
	}
	if info.DVDID != "" {
		if err := root.appendLeaf("uniqueid", info.DVDID, attr{"type", "num"}, attr{"default", "true"}); err != nil {
			return "", err
		}
	}
	if info.CID != "" {
		if err := root.appendLeaf("uniqueid", info.CID, attr{"type", "cid"}); err != nil {
			return "", err
		}
	}

	genres := make([]string, 0, len(info.GenreNorm)+len(info.Genre)+len(opts.CustomGenresFields))
	if len(info.GenreNorm) > 0 {
		genres = append(genres, info.GenreNorm...)
	} else if len(info.Genre) > 0 {
		genres = append(genres, info.Genre...)
	}
	for _, tpl := range opts.CustomGenresFields {
		rendered, err := formatTemplate(tpl, dict)
		if err != nil {
			return "", err
		}
		genres = append(genres, rendered)
	}
	for _, genre := range dedupe(genres) {
		if err := root.appendLeaf("genre", genre); err != nil {
			return "", err
		}
	}

	tags := make([]string, 0, len(opts.CustomTagsFields))
	for _, tpl := range opts.CustomTagsFields {
		rendered, err := formatTemplate(tpl, dict)
		if err != nil {
			return "", err
		}
		tags = append(tags, rendered)
	}
	for _, tag := range dedupe(tags) {
		if err := root.appendLeaf("tag", tag); err != nil {
			return "", err
		}
	}

	if err := root.appendLeaf("country", defaultCountry); err != nil {
		return "", err
	}

	if info.Serial != "" {
		set := &node{name: "set"}
		if err := set.appendLeaf("name", info.Serial); err != nil {
			return "", err
		}
		root.children = append(root.children, set)
	}
	if info.Director != "" {
		if err := root.appendLeaf("director", info.Director); err != nil {
			return "", err
		}
	}
	if info.PublishDate != "" {
		if err := root.appendLeaf("premiered", info.PublishDate); err != nil {
			return "", err
		}
	}
	if info.Producer != "" {
		if err := root.appendLeaf("studio", info.Producer); err != nil {
			return "", err
		}
	}
	if info.PreviewVideo != "" {
		if err := root.appendLeaf("trailer", info.PreviewVideo); err != nil {
			return "", err
		}
	}

	for _, name := range info.Actress {
		actor := &node{name: "actor"}
		if err := actor.appendLeaf("name", name); err != nil {
			return "", err
		}
		if len(info.ActressPics) > 0 {
			if pic, ok := info.ActressPics[name]; ok {
				if err := actor.appendLeaf("thumb", pic); err != nil {
					return "", err
				}
			}
		}
		root.children = append(root.children, actor)
	}

	return serialize(root), nil
}

// Write mirrors write_nfo(info, nfo_file): serialize first, then atomically
// write the UTF-8 text (atomic_text: fsync temp + rename + parent dir fsync).
func Write(info Info, nfoFile string, opts Options) error {
	text, err := Generate(info, opts)
	if err != nil {
		return err
	}
	return AtomicText(nfoFile, text)
}

func dedupe(items []string) []string {
	if len(items) < 2 {
		return items
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	return out
}

type attr struct {
	name  string
	value string
}

type node struct {
	name     string
	attrs    []attr
	text     string
	children []*node
}

func (n *node) appendLeaf(tag, text string, attrs ...attr) error {
	if err := validateXMLString(text); err != nil {
		return fmt.Errorf("%w (%s)", err, tag)
	}
	for _, a := range attrs {
		if err := validateXMLString(a.value); err != nil {
			return fmt.Errorf("%w (%s %s)", err, tag, a.name)
		}
	}
	n.children = append(n.children, &node{name: tag, attrs: attrs, text: text})
	return nil
}

func validateXMLString(s string) error {
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			return fmt.Errorf("%w (invalid UTF-8)", ErrInvalidXML)
		}
		if !validXMLRune(r) {
			return fmt.Errorf("%w (U+%04X)", ErrInvalidXML, r)
		}
		i += size
	}
	return nil
}

// validXMLRune matches libxml2/lxml's XML 1.0 character acceptance, including
// rejecting U+FFFE/U+FFFF while accepting noncharacters in higher planes.
func validXMLRune(r rune) bool {
	return r == 0x9 || r == 0xA || r == 0xD ||
		(r >= 0x20 && r <= 0xD7FF) ||
		(r >= 0xE000 && r <= 0xFFFD) ||
		(r >= 0x10000 && r <= 0x10FFFF)
}

func escapeText(s string) string {
	if !strings.ContainsAny(s, "&<>\r") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '\r':
			b.WriteString("&#13;")
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func escapeAttr(s string) string {
	if !strings.ContainsAny(s, "&<>\"\n\t\r") {
		return s
	}
	var b strings.Builder
	b.Grow(len(s) + 8)
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\n':
			b.WriteString("&#10;")
		case '\t':
			b.WriteString("&#9;")
		case '\r':
			b.WriteString("&#13;")
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func serialize(root *node) string {
	var b strings.Builder
	b.WriteString(xmlDeclaration)
	b.WriteByte('\n')
	if len(root.children) == 0 {
		b.WriteString("<" + root.name + "/>\n")
		return b.String()
	}
	writeNode(&b, root, 0)
	b.WriteByte('\n')
	return b.String()
}

func writeNode(b *strings.Builder, n *node, depth int) {
	indent := strings.Repeat("  ", depth)
	b.WriteString(indent)
	b.WriteByte('<')
	b.WriteString(n.name)
	for _, a := range n.attrs {
		b.WriteByte(' ')
		b.WriteString(a.name)
		b.WriteString(`="`)
		b.WriteString(escapeAttr(a.value))
		b.WriteByte('"')
	}
	if len(n.children) > 0 {
		b.WriteString(">\n")
		for _, child := range n.children {
			writeNode(b, child, depth+1)
			b.WriteByte('\n')
		}
		b.WriteString(indent)
		b.WriteString("</")
		b.WriteString(n.name)
		b.WriteByte('>')
		return
	}
	// lxml never self-closes non-root elements, even with empty text:
	// <title></title>, <thumb></thumb>.
	b.WriteByte('>')
	b.WriteString(escapeText(n.text))
	b.WriteString("</")
	b.WriteString(n.name)
	b.WriteByte('>')
}

// formatTemplate mirrors Python str.format(**dict) for the placeholder syntax
// used by custom_genres_fields / custom_tags_fields: {{ and }} escapes,
// {name}, optional !s/!r conversion and simple align/width/precision specs.
func formatTemplate(tpl string, values map[string]string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(tpl); {
		switch tpl[i] {
		case '{':
			if i+1 < len(tpl) && tpl[i+1] == '{' {
				b.WriteByte('{')
				i += 2
				continue
			}
			end := strings.IndexByte(tpl[i+1:], '}')
			if end < 0 {
				return "", errors.New("ValueError: Single '{' encountered in format string")
			}
			piece, err := evalField(tpl[i+1:i+1+end], values)
			if err != nil {
				return "", err
			}
			b.WriteString(piece)
			i = i + 1 + end + 1
		case '}':
			if i+1 < len(tpl) && tpl[i+1] == '}' {
				b.WriteByte('}')
				i += 2
				continue
			}
			return "", errors.New("ValueError: Single '}' encountered in format string")
		default:
			b.WriteByte(tpl[i])
			i++
		}
	}
	return b.String(), nil
}

func evalField(content string, values map[string]string) (string, error) {
	nameEnd := len(content)
	for i := 0; i < len(content); i++ {
		if content[i] == '!' || content[i] == ':' {
			nameEnd = i
			break
		}
	}
	name := content[:nameEnd]
	rest := content[nameEnd:]
	conv := byte(0)
	if strings.HasPrefix(rest, "!") {
		if len(rest) < 2 || (rest[1] != 's' && rest[1] != 'r' && rest[1] != 'a') {
			return "", fmt.Errorf("ValueError: unsupported conversion in format field %q", content)
		}
		conv = rest[1]
		rest = rest[2:]
	}
	spec := ""
	if strings.HasPrefix(rest, ":") {
		spec = rest[1:]
		rest = ""
	}
	if rest != "" {
		return "", fmt.Errorf("ValueError: invalid format field %q", content)
	}
	if name == "" {
		return "", errors.New("IndexError: Replacement index 0 out of range for positional args tuple")
	}
	value, ok := values[name]
	if !ok {
		return "", fmt.Errorf("%w: '%s'", ErrMissingTemplateKey, name)
	}
	switch conv {
	case 'r':
		value = pythonRepr(value)
	case 'a':
		value = pythonASCII(value)
	}
	if spec != "" {
		return applyFormatSpec(value, spec)
	}
	return value, nil
}

func pythonRepr(s string) string {
	quote := byte('\'')
	if strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, '"') {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteByte(quote)
		default:
			if r < 0x20 || r == 0x7f {
				writeEscapedRune(&b, `\x`, r, 2)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte(quote)
	return b.String()
}

func writeEscapedRune(b *strings.Builder, prefix string, r rune, width int) {
	b.WriteString(prefix)
	hex := strconv.FormatInt(int64(r), 16)
	for i := len(hex); i < width; i++ {
		b.WriteByte('0')
	}
	b.WriteString(hex)
}

func pythonASCII(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			writeEscapedRune(&b, `\x`, r, 2)
		case r < 0x7f:
			b.WriteRune(r)
		case r <= 0xff:
			writeEscapedRune(&b, `\x`, r, 2)
		case r <= 0xffff:
			writeEscapedRune(&b, `\u`, r, 4)
		default:
			writeEscapedRune(&b, `\U`, r, 8)
		}
	}
	return b.String()
}

func applyFormatSpec(s, spec string) (string, error) {
	fill := ' '
	align := byte('<')
	rest := spec
	if len(rest) >= 2 && isAlignByte(rest[1]) {
		fill = rune(rest[0])
		align = rest[1]
		rest = rest[2:]
	} else if len(rest) >= 1 && isAlignByte(rest[0]) {
		align = rest[0]
		rest = rest[1:]
	}
	width := 0
	for len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
		width = width*10 + int(rest[0]-'0')
		rest = rest[1:]
	}
	precision := -1
	if strings.HasPrefix(rest, ".") {
		rest = rest[1:]
		digits := 0
		for digits < len(rest) && rest[digits] >= '0' && rest[digits] <= '9' {
			precision = precisionValue(precision, rest[digits])
			digits++
		}
		if digits == 0 {
			return "", fmt.Errorf("ValueError: invalid format spec %q", spec)
		}
		rest = rest[digits:]
	}
	if rest == "s" {
		rest = ""
	}
	if rest != "" {
		return "", fmt.Errorf("ValueError: unsupported format spec %q", spec)
	}
	runes := []rune(s)
	if precision >= 0 && precision < len(runes) {
		runes = runes[:precision]
	}
	if width <= len(runes) {
		return string(runes), nil
	}
	pad := width - len(runes)
	padStr := strings.Repeat(string(fill), pad)
	switch align {
	case '>':
		return padStr + string(runes), nil
	case '^':
		left := pad / 2
		right := pad - left
		return strings.Repeat(string(fill), left) + string(runes) + strings.Repeat(string(fill), right), nil
	default:
		return string(runes) + padStr, nil
	}
}

func precisionValue(current int, digit byte) int {
	if current < 0 {
		current = 0
	}
	return current*10 + int(digit-'0')
}

func isAlignByte(b byte) bool {
	return b == '<' || b == '>' || b == '^'
}
