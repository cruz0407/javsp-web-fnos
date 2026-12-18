package discovery

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// This file ports the discovery.py ranking parsers onto golang.org/x/net/html.
// The Python implementation uses lxml xpath; every helper below mirrors the
// xpath axes used there (descendant `.//`, direct child `./`, class-token
// predicate, normalize-space, string(@attr), attribute presence predicates,
// text()/normalize-space(.)). Parsing structure instead of splitting raw HTML
// keeps the adapters robust to site markup changes (nested wrappers, attribute
// reordering, entity encoding, whitespace/comment noise).

func parseDocument(content string) (*html.Node, error) {
	doc, err := html.Parse(strings.NewReader(content))
	if err != nil {
		return nil, NewSourceError("来源没有返回可解析的页面", 0, "")
	}
	return doc, nil
}

func nodeAttr(n *html.Node, name string) string {
	if n == nil {
		return ""
	}
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, name) {
			return attr.Val
		}
	}
	return ""
}

func hasAttr(n *html.Node, name string) bool {
	if n == nil {
		return false
	}
	for _, attr := range n.Attr {
		if strings.EqualFold(attr.Key, name) {
			return true
		}
	}
	return false
}

// hasClass mirrors the xpath predicate contains(concat(" ", normalize-space(@class), " "), " name ").
func hasClass(n *html.Node, className string) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	value := nodeAttr(n, "class")
	if value == "" {
		return false
	}
	for _, token := range strings.Fields(value) {
		if token == className {
			return true
		}
	}
	return false
}

// classAttrContains mirrors xpath contains(@class, "sub").
func classAttrContains(n *html.Node, substring string) bool {
	if n == nil || n.Type != html.ElementNode {
		return false
	}
	return strings.Contains(nodeAttr(n, "class"), substring)
}

func childElements(n *html.Node) []*html.Node {
	if n == nil {
		return nil
	}
	children := []*html.Node{}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			children = append(children, c)
		}
	}
	return children
}

// descendants returns all element descendants of root in document order
// (equivalent to xpath `.//*` / `.//tag`).
func descendants(root *html.Node, match func(*html.Node) bool) []*html.Node {
	out := []*html.Node{}
	if root == nil {
		return out
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode {
				if match(c) {
					out = append(out, c)
				}
				walk(c)
			}
		}
	}
	walk(root)
	return out
}

func firstDescendant(root *html.Node, match func(*html.Node) bool) *html.Node {
	nodes := descendants(root, match)
	if len(nodes) == 0 {
		return nil
	}
	return nodes[0]
}

func tagIs(name string) func(*html.Node) bool {
	return func(n *html.Node) bool {
		return strings.EqualFold(n.Data, name)
	}
}

// rawText concatenates all descendant text nodes in document order
// (equivalent to xpath string(.) / normalize-space(.) with no inserted spaces).
func rawText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(node *html.Node) {
		if node.Type == html.TextNode {
			b.WriteString(node.Data)
			return
		}
		for c := node.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return b.String()
}

