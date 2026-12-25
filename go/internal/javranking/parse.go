package javranking

import (
	"errors"
	"fmt"
	"html"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/discovery"
)

// Error mirrors javranking.JavRankingError (a ValueError subclass): the public
// board could not be read or failed its sanity checks.
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

func javError(message string) error { return &Error{Message: message} }

// IsError reports whether err is a JavRanking error.
func IsError(err error) bool {
	var target *Error
	return errors.As(err, &target)
}

// splitLines mirrors Python str.splitlines(): it splits on every line boundary
// Python recognises (\n, \r, \r\n, \v, \f, \x1c-\x1e, \x85, \u2028, \u2029)
// and does not emit a trailing empty line for a final boundary.
func splitLines(s string) []string {
	lines := make([]string, 0, strings.Count(s, "\n")+1)
	start := 0
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !isLineBoundary(r) {
			i += size
			continue
		}
		lines = append(lines, s[start:i])
		if r == '\r' && i+size < len(s) && s[i+size] == '\n' {
			i += size + 1
		} else {
			i += size
		}
		start = i
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func isLineBoundary(r rune) bool {
	switch r {
	case '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x85, 0x2028, 0x2029:
		return true
	}
	return false
}

// MonthPeriod mirrors javranking.month_period: a strict YYYY-MM period, or ""
// for anything else (year 2000..2100, month 01..12).
func MonthPeriod(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	match := monthRE.FindStringSubmatch(text)
	if match == nil {
		return ""
	}
	year, _ := strconv.Atoi(match[1])
	month, _ := strconv.Atoi(match[2])
	if year < 2000 || year > 2100 || month < 1 || month > 12 {
		return ""
	}
	return fmt.Sprintf("%04d-%02d", year, month)
}

// MonthlySlug mirrors javranking.monthly_slug.
func MonthlySlug(period string) (string, error) {
	value := MonthPeriod(period)
	if value == "" {
		return "", javError("DMM 月度榜单周期无效")
	}
	return "dmm-monthly-" + value, nil
}

// MonthlyFromSlug mirrors javranking.monthly_from_slug.
func MonthlyFromSlug(slug any) string {
	text, ok := slug.(string)
	if !ok {
		return ""
	}
	const prefix = "dmm-monthly-"
	if !strings.HasPrefix(text, prefix) {
		return ""
	}
	return MonthPeriod(text[len(prefix):])
}

// MonthlyBoard mirrors javranking.monthly_board.
func MonthlyBoard(period string) (Board, error) {
	value := MonthPeriod(period)
	if value == "" {
		return Board{}, javError("DMM 月度榜单周期无效")
	}
	return Board{
		List: MonthlyList, Source: MonthlySource, Slug: "dmm-monthly-" + value,
		Name: MonthlyName, MinItems: MonthlyMinItems,
	}, nil
}

// BoardURL mirrors javranking.board_url (the awarded board is a site-level
// page, not one of /rankings/*).
func BoardURL(board Board) string {
	prefix := Base
	if board.List == "awarded" {
		prefix = Site
	}
	return prefix + board.Slug + ".md"
}

// BoardPageURL mirrors javranking.board_page_url.
func BoardPageURL(board Board) string {
	prefix := Base
	if board.List == "awarded" {
		prefix = Site
	}
	return prefix + board.Slug + "/"
}

// ParseMonthIndex mirrors javranking.parse_month_index: return the published
// YYYY-MM boards, newest first.
func ParseMonthIndex(content string) ([]string, error) {
	canonical := false
	for _, line := range splitLines(content) {
		if strings.TrimSpace(line) == "Canonical HTML: "+Base {
			canonical = true
			break
		}
	}
	if !canonical {
		return nil, javError("未收到 JavRanking 榜单目录")
	}
	months := map[string]bool{}
	for _, match := range monthLinkRE.FindAllStringSubmatch(content, -1) {
		if period := MonthPeriod(match[1] + "-" + match[2]); period != "" {
			months[period] = true
		}
	}
	if len(months) == 0 {
		return nil, javError("JavRanking 目录未列出 DMM 月度榜单")
	}
	out := make([]string, 0, len(months))
	for period := range months {
		out = append(out, period)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(out)))
	return out, nil
}

// ValidCode mirrors javranking.valid_code: the ASCII board code grammar with
// at least one digit.
func ValidCode(value any) bool {
	text, ok := value.(string)
	if !ok || !codeRE.MatchString(text) {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] >= '0' && text[i] <= '9' {
			return true
		}
	}
	return false
}

