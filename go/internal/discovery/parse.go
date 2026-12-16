package discovery

import (
	"fmt"
	"html"
	"regexp"
	"sort"
	"strings"
	"time"
)

// This file ports the discovery.py ranking parsers. The Python implementation
// uses lxml xpath; golang.org/x/net/html is not in go.mod, so this is a
// regex/segment parser covering the frozen page structures (JavDB movie-list
// cards, FC2 ranklist, MissAV thumbnail cards, JavLibrary video cards). Full
// lxml parity for future site markup changes should swap in x/net/html
// (reported as a dependency request).

func classAttrRE(className string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)class\s*=\s*["'][^"']*\b` + regexp.QuoteMeta(className) + `\b[^"']*["']`)
}

func splitByClass(content, className string) []string {
	re := classAttrRE(className)
	indexes := re.FindAllStringIndex(content, -1)
	if len(indexes) == 0 {
		return nil
	}
	out := make([]string, 0, len(indexes))
	for i, idx := range indexes {
		end := len(content)
		if i+1 < len(indexes) {
			end = indexes[i+1][0]
		}
		start := idx[0]
		// Include the opening tag for attribute inspection.
		if tagStart := strings.LastIndexByte(content[:start], '<'); tagStart >= 0 && start-tagStart < 2 {
			start = tagStart
		}
		out = append(out, content[start:end])
	}
	return out
}

func attrValue(segment, name string) string {
	re := regexp.MustCompile(`(?is)\b` + regexp.QuoteMeta(name) + `\s*=\s*["']([^"']*)["']`)
	m := re.FindStringSubmatch(segment)
	if m == nil {
		return ""
	}
	return html.UnescapeString(m[1])
}

func hasClassAttr(segment, className string) bool {
	return classAttrRE(className).MatchString(segment)
}

var tagStripRE = regexp.MustCompile(`(?s)<[^>]*>`)

func elementText(segment, className string) string {
	re := regexp.MustCompile(`(?is)<([a-zA-Z0-9]+)[^>]*class\s*=\s*["'][^"']*\b` + regexp.QuoteMeta(className) + `\b[^"']*["'][^>]*>(.*?)</([a-zA-Z0-9]+)>`)
	m := re.FindStringSubmatch(segment)
	if m == nil {
		// Fallback: attribute then text until next tag.
		attr := classAttrRE(className)
		idx := attr.FindStringIndex(segment)
		if idx == nil {
			return ""
		}
		rest := segment[idx[1]:]
		if pos := strings.IndexByte(rest, '>'); pos >= 0 {
			rest = rest[pos+1:]
		}
		rest = tagStripRE.ReplaceAllString(rest, " ")
		rest = html.UnescapeString(rest)
		return strings.Join(strings.Fields(rest), " ")
	}
	inner := tagStripRE.ReplaceAllString(m[2], " ")
	return strings.Join(strings.Fields(html.UnescapeString(inner)), " ")
}

func firstAnchorTag(segment string) string {
	re := regexp.MustCompile(`(?is)<a\b[^>]*>`)
	return re.FindString(segment)
}

func imgSrcIn(segment, classHint string) string {
	scope := segment
	if classHint != "" {
		re := regexp.MustCompile(`(?is)<([a-zA-Z0-9]+)[^>]*class\s*=\s*["'][^"']*\b` + regexp.QuoteMeta(classHint) + `\b[^"']*["'][^>]*>(.*?)</([a-zA-Z0-9]+)>`)
		if m := re.FindStringSubmatch(segment); m != nil {
			scope = m[2]
		}
	}
	re := regexp.MustCompile(`(?is)<img\b[^>]*>`)
	img := re.FindString(scope)
	if img == "" {
		return ""
	}
	return attrValue(img, "src")
}

func uniqueRows(rows []map[string]any) []map[string]any {
	seen := map[string]bool{}
	out := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		code, _ := row["code"].(string)
		if seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, row)
	}
	return out
}