// normalizeSpace mirrors xpath normalize-space(): collapse XML whitespace
// (space, tab, CR, LF) sequences and trim. Non-breaking spaces stay intact
// like in libxml2.
func normalizeSpace(value string) string {
	fields := strings.FieldsFunc(value, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	return strings.Join(fields, " ")
}

func normalizedText(n *html.Node) string {
	return normalizeSpace(rawText(n))
}

// firstDescendantWithClassText mirrors normalize-space(.//*[has_class(cls)]).
func firstDescendantWithClassText(root *html.Node, className string) string {
	node := firstDescendant(root, func(n *html.Node) bool { return hasClass(n, className) })
	if node == nil {
		return ""
	}
	return normalizedText(node)
}

func firstDescendantWithClassContainsText(root *html.Node, substring string) string {
	node := firstDescendant(root, func(n *html.Node) bool { return classAttrContains(n, substring) })
	if node == nil {
		return ""
	}
	return normalizedText(node)
}

// firstImgAttr mirrors string(.//img/@attr): the first img descendant that
// actually carries the attribute (xpath attribute nodes only exist when set).
func firstImgAttr(root *html.Node, attrName string) string {
	if root == nil {
		return ""
	}
	node := firstDescendant(root, func(n *html.Node) bool {
		return strings.EqualFold(n.Data, "img") && hasAttr(n, attrName)
	})
	if node == nil {
		return ""
	}
	return nodeAttr(node, attrName)
}

// imgAttrWithinClass mirrors string(.//*[has_class(cls)]//img/@attr).
func imgAttrWithinClass(root *html.Node, className, attrName string) string {
	container := firstDescendant(root, func(n *html.Node) bool { return hasClass(n, className) })
	if container == nil {
		return ""
	}
	return firstImgAttr(container, attrName)
}

// firstDirectChild returns the first direct child element matching match.
func firstDirectChild(n *html.Node, match func(*html.Node) bool) *html.Node {
	if n == nil {
		return nil
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && match(c) {
			return c
		}
	}
	return nil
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

var datePatternRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

func sourceDate(value string) string {
	if !datePatternRE.MatchString(value) {
		return ""
	}
	if _, err := time.Parse("2006-01-02", value); err != nil {
		return ""
	}
	return value
}

var hrefVideoRE = regexp.MustCompile(`^/v/[A-Za-z0-9]+$`)

// cardsInClassList mirrors //*[has_class(container)]/*[has_class(card)]:
// direct card children of every container with the given class, document order.
func cardsInClassList(doc *html.Node, containerClass, cardClass string) []*html.Node {
	containers := descendants(doc, func(n *html.Node) bool { return hasClass(n, containerClass) })
	cards := []*html.Node{}
	for _, container := range containers {
		for _, child := range childElements(container) {
			if hasClass(child, cardClass) {
				cards = append(cards, child)
			}
		}
	}
	return cards
}

// ParseJavDB mirrors parse_javdb / _javdb_movies.
func ParseJavDB(content string, ranked bool) ([]map[string]any, error) {
	doc, err := parseDocument(content)
	if err != nil {
		return nil, err
	}
	if ranked {
		mainTitle := firstDescendant(doc, func(n *html.Node) bool {
			return strings.EqualFold(n.Data, "h3") && hasClass(n, "main-title")
		})
		if mainTitle == nil {
			return nil, NewSourceError("JavDB 未返回排行榜页面", 0, "")
		}
	}
	return javdbMoviesFromDoc(doc, ranked)
}

// javdbMoviesFromDoc is _javdb_movies over an already parsed document (shared
// by parse_javdb and WebCatalog's search/actor pages).
func javdbMoviesFromDoc(doc *html.Node, ranked bool) ([]map[string]any, error) {
	rows := []map[string]any{}
	position := 0
	for _, card := range cardsInClassList(doc, "movie-list", "item") {
		position++
		link := firstDirectChild(card, tagIs("a"))
		if link == nil {
			continue
		}
		href := nodeAttr(link, "href")
		title := strings.TrimSpace(nodeAttr(link, "title"))
		codeText := ""
		if videoTitle := firstDescendant(link, func(n *html.Node) bool { return hasClass(n, "video-title") }); videoTitle != nil {
			if strong := firstDescendant(videoTitle, tagIs("strong")); strong != nil {
				codeText = normalizedText(strong)
			}
		}
		code, ok := NormalizeCode(codeText)
		if !ok || title == "" || !hrefVideoRE.MatchString(href) {
			continue
		}
		row := map[string]any{
			"code": code, "title": title, "source": "javdb",
			"source_url":  JavDB + href,
			"cover":       SafeURL(JavDB, imgAttrWithinClass(link, "cover", "src"), []string{"jdbstatic.com"}),
			"released_at": sourceDate(firstDescendantWithClassText(link, "meta")),
		}
		if ranked {
			row["rank"] = position
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		empty := firstDescendant(doc, func(n *html.Node) bool { return hasClass(n, "empty-message") })
		if empty == nil {
			return nil, NewSourceError("JavDB 页面结构改变或没有可识别的影片", 0, "")
		}
	}
	return uniqueRows(rows), nil
}

// ancestorOrSelfHasClass mirrors the xpath ancestor-or-self::*[has_class(c)].
func ancestorOrSelfHasClass(n *html.Node, className string) bool {
	for cur := n; cur != nil; cur = cur.Parent {
		if hasClass(cur, className) {
			return true
		}
	}
	return false
}

// ParseJavDBActors mirrors parse_javdb_actors: the actor-box class wraps the
// link; ids dedupe in first-seen order.
func ParseJavDBActors(content string) ([]map[string]any, error) {
	doc, err := parseDocument(content)
	if err != nil {
		return nil, err
	}
	container := firstDescendant(doc, func(n *html.Node) bool { return nodeAttr(n, "id") == "actors" })
	if container == nil {
		loginForm := firstDescendant(doc, func(n *html.Node) bool {
			if !strings.EqualFold(n.Data, "form") {
				return false
			}
			action := nodeAttr(n, "action")
			return strings.Contains(action, "/login") || strings.Contains(action, "/auth")
		})
		challengeScript := firstDescendant(doc, func(n *html.Node) bool {
			return strings.EqualFold(n.Data, "script") && strings.Contains(rawText(n), "challenge-platform")
		})
		if loginForm != nil || challengeScript != nil {
			return nil, NewSourceError("JavDB 要求登录或浏览器验证，当前无法读取公开演员搜索", 0, "")
		}
		return nil, NewSourceError("JavDB 未返回演员搜索结果页面", 0, "")
	}
	items := []map[string]any{}
	seen := map[string]bool{}
	for _, link := range descendants(container, func(n *html.Node) bool {
		return strings.EqualFold(n.Data, "a") && strings.HasPrefix(nodeAttr(n, "href"), "/actors/")
	}) {
		if !ancestorOrSelfHasClass(link, "actor-box") {
			continue
		}
		href := nodeAttr(link, "href")
		path := href
		if parsed, parseErr := url.Parse(href); parseErr == nil {
			path = parsed.Path
		}
		actorID := strings.Trim(strings.TrimPrefix(path, "/actors/"), "/")
		label := ""
		if strong := firstDescendant(link, tagIs("strong")); strong != nil {
			label = normalizedText(strong)
		}
		if label == "" {
			label = normalizedText(link)
		}
		if !actorIDRE.MatchString(actorID) || label == "" || seen[actorID] {
			continue
		}
		seen[actorID] = true
		items = append(items, map[string]any{"id": actorID, "name": label, "url": JavDB + path})
	}
	if len(items) == 0 {
		empty := firstDescendant(container, func(n *html.Node) bool { return hasClass(n, "empty-message") })
		if empty == nil {
			return nil, NewSourceError("JavDB 演员搜索页面结构改变或没有可识别的演员", 0, "")
		}
	}
	return items, nil
}

var (
	fc2HrefRE    = regexp.MustCompile(`^/article_search\.php\?id=(\d{5,8})$`)
	fc2RankLabel = regexp.MustCompile(`^[0-9]+$`)
)

// ParseFC2 mirrors parse_fc2.
func ParseFC2(content string) ([]map[string]any, error) {
	doc, err := parseDocument(content)
	if err != nil {
		return nil, err
	}
	rows := []map[string]any{}
	cards := descendants(doc, func(n *html.Node) bool { return hasClass(n, "c-ranklist-110") })
	for _, card := range cards {
		position := firstDescendantWithClassText(card, "c-ranklabel-120")
		if position == "" {
			position = firstDescendantWithClassText(card, "c-ranklabel-121")
		}
		if !fc2RankLabel.MatchString(position) {
			continue
		}
		rank, err := parsePositiveInt(position)
		if err != nil || rank < 1 {
			continue
		}
		// xpath .//*[has_class("c-ranklist-110_tmb")]/a[img]
		var coverLink *html.Node
		for _, container := range descendants(card, func(n *html.Node) bool { return hasClass(n, "c-ranklist-110_tmb") }) {
			candidate := firstDirectChild(container, func(n *html.Node) bool {
				return strings.EqualFold(n.Data, "a") && firstDirectChild(n, tagIs("img")) != nil
			})
			if candidate != nil {
				coverLink = candidate
				break
			}
		}
		if coverLink == nil {
			continue
		}
		href := nodeAttr(coverLink, "href")
		match := fc2HrefRE.FindStringSubmatch(href)
		if match == nil {
			continue
		}
		title := ""
		for _, link := range descendants(card, tagIs("a")) {
			if nodeAttr(link, "href") != href {
				continue
			}
			if firstDirectChild(link, tagIs("img")) != nil {
				continue
			}
			if text := normalizedText(link); text != "" {
				title = text
				break
			}
		}
		if title == "" {
			continue
		}
		coverSrc := ""
		if img := firstDirectChild(coverLink, tagIs("img")); img != nil {
			coverSrc = nodeAttr(img, "src")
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

func parsePositiveInt(value string) (int, error) {
	result := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("invalid integer")
		}
		result = result*10 + int(r-'0')
	}
	if result <= 0 {
		return 0, fmt.Errorf("non-positive integer")
	}
	return result, nil
}

// ParseJavLibrary mirrors parse_javlibrary / _javlibrary_movies.
func ParseJavLibrary(content, source string, offset int) []map[string]any {
	doc, err := parseDocument(content)
	if err != nil {
		return []map[string]any{}
	}
	// cards = //*[has_class("videos")]/*[has_class("video")], falling back to
	// //*[has_class("videothumblist")]//*[has_class("video")].
	cards := cardsInClassList(doc, "videos", "video")
	if len(cards) == 0 {
		for _, container := range descendants(doc, func(n *html.Node) bool { return hasClass(n, "videothumblist") }) {
			cards = append(cards, descendants(container, func(n *html.Node) bool { return hasClass(n, "video") })...)
		}
	}
	rows := []map[string]any{}
	position := 0
	for _, card := range cards {
		position++
		code, ok := NormalizeCode(firstDescendantWithClassText(card, "id"))
		if !ok {
			continue
		}
		link := firstDirectChild(card, tagIs("a"))
		if link == nil {
			link = firstDescendant(card, tagIs("a"))
		}
		href := ""
		if link != nil {
			href = nodeAttr(link, "href")
		}
		title := firstDescendantWithClassText(card, "title")
		if title == "" {
			title = code
		}
		rows = append(rows, map[string]any{
			"rank": offset + position, "code": code, "title": title, "source": source,
			"source_url":  SafeURL(JavLibrary+"/cn/", href, []string{"f101w.com"}),
			"cover":       SafeURL(JavLibrary+"/cn/", firstImgAttr(card, "src"), []string{"f101w.com", "dmm.co.jp"}),
			"released_at": "",
		})
	}
	return uniqueRows(rows)
}

// ParseMoreHot mirrors parse_more_hot / _missav_movies.
func ParseMoreHot(content, source string, offset int) []map[string]any {
	doc, err := parseDocument(content)
	if err != nil {
		return []map[string]any{}
	}
	cards := descendants(doc, func(n *html.Node) bool {
		return hasClass(n, "thumbnail") && hasClass(n, "group")
	})
	rows := []map[string]any{}
	position := 0
	for _, card := range cards {
		position++
		links := descendants(card, func(n *html.Node) bool {
			return strings.EqualFold(n.Data, "a") && hasAttr(n, "alt")
		})
		code := ""
		for _, link := range links {
			if value, ok := NormalizeCode(nodeAttr(link, "alt")); ok {
				code = value
				break
			}
		}
		if code == "" {
			continue
		}
		href := ""
		for _, link := range links {
			if value, ok := NormalizeCode(nodeAttr(link, "alt")); ok && value == code {
				href = nodeAttr(link, "href")
				break
			}
		}
		title := firstDescendantWithClassText(card, "text-secondary")
		if title == "" {
			title = firstDescendantWithClassContainsText(card, "truncate")
		}
		if title == "" {
			if img := firstDescendant(card, func(n *html.Node) bool { return strings.EqualFold(n.Data, "img") && hasAttr(n, "alt") }); img != nil {
				title = normalizeSpace(nodeAttr(img, "alt"))
			}
		}
		if title == "" {
			title = code
		}
		cover := firstImgAttr(card, "data-src")
		if cover == "" {
			cover = firstImgAttr(card, "src")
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