// nfkc implements the subset of unicode.normalize('NFKC') that matters for
// catalogue numbers: full-width ASCII forms (U+FF01..U+FF5E) and the
// ideographic space.
func nfkc(value string) string {
	var b strings.Builder
	b.Grow(len(value))
	for _, r := range value {
		switch {
		case r == 0x3000:
			b.WriteRune(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeNumber mirrors javranking.normalize_number: normalise a board
// number with the shared discovery identity rules. "" stands for None.
func NormalizeNumber(value any) string {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	raw := strings.ToUpper(strings.TrimSpace(nfkc(text)))
	if !ValidCode(raw) {
		return ""
	}
	if code, ok := discovery.NormalizeCode(raw); ok && code != "" {
		return code
	}
	return raw
}

// CoverURL mirrors javranking.cover_url: accept only the public cover files
// used by the board's own cards.
func CoverURL(value any) string {
	text, ok := value.(string)
	if !ok || text == "" {
		return ""
	}
	parts, err := url.Parse(text)
	if err != nil {
		return ""
	}
	if parts.Scheme != "https" {
		return ""
	}
	if parts.User != nil {
		username := parts.User.Username()
		password, hasPassword := parts.User.Password()
		if username != "" || (hasPassword && password != "") {
			return ""
		}
	}
	host := strings.ToLower(parts.Hostname())
	allowed := false
	for _, item := range coverHosts {
		if host == item || strings.HasSuffix(host, "."+item) {
			allowed = true
			break
		}
	}
	if !allowed {
		return ""
	}
	path := parts.EscapedPath()
	if coverPathRE.MatchString(path) || jdbCoverPathRE.MatchString(path) {
		return text
	}
	return ""
}

// ParseBoardCovers mirrors javranking.parse_board_covers: map video IDs and
// catalogue numbers to the covers embedded in a board page. A missing or
// changed payload only means no covers, never a failed board.
func ParseBoardCovers(content string) map[string]string {
	match := filmsJSONRE.FindStringSubmatch(content)
	if match == nil {
		return map[string]string{}
	}
	value, err := pyjson.ParseJSON([]byte(match[1]))
	if err != nil {
		return map[string]string{}
	}
	films, ok := value.([]any)
	if !ok {
		return map[string]string{}
	}
	covers := map[string]string{}
	for _, item := range films {
		film, ok := item.(*pyjson.OrderedMap)
		if !ok {
			continue
		}
		rawCover, _ := film.Get("coverUrl")
		cover := CoverURL(rawCover)
		if cover == "" {
			continue
		}
		if rawID, ok := film.Get("videoId"); ok {
			if key, ok := jsonPositiveIntString(rawID); ok {
				covers[key] = cover
			}
		}
		rawCode, _ := film.Get("code")
		if code := NormalizeNumber(rawCode); code != "" {
			covers[code] = cover
		}
	}
	return covers
}

// jsonPositiveIntString mirrors Python "isinstance(v, int) and not
// isinstance(v, bool) and v > 0" for a decoded JSON value: only integer
// literals qualify (1e2 and 928.0 are floats in Python).
func jsonPositiveIntString(value any) (string, bool) {
	number, ok := value.(pyjson.Number)
	if !ok {
		return "", false
	}
	text := string(number)
	if text == "" {
		return "", false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return "", false
		}
	}
	trimmed := strings.TrimLeft(text, "0")
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

// jsonLDCover mirrors javranking._json_ld_cover: walk every ld+json script
// depth-first and return the first accepted cover URL.
func jsonLDCover(content string) string {
	for _, match := range ldJSONRE.FindAllStringSubmatch(content, -1) {
		value, err := pyjson.ParseJSON([]byte(match[1]))
		if err != nil {
			continue
		}
		stack := []any{value}
		for len(stack) > 0 {
			node := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch item := node.(type) {
			case *pyjson.OrderedMap:
				if image, ok := item.Get("image"); ok {
					switch v := image.(type) {
					case string:
						if cover := CoverURL(v); cover != "" {
							return cover
						}
					case *pyjson.OrderedMap:
						if raw, ok := v.Get("url"); ok {
							if cover := CoverURL(raw); cover != "" {
								return cover
							}
						}
					}
				}
				for _, key := range item.Keys() {
					child, _ := item.Get(key)
					stack = append(stack, child)
				}
			case []any:
				stack = append(stack, item...)
			}
		}
	}
	return ""
}

// ParseTable mirrors javranking.parse_table: ranked rows from one public
// Markdown board. Rows keep the published rank (gaps included). Duplicate
// numbers collapse to the highest published position. Missing title/video
// cells fall back to the number and the public board URL.
func ParseTable(content, slug string) ([]map[string]any, error) {
	source := ""
	if board, ok := BoardBySlug[slug]; ok {
		source = SourceID(board)
	} else if MonthlyFromSlug(slug) != "" {
		source = MonthlySource
	} else {
		source = "javranking_" + slug
	}
	lines := splitLines(content)
	canonical := "Canonical HTML: " + Base + slug + "/"
	foundCanonical := false
	for _, line := range lines {
		if strings.TrimSpace(line) == canonical {
			foundCanonical = true
			break
		}
	}
	if !foundCanonical {
		return nil, javError(fmt.Sprintf("%s: 未收到该榜的 Markdown 页面", slug))
	}
	header := -1
	for index, line := range lines {
		cells := tableCells(line)
		if len(cells) >= 2 && cells[0] == "Rank" && cells[1] == "Code" {
			header = index
			break
		}
	}
	if header < 0 || header+1 >= len(lines) ||
		!tableSeparatorRE.MatchString(strings.TrimSpace(lines[header+1])) {
		return nil, javError(fmt.Sprintf("%s: 未找到 Rank / Code 榜单表", slug))
	}
	rows := make([]map[string]any, 0, len(lines)-header-2)
	skipped := 0
	for _, line := range lines[header+2:] {
		if strings.TrimSpace(line) == "" {
			break
		}
		if !strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "|") {
			break
		}
		cells := tableCells(line)
		if len(cells) < 2 || !isASCIIDecimal(cells[0]) {
			return nil, javError(fmt.Sprintf("%s: 榜单行格式变化", slug))
		}
		rank, err := strconv.Atoi(cells[0])
		if err != nil {
			return nil, javError(fmt.Sprintf("%s: 榜单行格式变化", slug))
		}
		if rank < 1 {
			return nil, javError(fmt.Sprintf("%s: 非法名次", slug))
		}
		code := NormalizeNumber(cells[1])
		if code == "" {
			// Some DMM products carry a descriptive name instead of an identifier.
			skipped++
			continue
		}
		title := code
		if len(cells) > 2 && cells[2] != "" {
			title = cells[2]
		}
		sourceURL := Base + slug + "/"
		if match := videoLinkRE.FindString(line); match != "" {
			sourceURL = match
		}
		rows = append(rows, map[string]any{
			"rank": rank, "code": code, "title": title, "source": source,
			"source_url": sourceURL, "cover": "", "released_at": "",
		})
	}
	if len(rows) == 0 {
		return nil, javError(fmt.Sprintf("%s: 榜单为空，取消更新", slug))
	}
	if skipped*10 > len(rows)+skipped {
		return nil, javError(fmt.Sprintf("%s: 无效番号超过一成，取消更新", slug))
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i]["rank"].(int) < rows[j]["rank"].(int)
	})
	seen := map[string]bool{}
	result := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		code := row["code"].(string)
		if seen[code] {
			continue
		}
		seen[code] = true
		result = append(result, row)
	}
	return result, nil
}