func sourceDate(value string) string {
	if !regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`).MatchString(value) {
		return ""
	}
	if _, err := time.Parse("2006-01-02", value); err != nil {
		return ""
	}
	return value
}

var hrefVideoRE = regexp.MustCompile(`^/v/[A-Za-z0-9]+$`)

// ParseJavDB mirrors parse_javdb.
func ParseJavDB(content string, ranked bool) ([]map[string]any, error) {
	if ranked && !regexp.MustCompile(`(?is)<h3[^>]*class\s*=\s*["'][^"']*\bmain-title\b[^"']*["']`).MatchString(content) {
		return nil, NewSourceError("JavDB 未返回排行榜页面", 0, "")
	}
	rows := []map[string]any{}
	position := 0
	for _, card := range splitByClass(content, "item") {
		position++
		anchor := firstAnchorTag(card)
		if anchor == "" {
			continue
		}
		href := attrValue(anchor, "href")
		title := strings.TrimSpace(attrValue(anchor, "title"))
		codeRaw := elementText(card, "video-title")
		if strong := regexp.MustCompile(`(?is)<strong[^>]*>(.*?)</strong>`).FindStringSubmatch(codeRaw); strong != nil {
			codeRaw = tagStripRE.ReplaceAllString(strong[1], "")
		}
		code, ok := NormalizeCode(strings.TrimSpace(codeRaw))
		if !ok || title == "" || !hrefVideoRE.MatchString(href) {
			continue
		}
		row := map[string]any{
			"code": code, "title": title, "source": "javdb",
			"source_url":  JavDB + href,
			"cover":       SafeURL(JavDB, imgSrcIn(card, "cover"), []string{"jdbstatic.com"}),
			"released_at": sourceDate(elementText(card, "meta")),
		}
		if ranked {
			row["rank"] = position
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 && !classAttrRE("empty-message").MatchString(content) {
		return nil, NewSourceError("JavDB 页面结构改变或没有可识别的影片", 0, "")
	}
	return uniqueRows(rows), nil
}

// ParseFC2 mirrors parse_fc2.
func ParseFC2(content string) ([]map[string]any, error) {
	rows := []map[string]any{}
	hrefRE := regexp.MustCompile(`^/article_search\.php\?id=(\d{5,8})$`)
	for _, card := range splitByClass(content, "c-ranklist-110") {
		position := strings.TrimSpace(elementText(card, "c-ranklabel-120"))
		if position == "" {
			position = strings.TrimSpace(elementText(card, "c-ranklabel-121"))
		}
		if position == "" || strings.Trim(position, "0123456789") != "" {
			continue
		}
		rank := 0
		for _, r := range position {
			rank = rank*10 + int(r-'0')
		}
		// Cover link: anchor containing an img inside the thumbnail cell.
		tmb := splitByClass(card, "c-ranklist-110_tmb")
		scope := card
		if len(tmb) > 0 {
			scope = tmb[0]
		}
		anchorRe := regexp.MustCompile(`(?is)<a\b[^>]*>(.*?)</a>`)
		var href string
		var coverSrc string
		for _, m := range anchorRe.FindAllStringSubmatch(scope, -1) {
			inner := m[1]
			full := m[0]
			if strings.Contains(strings.ToLower(inner), "<img") {
				href = attrValue(full, "href")
				img := regexp.MustCompile(`(?is)<img\b[^>]*>`).FindString(inner)
				if img != "" {
					coverSrc = attrValue(img, "src")
				}
				break
			}
		}
		match := hrefRE.FindStringSubmatch(href)
		if match == nil || rank < 1 {
			continue
		}
		title := ""
		for _, m := range anchorRe.FindAllStringSubmatch(card, -1) {
			if attrValue(m[0], "href") != href {
				continue
			}
			if strings.Contains(strings.ToLower(m[1]), "<img") {
				continue
			}
			text := strings.Join(strings.Fields(html.UnescapeString(tagStripRE.ReplaceAllString(m[1], " "))), " ")
			if text != "" {
				title = text
				break
			}
		}
		if title == "" {
			continue
		}
		rows = append(rows, map[string]any{
			"rank": rank, "code": "FC2-" + match[1], "title": title, "source": "fc2",
			"source_url": FC2 + href, "released_at": "",
			"cover": SafeURL(FC2, coverSrc, []string{"fc2.com"}),
		})
	}
	if len(rows) == 0 {
		return nil, NewSourceError("FC2 未返回可识别的作品排行榜", 0, "")
	}
	sort.SliceStable(rows, func(i, j int) bool {
		return rows[i]["rank"].(int) < rows[j]["rank"].(int)
	})
	return uniqueRows(rows), nil
}

// ParseJavLibrary mirrors parse_javlibrary / _javlibrary_movies.
func ParseJavLibrary(content, source string, offset int) []map[string]any {
	rows := []map[string]any{}
	cards := splitByClass(content, "video")
	position := 0
	for _, card := range cards {
		position++
		code, ok := NormalizeCode(elementText(card, "id"))
		if !ok {
			continue
		}
		href := ""
		if anchor := firstAnchorTag(card); anchor != "" {
			href = attrValue(anchor, "href")
		}
		title := elementText(card, "title")
		if title == "" {
			title = code
		}
		coverSrc := ""
		if img := regexp.MustCompile(`(?is)<img\b[^>]*>`).FindString(card); img != "" {
			coverSrc = attrValue(img, "src")
		}
		rows = append(rows, map[string]any{
			"rank": offset + position, "code": code, "title": title, "source": source,
			"source_url":  SafeURL(JavLibrary+"/cn/", href, []string{"f101w.com"}),
			"cover":       SafeURL(JavLibrary+"/cn/", coverSrc, []string{"f101w.com", "dmm.co.jp"}),
			"released_at": "",
		})
	}
	return uniqueRows(rows)
}

// ParseMoreHot mirrors parse_more_hot / _missav_movies.
func ParseMoreHot(content, source string, offset int) []map[string]any {
	rows := []map[string]any{}
	position := 0
	for _, card := range splitByClass(content, "thumbnail") {
		if !hasClassAttr(card, "group") {
			continue
		}
		position++
		anchorRE := regexp.MustCompile(`(?is)<a\b[^>]*>`)
		code := ""
		href := ""
		for _, anchor := range anchorRE.FindAllString(card, -1) {
			alt := attrValue(anchor, "alt")
			if value, ok := NormalizeCode(alt); ok {
				if code == "" {
					code = value
					href = attrValue(anchor, "href")
				} else if value == code {
					href = attrValue(anchor, "href")
				}
			}
		}
		if code == "" {
			continue
		}
		title := elementText(card, "text-secondary")
		if title == "" {
			title = elementText(card, "truncate")
		}
		if title == "" {
			if img := regexp.MustCompile(`(?is)<img\b[^>]*>`).FindString(card); img != "" {
				title = attrValue(img, "alt")
			}
		}
		if title == "" {
			title = code
		}
		cover := ""
		if img := regexp.MustCompile(`(?is)<img\b[^>]*>`).FindString(card); img != "" {
			cover = attrValue(img, "data-src")
			if cover == "" {
				cover = attrValue(img, "src")
			}
		}
		rows = append(rows, map[string]any{
			"rank": offset + position, "code": code, "title": title, "source": source,
			"source_url":  SafeURL(MissAV, href, []string{"missav.live"}),
			"cover":       SafeURL(MissAV, cover, []string{"surrit.com", "missav.live"}),
			"released_at": "",
		})
	}
	return uniqueRows(rows)
}

// ParseRankingPage mirrors parse_ranking_page (single already-fetched page).
func ParseRankingPage(source, period, content string, page int, allowEmpty bool) ([]map[string]any, error) {
	if page < 1 {
		return nil, selectionErr("榜单页码无效")
	}
	if IsChallengePage(content) {
		return nil, NewSourceError("来源返回的仍是人机验证页，未写入缓存", 403, "challenge")
	}
	var rows []map[string]any
	var err error
	offset := (page - 1) * RankingPageSize[source]
	switch {
	case source == "javdb":
		rows, err = ParseJavDB(content, true)
	case source == "fc2":
		rows, err = ParseFC2(content)
	case source == "more_hot":
		rows = ParseMoreHot(content, source, offset)
	case func() bool {
		_, ok := JavLibraryBoards[source]
		return ok
	}():
		rows = ParseJavLibrary(content, source, offset)
	default:
		return nil, selectionErr("该来源不支持人工验证恢复")
	}
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 && !allowEmpty {
		return nil, NewSourceError(fmt.Sprintf("%s 未返回可识别的榜单", SourceName(source)), 0, "not_indexed")
	}
	_ = period
	return rows, nil
}