// tableCells mirrors `[cell.strip() for cell in line.strip().strip('|').split('|')]`.
func tableCells(line string) []string {
	trimmed := strings.Trim(strings.TrimSpace(line), "|")
	parts := strings.Split(trimmed, "|")
	cells := make([]string, len(parts))
	for i, part := range parts {
		cells[i] = strings.TrimSpace(part)
	}
	return cells
}

// htmlSpaceByte matches the ASCII whitespace HTML tag syntax mixes with
// attributes; HTMLParser uses \s in its tag/attr regular expressions.
func htmlSpaceByte(ch byte) bool {
	return ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' || ch == '\v'
}

// isASCIIDecimal mirrors `cell.isascii() and cell.isdecimal()`.
func isASCIIDecimal(text string) bool {
	if text == "" {
		return false
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return false
		}
	}
	return true
}

// videoCodeParser mirrors javranking.VideoCodeParser (html.parser.HTMLParser):
// collect the text of every <p class="video-code"> element, upper-cased and
// trimmed.
type videoCodeParser struct {
	active  bool
	capture []string
	codes   []string
}

func (p *videoCodeParser) feed(content string) {
	i := 0
	for i < len(content) {
		if content[i] != '<' {
			end := strings.IndexByte(content[i:], '<')
			if end < 0 {
				end = len(content)
			} else {
				end += i
			}
			if p.active {
				p.capture = append(p.capture, html.UnescapeString(content[i:end]))
			}
			i = end
			continue
		}
		if strings.HasPrefix(content[i:], "<!--") {
			end := strings.Index(content[i+4:], "-->")
			if end < 0 {
				return
			}
			i += 4 + end + 3
			continue
		}
		end := tagEnd(content, i)
		if end < 0 {
			// An unfinished tag at EOF is buffered by HTMLParser.close().
			return
		}
		inner := content[i+1 : end]
		if inner == "" {
			// "<>" is not a tag: HTMLParser emits it as data.
			if p.active {
				p.capture = append(p.capture, "<>")
			}
			i = end + 1
			continue
		}
		if inner[0] == '!' || inner[0] == '?' {
			i = end + 1
			continue
		}
		if inner[0] == '/' {
			i = end + 1
			name := strings.ToLower(strings.TrimSpace(inner[1:]))
			if space := strings.IndexFunc(name, unicode.IsSpace); space >= 0 {
				name = name[:space]
			}
			if name == "p" && p.active {
				p.codes = append(p.codes, strings.ToUpper(strings.TrimSpace(strings.Join(p.capture, ""))))
				p.active = false
				p.capture = nil
			}
			continue
		}
		if !isTagNameStart(inner[0]) {
			// A bare '<' (like "a < b") is data for HTMLParser.
			if p.active {
				p.capture = append(p.capture, html.UnescapeString(content[i:end+1]))
			}
			i = end + 1
			continue
		}
		i = end + 1
		name, attrs, selfClosing := parseStartTag(inner)
		if name == "" {
			continue
		}
		if name == "p" {
			class := attrs["class"]
			if tokensContain(strings.Fields(class), "video-code") {
				p.active = true
				p.capture = nil
			}
		}
		if selfClosing {
			if name == "p" && p.active {
				p.codes = append(p.codes, strings.ToUpper(strings.TrimSpace(strings.Join(p.capture, ""))))
				p.active = false
				p.capture = nil
			}
			continue
		}
		if name == "script" || name == "style" {
			closing := "</" + name
			lower := strings.ToLower(content[i:])
			idx := strings.Index(lower, closing)
			if idx < 0 {
				return
			}
			after := i + idx + len(closing)
			if gt := strings.IndexByte(content[after:], '>'); gt >= 0 {
				i = after + gt + 1
			} else {
				return
			}
		}
	}
}

func isTagNameStart(ch byte) bool {
	return ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
}

func tokensContain(tokens []string, target string) bool {
	for _, token := range tokens {
		if token == target {
			return true
		}
	}
	return false
}

// tagEnd returns the index of the '>' closing the tag starting at '<' (idx),
// honouring quoted attribute values. It returns -1 when the tag is unfinished.
func tagEnd(content string, idx int) int {
	var quote byte
	for i := idx + 1; i < len(content); i++ {
		ch := content[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '>':
			return i
		}
	}
	return -1
}

// parseStartTag parses a start tag body (between '<' and '>') the way
// HTMLParser does: lower-cased tag and attribute names, unescaped attribute
// values, last duplicate attribute wins.
func parseStartTag(inner string) (string, map[string]string, bool) {
	text := strings.TrimRightFunc(inner, htmlSpaceRune)
	selfClosing := false
	if strings.HasSuffix(text, "/") {
		selfClosing = true
		text = strings.TrimRightFunc(text[:len(text)-1], htmlSpaceRune)
	}
	i := 0
	for i < len(text) && !htmlSpaceByte(text[i]) {
		i++
	}
	name := strings.ToLower(text[:i])
	attrs := map[string]string{}
	for i < len(text) {
		for i < len(text) && (htmlSpaceByte(text[i]) || text[i] == '/') {
			i++
		}
		if i >= len(text) {
			break
		}
		start := i
		for i < len(text) && !htmlSpaceByte(text[i]) && text[i] != '=' && text[i] != '/' {
			i++
		}
		attrName := strings.ToLower(text[start:i])
		for i < len(text) && htmlSpaceByte(text[i]) {
			i++
		}
		value := ""
		if i < len(text) && text[i] == '=' {
			i++
			for i < len(text) && htmlSpaceByte(text[i]) {
				i++
			}
			if i < len(text) && (text[i] == '"' || text[i] == '\'') {
				quote := text[i]
				end := strings.IndexByte(text[i+1:], quote)
				if end < 0 {
					value = text[i+1:]
					i = len(text)
				} else {
					value = text[i+1 : i+1+end]
					i += end + 2
				}
			} else {
				start = i
				for i < len(text) && !htmlSpaceByte(text[i]) && text[i] != '>' {
					i++
				}
				value = text[start:i]
			}
			value = html.UnescapeString(value)
		}
		if attrName != "" {
			attrs[attrName] = value
		} else if i < len(text) {
			i++ // guarantee progress on stray characters
		}
	}
	return name, attrs, selfClosing
}

// ParseVideoDetail mirrors javranking.parse_video_detail: return the catalogue
// number and public cover of one awarded detail page.
func ParseVideoDetail(content string) (string, string, error) {
	parser := &videoCodeParser{}
	parser.feed(content)
	if len(parser.codes) != 1 || !ValidCode(parser.codes[0]) {
		return "", "", javError("神作榜影片详情缺少唯一有效番号，保留旧榜")
	}
	return parser.codes[0], jsonLDCover(content), nil
}

// ParseVideoDetailWithTitle parses one awarded detail page and additionally
// resolves its display title. ParseVideoDetail keeps its original signature
// for Python golden parity; awarded caching uses this richer helper.
func ParseVideoDetailWithTitle(content string) (code, cover, title string, err error) {
	code, cover, err = ParseVideoDetail(content)
	if err != nil {
		return "", "", "", err
	}
	return code, cover, ParseVideoTitle(content, code), nil
}

// MaxTitleRunes caps an accepted title candidate; longer values are truncated
// at a rune boundary so a malformed page cannot bloat the cache.
const MaxTitleRunes = 300

// titleSuffixRE strips a trailing site name from <title> text (for example
// "Sample Title - JavRanking").
var titleSuffixRE = regexp.MustCompile(`(?i)\s*[-\x{2013}\x{2014}|·]\s*(?:www\.)?javranking(?:\.[a-z]{2,})?\s*$`)

// cleanTitle normalises a raw title candidate: HTML entities are decoded,
// whitespace runs collapse to a single space, the value is trimmed and its
// length is capped. The text is otherwise kept verbatim as a plain string.
func cleanTitle(value string) string {
	text := html.UnescapeString(value)
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) > MaxTitleRunes {
		text = strings.TrimSpace(string(runes[:MaxTitleRunes]))
	}
	return text
}

func titleEqualsCode(title, code string) bool {
	if strings.EqualFold(title, code) {
		return true
	}
	normalizedCode := NormalizeNumber(code)
	return normalizedCode != "" && strings.EqualFold(NormalizeNumber(title), normalizedCode)
}

func acceptableTitle(candidate, code string) string {
	text := cleanTitle(candidate)
	if text == "" || titleEqualsCode(text, code) {
		return ""
	}
	return text
}

// jsonLDNames returns every non-empty string "name" found in ld+json scripts,
// depth-first, in the same traversal order as jsonLDCover.
func jsonLDNames(content string) []string {
	var names []string
	for _, match := range ldJSONRE.FindAllStringSubmatch(content, -1) {
		value, err := pyjson.ParseJSON([]byte(match[1]))
		if err != nil {
			continue
		}
		stack := []any{value}
		for len(stack) > 0 {
			node := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch item := node.(type) {
			case *pyjson.OrderedMap:
				if raw, ok := item.Get("name"); ok {
					if text, ok := raw.(string); ok {
						if cleaned := cleanTitle(text); cleaned != "" {
							names = append(names, cleaned)
						}
					}
				}
				for _, key := range item.Keys() {
					child, _ := item.Get(key)
					stack = append(stack, child)
				}
			case []any:
				stack = append(stack, item...)
			}
		}
	}
	return names
}

// titleHTMLParser extracts og:title, twitter:title, the first <title> and the
// first <h1> from one HTML document. It follows the same lightweight tag
// tokenizer as videoCodeParser: comments and script/style bodies are skipped,
// nested tags inside h1 are ignored while their text is captured.
type titleHTMLParser struct {
	ogTitle      string
	twitterTitle string
	title        string
	h1           string
	hasTitle     bool
	hasH1        bool
	activeTag    string
	capture      strings.Builder
}

func (p *titleHTMLParser) finishCapture() {
	text := strings.TrimSpace(p.capture.String())
	switch p.activeTag {
	case "title":
		if !p.hasTitle && text != "" {
			p.title = text
			p.hasTitle = true
		}
	case "h1":
		if !p.hasH1 && text != "" {
			p.h1 = text
			p.hasH1 = true
		}
	}
	p.activeTag = ""
	p.capture.Reset()
}

func (p *titleHTMLParser) feed(content string) {
	i := 0
	for i < len(content) {
		if content[i] != '<' {
			end := strings.IndexByte(content[i:], '<')
			if end < 0 {
				end = len(content)
			} else {
				end += i
			}
			if p.activeTag != "" {
				p.capture.WriteString(content[i:end])
			}
			i = end
			continue
		}
		if strings.HasPrefix(content[i:], "<!--") {
			end := strings.Index(content[i+4:], "-->")
			if end < 0 {
				return
			}
			i += 4 + end + 3
			continue
		}
		end := tagEnd(content, i)
		if end < 0 {
			return
		}
		inner := content[i+1 : end]
		if inner == "" {
			if p.activeTag != "" {
				p.capture.WriteString("<>")
			}
			i = end + 1
			continue
		}
		if inner[0] == '!' || inner[0] == '?' {
			i = end + 1
			continue
		}
		if inner[0] == '/' {
			i = end + 1
			name := strings.ToLower(strings.TrimSpace(inner[1:]))
			if space := strings.IndexFunc(name, unicode.IsSpace); space >= 0 {
				name = name[:space]
			}
			if p.activeTag != "" && name == p.activeTag {
				p.finishCapture()
			}
			continue
		}
		if !isTagNameStart(inner[0]) {
			if p.activeTag != "" {
				p.capture.WriteString(content[i : end+1])
			}
			i = end + 1
			continue
		}
		i = end + 1
		name, attrs, selfClosing := parseStartTag(inner)
		if name == "" {
			continue
		}
		switch name {
		case "meta":
			if p.ogTitle == "" && strings.EqualFold(attrs["property"], "og:title") && attrs["content"] != "" {
				p.ogTitle = attrs["content"]
			}
			if p.twitterTitle == "" && strings.EqualFold(attrs["name"], "twitter:title") && attrs["content"] != "" {
				p.twitterTitle = attrs["content"]
			}
			continue
		case "title":
			if !selfClosing && !p.hasTitle && p.activeTag == "" {
				p.activeTag = "title"
				p.capture.Reset()
			}
		case "h1":
			if !selfClosing && !p.hasH1 && p.activeTag == "" {
				p.activeTag = "h1"
				p.capture.Reset()
			}
		case "script", "style":
			if !selfClosing {
				closing := "</" + name
				lower := strings.ToLower(content[i:])
				idx := strings.Index(lower, closing)
				if idx < 0 {
					return
				}
				after := i + idx + len(closing)
				if gt := strings.IndexByte(content[after:], '>'); gt >= 0 {
					i = after + gt + 1
				} else {
					return
				}
			}
			continue
		}
		if selfClosing && p.activeTag == name {
			p.finishCapture()
		}
	}
	if p.activeTag != "" {
		p.finishCapture()
	}
}

// ParseVideoTitle resolves the display title of one detail page. Candidates
// are tried in priority order: ld+json name, og:title, twitter:title, <title>
// (with a trailing site suffix removed) and <h1>. The first usable value wins;
// an empty value or one equal to the catalogue number falls back to code.
func ParseVideoTitle(content, code string) string {
	parser := &titleHTMLParser{}
	parser.feed(content)
	candidates := jsonLDNames(content)
	if parser.ogTitle != "" {
		candidates = append(candidates, parser.ogTitle)
	}
	if parser.twitterTitle != "" {
		candidates = append(candidates, parser.twitterTitle)
	}
	if parser.title != "" {
		candidates = append(candidates, strings.TrimSpace(titleSuffixRE.ReplaceAllString(parser.title, "")))
	}
	if parser.h1 != "" {
		candidates = append(candidates, parser.h1)
	}
	for _, candidate := range candidates {
		if title := acceptableTitle(candidate, code); title != "" {
			return title
		}
	}
	return code
}

// ParseVideoCode mirrors javranking.parse_video_code.
func ParseVideoCode(content string) (string, error) {
	code, _, err := ParseVideoDetail(content)
	return code, err
}

// ParseAwardedIDs mirrors javranking.parse_awarded_ids: exactly TOP_COUNT
// unique awarded video links in page order.
func ParseAwardedIDs(content string) ([]string, error) {
	lines := splitLines(content)
	canonical := "Canonical HTML: " + Site + AwardedSlug + "/"
	foundCanonical := false
	for _, line := range lines {
		if strings.TrimSpace(line) == canonical {
			foundCanonical = true
			break
		}
	}
	if !foundCanonical {
		return nil, javError("未收到全站神作总榜的 Markdown 页面")
	}
	ids := make([]string, 0, TopCount)
	for _, line := range lines {
		if match := awardedLinkRE.FindStringSubmatch(strings.TrimSpace(line)); match != nil {
			ids = append(ids, match[1])
		}
	}
	if len(ids) != TopCount || len(uniqueSet(ids)) != TopCount {
		return nil, javError(fmt.Sprintf("神作榜链接数量异常（%d 条），保留旧榜", len(ids)))
	}
	return ids, nil
}

func uniqueSet(items []string) map[string]bool {
	out := make(map[string]bool, len(items))
	for _, item := range items {
		out[item] = true
	}
	return out
}

// awardedEntry stores the resolved number, public cover and display title of
// one video id. Cover == nil marks a legacy cache entry that stored only the
// code string; Title == nil marks a legacy entry without a stored title. The
// next run fetches the detail page once to fill every missing field.
type awardedEntry struct {
	Code  string
	Cover *string
	Title *string
}

type awardedCache struct {
	entries map[string]awardedEntry
	order   []string
}

func (c *awardedCache) set(key string, entry awardedEntry) {
	if _, exists := c.entries[key]; !exists {
		c.order = append(c.order, key)
	}
	c.entries[key] = entry
}

func (c *awardedCache) orderedMap() *pyjson.OrderedMap {
	out := pyjson.NewOrderedMap()
	for _, key := range c.order {
		entry := c.entries[key]
		cover := ""
		if entry.Cover != nil {
			cover = *entry.Cover
		}
		title := ""
		if entry.Title != nil {
			title = *entry.Title
		}
		out.Set(key, pyjson.NewOrderedMap().Set("code", entry.Code).Set("title", title).Set("cover", cover))
	}
	return out
}

func strPtr(value string) *string { return &value }

// loadAwardedCache mirrors javranking._awarded_cache.
func loadAwardedCache(path string) *awardedCache {
	cache := &awardedCache{entries: map[string]awardedEntry{}}
	if path == "" {
		return cache
	}
	raw, err := readOrderedJSON(path)
	if err != nil {
		return cache
	}
	saved, ok := raw.(*pyjson.OrderedMap)
	if !ok {
		return cache
	}
	for _, key := range saved.Keys() {
		value, _ := saved.Get(key)
		switch item := value.(type) {
		case string:
			if ValidCode(item) {
				cache.set(key, awardedEntry{Code: item, Cover: nil})
			}
		case *pyjson.OrderedMap:
			rawCode, _ := item.Get("code")
			code, _ := rawCode.(string)
			if ValidCode(code) {
				rawCover, _ := item.Get("cover")
				var title *string
				if rawTitle, ok := item.Get("title"); ok {
					if text, ok := rawTitle.(string); ok {
						if cleaned := cleanTitle(text); cleaned != "" {
							title = strPtr(cleaned)
						}
					}
				}
				// Unknown entry fields stay ignored; a missing or empty title
				// keeps Title nil so the next run refetches the detail page.
				cache.set(key, awardedEntry{Code: code, Cover: strPtr(CoverURL(rawCover)), Title: title})
			}
		}
	}
	return cache
}

// writeAwardedCache mirrors storage._write_json(cache_path, cache).
func writeAwardedCache(path string, cache *awardedCache) error {
	return writeJSONFile(path, cache.orderedMap())
}

// FetchAwardedItems mirrors javranking.fetch_awarded_items: resolve the
// awarded board's 100 video IDs through their public detail pages. sleep may
// be nil (no delay, used by focused tests).
func FetchAwardedItems(fetchMD, fetchDetail func(string) (string, error), cachePath string, sleep func(time.Duration)) ([]map[string]any, error) {
	content, err := fetchMD(Site + AwardedSlug + ".md")
	if err != nil {
		return nil, err
	}
	ids, err := ParseAwardedIDs(content)
	if err != nil {
		return nil, err
	}
	cache := loadAwardedCache(cachePath)
	missing := make([]string, 0, len(ids))
	for _, key := range ids {
		entry, ok := cache.entries[key]
		if !ok || entry.Cover == nil || entry.Title == nil {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		workers := DetailWorkers
		if workers > len(missing) {
			workers = len(missing)
		}
		if workers < 1 {
			workers = 1
		}
		type resolved struct {
			key   string
			entry awardedEntry
			err   error
		}
		jobs := make(chan string)
		results := make(chan resolved, len(missing))
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for key := range jobs {
					if sleep != nil {
						sleep(time.Duration(DetailDelaySeconds * float64(time.Second)))
					}
					page, fetchErr := fetchDetail(Site + "videos/" + key + "/")
					if fetchErr != nil {
						results <- resolved{key: key, err: fetchErr}
						continue
					}
					code, cover, title, err := ParseVideoDetailWithTitle(page)
					if err != nil {
						results <- resolved{key: key, err: err}
						continue
					}
					results <- resolved{key: key, entry: awardedEntry{Code: code, Cover: strPtr(cover), Title: strPtr(title)}}
				}
			}()
		}
		go func() {
			for _, key := range missing {
				jobs <- key
			}
			close(jobs)
			wg.Wait()
			close(results)
		}()
		var firstErr error
		for item := range results {
			if item.err != nil {
				if firstErr == nil {
					firstErr = item.err
				}
				continue
			}
			if firstErr != nil {
				continue
			}
			cache.set(item.key, item.entry)
			if cachePath != "" {
				if err := writeAwardedCache(cachePath, cache); err != nil {
					// Keep this run in memory when the directory is not writable.
					cachePath = ""
				}
			}
		}
		if firstErr != nil {
			return nil, firstErr
		}
	}
	items := make([]map[string]any, 0, len(ids))
	seen := map[string]bool{}
	for index, key := range ids {
		entry := cache.entries[key]
		code := NormalizeNumber(entry.Code)
		if code == "" {
			return nil, javError(fmt.Sprintf("神作榜影片 %s 的番号无效，保留旧榜", key))
		}
		if seen[code] {
			return nil, javError("神作榜番号有重复，保留旧榜")
		}
		seen[code] = true
		cover := ""
		if entry.Cover != nil {
			cover = *entry.Cover
		}
		title := code
		if entry.Title != nil {
			if cleaned := cleanTitle(*entry.Title); cleaned != "" {
				title = cleaned
			}
		}
		items = append(items, map[string]any{
			"rank": index + 1, "code": code, "title": title, "source": "javranking_awarded",
			"source_url": Site + "videos/" + key + "/", "cover": cover, "released_at": "",
		})
	}
	limit := MinItems["awarded"]
	if len(items) < limit {
		name := BoardByID["javranking_awarded"].Name
		return nil, javError(fmt.Sprintf("%s 仅抓到 %d 个番号（至少 %d 个），拒绝覆盖已有榜单",
			name, len(items), limit))
	}
	return items, nil
}

func htmlSpaceRune(r rune) bool {
	return r < 128 && htmlSpaceByte(byte(r))
}

// FetchBoard mirrors javranking.fetch_board. minimum == nil uses MinItems;
// coverFetch may be nil to skip the cover enhancement.
func FetchBoard(board Board, fetch func(string) (string, error), minimum *int, coverFetch func(string) (string, error)) ([]map[string]any, error) {
	content, err := fetch(BoardURL(board))
	if err != nil {
		return nil, err
	}
	items, err := ParseTable(content, board.Slug)
	if err != nil {
		return nil, err
	}
	limit := 1
	if declared, ok := MinItems[board.List]; ok {
		limit = declared
	}
	if minimum != nil {
		limit = *minimum
	}
	if len(items) < limit {
		return nil, javError(fmt.Sprintf("%s 仅抓到 %d 个番号（至少 %d 个），拒绝覆盖已有榜单",
			board.Name, len(items), limit))
	}
	if coverFetch != nil {
		// Covers are an enhancement: a blocked or changed HTML page must not
		// discard a valid board, so the rows simply keep their empty cover.
		covers := map[string]string{}
		page, pageErr := coverFetch(BoardPageURL(board))
		if pageErr == nil {
			covers = ParseBoardCovers(page)
		} else if !IsError(pageErr) {
			return nil, pageErr
		}
		for _, item := range items {
			cover := ""
			sourceURL, _ := item["source_url"].(string)
			if match := videoIDRE.FindStringSubmatch(sourceURL); match != nil {
				cover = covers[match[1]]
			}
			if cover == "" {
				if code, ok := item["code"].(string); ok {
					cover = covers[code]
				}
			}
			item["cover"] = cover
		}
	}
	return items, nil
}

// ItemFetchOptions carries the collaborators of FetchItems (Python's
// fetch_items keyword arguments).
type ItemFetchOptions struct {
	FetchMD     func(string) (string, error)
	FetchDetail func(string) (string, error)
	CoverFetch  func(string) (string, error)
	CachePath   string
	Sleep       func(time.Duration)
	Minimum     *int
}

// FetchItems mirrors javranking.fetch_items.
func FetchItems(source, period string, opts ItemFetchOptions) ([]map[string]any, error) {
	if source == MonthlySource {
		board, err := MonthlyBoard(period)
		if err != nil {
			return nil, err
		}
		minimum := MonthlyMinItems
		return FetchBoard(board, opts.FetchMD, &minimum, opts.CoverFetch)
	}
	board, ok := BoardByID[source]
	if !ok {
		return nil, javError("未知或未启用的榜单来源")
	}
	if board.List == "awarded" {
		return FetchAwardedItems(opts.FetchMD, opts.FetchDetail, opts.CachePath, opts.Sleep)
	}
	return FetchBoard(board, opts.FetchMD, opts.Minimum, opts.CoverFetch)
}

// readOrderedJSON reads a JSON file into the order-preserving pyjson tree.
// Missing, unreadable or malformed files behave like storage._read_json with
// a fallback (an error is returned so callers pick their fallback).
func readOrderedJSON(path string) (any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	value, err := pyjson.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	return value, nil
}
